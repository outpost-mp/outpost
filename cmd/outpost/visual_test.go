package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func shotTask(t *testing.T) *Task {
	dir := t.TempDir()
	tk := &Task{ID: "task_x", dir: dir, Round: 1, Title: "Page", Status: "done", Planner: "claude"}
	os.MkdirAll(tk.repoDir(), 0o755)
	return tk
}

func TestPreviewTargets(t *testing.T) {
	tk := shotTask(t)
	write := func(p string) {
		if err := tk.writeFile(p, "<html></html>"); err != nil {
			t.Fatal(err)
		}
	}
	for _, p := range []string{"about.html", "index.html", "mockups/b.html", "mockups/a.html", "style.css"} {
		write(p)
	}
	tk.touch("about.html", "index.html", "mockups/a.html")
	got := previewTargets(tk, &Plan{})
	if len(got) != 2 || got[0].Page != "index.html" || got[1].Page != "about.html" {
		t.Fatalf("touched pages, index first: %+v", got)
	}
	if got := previewTargets(tk, &Plan{PreviewPage: "./about.html"}); len(got) != 1 || got[0].Page != "about.html" {
		t.Fatalf("preview page: %+v", got)
	}
	if got := previewTargets(tk, &Plan{PreviewPage: "missing.html"}); len(got) != 2 {
		t.Fatalf("missing preview page falls back to touched pages: %+v", got)
	}
	got = previewTargets(tk, &Plan{Mockup: true})
	if len(got) != 2 || got[0].Label != "a" || got[1].Label != "b" {
		t.Fatalf("mockup variants: %+v", got)
	}
	app := &Plan{PreviewCommand: "python3 app.py", PreviewURL: "http://127.0.0.1:8000"}
	if got := previewTargets(tk, app); len(got) != 1 || got[0].URL == "" {
		t.Fatalf("app target: %+v", got)
	}
	app.PreviewURL = "http://example.com/"
	if got := previewTargets(tk, app); len(got) == 1 && got[0].URL != "" {
		t.Fatalf("a remote URL must not be previewed: %+v", got)
	}
	// A stylesheet-only change shows the main page.
	tk2 := shotTask(t)
	tk2.writeFile("index.html", "x")
	tk2.writeFile("style.css", "x")
	tk2.touch("style.css")
	if got := previewTargets(tk2, &Plan{}); len(got) != 1 || got[0].Page != "index.html" {
		t.Fatalf("css-only change: %+v", got)
	}
	if got := previewTargets(shotTask(t), &Plan{}); len(got) != 0 {
		t.Fatalf("no pages, no targets: %+v", got)
	}
}

func TestValidateMockupPlan(t *testing.T) {
	ok := &Plan{Subtasks: []PlanSubtask{{Files: []string{"mockups/a.html"}}, {Files: []string{"mockups/b.html"}}}}
	if err := validateMockupPlan(ok); err != nil {
		t.Fatal(err)
	}
	for name, p := range map[string]*Plan{
		"one variant": {Subtasks: []PlanSubtask{{Files: []string{"mockups/a.html"}}}},
		"four":        {Subtasks: []PlanSubtask{{Files: []string{"mockups/a.html", "mockups/b.html", "mockups/c.html", "mockups/d.html"}}}},
		"real code":   {Subtasks: []PlanSubtask{{Files: []string{"mockups/a.html", "mockups/b.html", "app.py"}}}},
		"nested":      {Subtasks: []PlanSubtask{{Files: []string{"mockups/x/a.html", "mockups/b.html"}}}},
	} {
		if validateMockupPlan(p) == nil {
			t.Errorf("%s should be rejected", name)
		}
	}
}

func TestChromeArgs(t *testing.T) {
	a := chromeArgs("/usr/bin/chromium", "shot-phone.png", 390, 844, "mockups/a.html")
	j := strings.Join(a, " ")
	for _, want := range []string{"/usr/bin/chromium --headless", "--no-sandbox", "--window-size=390,844", "--screenshot=shot-phone.png", "mockups/a.html"} {
		if !strings.Contains(j, want) {
			t.Errorf("args lack %q: %s", want, j)
		}
	}
	if a[len(a)-1] != "mockups/a.html" {
		t.Errorf("the page must be last: %v", a)
	}
}

