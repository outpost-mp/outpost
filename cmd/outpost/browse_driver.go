package main

import (
	"bufio"
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// The text browser: `outpost browse-driver` runs on an exec node as a helper job (ExecSpec.Self), starts
// Chromium with a debugging pipe (no port that other jobs could reach), opens one page, runs a short list
// of actions and prints the page as numbered text. Each run starts fresh and keeps nothing.

//go:embed browse_snapshot.js
var browseSnapshotJS string

const (
	browseMaxActions = 20
	browseMaxWaitMS  = 5000
	browseLoadWait   = 15 * time.Second
	browseKeepLogs   = 20
	browseMaxText    = 30000
	browseMaxDialogs = 10 // message boxes that are only answered; from then on what the page is doing is ended as well
)

// browseAction is one step. Exactly one of click, type, select, key, wait_ms is set.
type browseAction struct {
	Click  *int   `json:"click,omitempty"`
	Type   *int   `json:"type,omitempty"`
	Text   string `json:"text,omitempty"`
	Select *int   `json:"select,omitempty"`
	Value  string `json:"value,omitempty"`
	Key    string `json:"key,omitempty"`
	WaitMS int    `json:"wait_ms,omitempty"`
}

func (a browseAction) label() string {
	switch {
	case a.Click != nil:
		return fmt.Sprintf("click [%d]", *a.Click)
	case a.Type != nil:
		return fmt.Sprintf("type into [%d]", *a.Type)
	case a.Select != nil:
		return fmt.Sprintf("select in [%d]", *a.Select)
	case a.Key != "":
		return "key " + a.Key
	}
	return "wait"
}

// parseBrowseActions reads the model's action list; empty is fine, more than browseMaxActions is an error.
func parseBrowseActions(raw string) ([]browseAction, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" || raw == "null" {
		return nil, nil
	}
	var acts []browseAction
	if err := json.Unmarshal([]byte(raw), &acts); err != nil {
		return nil, fmt.Errorf("actions must be a list like [{\"click\":3},{\"type\":5,\"text\":\"hello\"}]: %v", err)
	}
	if len(acts) > browseMaxActions {
		return nil, fmt.Errorf("at most %d actions per call", browseMaxActions)
	}
	for i, a := range acts {
		n := 0
		for _, set := range []bool{a.Click != nil, a.Type != nil, a.Select != nil, a.Key != "", a.WaitMS != 0} {
			if set {
				n++
			}
		}
		if n != 1 {
			return nil, fmt.Errorf("action %d needs exactly one of click, type, select, key, wait_ms", i+1)
		}
		if a.Key != "" && a.Key != "Enter" && a.Key != "Tab" && a.Key != "Escape" {
			return nil, fmt.Errorf("action %d: key must be Enter, Tab or Escape", i+1)
		}
		if a.WaitMS < 0 || a.WaitMS > browseMaxWaitMS {
			return nil, fmt.Errorf("action %d: wait_ms is at most %d", i+1, browseMaxWaitMS)
		}
	}
	return acts, nil
}

// browseTarget decides what a target string may open. A file must be a relative path inside the working
// directory; an address must be http on this machine (exact host, so localhost.example.com is refused).
func browseTarget(target, cwd string) (string, error) {
	target = strings.TrimSpace(target)
	if target == "" {
		return "", errors.New("target is empty")
	}
	if strings.Contains(target, "://") {
		u, err := url.Parse(target)
		if err != nil || u.Scheme != "http" || u.User != nil {
			return "", errors.New("only http://localhost or http://127.0.0.1 addresses can be opened")
		}
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" {
			return "", errors.New("only http://localhost or http://127.0.0.1 addresses can be opened")
		}
		return u.String(), nil
	}
	if filepath.IsAbs(target) || strings.HasPrefix(target, "/") || strings.HasPrefix(target, "\\") || strings.Contains(target, "\\") {
		return "", errors.New("a file target must be a path inside the project, like index.html")
	}
	clean := path.Clean(target)
	if clean == ".." || strings.HasPrefix(clean, "../") || clean == "." {
		return "", errors.New("a file target must stay inside the project")
	}
	return (&url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(cwd, clean))}).String(), nil
}

// browseResult is what the driver prints and the controller reads.
type browseResult struct {
	Title          string   `json:"title"`
	URL            string   `json:"url"`
	Text           string   `json:"text"`
	Console        []string `json:"console"`
	FailedRequests []string `json:"failed_requests"`
	Notes          []string `json:"notes,omitempty"`
}

