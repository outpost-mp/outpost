package main

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// cliStub is a controller stub: statuses are served in order, one per task GET.
func cliStub(t *testing.T, statuses []string, tests string) (*httptest.Server, *int32) {
	t.Helper()
	var gets, approves int32
	mux := http.NewServeMux()
	auth := func(h http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if r.Header.Get("Authorization") != "Bearer tok" {
				writeJSON(w, 401, map[string]string{"error": "bad token"})
				return
			}
			h(w, r)
		}
	}
	mux.HandleFunc("POST /api/tasks", auth(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err != nil {
			t.Errorf("not multipart: %v", err)
		}
		var req createReq
		json.Unmarshal([]byte(r.FormValue("payload")), &req)
		if req.Prompt != "make it" || req.Project != "p1" {
			t.Errorf("payload %+v", req)
		}
		writeJSON(w, 200, map[string]string{"id": "task_1"})
	}))
	mux.HandleFunc("GET /api/tasks/task_1", auth(func(w http.ResponseWriter, r *http.Request) {
		i := int(atomic.AddInt32(&gets, 1)) - 1
		if i >= len(statuses) {
			i = len(statuses) - 1
		}
		writeJSON(w, 200, map[string]any{"id": "task_1", "status": statuses[i], "test_status": tests,
			"messages": []map[string]any{{"kind": "questions", "questions": []Question{{ID: "q", Question: "Which?", Options: []string{"a", "b"}}}}}})
	}))
	mux.HandleFunc("POST /api/tasks/task_1/approve", auth(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&approves, 1)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}))
	mux.HandleFunc("GET /api/tasks", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, []taskSummary{{ID: "task_1", Title: "t", Status: "running"}})
	}))
	mux.HandleFunc("GET /api/state", auth(func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, map[string]any{"nodes": []map[string]any{{"name": "n1", "online": true, "heartbeat": map[string]any{"loaded_model": "m.gguf"}}}})
	}))
	return httptest.NewTLSServer(mux), &approves
}

func fpOf(s *httptest.Server) string { return certFingerprint(s.Certificate().Raw) }

func runWith(t *testing.T, args ...string) (int, string, string) {
	t.Helper()
	var out, errOut bytes.Buffer
	return runCLI(args, &out, &errOut), out.String(), errOut.String()
}

func TestCLIStatusAndPin(t *testing.T) {
	launchEnvClean(t)
	srv, _ := cliStub(t, []string{"done"}, "")
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	if code, out, _ := runWith(t, "status", "--controller", srv.URL, "--fingerprint", fpOf(srv)); code != 0 || !strings.Contains(out, "n1") || !strings.Contains(out, "m.gguf") {
		t.Fatalf("status: %d %q", code, out)
	}
	if code, _, e := runWith(t, "status", "--controller", srv.URL, "--fingerprint", strings.Repeat("0", 64)); code != cliConnError || !strings.Contains(e, "mismatch") {
		t.Fatalf("wrong pin: %d %q", code, e)
	}
	// no fingerprint and an untrusted certificate: exit 3 and the fingerprint is shown
	if code, _, e := runWith(t, "status", "--controller", srv.URL); code != cliConnError || !strings.Contains(e, fpOf(srv)) {
		t.Fatalf("no pin: %d %q", code, e)
	}
	t.Setenv("OUTPOST_TOKEN", "")
	if code, _, _ := runWith(t, "status", "--controller", srv.URL, "--fingerprint", fpOf(srv)); code != cliConnError {
		t.Fatalf("missing token: %d", code)
	}
	t.Setenv("OUTPOST_TOKEN", "wrong")
	if code, _, e := runWith(t, "status", "--controller", srv.URL, "--fingerprint", fpOf(srv)); code != cliConnError || !strings.Contains(e, "bad token") {
		t.Fatalf("wrong token: %d %q", code, e)
	}
}