func TestNoChromiumNode(t *testing.T) {
	c := &Controller{lives: withConns(nil, map[string]*nodeConn{"a": {}}),
		nodes: map[string]*NodeRec{"a": {ID: "a", ExecEnabled: true, Hello: &Hello{Shell: shellSh, Tools: []ToolInfo{{Name: "go"}}}}}}
	if _, _, ok := c.chromiumNodeFor(nil); ok {
		t.Fatal("a node without Chromium must not be chosen")
	}
	tk := shotTask(t)
	tk.writeFile("index.html", "x")
	_, err := c.renderShots(context.Background(), tk, []shotTarget{{Label: "index", Page: "index.html"}})
	if err == nil || !strings.Contains(err.Error(), "Chromium") {
		t.Fatalf("want the Chromium note, got %v", err)
	}
	c.nodes["a"].Hello.Tools = append(c.nodes["a"].Hello.Tools, ToolInfo{Name: "chromium", Cmd: "chromium", Path: "/usr/bin/chromium"})
	if id, tl, ok := c.chromiumNodeFor(nil); !ok || id != "a" || tl.Path != "/usr/bin/chromium" {
		t.Fatalf("chromium node: %v %v %v", id, tl, ok)
	}
}

// fakeExecNode connects a websocket "node" that runs each exec job for real
// in a temp folder and reports the collected files back.
func fakeExecNode(t *testing.T, c *Controller, id string) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.liveLocked(id).conn = &nodeConn{conn: conn}
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(64 << 20)
	// A cancelled job may still be running here when the test ends: wait for it, or it writes into the test's
	// folders while they are being removed. Asking for a folder first makes the wait run before that removal.
	t.TempDir()
	done := make(chan struct{})
	t.Cleanup(func() { cancel(); <-done })
	go func() {
		defer close(done)
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			if env.Type != "job.dispatch" {
				continue
			}
			var jd JobDispatch
			json.Unmarshal(env.Body, &jd)
			dir, err := os.MkdirTemp("", "outpost-fake-exec-") // not t.TempDir: this is not the test's own goroutine
			if err != nil {
				t.Error(err)
				return
			}
			for _, in := range jd.Inputs {
				data, _ := base64.StdEncoding.DecodeString(in.InlineB64)
				os.MkdirAll(filepath.Dir(filepath.Join(dir, in.Path)), 0o755)
				os.WriteFile(filepath.Join(dir, in.Path), data, 0o644)
			}
			var spec ExecSpec
			json.Unmarshal(jd.Spec, &spec)
			cmd := exec.Command(spec.Argv[0], spec.Argv[1:]...)
			cmd.Dir = dir
			var errb strings.Builder
			cmd.Stderr = &errb
			code := -1
			if err := cmd.Run(); cmd.ProcessState != nil {
				code = cmd.ProcessState.ExitCode()
			} else {
				errb.WriteString(err.Error()) // it did not start
			}
			files := []FileEntry{}
			for _, pat := range jd.Collect {
				if data, err := os.ReadFile(filepath.Join(dir, pat)); err == nil {
					files = append(files, inlineFile(pat, data))
				}
			}
			os.RemoveAll(dir)
			out, _ := json.Marshal(ExecOutput{ExitCode: code, StderrTail: errb.String()})
			res, _ := json.Marshal(JobResult{JobID: jd.JobID, Status: "succeeded", Output: out, Files: files})
			c.handleNodeMessage(id, &Envelope{Type: "job.result", Body: res})
		}
	}()
	for i := 0; i < 100; i++ {
		c.mu.Lock()
		ok := c.peekLiveLocked(id).conn != nil
		c.mu.Unlock()
		if ok {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("fake node did not connect")
}

func newShotController(bin string) *Controller {
	return &Controller{
		jobs: map[string]*JobRec{},
		nodes: map[string]*NodeRec{"n": {ID: "n", Name: "n", ExecEnabled: true,
			Hello: &Hello{Shell: shellSh, Tools: []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: bin}}}}},
	}
}

// With a real headless Chromium available the whole path runs: inputs are
// sent, the browser renders, PNGs come back and are stored.
func TestRenderShotsWithBrowser(t *testing.T) {
	bin := os.Getenv("OUTPOST_TEST_CHROME")
	if bin == "" {
		if m, _ := filepath.Glob("/opt/pw-browsers/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell"); len(m) > 0 {
			bin = m[0]
		}
	}
	if bin == "" {
		t.Skip("no headless Chromium; set OUTPOST_TEST_CHROME")
	}
	c := newShotController(bin)
	fakeExecNode(t, c, "n")
	tk := shotTask(t)
	tk.writeFile("index.html", `<html><body style="background:#246"><h1>Hello</h1></body></html>`)
	shots, err := c.renderShots(context.Background(), tk, []shotTarget{{Label: "index", Page: "index.html"}})
	if err != nil {
		t.Fatal(err)
	}
	if len(shots) != 1 || shots[0].Desktop == "" || shots[0].Phone == "" {
		t.Fatalf("shots: %+v", shots)
	}
	for _, f := range []string{shots[0].Desktop, shots[0].Phone} {
		raw, err := os.ReadFile(filepath.Join(tk.shotsDir(), f))
		if err != nil || !isPNG(raw) {
			t.Fatalf("%s: %v", f, err)
		}
	}
}

