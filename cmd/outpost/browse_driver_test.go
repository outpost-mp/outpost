package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestBrowseTargetRule(t *testing.T) {
	for _, bad := range []string{"", "/etc/passwd", "../x.html", "a/../../x.html", "C:\\x.html", "\\\\host\\x", "http://example.com/", "https://localhost/", "http://localhost.example.com/", "http://user@localhost/", "file:///etc/passwd", "."} {
		if _, err := browseTarget(bad, "/work/ws1"); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
	for target, want := range map[string]string{
		"index.html":              "file:///work/ws1/index.html",
		"sub/page.html":           "file:///work/ws1/sub/page.html",
		"http://localhost:3000/x": "http://localhost:3000/x",
		"http://127.0.0.1:8080/":  "http://127.0.0.1:8080/",
	} {
		if got, err := browseTarget(target, "/work/ws1"); err != nil || got != want {
			t.Errorf("%q -> %q, %v (want %q)", target, got, err, want)
		}
	}
}

func TestParseBrowseActions(t *testing.T) {
	acts, err := parseBrowseActions(`[{"click":3},{"type":5,"text":"hi"},{"key":"Enter"},{"wait_ms":200}]`)
	if err != nil || len(acts) != 4 || *acts[0].Click != 3 || acts[1].Text != "hi" {
		t.Fatalf("%v %v", acts, err)
	}
	if a, err := parseBrowseActions(""); err != nil || a != nil {
		t.Fatalf("empty: %v %v", a, err)
	}
	var many []string
	for i := 0; i < browseMaxActions+1; i++ {
		many = append(many, `{"click":1}`)
	}
	for _, bad := range []string{"not json", `[{"click":1,"key":"Enter"}]`, `[{}]`, `[{"key":"F5"}]`, `[{"wait_ms":99999}]`, "[" + strings.Join(many, ",") + "]"} {
		if _, err := parseBrowseActions(bad); err == nil {
			t.Errorf("%q should be refused", bad)
		}
	}
}

// fakeBrowser answers the CDP calls the driver makes, over the same zero-terminated pipe protocol.
type fakeBrowser struct {
	clicked bool
	lan     bool // send a request for a numeric LAN address and a local one after navigating
	mu      sync.Mutex
	seen    []string
}

func (f *fakeBrowser) saw(m string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, s := range f.seen {
		if s == m {
			return true
		}
	}
	return false
}

func (f *fakeBrowser) serve(t *testing.T, fromDriver *os.File, toDriver *os.File) {
	br := bufio.NewReader(fromDriver)
	send := func(v any) { b, _ := json.Marshal(v); toDriver.Write(append(b, 0)) }
	for {
		line, err := br.ReadBytes(0)
		if err != nil {
			return
		}
		var m struct {
			ID     int            `json:"id"`
			Method string         `json:"method"`
			Params map[string]any `json:"params"`
		}
		if json.Unmarshal(bytes.TrimRight(line, "\x00"), &m) != nil {
			continue
		}
		f.mu.Lock()
		f.seen = append(f.seen, m.Method)
		f.mu.Unlock()
		result := map[string]any{}
		switch m.Method {
		case "Target.createTarget":
			result["targetId"] = "T1"
		case "Target.attachToTarget":
			result["sessionId"] = "S1"
		case "Page.navigate":
			send(map[string]any{"id": m.ID, "result": result})
			send(map[string]any{"method": "Runtime.consoleAPICalled", "params": map[string]any{"type": "error", "args": []any{map[string]any{"value": "boom"}}}})
			send(map[string]any{"method": "Network.loadingFailed", "params": map[string]any{"errorText": "net::ERR_NAME_NOT_RESOLVED"}})
			if f.lan {
				for i, u := range []string{"http://192.0.2.7/x", "http://127.0.0.1:8080/ok", "file:///x/app.js"} {
					send(map[string]any{"method": "Fetch.requestPaused", "params": map[string]any{"requestId": fmt.Sprint("r", i), "request": map[string]any{"url": u}}})
				}
			}
			send(map[string]any{"method": "Page.loadEventFired", "params": map[string]any{}})
			continue
		case "Runtime.evaluate":
			expr, _ := m.Params["expression"].(string)
			val := ""
			switch {
			case strings.HasSuffix(expr, "__op.click(7)"):
				val = "no element [7]"
			case strings.HasSuffix(expr, "__op.click(1)"):
				f.clicked = true
			case strings.HasSuffix(expr, "JSON.stringify(__op.snapshot())"):
				h := "# Start"
				if f.clicked {
					h = "# Clicked"
				}
				b, _ := json.Marshal(map[string]string{"title": "T", "url": "file:///x/index.html", "text": h + "\n[1] button: Go"})
				val = string(b)
			}
			result["result"] = map[string]any{"type": "string", "value": val}
		}
		send(map[string]any{"id": m.ID, "result": result})
	}
}

func fakeRun(t *testing.T, acts []browseAction) (*browseResult, *fakeBrowser) {
	t.Helper()
	return fakeRunWith(t, &fakeBrowser{}, acts)
}

func fakeRunWith(t *testing.T, fb *fakeBrowser, acts []browseAction) (*browseResult, *fakeBrowser) {
	t.Helper()
	toBR, toBW, _ := os.Pipe()
	fromBR, fromBW, _ := os.Pipe()
	go fb.serve(t, toBR, fromBW)
	defer func() { toBW.Close(); fromBW.Close() }()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	res, err := browseRun(ctx, newCDP(fromBR, toBW), "file:///x/index.html", acts, 5*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	return res, fb
}

func TestBrowseRunAgainstFakeBrowser(t *testing.T) {
	one := 1
	res, fb := fakeRun(t, []browseAction{{Click: &one}})
	if !fb.clicked || !strings.HasPrefix(res.Text, "# Clicked") || res.Title != "T" {
		t.Fatalf("result %+v", res)
	}
	if len(res.Console) != 1 || res.Console[0] != "error: boom" || len(res.FailedRequests) != 1 {
		t.Fatalf("logs %+v", res)
	}
	// A failed action stops the list and is reported; the page is still returned.
	seven := 7
	res, _ = fakeRun(t, []browseAction{{Click: &seven}, {Click: &one}})
	if len(res.Notes) != 1 || !strings.Contains(res.Notes[0], "action 1 (click [7]) failed: no element [7]") || !strings.HasPrefix(res.Text, "# Start") {
		t.Fatalf("failed action: %+v", res)
	}
}

// With a real Chromium (OUTPOST_TEST_CHROME=/path/to/chrome): a button changes a heading and logs an error.
func TestBrowseDriverRealChromium(t *testing.T) {
	chrome := os.Getenv("OUTPOST_TEST_CHROME")
	if chrome == "" || runtime.GOOS == "windows" {
		t.Skip("set OUTPOST_TEST_CHROME to a Chromium binary")
	}
	dir := t.TempDir()
	html := `<!doctype html><title>Demo</title><h1 id=h>Before</h1><button onclick="document.getElementById('h').textContent='After';console.error('clicked')">Go</button><a href="/x">Next</a><input name=email>`
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte(html), 0o644); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "browse-driver", "--chrome", chrome, "--target", "index.html", "--actions", `[{"click":1},{"type":3,"text":"a@example.com"}]`)
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("driver failed: %v: %s", err, stderr.String())
	}
	var r browseResult
	if err := json.Unmarshal(out, &r); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	if !strings.Contains(r.Text, "# After") || !strings.Contains(r.Text, "[1] button: Go") || !strings.Contains(r.Text, "[2] link: Next") || !strings.Contains(r.Text, `value="a@example.com"`) {
		t.Fatalf("text:\n%s", r.Text)
	}
	if len(r.Console) == 0 || !strings.Contains(r.Console[0], "clicked") {
		t.Fatalf("console %v", r.Console)
	}
}