func TestCLITrustOnFirstUse(t *testing.T) {
	launchEnvClean(t) // --trust writes the trust file: never the person's own
	srv, _ := cliStub(t, []string{"done"}, "")
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	if code, _, e := runWith(t, "status", "--controller", srv.URL, "--trust"); code != 0 {
		t.Fatalf("trust: %d %q", code, e)
	}
	if code, _, e := runWith(t, "status", "--controller", srv.URL); code != 0 { // remembered
		t.Fatalf("remembered: %d %q", code, e)
	}
}

func TestCLIRunWaitExitCodes(t *testing.T) {
	t.Setenv("OUTPOST_TOKEN", "tok")
	cases := []struct {
		name     string
		statuses []string
		tests    string
		extra    []string
		want     int
		approves int32
	}{
		{"passed", []string{"planning", "running", "done"}, "passed", nil, cliOK, 0},
		{"no tests", []string{"done"}, "", nil, cliOK, 0},
		{"tests failing", []string{"done"}, "failing", nil, cliFailed, 0},
		{"failed", []string{"running", "failed"}, "", nil, cliFailed, 0},
		{"questions", []string{"awaiting_answers"}, "", nil, cliNeedsYou, 0},
		{"plan without approve", []string{"awaiting_approval"}, "", nil, cliNeedsYou, 0},
		{"approve", []string{"awaiting_approval", "awaiting_approval", "done"}, "passed", []string{"--approve"}, cliOK, 1},
		{"approve again after a new round", []string{"awaiting_approval", "running", "awaiting_approval", "done"}, "passed", []string{"--approve"}, cliOK, 2},
		{"timeout", []string{"running"}, "", []string{"--timeout", "30ms"}, cliTimeout, 0},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			srv, approves := cliStub(t, c.statuses, c.tests)
			defer srv.Close()
			args := append([]string{"task", "run", "make it", "--project", "p1", "--wait", "--poll", "5ms", "--controller", srv.URL, "--fingerprint", fpOf(srv)}, c.extra...)
			if code, _, e := runWith(t, args...); code != c.want {
				t.Fatalf("exit %d, want %d (%s)", code, c.want, e)
			}
			if got := atomic.LoadInt32(approves); got != c.approves {
				t.Fatalf("approves %d, want %d", got, c.approves)
			}
		})
	}
	_ = time.Second
}

func TestCLIRunWithoutWaitPrintsID(t *testing.T) {
	t.Setenv("OUTPOST_TOKEN", "tok")
	srv, _ := cliStub(t, []string{"running"}, "")
	defer srv.Close()
	code, out, _ := runWith(t, "task", "run", "make it", "--project", "p1", "--controller", srv.URL, "--fingerprint", fpOf(srv))
	if code != 0 || strings.TrimSpace(out) != "task_1" {
		t.Fatalf("%d %q", code, out)
	}
}

func TestCLIUnzipSafe(t *testing.T) {
	mk := func(names ...string) *bytes.Reader {
		var b bytes.Buffer
		zw := zip.NewWriter(&b)
		for _, n := range names {
			w, _ := zw.Create(n)
			w.Write([]byte("x"))
		}
		zw.Close()
		return bytes.NewReader(b.Bytes())
	}
	dir := t.TempDir()
	r := mk("a/b.txt", "c.txt")
	if err := unzipReader(r, r.Size(), dir); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "a", "b.txt")); err != nil {
		t.Fatal(err)
	}
	for _, bad := range []string{"../evil", "a/../../evil", "/abs", `a\..\evil`} {
		if r := mk(bad); unzipReader(r, r.Size(), t.TempDir()) == nil {
			t.Errorf("accepted %q", bad)
		}
	}
}

func TestSplitPrompt(t *testing.T) {
	p, rest := splitPrompt([]string{"--project", "p1", "do it", "--wait"})
	if p != "do it" || strings.Join(rest, " ") != "--project p1 --wait" {
		t.Fatalf("%q %v", p, rest)
	}
}