func TestPickVariantAndShotServing(t *testing.T) {
	c := &Controller{tasks: map[string]*Task{}}
	tk := shotTask(t)
	tk.Mockup = true
	tk.Prompt = "A landing page for a bakery"
	tk.Plan = &Plan{Mockup: true}
	os.MkdirAll(tk.shotsDir(), 0o755)
	png, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR4nGP4z8DwHwAFAAH/q842iQAAAABJRU5ErkJggg==")
	os.WriteFile(filepath.Join(tk.shotsDir(), "a.png"), png, 0o644)
	tk.Messages = []TaskMessage{{ID: "m1", Kind: "mockup", Shots: []Shot{{Label: "a", Page: "mockups/a.html", Desktop: "a.png", Phone: "a.png"}}}}
	c.tasks[tk.ID] = tk

	req := httptest.NewRequest("GET", "/api/tasks/task_x/shot?name=../a.png", nil)
	req.SetPathValue("id", tk.ID)
	rec := httptest.NewRecorder()
	c.handleTaskShot(rec, req)
	if rec.Code != 200 || rec.Header().Get("Content-Type") != "image/png" {
		t.Fatalf("serve shot: %d %s", rec.Code, rec.Header().Get("Content-Type"))
	}

	pick := func(page string) int {
		req := httptest.NewRequest("POST", "/api/tasks/task_x/pick", strings.NewReader(`{"page":"`+page+`"}`))
		req.SetPathValue("id", tk.ID)
		rec := httptest.NewRecorder()
		c.handlePickVariant(rec, req)
		return rec.Code
	}
	if code := pick("mockups/zzz.html"); code != 409 {
		t.Fatalf("unknown variant: %d", code)
	}
	if !tk.Mockup {
		t.Fatal("a rejected pick must not change the task")
	}
}

// The full check: render, show the shots, let the (stub) planner see them,
// apply its fix, render again, and stop when it says the page is right.
func TestVisualCheckFixesWhatItSees(t *testing.T) {
	bin := os.Getenv("OUTPOST_TEST_CHROME")
	if bin == "" {
		if m, _ := filepath.Glob("/opt/pw-browsers/chromium_headless_shell-*/chrome-headless-shell-linux64/chrome-headless-shell"); len(m) > 0 {
			bin = m[0]
		}
	}
	if bin == "" {
		t.Skip("no headless Chromium; set OUTPOST_TEST_CHROME")
	}
	var calls, images int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			Messages []struct {
				Content []map[string]any `json:"content"`
			} `json:"messages"`
		}
		json.NewDecoder(r.Body).Decode(&body)
		for _, p := range body.Messages[0].Content {
			if p["type"] == "image" {
				images++
			}
		}
		calls++
		text := "<<<OK>>>"
		if calls == 1 {
			text = "ISSUES: the heading is unreadable on the phone\n<<<FILE index.html>>>\n<html><body><h1>Fixed</h1></body></html>\n<<<END>>>"
		}
		json.NewEncoder(w).Encode(map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "usage": map[string]int{"input_tokens": 10, "output_tokens": 2}})
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)

	c := newShotController(bin)
	c.dataDir = t.TempDir()
	enc, err := c.encrypt("test-key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	fakeExecNode(t, c, "n")
	tk := shotTask(t)
	tk.Status, tk.Prompt, tk.CapUSD, tk.ClaudeModel = "running", "a page with a heading", 5, "claude-sonnet-5-5"
	tk.Plan = &Plan{Title: "Page", Summary: "one page", PreviewPage: "index.html"}
	tk.writeFile("index.html", "<html><body><h1>Broken</h1></body></html>")
	tk.touch("index.html")
	c.visualCheck(context.Background(), tk)

	if calls != 2 {
		t.Fatalf("planner calls: %d (one fix, one OK); events %+v; messages %+v", calls, tk.Events, tk.Messages)
	}
	if images != 4 { // desktop and phone, twice
		t.Errorf("images sent: %d", images)
	}
	got, _ := os.ReadFile(filepath.Join(tk.repoDir(), "index.html"))
	if !strings.Contains(string(got), "Fixed") {
		t.Errorf("the fix was not written: %s", got)
	}
	kinds := map[string]int{}
	for _, m := range tk.Messages {
		kinds[m.Kind]++
	}
	if kinds["shots"] != 2 || kinds["event"] < 2 {
		t.Errorf("messages: %v", kinds)
	}
}