// B-0: the driver stops at once, with the reason, when this process cannot listen on loopback.
func TestBrowseDriverFailsFastWhenLoopbackBlocked(t *testing.T) {
	unixOnly(t)
	old := localListenProbe
	localListenProbe = func() error { return errors.New("operation not permitted") }
	defer func() { localListenProbe = old }()
	var stderr bytes.Buffer
	oldErr := os.Stderr
	r, w, _ := os.Pipe()
	os.Stderr = w
	code := runBrowseDriver([]string{"--chrome", "/nonexistent", "--target", "http://localhost:3000/", "--start", "true", "--wait-url", "http://localhost:3000/"})
	w.Close()
	os.Stderr = oldErr
	io.Copy(&stderr, r)
	if code == 0 || !strings.Contains(stderr.String(), "strict sandbox blocks local network") {
		t.Fatalf("code %d: %s", code, stderr.String())
	}
}

// With a real Chromium: file and app targets both open under the strict sandbox with a network namespace
// (checked 2026-12-05 for roadmap agent-browse-tool). Skipped where user namespaces are blocked.
func TestBrowseDriverRealChromiumStrict(t *testing.T) {
	chrome := os.Getenv("OUTPOST_TEST_CHROME")
	if chrome == "" || runtime.GOOS != "linux" {
		t.Skip("set OUTPOST_TEST_CHROME to a Chromium binary (Linux)")
	}
	if !slices.Contains(sandboxLayers(sandboxStrict), "netns") {
		t.Skip("no network namespace here, so strict blocks localhost (the case the driver refuses)")
	}
	exe, _ := os.Executable()
	for _, app := range []bool{false, true} {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "index.html"), []byte(`<!doctype html><title>Demo</title><h1>Hi</h1>`), 0o644)
		argv := []string{exe, "browse-driver", "--chrome", chrome, "--target", "index.html"}
		if app {
			ln, _ := net.Listen("tcp", "127.0.0.1:0")
			port := ln.Addr().(*net.TCPAddr).Port
			ln.Close()
			addr := fmt.Sprintf("http://127.0.0.1:%d/", port)
			argv = []string{exe, "browse-driver", "--chrome", chrome, "--target", addr + "index.html", "--start",
				fmt.Sprintf("python3 -m http.server %d --bind 127.0.0.1", port), "--wait-url", addr}
		}
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Dir = dir
		pol := buildSandboxPolicy(sandboxInput{Mode: sandboxStrict, Dir: dir, ToolDir: t.TempDir(), CacheDir: t.TempDir(), HostEnv: os.Environ(),
			ExtraRO: []string{exe, filepath.Dir(filepath.Dir(chrome)), "/proc"}, Argv: argv})
		_ = os.MkdirAll(pol.Tmp, 0o700)
		if e := sandboxWrap(cmd, pol); e != nil {
			t.Skipf("sandbox unavailable: %v", e)
		}
		var so, se bytes.Buffer
		cmd.Stdout, cmd.Stderr = &so, &se
		if err := cmd.Run(); err != nil || !strings.Contains(so.String(), `"text":"# Hi"`) {
			t.Fatalf("app=%v: %v\nstdout=%s\nstderr=%s", app, err, so.String(), se.String())
		}
	}
}