// A few failed polls in a row (a dropped connection, a controller restart) do not end --wait; a refused token does.
func TestCLIWaitRetriesFailedPolls(t *testing.T) {
	t.Setenv("OUTPOST_TOKEN", "tok")
	var gets int32
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		if atomic.AddInt32(&gets, 1) <= 3 {
			writeJSON(w, 502, map[string]string{"error": "restarting"})
			return
		}
		writeJSON(w, 200, map[string]any{"id": "task_1", "status": "done", "test_status": "passed"})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	var out, errOut bytes.Buffer
	cc, code := newCLIClient(cliCommon{controller: srv.URL, fingerprint: fpOf(srv)}, &out, &errOut)
	if code != 0 {
		t.Fatal(errOut.String())
	}
	if got := cc.waitTask("task_1", false, time.Minute, 5*time.Millisecond, false, &out, &errOut); got != cliOK {
		t.Fatalf("gave up on a few failed polls: exit %d (%s)", got, errOut.String())
	}
	atomic.StoreInt32(&gets, 0)
	mux2 := http.NewServeMux()
	mux2.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&gets, 1)
		writeJSON(w, 401, map[string]string{"error": "bad token"})
	})
	srv2 := httptest.NewTLSServer(mux2)
	defer srv2.Close()
	cc.base, cc.http = srv2.URL, srv2.Client()
	if got := cc.waitTask("task_1", false, time.Minute, 5*time.Millisecond, false, &out, &errOut); got != cliConnError || atomic.LoadInt32(&gets) != 1 {
		t.Fatalf("a refused token should stop at once: exit %d after %d polls", got, gets)
	}
	atomic.StoreInt32(&gets, 0)
	mux3 := http.NewServeMux()
	mux3.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&gets, 1)
		writeJSON(w, 500, map[string]string{"error": "down"})
	})
	srv3 := httptest.NewTLSServer(mux3)
	defer srv3.Close()
	cc.base, cc.http = srv3.URL, srv3.Client()
	if got := cc.waitTask("task_1", false, time.Minute, 5*time.Millisecond, false, &out, &errOut); got != cliConnError || atomic.LoadInt32(&gets) != waitMaxFailures {
		t.Fatalf("should give up after %d failures: exit %d after %d polls", waitMaxFailures, got, gets)
	}
}