func TestShotProxyArgLimitsHosts(t *testing.T) {
	t.Setenv("OUTPOST_SHOT_ALLOW_HOSTS", "assets.example.com, bad host,x\"y")
	arg := shotProxyArg()
	const pre = "--proxy-pac-url=data:application/x-ns-proxy-autoconfig;base64,"
	if !strings.HasPrefix(arg, pre) {
		t.Fatalf("bad flag: %s", arg)
	}
	raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(arg, pre))
	if err != nil {
		t.Fatal(err)
	}
	pac := string(raw)
	for _, want := range []string{`"cdn.jsdelivr.net"`, `"assets.example.com"`, `host == "127.0.0.1"`, `return "PROXY 127.0.0.1:9"`} {
		if !strings.Contains(pac, want) {
			t.Errorf("proxy script lacks %s: %s", want, pac)
		}
	}
	for _, bad := range []string{"bad host", `x"y`} {
		if strings.Contains(pac, bad) {
			t.Errorf("unsafe host kept: %s", bad)
		}
	}
	if !strings.Contains(strings.Join(chromeArgs("c", "o.png", 1, 1, "p.html"), " "), pre) {
		t.Error("chromeArgs lacks the proxy flag")
	}
	if !strings.Contains(appShotScript, `"$4"`) {
		t.Error("the app screenshot script does not pass the proxy flag")
	}
}

// Chromium's socket in TMPDIR may not have a path over about 100 characters, and a job folder's often is.
func TestScreenshotsUseAShortTempFolder(t *testing.T) {
	if st, err := os.Stat("/dev/shm"); runtime.GOOS != "linux" || err != nil || !st.IsDir() {
		t.Skip("needs /dev/shm")
	}
	run := func(tmp string) string {
		argv := shotArgv([]string{"/bin/sh", "-c", `echo "$TMPDIR"; test -d "$TMPDIR" && echo "$0"; exit 3`, "a b"})
		cmd := exec.Command(argv[0], argv[1:]...)
		cmd.Env = append(os.Environ(), "TMPDIR="+tmp)
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState.ExitCode() != 3 {
			t.Fatalf("exit code lost: %v %s", err, out)
		}
		return string(out)
	}
	short := t.TempDir()[:4]
	if got := run(short); got != short+"\na b\n" {
		t.Errorf("a short one stays: %q", got)
	}
	got := run("/tmp/" + strings.Repeat("x", 80))
	dir, _, _ := strings.Cut(got, "\n")
	if !strings.HasPrefix(dir, "/dev/shm/ob") || !strings.HasSuffix(got, "\na b\n") {
		t.Fatalf("got %q", got)
	}
	if _, err := os.Stat(dir); err == nil {
		t.Errorf("%s was left behind", dir)
	}
	if a := shotArgv([]string{`C:\chrome.exe`, "x"}); a[0] != `C:\chrome.exe` {
		t.Errorf("no sh on Windows: %v", a)
	}
}

