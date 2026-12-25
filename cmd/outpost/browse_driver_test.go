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
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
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
	boxes   int  // message boxes opened after navigating
	loading int  // answers that are still to come before the page is loaded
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
			for range f.boxes {
				send(map[string]any{"method": "Page.javascriptDialogOpening", "params": map[string]any{"type": "alert", "message": "Saved"}})
			}
			f.loading = f.boxes + max(0, f.boxes-browseMaxDialogs)
			if f.boxes > 0 { // the page goes on when the last box is answered
				continue
			}
			send(map[string]any{"method": "Page.loadEventFired", "params": map[string]any{}})
			continue
		case "Page.handleJavaScriptDialog", "Runtime.terminateExecution":
			if f.loading--; f.loading == 0 {
				send(map[string]any{"method": "Page.loadEventFired", "params": map[string]any{}})
			}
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
	deadline := time.Now().Add(testPatience)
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

// pidRunning is false for a process that is gone, or that ended and only waits to be collected.
func pidRunning(pid int) bool {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return false
	}
	f := strings.Fields(string(b[bytes.LastIndexByte(b, ')')+1:]))
	return len(f) > 0 && f[0] != "Z" && f[0] != "X"
}

// A cancel that comes at the very moment the browser starts must stop it too: it stayed on the node when the signal
// fell between its start and the driver's note of it. Many at once, because a busy machine makes that gap wider.
func TestBrowseDriverCancelledAsTheBrowserStarts(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc to see whether the processes are gone")
	}
	exe, _ := os.Executable()
	chrome := filepath.Join(t.TempDir(), "fake-chrome")
	if err := os.WriteFile(chrome, []byte("#!/bin/sh\necho $$ > browser.pid\nkill -INT $PPID\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	var started atomic.Int32
	slots := make(chan struct{}, 16)
	for range 80 {
		dir := t.TempDir()
		if err := os.WriteFile(filepath.Join(dir, "a.html"), nil, 0o644); err != nil {
			t.Fatal(err)
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			slots <- struct{}{}
			defer func() { <-slots }()
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			cmd := exec.CommandContext(ctx, exe, "browse-driver", "--chrome", chrome, "--target", "a.html")
			cmd.Dir = dir
			_ = cmd.Run() // ends with an error: it was cancelled
			if ctx.Err() != nil {
				t.Error("the driver did not stop on the signal")
			}
			b, _ := os.ReadFile(filepath.Join(dir, "browser.pid"))
			pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
			if pid == 0 {
				return // stopped before it could note its id
			}
			started.Add(1)
			for i := 0; i < 100 && pidRunning(pid); i++ {
				time.Sleep(20 * time.Millisecond)
			}
			if pidRunning(pid) {
				t.Error("the browser is still running after the run was cancelled")
				if p, err := os.FindProcess(pid); err == nil {
					_ = p.Kill()
				}
			}
		}()
	}
	wg.Wait()
	if started.Load() == 0 {
		t.Error("no browser started, so nothing was tested")
	}
}

// SB-3: a browse run the node cancels (or that runs out of time) gets a signal to the driver
// only. The driver must stop the app and the browser it started before it leaves.
func TestBrowseDriverStopsAppAndBrowserWhenCancelled(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc to see whether the processes are gone")
	}
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})) // "the app answers"
	defer app.Close()
	dir := t.TempDir()
	// Stand-ins that note their process id and then stay, as a dev server and a browser would.
	chrome := filepath.Join(dir, "fake-chrome")
	if err := os.WriteFile(chrome, []byte("#!/bin/sh\necho $$ > browser.pid\nexec sleep 300\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	cmd := exec.CommandContext(context.Background(), exe, "browse-driver", "--chrome", chrome, "--target", app.URL+"/",
		"--start", "echo $$ > app.pid; exec sleep 300", "--wait-url", app.URL+"/")
	cmd.Dir = dir
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	setProcGroup(cmd) // as the node starts it; Cancel signals this group only
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	pidOf := func(name string) int {
		b, _ := os.ReadFile(filepath.Join(dir, name))
		pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
		return pid
	}
	running := pidRunning
	t.Cleanup(func() { // whatever the outcome, leave nothing behind
		killProcGroup(cmd)
		for _, name := range []string{"app.pid", "browser.pid"} {
			if p, err := os.FindProcess(pidOf(name)); err == nil && pidOf(name) > 0 {
				_ = p.Kill()
			}
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for pidOf("app.pid") == 0 || pidOf("browser.pid") == 0 {
		select {
		case <-exited:
			t.Fatalf("the driver ended before it started both: %s", stderr.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the driver did not start the app and the browser: %s", stderr.String())
		}
		time.Sleep(20 * time.Millisecond)
	}
	appPID, browserPID := pidOf("app.pid"), pidOf("browser.pid")
	if !running(appPID) || !running(browserPID) {
		t.Fatal("test set-up: the stand-ins are not running")
	}
	if err := cmd.Cancel(); err != nil { // what the node does on a cancel or a time limit
		t.Fatal(err)
	}
	select {
	case <-exited:
	case <-time.After(10 * time.Second):
		t.Fatal("the driver did not stop on the signal")
	}
	for i := 0; i < 100 && (running(appPID) || running(browserPID)); i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if running(appPID) {
		t.Error("the app the driver started is still running after the run was cancelled")
	}
	if running(browserPID) {
		t.Error("the browser the driver started is still running after the run was cancelled")
	}
	if _, err := os.Stat(filepath.Join(dir, ".browse-profile")); err == nil {
		t.Error("the browser profile was left in the job folder")
	}
}

// openInChromium runs the driver on a page with a real Chromium.
func openInChromium(t *testing.T, html, actions string) browseResult {
	t.Helper()
	chrome := os.Getenv("OUTPOST_TEST_CHROME")
	if chrome == "" || runtime.GOOS == "windows" {
		t.Skip("set OUTPOST_TEST_CHROME to a Chromium binary")
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<!doctype html><title>T</title>"+html), 0o644); err != nil {
		t.Fatal(err)
	}
	exe, _ := os.Executable()
	cmd := exec.Command(exe, "browse-driver", "--chrome", chrome, "--target", "index.html", "--actions", actions)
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
	return r
}

// F-1: a page stands still while a message box is open, and nobody closed it.
func TestBrowseAnswersMessageBoxes(t *testing.T) {
	fb := &fakeBrowser{boxes: browseMaxDialogs + 2}
	res, _ := fakeRunWith(t, fb, nil)
	fb.mu.Lock()
	seen := strings.Join(fb.seen, " ")
	fb.mu.Unlock()
	if n := strings.Count(seen, "Page.handleJavaScriptDialog"); n != browseMaxDialogs+2 {
		t.Errorf("%d boxes were answered, want %d", n, browseMaxDialogs+2)
	}
	if n := strings.Count(seen, "Runtime.terminateExecution"); n != 2 {
		t.Errorf("a script was ended %d times, want 2", n)
	}
	if len(res.Notes) != browseMaxDialogs+1 || !strings.Contains(res.Notes[0], `(alert) that says "Saved"`) || !strings.Contains(res.Notes[browseMaxDialogs], "12 message boxes") {
		t.Errorf("notes %q", res.Notes)
	}
}

func TestBrowseMessageBoxesRealChromium(t *testing.T) {
	r := openInChromium(t, `<h1 id=h>Before</h1><button onclick="alert('Saved');h.textContent=confirm('Sure?')+' '+prompt('Name?','Ada')">Go</button>`, `[{"click":1}]`)
	if !strings.Contains(r.Text, "# true Ada") || len(r.Notes) != 3 || !strings.Contains(r.Notes[0], "Saved") || !strings.Contains(r.Notes[2], "Name?") {
		t.Errorf("%+v", r)
	}
	if r := openInChromium(t, `<script>alert('at load')</script><h1>Hi</h1>`, ``); !strings.Contains(r.Text, "# Hi") || len(r.Notes) != 1 {
		t.Errorf("at load: %+v", r)
	}
	start := time.Now()
	if r := openInChromium(t, `<h1>Hi</h1><button onclick="for(;;)alert('again')">Go</button>`, `[{"click":1}]`); !strings.Contains(r.Text, "# Hi") || !strings.Contains(strings.Join(r.Notes, " "), "were stopped") {
		t.Errorf("in a loop: %+v", r)
	}
	t.Logf("a page that opens boxes in a loop took %s", time.Since(start))
}

// F-2: an element with display: contents has no box, but what is in it shows.
func TestBrowseDisplayContentsRealChromium(t *testing.T) {
	r := openInChromium(t, `<style>.c{display:contents}</style><div class=c><div class=c><h1>Hello</h1><button>Go</button>loose text<p style="display:none">no1</p></div></div>
<a class=c href="/card"><b>Card</b></a><div style="display:none"><div class=c>no2<button>no3</button></div></div><div class=c style="visibility:hidden">no4</div><div class=c></div>`, ``)
	if want := "# Hello\n[1] button: Go\nloose text\n[2] link: Card -> /card"; r.Text != want {
		t.Errorf("text %q, want %q", r.Text, want)
	}
}