// A held plan is approved only when the controller lets this token (it answers 403 otherwise); interrupted tasks wait only when they resume by themselves.
func TestCLIHeldPlanAndInterrupted(t *testing.T) {
	t.Setenv("OUTPOST_TOKEN", "tok")
	var approves, refused, gets int32
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tasks", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]string{"id": "task_1"}) })
	mux.HandleFunc("GET /api/tasks/task_1", func(w http.ResponseWriter, r *http.Request) {
		i := atomic.AddInt32(&gets, 1)
		writeJSON(w, 200, map[string]any{"id": "task_1", "status": testCLIStatus(i), "hold_reason": testCLIHold, "auto_resume": testCLIResume})
	})
	mux.HandleFunc("POST /api/tasks/task_1/approve", func(w http.ResponseWriter, r *http.Request) {
		if testCLIHold != "" { // the controller refuses a token that was not given the right
			atomic.AddInt32(&refused, 1)
			writeJSON(w, 403, map[string]string{"error": heldPlanRefusal})
			return
		}
		atomic.AddInt32(&approves, 1)
		writeJSON(w, 200, map[string]bool{"ok": true})
	})
	mux.HandleFunc("POST /api/tasks/task_1/cancel", func(w http.ResponseWriter, r *http.Request) { writeJSON(w, 200, map[string]bool{"ok": true}) })
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	base := []string{"--controller", srv.URL, "--fingerprint", fpOf(srv)}
	run := func(args ...string) int { code, _, _ := runWith(t, append(args, base...)...); return code }

	testCLIStatus, testCLIHold, testCLIResume = func(int32) string { return "awaiting_approval" }, "read a web page", false
	if code := run("task", "run", "x", "--wait", "--poll", "5ms"); code != cliNeedsYou || atomic.LoadInt32(&refused) != 0 {
		t.Fatalf("held plan without --approve: exit %d, refused %d", code, refused)
	}
	if code := run("task", "run", "x", "--wait", "--approve", "--poll", "5ms"); code != cliNeedsYou || atomic.LoadInt32(&approves) != 0 || atomic.LoadInt32(&refused) != 1 {
		t.Fatalf("held plan: exit %d, approves %d, refused %d", code, approves, refused)
	}
	if code := run("task", "approve", "task_1"); code != cliNeedsYou || atomic.LoadInt32(&approves) != 0 || atomic.LoadInt32(&refused) != 2 {
		t.Fatalf("approve of a held plan: exit %d, approves %d, refused %d", code, approves, refused)
	}
	testCLIHold = ""
	if code := run("task", "approve", "task_1"); code != cliOK || atomic.LoadInt32(&approves) != 1 {
		t.Fatalf("approve: exit %d, approves %d", code, approves)
	}
	if code := run("task", "cancel", "task_1"); code != cliOK {
		t.Fatalf("cancel: exit %d", code)
	}
	testCLIStatus = func(int32) string { return "interrupted" }
	if code := run("task", "run", "x", "--wait", "--poll", "5ms"); code != cliNeedsYou {
		t.Fatalf("interrupted, no auto resume: exit %d", code)
	}
	testCLIResume = true
	testCLIStatus = func(i int32) string {
		if i < 4 {
			return "interrupted"
		}
		return "done"
	}
	atomic.StoreInt32(&gets, 0)
	if code := run("task", "run", "x", "--wait", "--poll", "5ms"); code != cliOK {
		t.Fatalf("interrupted with auto resume: exit %d", code)
	}
}

var (
	testCLIStatus func(int32) string
	testCLIHold   string
	testCLIResume bool
)

// A zip that declares more unpacked bytes than the cap is refused before anything is written.
func TestCLIZipTooBig(t *testing.T) {
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	w, _ := zw.Create("a.txt")
	w.Write([]byte("x"))
	zw.Close()
	r := bytes.NewReader(buf.Bytes())
	if err := unzipReader(r, r.Size(), t.TempDir()); err != nil {
		t.Fatal(err)
	}
	old := cliMaxUnpacked
	cliMaxUnpacked = 0
	defer func() { cliMaxUnpacked = old }()
	dir := t.TempDir()
	if err := unzipReader(r, r.Size(), dir); err == nil {
		t.Fatal("over the cap must be refused")
	}
	if _, err := os.Stat(filepath.Join(dir, "a.txt")); err == nil {
		t.Fatal("nothing may be written")
	}
}

// The API token is never sent over plain http to another machine.
func TestCLIRefusesPlainHTTP(t *testing.T) {
	t.Setenv("OUTPOST_TOKEN", "tok")
	for addr, ok := range map[string]bool{
		"http://192.0.2.10:8443":    false,
		"http://example.local:8443": false,
		"ftp://192.0.2.10":          false,
		"https://192.0.2.10:8443":   true,
		"192.0.2.10:8443":           true, // https is assumed
		"http://127.0.0.1:8443":     true,
		"http://localhost:8443":     true,
		"http://[::1]:8443":         true,
	} {
		var out, errOut bytes.Buffer
		cc, code := newCLIClient(cliCommon{controller: addr, fingerprint: strings.Repeat("ab", 32)}, &out, &errOut)
		if (cc != nil) != ok {
			t.Errorf("%s: client made = %v, want %v (%s)", addr, cc != nil, ok, errOut.String())
		}
		if !ok && (code != cliConnError || !strings.Contains(errOut.String(), "https://")) {
			t.Errorf("%s: code %d, message %q", addr, code, errOut.String())
		}
	}
}