func TestBrowseURLAllowed(t *testing.T) {
	for u, want := range map[string]bool{
		"file:///x/index.html": true, "data:text/html,hi": true, "blob:null/1": true,
		"http://localhost:3000/": true, "http://127.0.0.1/": true, "https://LOCALHOST/": true,
		"http://192.0.2.7/": false, "http://example.com/": false, "http://127.0.0.1.example.com/": false,
		"http://localhost@192.0.2.7/": false, "ftp://localhost/": false, "http://[::ffff:192.0.2.7]/": false,
	} {
		if got := browseURLAllowed(u); got != want {
			t.Errorf("%s: got %v want %v", u, got, want)
		}
	}
}

func TestBrowseBlocksNumericLANRequests(t *testing.T) {
	res, fb := fakeRunWith(t, &fakeBrowser{lan: true}, nil)
	deadline := time.Now().Add(3 * time.Second)
	for !(fb.saw("Fetch.failRequest") && fb.saw("Fetch.continueRequest")) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if !fb.saw("Fetch.failRequest") || !fb.saw("Fetch.continueRequest") {
		t.Fatalf("expected one blocked and one allowed request, saw %v", fb.seen)
	}
	found := false
	for _, f := range res.FailedRequests {
		if strings.Contains(f, "blocked http://192.0.2.7/x") {
			found = true
		}
		if strings.Contains(f, "127.0.0.1") || strings.Contains(f, "file:") {
			t.Errorf("allowed request listed as failed: %s", f)
		}
	}
	if !found {
		t.Errorf("blocked request missing from failed requests: %v", res.FailedRequests)
	}
}