// A browser that crashes is tried once more, on another node when there is one, without OpenGL, and the
// log names the node that crashed and the one that took over.
func TestCrashedBrowserIsRetriedElsewhere(t *testing.T) {
	unixOnly(t) // the stand-in browsers are sh scripts
	dir := t.TempDir()
	png := filepath.Join(dir, "p.png")
	os.WriteFile(png, []byte("\x89PNG\r\n\x1a\nxxxx"), 0o644)
	script := func(name, body string) string {
		p := filepath.Join(dir, name)
		os.WriteFile(p, []byte("#!/bin/sh\n"+body), 0o755)
		return p
	}
	crash := script("crash", "echo 'x:FATAL:gpu.cc(1)] GPU process is not usable.' >&2\nexit 134\n")
	// works only with the retry's flag, so the second page shows that the call stayed on the node and kept it
	good := script("good", `case "$*" in *--use-gl=disabled*) ;; *) exit 1;; esac
for a in "$@"; do case "$a" in --screenshot=*) cp `+png+` "${a#--screenshot=}";; esac; done
`)
	for _, two := range []bool{true, false} {
		c := newShotController(crash)
		fakeExecNode(t, c, "n")
		want := "once more, on n."
		if two {
			c.nodes["z"] = &NodeRec{ID: "z", Name: "z", ExecEnabled: true,
				Hello: &Hello{Shell: shellSh, Tools: []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: good}}}}
			fakeExecNode(t, c, "z")
			want = "once more, on z."
		}
		c.nodes["n"].Hello.Tools[0].Path = crash
		tk := shotTask(t)
		tk.writeFile("index.html", "x")
		tk.writeFile("two.html", "x")
		targets := []shotTarget{{Label: "index", Page: "index.html"}, {Label: "two", Page: "two.html"}}
		shots, err := c.renderShots(context.Background(), tk, targets)
		if !two && (err == nil || !strings.Contains(err.Error(), "the browser failed on n (exit 134)")) {
			t.Fatalf("one node: %v", err)
		}
		if two && (err != nil || len(shots) != 2) {
			t.Fatalf("two nodes: %v %+v", err, shots)
		}
		logs := ""
		for _, l := range tk.Events {
			logs += l.Text + "\n"
		}
		if !strings.Contains(logs, want) {
			t.Errorf("want %q in the log:\n%s", want, logs)
		}
	}
}

// Where the sandbox shows /sys/bus/pci and refuses to list it, the browser is started without OpenGL: the driver asks
// pciHidden, the screenshot commands ask the same thing in shell.
func TestBrowserWithoutGraphicsCardList(t *testing.T) {
	was := pciList
	t.Cleanup(func() { pciList = was })
	pciList = filepath.Join(t.TempDir(), "none")
	if pciHidden() {
		t.Error("a missing list is not a hidden one")
	}
	if os.Getuid() != 0 && unixModes() {
		pciList = t.TempDir()
		os.Chmod(pciList, 0)
		list := pciList
		t.Cleanup(func() { os.Chmod(list, 0o700) })
		if !pciHidden() {
			t.Error("a list that may not be read is hidden")
		}
	}
	for _, sh := range []string{shotArgv([]string{"/usr/bin/chromium"})[2], appShotScript} {
		if !strings.Contains(sh, "gl="+noGLFlag) || !strings.Contains(sh, was) || !strings.Contains(sh, "$gl") {
			t.Errorf("a screenshot command does not check for hidden graphics cards:\n%s", sh)
		}
	}
}

// An app that started where the browser crashed, and not on the node the screenshot moved to, is not a broken app:
// no fix round may follow (appNoStart).
func TestAppThatStartedBeforeTheMoveIsNotBroken(t *testing.T) {
	unixOnly(t) // the stand-in browser and the app are sh scripts
	for _, tool := range []string{"curl", "python3"} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skip("needs " + tool)
		}
	}
	dir := t.TempDir()
	crash := filepath.Join(dir, "crash")
	os.WriteFile(crash, []byte("#!/bin/sh\nexit 134\n"), 0o755)
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	port := l.Addr().(*net.TCPAddr).Port
	l.Close()
	// the script waits 40 times a second for an app: shorter seconds, so the failed start takes a few
	os.WriteFile(filepath.Join(dir, "sleep"), []byte("#!/bin/sh\nPATH=/usr/bin:/bin exec sleep 0.2\n"), 0o755)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	c := newShotController(crash)
	fakeExecNode(t, c, "n")
	c.nodes["z"] = &NodeRec{ID: "z", Name: "z", ExecEnabled: true,
		Hello: &Hello{Shell: shellSh, Tools: []ToolInfo{{Name: "chromium", Cmd: "chromium", Path: crash}}}}
	fakeExecNode(t, c, "z")
	tk := shotTask(t)
	// serves the first time, fails from then on
	cmd := fmt.Sprintf("if mkdir %s/ran; then exec python3 -m http.server %d --bind 127.0.0.1; fi; echo 'SyntaxError: invalid syntax' >&2; exit 1", dir, port)
	_, err = c.renderShots(context.Background(), tk, []shotTarget{{Label: "app", Cmd: cmd, URL: fmt.Sprintf("http://127.0.0.1:%d/", port)}})
	if err == nil || !strings.Contains(err.Error(), "(exit 134)") || appFault(err, cmd) != "" {
		t.Fatalf("want the first node's browser crash, got %v", err)
	}
}