// ---- Chrome DevTools Protocol over a pipe: JSON messages each ended by a zero byte ----

type cdpEvent struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params"`
}

type cdpMsg struct {
	ID        int             `json:"id,omitempty"`
	Method    string          `json:"method,omitempty"`
	Params    any             `json:"params,omitempty"`
	SessionID string          `json:"sessionId,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	Error     *struct {
		Message string `json:"message"`
	} `json:"error,omitempty"`
}

type cdpClient struct {
	w      io.Writer
	mu     sync.Mutex
	nextID int
	pend   map[int]chan cdpMsg
	events chan cdpEvent
	closed chan struct{}
}

func newCDP(r io.Reader, w io.Writer) *cdpClient {
	c := &cdpClient{w: w, pend: map[int]chan cdpMsg{}, events: make(chan cdpEvent, 512), closed: make(chan struct{})}
	go func() {
		defer close(c.closed)
		br := bufio.NewReaderSize(r, 1<<20)
		for {
			b, err := br.ReadBytes(0)
			if len(b) > 1 {
				var m struct {
					cdpMsg
					Params json.RawMessage `json:"params"`
				}
				if json.Unmarshal(bytes.TrimRight(b, "\x00"), &m) == nil {
					if m.ID != 0 {
						c.mu.Lock()
						ch := c.pend[m.ID]
						delete(c.pend, m.ID)
						c.mu.Unlock()
						if ch != nil {
							ch <- m.cdpMsg
						}
					} else if m.Method != "" {
						select {
						case c.events <- cdpEvent{Method: m.Method, Params: m.Params}:
						default: // nobody is reading events: drop rather than block the pipe
						}
					}
				}
			}
			if err != nil {
				return
			}
		}
	}()
	return c
}

func (c *cdpClient) call(ctx context.Context, session, method string, params any) (json.RawMessage, error) {
	c.mu.Lock()
	c.nextID++
	id := c.nextID
	ch := make(chan cdpMsg, 1)
	c.pend[id] = ch
	c.mu.Unlock()
	b, _ := json.Marshal(cdpMsg{ID: id, Method: method, Params: params, SessionID: session})
	if _, err := c.w.Write(append(b, 0)); err != nil {
		return nil, err
	}
	select {
	case m := <-ch:
		if m.Error != nil {
			return nil, errors.New(method + ": " + m.Error.Message)
		}
		return m.Result, nil
	case <-c.closed:
		return nil, errors.New("the browser closed before it finished: try again")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// ---- one browse run over a CDP connection ----

type browsePage struct {
	c       *cdpClient
	session string
	mu      sync.Mutex
	console []string
	failed  []string
	dialogs []string // what alert, confirm and prompt said
	boxes   int      // how many there were
	loaded  chan struct{}
}

func (p *browsePage) eval(ctx context.Context, expr string) (string, error) {
	res, err := p.c.call(ctx, p.session, "Runtime.evaluate", map[string]any{"expression": expr, "returnByValue": true, "awaitPromise": true})
	if err != nil {
		return "", err
	}
	var r struct {
		Result struct {
			Value json.RawMessage `json:"value"`
		} `json:"result"`
		ExceptionDetails *struct {
			Text string `json:"text"`
		} `json:"exceptionDetails"`
	}
	_ = json.Unmarshal(res, &r)
	if r.ExceptionDetails != nil {
		return "", errors.New("page script failed: " + r.ExceptionDetails.Text)
	}
	var s string
	if json.Unmarshal(r.Result.Value, &s) == nil {
		return s, nil
	}
	return string(r.Result.Value), nil
}

func (p *browsePage) pump(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case ev := <-p.c.events:
			p.mu.Lock()
			switch ev.Method {
			case "Page.loadEventFired":
				select {
				case p.loaded <- struct{}{}:
				default:
				}
			case "Page.javascriptDialogOpening":
				var e struct {
					Type    string `json:"type"`
					Message string `json:"message"`
					Default string `json:"defaultPrompt"`
				}
				_ = json.Unmarshal(ev.Params, &e)
				if p.boxes++; p.boxes <= browseMaxDialogs && e.Type != "beforeunload" { // that one only asks whether to leave
					p.dialogs = append(p.dialogs, fmt.Sprintf("the page opened a message box (%s) that says %q; it was answered with OK", e.Type, clipText(e.Message, 200)))
				}
				go p.answerDialog(ctx, e.Default, p.boxes > browseMaxDialogs)
			case "Runtime.consoleAPICalled":
				var e struct {
					Type string `json:"type"`
					Args []struct {
						Value       json.RawMessage `json:"value"`
						Description string          `json:"description"`
					} `json:"args"`
				}
				if json.Unmarshal(ev.Params, &e) == nil && (e.Type == "error" || e.Type == "warning") && len(p.console) < browseKeepLogs {
					var parts []string
					for _, a := range e.Args {
						var s string
						if json.Unmarshal(a.Value, &s) == nil && s != "" {
							parts = append(parts, s)
						} else if a.Description != "" {
							parts = append(parts, a.Description)
						} else {
							parts = append(parts, string(a.Value))
						}
					}
					p.console = append(p.console, e.Type+": "+strings.Join(parts, " "))
				}
			case "Runtime.exceptionThrown":
				var e struct {
					ExceptionDetails struct {
						Text      string `json:"text"`
						Exception struct {
							Description string `json:"description"`
						} `json:"exception"`
					} `json:"exceptionDetails"`
				}
				if json.Unmarshal(ev.Params, &e) == nil && len(p.console) < browseKeepLogs {
					d := e.ExceptionDetails.Exception.Description
					if d == "" {
						d = e.ExceptionDetails.Text
					}
					p.console = append(p.console, "uncaught: "+d)
				}
			case "Fetch.requestPaused":
				var e struct {
					RequestID string `json:"requestId"`
					Request   struct {
						URL string `json:"url"`
					} `json:"request"`
				}
				if json.Unmarshal(ev.Params, &e) == nil {
					ok := browseURLAllowed(e.Request.URL)
					if !ok && len(p.failed) < browseKeepLogs {
						p.failed = append(p.failed, "blocked "+clipText(e.Request.URL, 200))
					}
					go p.answerPaused(ctx, e.RequestID, ok)
				}
			case "Network.loadingFailed":
				var e struct {
					ErrorText string `json:"errorText"`
					Canceled  bool   `json:"canceled"`
				}
				if json.Unmarshal(ev.Params, &e) == nil && !e.Canceled && len(p.failed) < browseKeepLogs {
					p.failed = append(p.failed, e.ErrorText)
				}
			case "Network.responseReceived":
				var e struct {
					Response struct {
						URL    string `json:"url"`
						Status int    `json:"status"`
					} `json:"response"`
				}
				if json.Unmarshal(ev.Params, &e) == nil && e.Response.Status >= 400 && len(p.failed) < browseKeepLogs {
					p.failed = append(p.failed, fmt.Sprintf("%d %s", e.Response.Status, e.Response.URL))
				}
			}
			p.mu.Unlock()
		}
	}
}

// browseURLAllowed is the page's network rule: local files, inline data and the machine itself only.
// --host-resolver-rules blocks names, but not addresses written as numbers, so every request is checked.
func browseURLAllowed(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "file", "data", "blob", "about":
		return true
	case "http", "https", "ws", "wss":
		h := strings.ToLower(u.Hostname())
		return h == "localhost" || h == "127.0.0.1"
	}
	return false
}

func (p *browsePage) answerPaused(ctx context.Context, id string, ok bool) {
	if ok {
		_, _ = p.c.call(ctx, p.session, "Fetch.continueRequest", map[string]any{"requestId": id})
		return
	}
	_, _ = p.c.call(ctx, p.session, "Fetch.failRequest", map[string]any{"requestId": id, "errorReason": "BlockedByClient"})
}

func (p *browsePage) tooManyBoxes() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.boxes > browseMaxDialogs
}

// answerDialog presses OK. The page stands still until somebody does, and so does everything asked about it. stop also
// ends the script that opened the box: one that opens them in a loop would never let the page go on.
func (p *browsePage) answerDialog(ctx context.Context, text string, stop bool) {
	if stop {
		go func() { _, _ = p.c.call(ctx, p.session, "Runtime.terminateExecution", nil) }() // may be answered only after the box is closed
	}
	_, _ = p.c.call(ctx, p.session, "Page.handleJavaScriptDialog", map[string]any{"accept": true, "promptText": text})
}

func (p *browsePage) settle(ctx context.Context, d time.Duration) {
	select {
	case <-time.After(d):
	case <-ctx.Done():
	}
}

// browseRun opens pageURL, runs the actions and returns the page as text. It never starts a process: the
// caller gives it a connection, so tests run it against a fake browser.
func browseRun(ctx context.Context, c *cdpClient, pageURL string, acts []browseAction, settle time.Duration) (*browseResult, error) {
	pctx, stop := context.WithCancel(ctx)
	defer stop()
	p := &browsePage{c: c, loaded: make(chan struct{}, 1)}
	go p.pump(pctx)
	res, err := c.call(ctx, "", "Target.createTarget", map[string]any{"url": "about:blank"})
	if err != nil {
		return nil, err
	}
	var tg struct {
		TargetID string `json:"targetId"`
	}
	_ = json.Unmarshal(res, &tg)
	res, err = c.call(ctx, "", "Target.attachToTarget", map[string]any{"targetId": tg.TargetID, "flatten": true})
	if err != nil {
		return nil, err
	}
	var at struct {
		SessionID string `json:"sessionId"`
	}
	_ = json.Unmarshal(res, &at)
	p.session = at.SessionID
	for _, m := range []string{"Page.enable", "Runtime.enable", "Network.enable"} {
		if _, err := c.call(ctx, p.session, m, nil); err != nil {
			return nil, err
		}
	}
	if _, err := c.call(ctx, p.session, "Fetch.enable", map[string]any{"patterns": []map[string]string{{"urlPattern": "*"}}}); err != nil {
		return nil, err
	}
	if _, err := c.call(ctx, p.session, "Page.navigate", map[string]any{"url": pageURL}); err != nil {
		return nil, err
	}
	out := &browseResult{}
	select {
	case <-p.loaded:
	case <-time.After(browseLoadWait):
		out.Notes = append(out.Notes, "the page did not finish loading in 15 seconds; showing what is there")
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	p.settle(ctx, settle)

	call := func(fn string) (string, error) { return p.eval(ctx, browseSnapshotJS+";"+fn) }
	for i, a := range acts {
		var msg string
		var err error
		switch {
		case a.Click != nil:
			msg, err = call(fmt.Sprintf("__op.click(%d)", *a.Click))
		case a.Type != nil:
			msg, err = call(fmt.Sprintf("__op.type(%d,%s)", *a.Type, jsString(a.Text)))
		case a.Select != nil:
			msg, err = call(fmt.Sprintf("__op.select(%d,%s)", *a.Select, jsString(a.Value)))
		case a.Key != "":
			err = p.key(ctx, a.Key)
		default:
			p.settle(ctx, time.Duration(a.WaitMS)*time.Millisecond)
		}
		if err != nil {
			msg = err.Error()
		}
		if msg != "" {
			out.Notes = append(out.Notes, fmt.Sprintf("action %d (%s) failed: %s; the rest were skipped", i+1, a.label(), msg))
			break
		}
		p.settle(ctx, settle)
	}
	snap, err := call("JSON.stringify(__op.snapshot())")
	for try := 0; err != nil && try < 5 && ctx.Err() == nil && p.tooManyBoxes(); try++ {
		p.settle(ctx, 200*time.Millisecond) // stopping the page's script may have hit this one
		snap, err = call("JSON.stringify(__op.snapshot())")
	}
	if err != nil {
		return nil, err
	}
	var s struct{ Title, URL, Text string }
	if err := json.Unmarshal([]byte(snap), &s); err != nil {
		return nil, fmt.Errorf("could not read the page: %v", err)
	}
	out.Title, out.URL, out.Text = clipText(s.Title, 300), clipText(s.URL, 2000), s.Text
	if len(out.Text) > browseMaxText { // the node keeps only the last 64 KiB of output, so stay well under it
		out.Text = cutRunes(out.Text, browseMaxText) + browseCut
	}
	p.mu.Lock()
	out.Notes = append(out.Notes, p.dialogs...)
	if p.boxes > browseMaxDialogs {
		out.Notes = append(out.Notes, fmt.Sprintf("the page opened %d message boxes; after the first %d, the scripts that opened them were stopped", p.boxes, browseMaxDialogs))
	}
	for _, l := range p.console {
		out.Console = append(out.Console, clipText(l, 300))
	}
	for _, l := range p.failed {
		out.FailedRequests = append(out.FailedRequests, clipText(l, 300))
	}
	p.mu.Unlock()
	out.fit(browseMaxAnswer)
	return out, nil
}

const (
	browseCut       = "\n…(page text cut)"
	browseMaxAnswer = 48 << 10 // the encoded answer: quotes, line breaks and control characters grow when they are encoded
)

// cutRunes is the first max bytes of s, less a character cut in half.
func cutRunes(s string, max int) string {
	if len(s) <= max {
		return s
	}
	for max > 0 && !utf8.RuneStart(s[max]) {
		max--
	}
	return s[:max]
}

// encode writes the answer as one line. Without HTML escaping: "<" as \u003c would make a page full of markup six
// times longer.
func (r *browseResult) encode() []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(r)
	return b.Bytes()
}

// fit cuts the page text until the encoded answer is at most max bytes. The node keeps only the end of a command's
// output (tailMax), and an answer without its start cannot be read.
func (r *browseResult) fit(max int) {
	text := strings.TrimSuffix(r.Text, browseCut)
	for len(r.encode()) > max && text != "" {
		text = cutRunes(text, len(text)*3/4)
		r.Text = text + browseCut
	}
}

func jsString(s string) string { b, _ := json.Marshal(s); return string(b) }

func (p *browsePage) key(ctx context.Context, k string) error {
	codes := map[string]int{"Enter": 13, "Tab": 9, "Escape": 27}
	for _, typ := range []string{"keyDown", "keyUp"} {
		params := map[string]any{"type": typ, "key": k, "code": k, "windowsVirtualKeyCode": codes[k]}
		if typ == "keyDown" && k == "Enter" {
			params["text"] = "\r"
		}
		if _, err := p.c.call(ctx, p.session, "Input.dispatchKeyEvent", params); err != nil {
			return err
		}
	}
	return nil
}

// browseNoLocalNet is what the model and the owner read when an app cannot start here: a strict sandbox that
// could not use a network namespace blocks TCP with Landlock, localhost included.
const browseNoLocalNet = "this node's strict sandbox blocks local network connections, so the app cannot be started or opened here. Open project files instead (such as index.html), or set this node's sandbox to basic"

// localListenProbe checks that this process may listen on the loopback interface. A variable so tests can
// stand in for a blocked sandbox.
var localListenProbe = func() error {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return err
	}
	return l.Close()
}

// shortTempDir makes a folder with a short path for the browser's socket. Inside the exec sandbox TMPDIR is
// under the job folder, whose path can be long; /dev/shm is writable there and short. Not found: use TMPDIR as is.
func shortTempDir() (string, bool) {
	if len(os.TempDir()) < 60 { // short enough already; /dev/shm is memory, so do not leave folders there needlessly
		return "", false
	}
	if st, err := os.Stat("/dev/shm"); err != nil || !st.IsDir() {
		return "", false
	}
	d, err := os.MkdirTemp("/dev/shm", "ob")
	return d, err == nil
}

// appLogEnd is the end of what an app printed, for the model that has to find out why it does not answer. The log itself
// goes with the job's folder.
func appLogEnd(file string) string {
	f, err := openPlainFile(file, math.MaxInt64)
	if err != nil {
		return ""
	}
	defer f.Close()
	if st, err := f.Stat(); err == nil && st.Size() > 1000 {
		_, _ = f.Seek(-1000, io.SeekEnd)
	}
	b, _ := io.ReadAll(io.LimitReader(f, 1000))
	if s := strings.TrimSpace(strings.ToValidUTF8(string(b), "")); s != "" {
		return ". The end of what it printed:\n" + s
	}
	return ". It printed nothing"
}

// ---- the subcommand ----

// runBrowseDriver is `outpost browse-driver --chrome BIN --target T [--actions JSON] [--start CMD --wait-url URL]`.
func runBrowseDriver(args []string) int {
	fs := flag.NewFlagSet("browse-driver", flag.ContinueOnError)
	chrome := fs.String("chrome", "", "Chromium or Chrome binary")
	target := fs.String("target", "", "project file or local address")
	actions := fs.String("actions", "", "JSON list of actions")
	start := fs.String("start", "", "command that starts the app")
	waitURL := fs.String("wait-url", "", "address to wait for after --start")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	fail := func(format string, a ...any) int { fmt.Fprintf(os.Stderr, format+"\n", a...); return 1 }
	if runtime.GOOS == "windows" {
		return fail("the browse tool needs a Linux or macOS node")
	}
	cwd, _ := os.Getwd()
	pageURL, err := browseTarget(*target, cwd)
	if err != nil {
		return fail("%v", err)
	}
	acts, err := parseBrowseActions(*actions)
	if err != nil {
		return fail("%v", err)
	}
	// The node stops a cancelled or timed-out run with a signal to this process only. The app and
	// the browser run in process groups of their own, so they are stopped here before leaving;
	// otherwise they would stay on the node, with the app still answering on its port.
	var stopMu sync.Mutex
	var stops []func()
	onStop := func(f func()) { stopMu.Lock(); stops = append(stops, f); stopMu.Unlock() }
	// startGroup starts cmd and notes how to stop it in one step: a signal in between would leave it running. The
	// goroutine below keeps the lock until the exit, so nothing starts after the signal either.
	startGroup := func(cmd *exec.Cmd) error {
		stopMu.Lock()
		defer stopMu.Unlock()
		setProcGroup(cmd)
		if err := cmd.Start(); err != nil {
			return err
		}
		stops = append(stops, func() { killProcGroup(cmd) })
		return nil
	}
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, osInterrupt())
	returned := make(chan struct{})
	defer close(returned)
	defer signal.Stop(sig)
	go func() {
		select {
		case <-sig:
		case <-returned:
			return
		}
		stopMu.Lock()
		for i := len(stops) - 1; i >= 0; i-- {
			stops[i]()
		}
		os.Exit(1)
	}()
	if *start != "" {
		if err := localListenProbe(); err != nil {
			return fail("%s", browseNoLocalNet)
		}
		if _, err := browseTarget(*waitURL, cwd); err != nil || !strings.HasPrefix(*waitURL, "http") {
			return fail("--wait-url must be a local http address")
		}
		app := exec.CommandContext(context.Background(), "sh", "-c", *start)
		app.Stdout, app.Stderr = nil, nil
		if f, err := os.Create("preview.log"); err == nil {
			app.Stdout, app.Stderr = f, f
		}
		if err := startGroup(app); err != nil {
			return fail("could not start the app: %v", err)
		}
		defer func() { killProcGroup(app); _ = app.Wait() }()
		up := false
		hc := &http.Client{Timeout: 5 * time.Second} // an app that takes the connection and never answers counts as not up
		for i := 0; i < 40 && !up; i++ {
			if r, err := hc.Get(*waitURL); err == nil {
				r.Body.Close()
				up = true
			} else {
				time.Sleep(time.Second)
			}
		}
		if !up {
			return fail("the app did not answer at %s in 40 seconds%s", *waitURL, appLogEnd("preview.log"))
		}
	}
	profile := ".browse-profile"
	onStop(func() { os.RemoveAll(profile) })
	defer os.RemoveAll(profile)
	toChromeR, toChromeW, err := os.Pipe()
	if err != nil {
		return fail("%v", err)
	}
	fromChromeR, fromChromeW, err := os.Pipe()
	if err != nil {
		return fail("%v", err)
	}
	cargs := []string{"--headless=new", "--remote-debugging-pipe", "--no-sandbox", "--disable-gpu", "--no-first-run",
		"--disable-background-networking", "--disable-component-update", "--disable-sync", "--disable-default-apps",
		"--disable-domain-reliability", "--disable-breakpad", "--disable-client-side-phishing-detection", "--no-pings",
		"--no-default-browser-check", "--metrics-recording-only",
		"--disable-features=OptimizationHints,MediaRouter,Translate,AutofillServerCommunication,CertificateTransparencyComponentUpdater,InterestFeedContentSuggestions",
		"--user-data-dir=" + profile, "--window-size=1280,900",
		"--host-resolver-rules=MAP * ~NOTFOUND, EXCLUDE localhost, EXCLUDE 127.0.0.1", "about:blank"}
	if pciHidden() {
		cargs = append([]string{noGLFlag}, cargs...)
	}
	cmd := exec.CommandContext(context.Background(), *chrome, cargs...)
	if tmp, ok := shortTempDir(); ok { // Chromium puts a unix socket in TMPDIR, and its path may not exceed about 100 characters
		onStop(func() { os.RemoveAll(tmp) })
		defer os.RemoveAll(tmp)
		cmd.Env = append(envNoSecrets(os.Environ()), "TMPDIR="+tmp)
	} else {
		cmd.Env = envNoSecrets(os.Environ())
	}
	cmd.ExtraFiles = []*os.File{toChromeR, fromChromeW} // file descriptors 3 and 4 in the browser
	if err := startGroup(cmd); err != nil {
		return fail("could not start the browser: %v", err)
	}
	toChromeR.Close()
	fromChromeW.Close()
	defer func() { killProcGroup(cmd); _ = cmd.Wait() }()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	res, err := browseRun(ctx, newCDP(fromChromeR, toChromeW), pageURL, acts, 300*time.Millisecond)
	if err != nil {
		return fail("%v", err)
	}
	_, _ = os.Stdout.Write(res.encode())
	return 0
}
