package main

// Tests for the command line client, aimed at what a script or a person relies on: the exit code, the machine or
// model a command acts on, whole files, and the certificate and token checks. Each one failed to notice a break in
// the code before (testing/mutate, round 2).

import (
	"archive/zip"
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// cliRig is a controller made of canned answers. An answer is a value (sent as JSON), a cliReply, or a function that
// gets the number of this call (from 1) and returns one of the two. Every request is kept.
type cliRig struct {
	*httptest.Server
	t    *testing.T
	mu   sync.Mutex
	seen []string            // "METHOD /path?query"
	body map[string]string   // the last body by "METHOD /path"
	ask  map[string]int      // calls by "METHOD /path"
	auth map[string]struct{} // Authorization values used
}

type cliReply struct {
	code int
	body string
}

func newCLIRig(t *testing.T, routes map[string]any) *cliRig {
	t.Helper()
	r := &cliRig{t: t, body: map[string]string{}, ask: map[string]int{}, auth: map[string]struct{}{}}
	r.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		b, _ := io.ReadAll(q.Body)
		key := q.Method + " " + q.URL.Path
		r.mu.Lock()
		r.seen = append(r.seen, q.Method+" "+q.URL.RequestURI())
		r.body[key] = string(b)
		r.ask[key]++
		n := r.ask[key]
		r.auth[q.Header.Get("Authorization")] = struct{}{}
		r.mu.Unlock()
		a, ok := routes[key]
		if !ok {
			writeJSON(w, 404, map[string]string{"error": "no such route: " + key})
			return
		}
		if f, ok := a.(func(int) any); ok {
			a = f(n)
		}
		if rep, ok := a.(cliReply); ok {
			w.WriteHeader(rep.code)
			io.WriteString(w, rep.body)
			return
		}
		writeJSON(w, 200, a)
	}))
	t.Cleanup(r.Close)
	was := cliPatience
	cliPatience = 0 // TestCLIWaitOutlastsARestart sets its own
	t.Cleanup(func() { cliPatience = was })
	home := t.TempDir()
	for _, k := range []string{"HOME", "XDG_CONFIG_HOME", "AppData"} {
		t.Setenv(k, home)
	}
	for _, k := range []string{"OUTPOST_CONTROLLER", "OUTPOST_FINGERPRINT"} {
		t.Setenv(k, "")
	}
	t.Setenv("OUTPOST_TOKEN", "tok")
	return r
}

// run runs a command against the rig; the connection flags go behind the first word, before any "--".
func (r *cliRig) run(args ...string) (int, string, string) {
	r.t.Helper()
	n := 1
	if len(args) > 1 && !strings.HasPrefix(args[1], "-") && cliCommands[args[0]] != nil {
		n = 2
	}
	full := append(append([]string{}, args[:n]...), "--controller", r.URL, "--fingerprint", fpOf(r.Server))
	return runWith(r.t, append(full, args[n:]...)...)
}

// wantRun runs a command and checks its exit code and a part of what it wrote.
func (r *cliRig) wantRun(code int, text string, args ...string) (string, string) {
	r.t.Helper()
	got, out, errOut := r.run(args...)
	if got != code || !strings.Contains(out+errOut, text) {
		r.t.Fatalf("outpost %s: exit %d, want %d with %q\nout: %s\nerr: %s", strings.Join(args, " "), got, code, text, out, errOut)
	}
	return out, errOut
}

func (r *cliRig) posted(path string) map[string]any {
	r.t.Helper()
	r.mu.Lock()
	defer r.mu.Unlock()
	b, ok := r.body["POST "+path]
	if !ok {
		r.t.Fatalf("nothing was posted to %s; requests: %v", path, r.seen)
	}
	var v map[string]any
	if err := json.Unmarshal([]byte(b), &v); err != nil {
		r.t.Fatalf("POST %s: %v in %q", path, err, b)
	}
	return v
}

func (r *cliRig) calls(key string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.ask[key]
}

func (r *cliRig) client() *cliClient {
	c, code := newCLIClient(cliCommon{controller: r.URL, fingerprint: fpOf(r.Server)}, io.Discard, io.Discard)
	if c == nil {
		r.t.Fatalf("no client: %d", code)
	}
	return c
}

type jm = map[string]any

func cliNodeJSON(id, name string, more jm) jm {
	n := jm{"id": id, "name": name, "online": true, "heartbeat": jm{}}
	for k, v := range more {
		n[k] = v
	}
	return n
}

// The remembered certificate: --trust keeps the other controllers it knows, and a changed certificate is refused
// even with --trust, with advice that fits this client and not a node.
func TestCLIRemembersOneCertificatePerController(t *testing.T) {
	r := newCLIRig(t, map[string]any{"GET /api/state": jm{"nodes": []jm{}}, "GET /api/tasks": []jm{}})
	if err := saveKnown("https://192.0.2.1:8443", strings.Repeat("A", 64)); err != nil {
		t.Fatal(err)
	}
	if err := saveKnown("https://192.0.2.2:8443", "old"); err != nil {
		t.Fatal(err)
	}
	if err := saveKnown("https://192.0.2.2:8443", strings.Repeat("b", 64)); err != nil {
		t.Fatal(err)
	}
	if code, _, e := runWith(t, "status", "--controller", r.URL+"/", "--trust"); code != cliOK || !strings.Contains(e, fpOf(r.Server)) {
		t.Fatalf("--trust must say what it trusts: %d %q", code, e)
	}
	for base, want := range map[string]string{"https://192.0.2.1:8443": strings.Repeat("a", 64), "https://192.0.2.2:8443": strings.Repeat("b", 64),
		r.URL: fpOf(r.Server), "https://192.0.2.3:8443": ""} {
		if got := readKnown(base); got != want {
			t.Fatalf("%s: remembered %q, want %q", base, got, want)
		}
	}
	b, _ := os.ReadFile(knownControllersPath())
	if n := strings.Count(string(b), "\n"); n != 3 {
		t.Fatalf("%d lines, want one per controller:\n%s", n, b)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(knownControllersPath()); fi.Mode().Perm() != 0o600 {
			t.Fatalf("mode %v", fi.Mode())
		}
	}

	if err := saveKnown(r.URL, strings.Repeat("c", 64)); err != nil { // as if the controller's certificate had changed
		t.Fatal(err)
	}
	before := r.calls("GET /api/state")
	code, _, e := runWith(t, "status", "--controller", r.URL, "--trust")
	if code != cliConnError || !strings.Contains(e, "mismatch") || !strings.Contains(e, fpOf(r.Server)) || !strings.Contains(e, knownControllersPath()) || strings.Contains(e, "repin") {
		t.Fatalf("changed certificate: %d %q", code, e)
	}
	if r.calls("GET /api/state") != before || readKnown(r.URL) != strings.Repeat("c", 64) {
		t.Fatal("a changed certificate must not get the token or replace the remembered one")
	}
	// Colons and capitals, as other tools print a fingerprint, are fine.
	fp := strings.ToUpper(fpOf(r.Server))
	var parts []string
	for i := 0; i < len(fp); i += 2 {
		parts = append(parts, fp[i:i+2])
	}
	if code, _, e := runWith(t, "status", "--controller", strings.TrimPrefix(r.URL, "https://"), "--fingerprint", strings.Join(parts, ":")); code != cliOK {
		t.Fatalf("fingerprint with colons: %d %q", code, e)
	}
}

func TestCLINeedsAnAddressAndAToken(t *testing.T) {
	r := newCLIRig(t, map[string]any{})
	for name, c := range map[string]struct {
		url, token, want string
	}{
		"no address":     {"", "tok", "--controller"},
		"no token":       {r.URL, " ", "OUTPOST_TOKEN"},
		"plain http":     {"http://192.0.2.10:8443", "tok", "https://"},
		"no host":        {"https://", "tok", "error:"},
		"another scheme": {"ftp://127.0.0.1", "tok", "https://"},
	} {
		t.Setenv("OUTPOST_TOKEN", c.token)
		if code, _, e := runWith(t, "status", "--controller", c.url, "--trust"); code != cliConnError || !strings.Contains(e, c.want) {
			t.Errorf("%s: %d %q", name, code, e)
		}
	}
	if len(r.seen) != 0 {
		t.Fatalf("nothing may be sent: %v", r.seen)
	}
	r.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	if code, _, e := runWith(t, "status", "--controller", r.URL, "--trust"); code != cliConnError || !strings.Contains(e, "error:") || readKnown(r.URL) != "" {
		t.Fatalf("a controller that is down: %d %q", code, e)
	}
}

// Every refusal says what to do, and never passes as an answer.
func TestCLISaysWhyTheControllerRefused(t *testing.T) {
	for _, c := range []struct {
		code int
		body string
		want string
	}{
		{409, `{"error":"the node is busy"}`, "controller says (409): the node is busy"},
		{400, `{"error":{"message":"no such model"}}`, "controller says (400): no such model"},
		{401, ``, "OUTPOST_TOKEN"},
		{403, `{}`, "full access"},
		{404, `<html>`, "older than this command"},
		{502, `bad gateway`, "restarting"},
		{504, `{"error":""}`, "restarting"},
		{500, ``, "journalctl"},
		{501, ``, "journalctl"},
		{505, ``, "journalctl"},
		{302, ``, "HTTP 302"},
		{418, `{"error":5}`, "HTTP 418"},
	} {
		if err := apiError(c.code, []byte(c.body)); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%d %s: %v, want %q", c.code, c.body, err, c.want)
		}
	}
}

// A command whose request the controller refuses, or cannot be asked for, must not exit with 0. Codes: 3 for the
// connection or the token, 1 for a refusal.
func TestCLIFailuresAreNeverSuccess(t *testing.T) {
	nodes := jm{"nodes": []jm{cliNodeJSON("nd_1", "box", nil)}}
	models := jm{"models": []jm{{"name": "m.gguf", "status": "ready"}}}
	reads := map[string]any{"GET /api/state": nodes, "GET /api/models": models, "GET /api/templates": []jm{{"id": "tpl_1", "name": "Nightly"}},
		"GET /api/tasks/task_1": jm{"status": "awaiting_answers", "messages": []jm{{"kind": "questions", "questions": []Question{{ID: "q1", Question: "Which?"}}}}}}
	posts := []struct {
		path string
		args []string
	}{
		{"/api/tasks", []string{"task", "run", "do it"}},
		{"/api/tasks/task_1/cancel", []string{"task", "cancel", "task_1"}},
		{"/api/tasks/task_1/answers", []string{"task", "answer", "task_1", "a"}},
		{"/api/templates/tpl_1/run", []string{"saved", "run", "Nightly"}},
		{"/api/nodes/nd_1/pause", []string{"nodes", "pause", "box"}},
		{"/api/nodes/nd_1/restart", []string{"nodes", "restart", "box"}},
		{"/api/nodes/nd_1/benchmark", []string{"nodes", "bench", "box"}},
		{"/api/nodes/nd_1/load", []string{"models", "load", "m.gguf"}},
		{"/api/nodes/nd_1/unload", []string{"models", "unload", "box"}},
		{"/api/nodes/nd_1/jobs", []string{"exec", "box", "--", "ls"}},
		{"/api/models", []string{"models", "add", "some-id"}},
		{"/api/ssh-servers/web/run", []string{"ssh", "web", "--", "ls"}},
		{"/v1/chat/completions", []string{"ask", "--no-stdin", "hi"}},
	}
	for _, p := range posts {
		for status, want := range map[int]int{401: cliConnError, 403: cliConnError, 409: cliFailed, 500: cliFailed} {
			routes := map[string]any{"POST " + p.path: cliReply{status, `{"error":"not today"}`}}
			for k, v := range reads {
				routes[k] = v
			}
			r := newCLIRig(t, routes)
			out, _ := r.wantRun(want, "not today", p.args...)
			if out != "" {
				t.Errorf("%v on %d wrote %q as its result", p.args, status, out)
			}
			r.Close()
		}
	}

	// The same with the read before it refused: 3 is only for the connection and the token, so not for "no such task".
	for _, args := range [][]string{{"status"}, {"task", "list"}, {"task", "get", "task_1"}, {"task", "logs", "task_1"}, {"task", "answer", "task_1", "a"},
		{"saved", "list"}, {"saved", "run", "Nightly"}, {"nodes"}, {"nodes", "logs", "box"}, {"nodes", "pause", "box"}, {"models"}, {"models", "catalog"},
		{"models", "load", "m"}, {"models", "unload", "box"}, {"projects"}, {"exec", "box", "--", "ls"}, {"ssh"}, {"spending"}, {"updates"}} {
		r := newCLIRig(t, map[string]any{})
		if out, _ := r.wantRun(cliFailed, "no such route", args...); out != "" {
			t.Errorf("%v wrote %q as its result", args, out)
		}
	}
}

// `status` for people and for scripts.
func TestCLIStatusAndTaskList(t *testing.T) {
	var tasks []jm
	for i := range 25 {
		tasks = append(tasks, jm{"id": fmt.Sprintf("task_%02d", i), "title": "Job", "status": []string{"done", "running", "failed", "cancelled", "awaiting_approval"}[i%5]})
	}
	r := newCLIRig(t, map[string]any{"GET /api/tasks": tasks, "GET /api/state": jm{"nodes": []jm{
		cliNodeJSON("a", "writing", jm{"heartbeat": jm{"loaded_model": "m.gguf", "inference_busy": 1}}),
		cliNodeJSON("b", "running", jm{"running_jobs": 1}),
		cliNodeJSON("c", "resting", nil),
		cliNodeJSON("d", "gone", jm{"online": false, "heartbeat": jm{"loaded_model": "m.gguf"}}),
		cliNodeJSON("e", "new", jm{"heartbeat": nil}),
	}}})
	out, _ := r.wantRun(cliOK, "tasks: 10 active, 25 total", "status")
	rows := map[string]string{}
	for _, ln := range strings.Split(out, "\n") {
		if f := strings.Fields(ln); len(f) == 4 {
			rows[f[0]] = strings.Join(f[1:], " ")
		}
	}
	for name, want := range map[string]string{"writing": "online m.gguf yes", "running": "online - yes", "resting": "online - no", "gone": "offline - -", "new": "online - -"} {
		if rows[name] != want {
			t.Errorf("%s: %q, want %q", name, rows[name], want)
		}
	}
	out, _ = r.wantRun(cliOK, "", "status", "--json")
	var v struct {
		State struct{ Nodes []jm }
		Tasks []jm
	}
	if err := json.Unmarshal([]byte(out), &v); err != nil || len(v.State.Nodes) != 5 || len(v.Tasks) != 25 {
		t.Fatalf("status --json: %v %s", err, out)
	}

	out, _ = r.wantRun(cliOK, "task_19", "task", "list")
	if strings.Contains(out, "task_20") || strings.Count(out, "\n") != 20 {
		t.Fatalf("task list shows the newest 20:\n%s", out)
	}
	if out, _ = r.wantRun(cliOK, "task_24", "task", "list", "--all"); strings.Count(out, "\n") != 25 {
		t.Fatalf("task list --all:\n%s", out)
	}
	out, _ = r.wantRun(cliOK, "", "task", "list", "--json", "--all")
	var list []jm
	if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 25 {
		t.Fatalf("task list --json: %v", err)
	}
}

func cliZip(t *testing.T, files map[string]string) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	for name, text := range files {
		w, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		io.WriteString(w, text)
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

// Files come out whole and in place, and a download that did not work is not reported as written.
func TestCLIDownloads(t *testing.T) {
	good := string(cliZip(t, map[string]string{"main.go": "package main\n", "sub/deep/a.txt": "a", "empty/": ""}))
	r := newCLIRig(t, map[string]any{
		"GET /api/tasks/task_1":             jm{"title": "Tidy up", "status": "failed", "error": "ran out of rounds", "test_status": "failing", "plan": jm{"summary": "Two steps"}},
		"GET /api/tasks/task_1/download":    cliReply{200, good},
		"GET /api/tasks/task_2":             jm{"title": "No files", "status": "running"},
		"GET /api/tasks/task_2/download":    cliReply{409, `{"error":"not finished yet"}`},
		"GET /api/tasks/task_3":             jm{"title": "Cut off", "status": "done"},
		"GET /api/tasks/task_3/download":    cliReply{200, good[:len(good)-30]},
		"GET /api/projects/p1/download":     cliReply{200, good},
		"GET /api/projects/locked/download": cliReply{403, ``},
	})
	dir := filepath.Join(t.TempDir(), "new", "folder")
	out, errOut := r.wantRun(cliOK, "files written to "+dir, "task", "get", "task_1", "--files", dir)
	for _, want := range []string{"Tidy up", "status: failed", "failing", "ran out of rounds", "Two steps"} {
		if !strings.Contains(out, want) {
			t.Errorf("task get: no %q in %s", want, out)
		}
	}
	if strings.Contains(out, "files written") || !strings.Contains(errOut, "files written") {
		t.Error("the note about the files belongs on stderr")
	}
	read := func(name string) string { b, _ := os.ReadFile(filepath.Join(dir, name)); return string(b) }
	if read("main.go") != "package main\n" || read("sub/deep/a.txt") != "a" {
		t.Fatalf("files: %q %q", read("main.go"), read("sub/deep/a.txt"))
	}
	if fi, err := os.Stat(filepath.Join(dir, "empty")); err != nil || !fi.IsDir() {
		t.Fatal("the empty folder is missing")
	}
	// A shorter file over a longer one leaves nothing of the old one.
	os.WriteFile(filepath.Join(dir, "main.go"), []byte(strings.Repeat("old ", 99)), 0o644)
	r.wantRun(cliOK, "files written", "projects", "get", "p1", "--files", dir)
	if read("main.go") != "package main\n" {
		t.Fatalf("leftovers: %q", read("main.go"))
	}

	for _, c := range [][]string{{"task", "get", "task_2"}, {"task", "get", "task_3"}, {"projects", "get", "locked"}, {"projects", "get", "none"}} {
		to := filepath.Join(t.TempDir(), "x")
		code, _, e := r.run(append(c, "--files", to)...)
		if code == cliOK || strings.Contains(e, "files written") || !strings.Contains(e, "error:") {
			t.Errorf("%v: %d %q", c, code, e)
		}
	}
	r.wantRun(2, "usage", "projects", "get", "p1")
	r.wantRun(cliOK, `"title":"No files"`, "task", "get", "task_2", "--json")

	// A folder that cannot be made, or a file where a folder must go.
	block := filepath.Join(t.TempDir(), "file")
	os.WriteFile(block, []byte("x"), 0o644)
	if code, _, e := r.run("projects", "get", "p1", "--files", block); code == cliOK || strings.Contains(e, "files written") {
		t.Fatalf("into a file: %d %q", code, e)
	}
}

func TestCLIRunSendsTheAskAsTyped(t *testing.T) {
	var form *http.Request
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if err := r.ParseMultipartForm(1 << 20); err == nil {
			form = r
		}
		if r.URL.Path == "/api/projects" {
			writeJSON(w, 200, []jm{})
			return
		}
		writeJSON(w, 200, jm{"id": "task_7", "nodes": []jm{cliNodeJSON("nd_1", "box", nil)}})
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	dir := t.TempDir()
	a, b := filepath.Join(dir, "a.txt"), filepath.Join(dir, "b.txt")
	os.WriteFile(a, []byte("first"), 0o644)
	os.WriteFile(b, []byte("second"), 0o644)
	conn := []string{"--controller", srv.URL, "--fingerprint", fpOf(srv)}
	code, out, e := runWith(t, append([]string{"task", "run", "--planner", "node:nd_1", "fix the bug", "--attach", a, "--project", "p1", "--attach", b}, conn...)...)
	if code != cliOK || out != "task_7\n" || form == nil {
		t.Fatalf("%d %q %q", code, out, e)
	}
	var req createReq
	json.Unmarshal([]byte(form.FormValue("payload")), &req)
	if req.Prompt != "fix the bug" || req.Planner != "node:nd_1" || req.Project != "p1" {
		t.Fatalf("payload %+v", req)
	}
	var got []string
	for _, fh := range form.MultipartForm.File["files"] {
		f, _ := fh.Open()
		data, _ := io.ReadAll(f)
		got = append(got, fh.Filename+"="+string(data))
	}
	if strings.Join(got, " ") != "a.txt=first b.txt=second" {
		t.Fatalf("files %v", got)
	}
	// A missing attachment stops the task before it starts.
	form = nil
	if code, _, e := runWith(t, append([]string{"task", "run", "x", "--attach", filepath.Join(dir, "none")}, conn...)...); code != 2 || form != nil || !strings.Contains(e, "none") {
		t.Fatalf("missing attachment: %d %q", code, e)
	}
	if code, _, _ := runWith(t, append([]string{"task", "run", "  "}, conn...)...); code != 2 || form != nil {
		t.Fatalf("empty prompt: %d", code)
	}
	if code, out, _ := runWith(t, append([]string{"task", "run", "x", "--json"}, conn...)...); code != cliOK || !strings.Contains(out, `"id":"task_7"`) {
		t.Fatalf("--json: %d %q", code, out)
	}
}

// Waiting on a task: the ends that scripts branch on.
func TestCLIWaitEnds(t *testing.T) {
	seq := func(steps ...any) func(int) any {
		return func(n int) any { return steps[min(n, len(steps))-1] }
	}
	at := func(status string) jm { return jm{"id": "task_1", "status": status} }
	task := func(more jm) jm {
		v := at("done")
		for k, x := range more {
			v[k] = x
		}
		return v
	}
	for name, c := range map[string]struct {
		get     any
		approve any
		args    []string
		code    int
		text    string
		gets    int
	}{
		"cancelled":                  {get: at("cancelled"), code: cliFailed, text: "task_1 cancelled"},
		"failed says why":            {get: task(jm{"status": "failed", "error": "no node"}), code: cliFailed, text: "failed: no node"},
		"json":                       {get: task(jm{"test_status": "failing"}), args: []string{"--json"}, code: cliFailed, text: `"test_status":"failing"`},
		"failed json":                {get: task(jm{"status": "failed", "error": "no node"}), args: []string{"--json"}, code: cliFailed, text: `"error":"no node"`},
		"token taken away":           {get: seq(at("running"), cliReply{401, ""}, at("done")), code: cliConnError, text: "OUTPOST_TOKEN", gets: 2},
		"not allowed":                {get: seq(at("running"), cliReply{403, ""}, at("done")), code: cliConnError, text: "403", gets: 2},
		"task deleted":               {get: seq(at("running"), cliReply{404, ""}, at("done")), code: cliConnError, text: "404", gets: 2},
		"restart in between":         {get: seq(at("running"), cliReply{502, ""}, cliReply{503, ""}, cliReply{502, ""}, cliReply{502, ""}, at("running"), cliReply{502, ""}, at("done")), code: cliOK, text: "retrying"},
		"down for good":              {get: seq(at("running"), cliReply{502, ""}), code: cliConnError, text: "not answering", gets: 1 + waitMaxFailures},
		"not JSON":                   {get: cliReply{200, "<html>"}, code: cliConnError, text: "error:", gets: waitMaxFailures},
		"interrupted for good":       {get: at("interrupted"), code: cliNeedsYou, text: "resume it in the web UI"},
		"interrupted, comes back":    {get: seq(task(jm{"status": "interrupted", "auto_resume": true}), task(jm{"status": "interrupted", "auto_resume": true}), at("done")), code: cliOK, text: "will resume by itself"},
		"at the task's cap":          {get: at("paused_cap"), args: []string{"--timeout", "20s"}, code: cliNeedsYou, text: "its spending cap", gets: 1},
		"at the monthly cap":         {get: task(jm{"status": "paused_cap", "cap_kind": "monthly"}), args: []string{"--timeout", "20s"}, code: cliNeedsYou, text: "the monthly spending cap", gets: 1},
		"held plan":                  {get: task(jm{"status": "awaiting_approval", "hold_reason": "it deletes files"}), code: cliNeedsYou, text: "held for a click: it deletes files"},
		"held plan, narrow token":    {get: task(jm{"status": "awaiting_approval", "hold_reason": "it deletes files"}), approve: cliReply{403, ""}, args: []string{"--approve"}, code: cliNeedsYou, text: "it deletes files"},
		"approval refused":           {get: at("awaiting_approval"), approve: cliReply{409, `{"error":"no node is free"}`}, args: []string{"--approve"}, code: cliFailed, text: "no node is free"},
		"approval, token too narrow": {get: at("awaiting_approval"), approve: cliReply{403, ""}, args: []string{"--approve"}, code: cliFailed, text: "403"},
		"a worker asks": {get: task(jm{"status": "running", "messages": []jm{{"id": "m1", "kind": "agent_question", "text": "Port?", "pending": true}}}),
			code: cliNeedsYou, text: "Port?"},
		"an answered worker": {get: task(jm{"messages": []jm{{"id": "m1", "kind": "agent_question", "text": "Port?"}}}), code: cliOK, text: "done"},
	} {
		routes := map[string]any{"GET /api/tasks/task_1": c.get}
		if c.approve != nil {
			routes["POST /api/tasks/task_1/approve"] = c.approve
		}
		r := newCLIRig(t, routes)
		r.wantRun(c.code, c.text, append([]string{"task", "wait", "task_1", "--poll", "1ms"}, c.args...)...)
		if n := r.calls("GET /api/tasks/task_1"); c.gets > 0 && n != c.gets {
			t.Errorf("%s: %d requests, want %d", name, n, c.gets)
		}
	}
}

// A "Run saved tasks" token sees only the saved task's status.
func TestCLIWaitOnASavedTask(t *testing.T) {
	for name, c := range map[string]struct {
		status any
		args   []string
		code   int
		text   string
		gets   int
	}{
		"done":        {jm{"task": "task_9", "status": "done", "test_status": "passing"}, nil, cliOK, "task_9 done, tests: passing", 1},
		"red tests":   {jm{"task": "task_9", "status": "done", "test_status": "failing"}, nil, cliFailed, "failing", 1},
		"failed":      {jm{"task": "task_9", "status": "failed"}, []string{"--json"}, cliFailed, `"status":"failed"`, 1},
		"cancelled":   {jm{"task": "task_9", "status": "cancelled"}, nil, cliFailed, "cancelled", 1},
		"needs you":   {jm{"task": "task_9", "status": "awaiting_answers"}, nil, cliNeedsYou, "needs a person", 1},
		"plan":        {jm{"task": "task_9", "status": "awaiting_approval"}, nil, cliNeedsYou, "needs a person", 1},
		"at the cap":  {jm{"task": "task_9", "status": "paused_cap", "cap_kind": "monthly"}, []string{"--timeout", "20s"}, cliNeedsYou, "monthly spending cap", 1},
		"interrupted": {jm{"task": "task_9", "status": "interrupted", "auto_resume": false}, []string{"--timeout", "20s"}, cliNeedsYou, "resume it in the web UI", 1},
		"resumes":     {jm{"task": "task_9", "status": "interrupted", "auto_resume": true}, []string{"--timeout", "20ms"}, cliTimeout, "still interrupted", 0},
		"older one":   {jm{"task": "task_9", "status": "interrupted"}, []string{"--timeout", "20ms"}, cliTimeout, "still interrupted", 0},
		"another run": {jm{"task": "task_10", "status": "done"}, nil, cliConnError, "another run", 1},
		"no token":    {cliReply{401, ""}, nil, cliConnError, "401", 1},
		"not allowed": {cliReply{403, ""}, nil, cliConnError, "403", 1},
		"deleted":     {cliReply{404, ""}, nil, cliConnError, "404", 1},
		"down":        {cliReply{502, ""}, nil, cliConnError, "not answering", waitMaxFailures},
		"slow":        {jm{"task": "task_9", "status": "running"}, []string{"--timeout", "20ms"}, cliTimeout, "still running", 0},
	} {
		r := newCLIRig(t, map[string]any{"POST /api/templates/tpl_1/run": jm{"id": "task_9"}, "GET /api/templates/tpl_1/status": c.status})
		r.wantRun(c.code, c.text, append([]string{"saved", "run", "tpl_1", "--wait", "--poll", "1ms"}, c.args...)...)
		if n := r.calls("GET /api/templates/tpl_1/status"); c.gets > 0 && n != c.gets {
			t.Errorf("%s: %d requests, want %d", name, n, c.gets)
		}
	}
	// By name such a token cannot work, and must say so instead of starting something else.
	r := newCLIRig(t, map[string]any{"GET /api/templates": cliReply{401, ""}})
	r.wantRun(cliConnError, "starts with tpl", "saved", "run", "Nightly")
	list := []jm{{"id": "tpl_1", "name": "Nightly lint"}, {"id": "tpl_2", "name": "Nightly"}, {"id": "tpl_3", "name": "Nightly report"}}
	r = newCLIRig(t, map[string]any{"GET /api/templates": list, "POST /api/templates/tpl_2/run": jm{"id": "task_9"}})
	r.wantRun(cliOK, "task_9", "saved", "run", "nightly") // the exact name wins over the longer ones
	r.wantRun(cliFailed, "more than one saved task: Nightly lint; Nightly; Nightly report", "saved", "run", "night")
	r.wantRun(cliFailed, "no saved task called", "saved", "run", "weekly")
}

func TestCLITaskLogsEnd(t *testing.T) {
	ev := func(i int, text string) jm {
		return jm{"time": time.Date(2026, 1, 2, 3, 4, i, 0, time.UTC), "level": "info", "text": text}
	}
	r := newCLIRig(t, map[string]any{"GET /api/tasks/task_1": func(n int) any {
		switch n {
		case 1:
			return jm{"status": "running", "events": []jm{ev(1, "one")}}
		case 2, 3:
			return cliReply{502, ""}
		case 4:
			return jm{"status": "interrupted", "auto_resume": true, "events": []jm{ev(1, "one"), ev(2, "two")}}
		}
		return jm{"status": "interrupted", "events": []jm{ev(1, "one"), ev(2, "two"), ev(3, "three")}}
	}})
	out, e := r.wantRun(cliOK, "resume it in the web UI", "task", "logs", "task_1", "--follow", "--poll", "1ms", "--json")
	if strings.Count(out, "\n") != 3 || strings.Count(out, `"text":"one"`) != 1 || !strings.Contains(out, `"text":"three"`) {
		t.Fatalf("%q %q", out, e)
	}
	r = newCLIRig(t, map[string]any{"GET /api/tasks/task_1": cliReply{502, ""}})
	r.wantRun(cliConnError, "not answering", "task", "logs", "task_1", "--follow", "--poll", "1ms")
	if n := r.calls("GET /api/tasks/task_1"); n != waitMaxFailures {
		t.Fatalf("%d tries", n)
	}
}

func TestCLIAnswers(t *testing.T) {
	qs := []Question{{ID: "q1", Question: "Which port?"}, {ID: "q2", Question: "Which user?"}, {ID: "q3", Question: "Which day?"}}
	msgs := []jm{{"kind": "questions", "questions": []Question{{ID: "old", Question: "Old?"}}}, {"kind": "questions", "questions": qs}}
	r := newCLIRig(t, map[string]any{"GET /api/tasks/task_1": jm{"status": "awaiting_answers", "messages": msgs}, "POST /api/tasks/task_1/answers": jm{}})
	r.wantRun(cliOK, "answer sent", "task", "answer", "task_1", "8080", "-", " admin ", "--note", "be quick")
	got := r.posted("/api/tasks/task_1/answers")
	if b, _ := json.Marshal(got); string(b) != `{"answers":{"q1":["8080"],"q3":["admin"]},"note":"be quick"}` {
		t.Fatalf("answers %s", b)
	}
	n := r.calls("POST /api/tasks/task_1/answers")
	r.wantRun(2, "4 answers for 3 questions", "task", "answer", "task_1", "a", "b", "c", "d")
	r.wantRun(2, "Which day?", "task", "answer", "task_1", "-", " ")
	if r.calls("POST /api/tasks/task_1/answers") != n {
		t.Fatal("a wrong answer was sent")
	}
	r.wantRun(cliOK, "answer sent", "task", "answer", "task_1", "--note", "you choose")

	r = newCLIRig(t, map[string]any{"GET /api/tasks/task_1": jm{"status": "running", "messages": []jm{{"id": "m0", "kind": "agent_question", "text": "Old?"},
		{"id": "m1", "kind": "agent_question", "text": "Port?", "pending": true}}}, "POST /api/tasks/task_1/agent-answer": jm{}})
	r.wantRun(2, "Port?", "task", "answer", "task_1", " ")
	r.wantRun(cliOK, "answer sent", "task", "answer", "task_1", "use", "8080")
	if got := r.posted("/api/tasks/task_1/agent-answer"); got["id"] != "m1" || got["answer"] != "use 8080" {
		t.Fatalf("worker's answer %v", got)
	}
}

// Loading a model picks the right machine, the right model and the settings that model had there.
func TestCLILoadPicksNodeModelAndSettings(t *testing.T) {
	prefs := jm{"name": "qwen.gguf", "ctx": 65536, "gpu_layers": "all", "threads": 6, "extra_args": []string{"--mlock", "--no-mmap"}, "cache_type": "q8_0",
		"flash_attn": "on", "draft": "small.gguf", "parallel": 2, "cpu_moe": "12", "split_mode": "tensor"}
	state := jm{"nodes": []jm{cliNodeJSON("nd_1", "box", jm{"load_prefs": prefs}), cliNodeJSON("nd_2", "off", jm{"online": false})}}
	models := jm{"models": []jm{{"name": "qwen-long-name.gguf", "status": "ready"}, {"name": "qwen.gguf", "status": "ready", "label": "Qwen 3"},
		{"name": "coming.gguf", "status": "downloading"}, {"name": "x.gguf", "status": "ready", "label": "Tiny"}}}
	r := newCLIRig(t, map[string]any{"GET /api/state": state, "GET /api/models": models, "POST /api/nodes/nd_1/load": jm{},
		"GET /api/nodes/nd_1/load-options": jm{"options": []jm{{"name": "qwen.gguf", "ctx": 1}, {"name": "x.gguf", "ctx": 8192}}}})
	load := func(args ...string) jm {
		t.Helper()
		r.wantRun(cliOK, "on box", append([]string{"models", "load"}, args...)...)
		return r.posted("/api/nodes/nd_1/load")
	}
	b, _ := json.Marshal(load("Qwen 3"))
	if want := `{"cache_type":"q8_0","cpu_moe":"12","ctx":65536,"draft":"small.gguf","extra_args":"--mlock --no-mmap","flash_attn":"on","gpu_layers":"all","name":"qwen.gguf","parallel":2,"pool":[],"split_mode":"tensor","threads":6}`; string(b) != want {
		t.Fatalf("the same model again\n got %s\nwant %s", b, want)
	}
	if got := load("qwen", "--ctx", "4096"); got["name"] != "qwen.gguf" || got["ctx"] != 4096.0 || got["gpu_layers"] != "all" {
		t.Fatalf("own context: %v", got)
	}
	// Another model: none of the settings carry over.
	b, _ = json.Marshal(load("tiny"))
	if want := `{"ctx":8192,"extra_args":"","gpu_layers":"","name":"x.gguf","pool":[],"threads":0}`; string(b) != want {
		t.Fatalf("another model\n got %s\nwant %s", b, want)
	}
	if got := load("tiny", "--ctx", "512"); got["ctx"] != 512.0 {
		t.Fatalf("own context: %v", got)
	}
	n := r.calls("POST /api/nodes/nd_1/load")
	r.wantRun(cliFailed, "coming.gguf is in the library but downloading", "models", "load", "coming")
	r.wantRun(cliFailed, "no model in the library", "models", "load", "llama")
	r.wantRun(cliFailed, "off is offline", "models", "load", "qwen", "--node", "off")
	r.wantRun(cliFailed, "no node called", "models", "load", "qwen", "--node", "nothere")
	if r.calls("POST /api/nodes/nd_1/load") != n {
		t.Fatal("a load was sent anyway")
	}
	r = newCLIRig(t, map[string]any{"GET /api/state": jm{"nodes": []jm{cliNodeJSON("a", "zeta", nil), cliNodeJSON("b", "alpha", nil)}}, "GET /api/models": models})
	r.wantRun(2, "pick a node with --node (online: alpha, zeta)", "models", "load", "qwen")
	r = newCLIRig(t, map[string]any{"GET /api/state": jm{"nodes": []jm{cliNodeJSON("a", "zeta", jm{"online": false})}}, "GET /api/models": models})
	r.wantRun(2, "no node is online", "models", "load", "qwen")
}

func TestCLIWaitLoaded(t *testing.T) {
	hb := func(model string, ready bool, llamaErr string) jm {
		return jm{"loaded_model": model, "inference_ready": ready, "llama_error": llamaErr}
	}
	state := func(h jm, ops jm) jm {
		return jm{"nodes": []jm{cliNodeJSON("other", "other", jm{"heartbeat": hb("m", true, "")}), cliNodeJSON("late", "late", jm{"heartbeat": nil}), cliNodeJSON("n1", "box", jm{"heartbeat": h})}, "ops": ops}
	}
	op := func(target, st, e string) jm {
		return jm{"n1": jm{"op": "model.push", "target": target, "state": st, "error": e}}
	}
	for name, c := range map[string]struct {
		steps    []any
		wasReady bool
		code     int
		text     string
	}{
		"another node has it":        {[]any{state(hb("old", true, ""), nil)}, false, cliTimeout, "not ready yet"},
		"another model is ready":     {[]any{state(hb("old", true, ""), nil), state(hb("m", false, ""), nil), state(hb("m", true, ""), nil)}, false, cliOK, "m is ready on box"},
		"an old error":               {[]any{state(hb("", false, "last week"), nil), state(hb("m", true, "last week"), nil)}, false, cliOK, "ready"},
		"a new error":                {[]any{state(hb("", false, "last week"), nil), state(hb("", false, "out of memory"), nil)}, false, cliFailed, "out of memory"},
		"another model's copy fails": {[]any{state(hb("", false, ""), op("x", "failed", "disk full")), state(hb("m", true, ""), nil)}, false, cliOK, "ready"},
		"the copy fails":             {[]any{state(hb("old", true, ""), op("m", "failed", ""))}, false, cliFailed, "model.push failed: no reason given"},
		"the copy is seen":           {[]any{state(hb("m", true, ""), op("m", "running", "")), state(hb("m", true, ""), op("m", "done", ""))}, true, cliOK, "ready"},
		"kept as it was":             {[]any{state(hb("m", true, ""), op("m", "done", ""))}, true, cliOK, "ready"},
		"a restart in between":       {[]any{cliReply{502, ""}, cliReply{502, ""}, cliReply{502, ""}, cliReply{502, ""}, state(hb("", false, ""), nil), cliReply{502, ""}, state(hb("m", true, ""), nil)}, false, cliOK, "ready"},
		"down for good":              {[]any{cliReply{502, ""}}, false, cliConnError, "not answering"},
	} {
		r := newCLIRig(t, map[string]any{"GET /api/state": func(n int) any { return c.steps[min(n, len(c.steps))-1] }})
		var out strings.Builder
		if code := r.client().waitLoaded("n1", "m", "last week", c.wasReady, 500*time.Millisecond, 2*time.Millisecond, &out, &out); code != c.code || !strings.Contains(out.String(), c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s", name, code, c.code, c.text, out.String())
		}
	}
}

func TestCLIModelAddForms(t *testing.T) {
	r := newCLIRig(t, map[string]any{"POST /api/models": jm{"name": "new.gguf"}})
	for _, c := range []struct{ args, want string }{
		{"some-id", `{"catalog_id":"some-id","name":""}`},
		{"some-id --store --name mine", `{"catalog_id":"some-id","name":"mine","storage":"controller"}`},
		{"https://example.com/m.gguf --sha256 abc --allow-local", `{"allow_local":true,"name":"","sha256":"abc","url":"https://example.com/m.gguf"}`},
		{"acme/m-GGUF --file a.gguf --file b.gguf --mmproj v.gguf", `{"files":["a.gguf","b.gguf"],"mmproj":"v.gguf","name":"","repo":"acme/m-GGUF"}`},
		{"acme/m --vllm", `{"format":"hf","name":"","repo":"acme/m"}`},
		{"https://huggingface.co/acme/m/ --vllm", `{"format":"hf","name":"","repo":"acme/m"}`},
	} {
		if out, _ := r.wantRun(cliOK, "adding new.gguf", append([]string{"models", "add"}, strings.Fields(c.args)...)...); out != "new.gguf\n" {
			t.Errorf("%s: %q", c.args, out)
		}
		if b, _ := json.Marshal(r.posted("/api/models")); string(b) != c.want {
			t.Errorf("%s\n got %s\nwant %s", c.args, b, c.want)
		}
	}
	n := r.calls("POST /api/models")
	r.wantRun(2, "--file", "models", "add", "acme/m-GGUF")
	if r.calls("POST /api/models") != n {
		t.Fatal("a repo without a file was sent")
	}

	model := func(more jm) jm { return jm{"models": []jm{{"name": "a", "status": "ready"}, more}} }
	down := jm{"name": "m", "status": "downloading", "bytes_done": 25, "bytes_total": 100}
	for name, c := range map[string]struct {
		steps []any
		code  int
		text  string
	}{
		"ready":         {[]any{model(down), model(jm{"name": "m", "status": "ready"})}, cliOK, "25% of"},
		"failed":        {[]any{model(down), model(jm{"name": "m", "status": "failed", "error": "wrong checksum"})}, cliFailed, "wrong checksum"},
		"deleted":       {[]any{model(down), model(jm{"name": "x", "status": "ready"})}, cliFailed, "no longer in the library"},
		"slow":          {[]any{model(down)}, cliTimeout, "not ready yet"},
		"down for good": {[]any{model(down), cliReply{502, ""}}, cliConnError, "not answering"},
		"restart": {[]any{cliReply{502, ""}, cliReply{502, ""}, cliReply{502, ""}, cliReply{502, ""}, model(down), cliReply{502, ""}, model(jm{"name": "m", "status": "ready"})},
			cliOK, "m is ready"},
	} {
		r := newCLIRig(t, map[string]any{"GET /api/models": func(n int) any { return c.steps[min(n, len(c.steps))-1] }})
		var out strings.Builder
		if code := r.client().waitModel("m", 300*time.Millisecond, time.Millisecond, &out, &out); code != c.code || !strings.Contains(out.String(), c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s", name, code, c.code, c.text, out.String())
		}
	}
}

// Commands on a node or a server: the exit code is the command's own, and only when it has one.
func TestCLIExecExitCodes(t *testing.T) {
	job := func(status string, more jm) jm {
		v := jm{"status": status}
		for k, x := range more {
			v[k] = x
		}
		return v
	}
	exit := func(n int) jm { return jm{"exec_output": jm{"exit_code": n}} }
	fail := jm{"result": jm{"error": jm{"message": "the node went away"}}}
	for name, c := range map[string]struct {
		get  any
		code int
		text string
	}{
		"success":              {job("succeeded", exit(0)), 0, ""},
		"no output kept":       {job("succeeded", nil), 0, ""},
		"its own code":         {job("failed", exit(42)), 42, ""},
		"killed":               {job("succeeded", exit(-1)), cliExecNoCode, "ended without an exit code"},
		"never started":        {job("failed", jm{"exec_output": jm{"exit_code": -1}, "result": jm{"error": jm{"message": "no such program"}}}), cliExecNoCode, "no such program"},
		"lost":                 {job("lost", exit(0)), cliExecNoCode, "job lost"},
		"timed out":            {job("timed_out", exit(0)), cliExecNoCode, "did not finish in 2s"},
		"cancelled":            {job("cancelled", exit(0)), cliExecNoCode, "job cancelled"},
		"failed without a run": {job("failed", fail), cliExecNoCode, "job failed: the node went away"},
		"no reason":            {job("failed", jm{"result": jm{}}), cliExecNoCode, "job failed"},
		"cut output":           {job("succeeded", jm{"truncated": true, "exec_output": jm{"exit_code": 0}}), 0, "the rest is cut"},
		"down for good":        {cliReply{502, ""}, cliConnError, "not answering"},
		"a restart": {func(n int) any {
			if n%waitMaxFailures != 0 {
				return cliReply{502, ""}
			}
			if n < 2*waitMaxFailures {
				return job("running", nil)
			}
			return job("failed", exit(9))
		}, 9, ""},
		"out of order": {job("succeeded", jm{"exec_output": jm{"exit_code": 0}, "chunks": []outChunk{{Seq: 2, Data: "c"}, {Seq: 0, Data: "a"}, {Seq: 1, Data: "b"}}}), 0, "abc"},
	} {
		r := newCLIRig(t, map[string]any{"GET /api/jobs/job_1": c.get})
		var out strings.Builder
		if code := r.client().followJob("job_1", 2*time.Second, time.Millisecond, nil, &out, &out); code != c.code || !strings.Contains(out.String(), c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s", name, code, c.code, c.text, out.String())
		}
	}

	// Ctrl+C stops the command on the node; a second one only stops waiting.
	for name, c := range map[string]struct {
		cancel any
		status string
		code   int
		text   string
	}{
		"stopped":      {jm{}, "cancelled", cliExecNoCode, "job cancelled"},
		"cannot":       {cliReply{409, `{"error":"already over"}`}, "running", 130, "cancel failed: controller says (409): already over"},
		"still there?": {jm{}, "running", 130, "may still be running on the node"},
	} {
		intr := make(chan os.Signal, 2)
		var r *cliRig
		r = newCLIRig(t, map[string]any{"POST /api/jobs/job_1/cancel": c.cancel, "GET /api/jobs/job_1": func(n int) any {
			if r.calls("POST /api/jobs/job_1/cancel") == 0 {
				intr <- os.Interrupt
				return job("running", nil)
			}
			if c.status == "running" {
				intr <- os.Interrupt
			}
			return job(c.status, nil)
		}})
		var out strings.Builder
		if code := r.client().followJob("job_1", 2*time.Second, time.Minute, intr, &out, &out); code != c.code || !strings.Contains(out.String(), c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s", name, code, c.code, c.text, out.String())
		}
		if n := r.calls("POST /api/jobs/job_1/cancel"); n != 1 {
			t.Errorf("%s: %d cancels", name, n)
		}
	}
}

// The words after -- reach the shell of that machine unharmed.
func TestCLIExecQuotesForTheNode(t *testing.T) {
	node := func(id string, hello jm) jm { return cliNodeJSON(id, id, jm{"hello": hello}) }
	r := newCLIRig(t, map[string]any{"GET /api/state": jm{"nodes": []jm{node("lin", jm{"os": "linux"}), node("win", jm{"os": "windows"}),
		node("ps", jm{"os": "windows", "shell": shellPowerShell}), node("old", nil)}},
		"POST /api/nodes/lin/jobs": jm{"job_id": "j"}, "POST /api/nodes/win/jobs": jm{"job_id": "j"}, "POST /api/nodes/ps/jobs": jm{"job_id": "j"}, "POST /api/nodes/old/jobs": jm{"job_id": "j"},
		"GET /api/jobs/j": jm{"status": "succeeded"}})
	for _, c := range []struct {
		node, want string
		args       []string
	}{
		{"lin", `rm 'my file'`, []string{"rm", "my file"}},
		{"old", `rm 'my file'`, []string{"rm", "my file"}},
		{"win", `del "my file"`, []string{"del", "my file"}},
		{"ps", `del 'my file'`, []string{"del", "my file"}},
		{"lin", `ls | wc -l`, []string{"ls | wc -l"}}, // one argument is the line as typed
	} {
		r.wantRun(cliOK, "", append([]string{"exec", c.node, "--timeout", "90500ms", "--"}, c.args...)...)
		if got := r.posted("/api/nodes/" + c.node + "/jobs"); got["command"] != c.want || got["timeout_s"] != 91.0 {
			t.Errorf("%s %v: %v, want %q", c.node, c.args, got, c.want)
		}
	}
	n := len(r.seen)
	r.wantRun(2, "--timeout", "exec", "lin", "--timeout", "0s", "--", "ls")
	r.wantRun(2, "--timeout", "exec", "lin", "--timeout", "25h", "--", "ls")
	if len(r.seen) != n {
		t.Fatal("a refused command was sent")
	}
	r.wantRun(cliFailed, "no node called", "exec", "nothere", "--", "ls")
}

func TestCLISSHExitCodes(t *testing.T) {
	res := func(v sshResult) sshResult { return v }
	for name, c := range map[string]struct {
		answer any
		code   int
		text   string
	}{
		"fine":      {res(sshResult{Stdout: "up 3 days\n"}), 0, "up 3 days"},
		"its code":  {res(sshResult{Stderr: "no such unit\n", ExitCode: 5}), 5, "no such unit"},
		"no code":   {res(sshResult{ExitCode: -1}), cliExecNoCode, "without an exit code"},
		"timed out": {res(sshResult{TimedOut: true}), cliTimeout, "did not finish"},
		"cut":       {res(sshResult{Truncated: true}), 0, "the rest is cut"},
		"not JSON":  {cliReply{200, "<html>"}, cliFailed, "error:"},
	} {
		r := newCLIRig(t, map[string]any{"POST /api/ssh-servers/web/run": c.answer})
		code, out, e := r.run("ssh", "web", "--timeout", "90s", "--", "systemctl", "status", "my app")
		if code != c.code || !strings.Contains(out+e, c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s%s", name, code, c.code, c.text, out, e)
		}
		if got := r.posted("/api/ssh-servers/web/run"); got["command"] != "systemctl status 'my app'" || got["timeout_s"] != 90.0 {
			t.Errorf("%s: sent %v", name, got)
		}
	}
	r := newCLIRig(t, map[string]any{"GET /api/ssh-servers": []sshView{{Name: "web", User: "admin", Host: "192.0.2.5", Port: 22, Trusted: true},
		{Name: "db", User: "admin", Host: "192.0.2.6", Port: 2222}, {Name: "nas", User: "admin", Host: "192.0.2.7", Port: 22, Trusted: true, Error: "login refused"}}})
	out, _ := r.wantRun(0, "admin@192.0.2.6:2222  host key not trusted yet", "ssh")
	if !strings.Contains(out, "admin@192.0.2.5:22  ready") || !strings.Contains(out, "login refused") {
		t.Fatalf("list: %s", out)
	}
	for _, args := range [][]string{{"ssh", "web"}, {"ssh", "web", "--timeout", "10ms", "--", "ls"}, {"ssh", "web", "--timeout", "11m", "--", "ls"}} {
		if code, _, _ := r.run(args...); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
	if len(r.seen) != 1 {
		t.Fatalf("a refused command was sent: %v", r.seen)
	}
}

func TestCLIAsk(t *testing.T) {
	oldIn, oldPiped := cliStdin, cliStdinPiped
	t.Cleanup(func() { cliStdin, cliStdinPiped = oldIn, oldPiped })
	cliStdinPiped = func() bool { return true }
	sse := func(lines ...string) cliReply {
		return cliReply{200, "data: " + strings.Join(lines, "\n\ndata: ") + "\n\n"}
	}
	text := func(s string) string { return `{"choices":[{"delta":{"content":` + tomlStr(s) + `}}]}` }
	r := newCLIRig(t, map[string]any{"POST /v1/chat/completions": sse(`{"choices":[{"delta":{"reasoning_content":"hmm"}}]}`, text("Hello"), text(" you"), "[DONE]")})
	cliStdin = strings.NewReader("line 1\nline 2\n")
	if out, _ := r.wantRun(cliOK, "", "ask", "sum", "up", "--system", "Be brief", "--model", "qwen"); out != "Hello you\n" {
		t.Fatalf("answer %q", out)
	}
	if b, _ := json.Marshal(r.posted("/v1/chat/completions")); string(b) != `{"messages":[{"content":"Be brief","role":"system"},{"content":"sum up\n\nline 1\nline 2","role":"user"}],"model":"qwen","stream":true}` {
		t.Fatalf("sent %s", b)
	}
	cliStdin = strings.NewReader("only this")
	if _, e := r.wantRun(cliOK, "", "ask", "-", "--think"); !strings.Contains(e, "hmm") {
		t.Fatalf("--think: %q", e)
	}
	if b, _ := json.Marshal(r.posted("/v1/chat/completions")["messages"]); string(b) != `[{"content":"only this","role":"user"}]` {
		t.Fatalf("sent %s", b)
	}
	cliStdin = strings.NewReader("a secret file")
	r.wantRun(cliOK, "Hello", "ask", "hi", "--no-stdin")
	if b, _ := json.Marshal(r.posted("/v1/chat/completions")); strings.Contains(string(b), "secret") {
		t.Fatalf("--no-stdin sent the input: %s", b)
	}
	n := r.calls("POST /v1/chat/completions")
	cliStdin = strings.NewReader(strings.Repeat("x", cliMaxStdin+1))
	r.wantRun(2, "larger than 1 MB", "ask", "hi")
	cliStdin = io.MultiReader(strings.NewReader("half"), cutReader{})
	r.wantRun(2, "reading input", "ask", "hi")
	cliStdin = strings.NewReader(" \n")
	r.wantRun(2, "usage", "ask")
	if r.calls("POST /v1/chat/completions") != n {
		t.Fatal("a refused question was sent")
	}

	cliStdinPiped = func() bool { return false }
	for name, c := range map[string]struct {
		answer any
		args   []string
		code   int
		text   string
	}{
		"half an answer": {sse(text("Hel")), nil, cliFailed, "stopped before it finished"},
		"an error":       {sse(text("Hel"), `{"error":{"message":"the node went away"}}`, "[DONE]"), nil, cliFailed, "the node went away"},
		"json":           {jm{"choices": []jm{}}, []string{"--json"}, cliOK, `{"choices":[]}`},
	} {
		r := newCLIRig(t, map[string]any{"POST /v1/chat/completions": c.answer})
		code, out, e := r.run(append([]string{"ask", "hi"}, c.args...)...)
		if code != c.code || !strings.Contains(out+e, c.text) {
			t.Errorf("%s: exit %d, want %d with %q: %s%s", name, code, c.code, c.text, out, e)
		}
	}
	slow := newCLIRig(t, map[string]any{"POST /v1/chat/completions": func(int) any { time.Sleep(300 * time.Millisecond); return jm{} }})
	slow.wantRun(cliTimeout, "timeout", "ask", "hi", "--timeout", "30ms")
	slow.wantRun(cliTimeout, "timeout", "ask", "hi", "--timeout", "30ms", "--json")
}

type cutReader struct{}

func (cutReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

func TestCLINodesListAndUpdates(t *testing.T) {
	since := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	hello := func(v, os, arch string) jm {
		return jm{"agent_version": v, "os": os, "arch": arch, "ram_bytes": 32 << 30}
	}
	state := jm{"version": "1.10.0", "platform": "linux-amd64", "controller_rollback_to": "1.9.0",
		"releases":       []jm{{"platform": "linux-amd64", "version": "1.10.0"}, {"platform": "darwin-arm64", "version": "1.9.0"}},
		"github_updates": jm{"enabled": true, "error": "no network", "host": "Gitea"},
		"nodes": []jm{
			cliNodeJSON("n1", "behind", jm{"hello": hello("1.9.0", "linux", "amd64"), "update_to": "1.10.0"}),
			cliNodeJSON("nb", "boxed", jm{"hello": hello("1.9.0", "linux", "amd64"), "image_to": "1.10.0"}),
			cliNodeJSON("nl", "builtin", jm{"hello": hello("1.9.0", "linux", "amd64"), "local": true}), // runs the controller's binary: no update of its own
			cliNodeJSON("n2", "current", jm{"hello": hello("1.10.0", "linux", "amd64"), "running_jobs": 1}),
			cliNodeJSON("n3", "ahead", jm{"hello": hello("1.10.0", "darwin", "arm64"), "heartbeat": jm{"paused": true}}),
			cliNodeJSON("n4", "asleep", jm{"online": false, "asleep_since": since}),
			cliNodeJSON("n5", "waking", jm{"online": false, "waking": true}),
			cliNodeJSON("n6", "gone", jm{"online": false, "heartbeat": jm{"loaded_model": "m.gguf"}}),
			cliNodeJSON("n7", "sick", jm{"heartbeat": jm{"llama_error": "x"}}),
			cliNodeJSON("n8", "starting", jm{"heartbeat": jm{"loaded_model": "m.gguf"}}),
			cliNodeJSON("n9", "napping", jm{"heartbeat": jm{"loaded_model": "m.gguf", "idle_unloaded": true}}),
			cliNodeJSON("nx", "helper", jm{"lending_to": "behind"}),
		}}
	r := newCLIRig(t, map[string]any{"GET /api/state": state})
	rows := func(out string) map[string]string {
		m := map[string]string{}
		for _, ln := range strings.Split(out, "\n") {
			if f := strings.Fields(ln); len(f) > 1 {
				m[f[0]] = strings.Join(f[1:], " ")
			}
		}
		return m
	}
	out, _ := r.wantRun(cliOK, "NODE", "nodes")
	got := rows(out)
	for name, want := range map[string]string{
		"behind": "idle 1.9.0 linux/amd64 32.0 GB - -", "current": "busy 1.10.0 linux/amd64 32.0 GB - -", "ahead": "paused 1.10.0 darwin/arm64 32.0 GB - -",
		"asleep": "asleep - - - - -", "waking": "waking - - - - -", "gone": "offline - - - - -", "sick": "error - - - - -", "starting": "loading - - - - m.gguf",
		"napping": "idle - - - - m.gguf (idle, unloaded)", "helper": "idle - - - - lending memory to behind"} {
		if got[name] != want {
			t.Errorf("nodes, %s: %q, want %q", name, got[name], want)
		}
	}
	out, _ = r.wantRun(cliOK, "1 node(s) can be updated", "updates")
	got = rows(out)
	if got["behind"] != "idle 1.9.0 1.10.0" || got["current"] != "busy 1.10.0 -" || got["boxed"] != "idle 1.9.0 1.10.0 (new image)" || got["builtin"] != "idle 1.9.0 -" || got["ahead"] != "paused 1.10.0 -" {
		t.Errorf("updates:\n%s", out)
	}
	for _, want := range []string{"controller 1.10.0 (linux-amd64), can roll back to 1.9.0", "Gitea): last check failed: no network"} {
		if !strings.Contains(out, want) {
			t.Errorf("updates: no %q in\n%s", want, out)
		}
	}
	for _, args := range [][]string{{"nodes", "--json"}, {"nodes", "list", "--json"}} {
		out, _ := r.wantRun(cliOK, "", args...)
		var list []jm
		if err := json.Unmarshal([]byte(out), &list); err != nil || len(list) != 12 {
			t.Errorf("%v: %v", args, err)
		}
	}
}

func TestCLIPauseFor(t *testing.T) {
	r := newCLIRig(t, map[string]any{"GET /api/state": jm{"nodes": []jm{cliNodeJSON("nd_1", "box", nil), cliNodeJSON("nd_2", "box-2", nil)}},
		"POST /api/nodes/nd_1/pause": jm{}, "POST /api/nodes/nd_1/wake": jm{}, "POST /api/nodes/nd_1/restart": jm{}})
	r.wantRun(cliOK, "box: paused for 1m30s", "nodes", "pause", "box", "--for", "90s")
	if got := r.posted("/api/nodes/nd_1/pause"); got["mode"] != "drain" || got["minutes"] != 2.0 {
		t.Fatalf("pause: %v", got)
	}
	r.wantRun(cliOK, "paused", "nodes", "pause", "box", "--now")
	if got := r.posted("/api/nodes/nd_1/pause"); got["mode"] != "now" || got["minutes"] != nil && got["minutes"] != 0.0 {
		t.Fatalf("pause --now: %v", got)
	}
	r.wantRun(cliOK, "resumed", "nodes", "resume", "box")
	if got := r.posted("/api/nodes/nd_1/pause"); got["mode"] != "resume" {
		t.Fatalf("resume: %v", got)
	}
	r.wantRun(cliOK, "wake packet sent", "nodes", "wake", "box")
	r.wantRun(2, "between 0 and a week", "nodes", "pause", "box", "--for", "200h")
	r.wantRun(cliFailed, "more than one node: box, box-2", "nodes", "restart", "bo")
	if r.calls("POST /api/nodes/nd_1/restart") != 0 {
		t.Fatal("a node was restarted")
	}
}

// launch hands over only what it should: one token, one certificate, and the tool's own exit code.
func TestCLILaunchRunsTheTool(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in tool is a shell script")
	}
	launchEnvClean(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 65536}}, 65536)
	defer srv.Close()
	bin := t.TempDir()
	seen := filepath.Join(bin, "seen")
	os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\nenv > "+seen+"\nfor a in \"$@\"; do echo \"arg:$a\" >> "+seen+"; done\nexit 7\n"), 0o755)
	t.Setenv("PATH", bin+":/usr/bin:/bin")
	t.Setenv("OUTPOST_TOKEN", "full")
	t.Setenv("OUTPOST_MCP_TOKEN", "mcp")
	conn := []string{"--controller", srv.URL, "--fingerprint", fpOf(srv)}
	code, _, e := runWith(t, append(append([]string{"launch", "claude"}, conn...), "--", "-p", "two words")...)
	b, _ := os.ReadFile(seen)
	if code != 7 || !strings.Contains(string(b), "OUTPOST_LAUNCH_TOKEN=mcp\n") || !strings.HasSuffix(string(b), "arg:-p\narg:two words\n") {
		t.Fatalf("exit %d %s\n%s", code, e, b)
	}
	if strings.Contains(string(b), "OUTPOST_TOKEN=full") {
		t.Fatal("the full access token reached the tool")
	}
	if code, _, e := runWith(t, append([]string{"launch", "opencode"}, conn...)...); code != cliFailed || !strings.Contains(e, "not installed") {
		t.Fatalf("missing tool: %d %q", code, e)
	}
	// The wrong certificate: nothing starts.
	os.Remove(seen)
	if code, _, _ := runWith(t, "launch", "claude", "--controller", srv.URL, "--fingerprint", strings.Repeat("0", 64)); code != cliConnError {
		t.Fatalf("wrong certificate: %d", code)
	}
	if _, err := os.Stat(seen); err == nil {
		t.Fatal("the tool started")
	}
}

func TestCLIBench(t *testing.T) {
	now := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	node := func(more jm) jm {
		return jm{"nodes": []jm{cliNodeJSON("nd_0", "other", nil), cliNodeJSON("nd_1", "box", more)}}
	}
	old := jm{"bench": NodeBench{Model: "m", GenTPS: 1, At: now}, "bench_fail": BenchFail{Error: "last week", At: now}}
	r := newCLIRig(t, map[string]any{"POST /api/nodes/nd_1/benchmark": jm{}, "GET /api/state": func(n int) any {
		if n < 3 {
			return node(old)
		}
		return node(jm{"bench": NodeBench{Model: "m", GenTPS: 42.5, PromptTPS: 900, At: now.Add(time.Hour)}, "bench_fail": BenchFail{Error: "last week", At: now}})
	}})
	bad := newCLIRig(t, map[string]any{"POST /api/nodes/nd_1/benchmark": jm{}, "GET /api/state": func(n int) any {
		if n < 2 {
			return node(old)
		}
		return node(jm{"bench": old["bench"], "bench_fail": BenchFail{Error: "out of memory", At: now.Add(time.Hour)}})
	}})
	// Each poll waits three seconds, so the two run side by side.
	var wg sync.WaitGroup
	wg.Go(func() {
		if code, out, e := r.run("nodes", "bench", "box", "--wait"); code != cliOK || !strings.Contains(out, "42.5 tok/s, reads prompts at 900 tok/s") {
			t.Errorf("bench: %d %q %q", code, out, e)
		}
	})
	wg.Go(func() {
		if code, out, e := bad.run("nodes", "bench", "box", "--wait"); code != cliFailed || !strings.Contains(e, "out of memory") {
			t.Errorf("failed bench: %d %q %q", code, out, e)
		}
	})
	wg.Wait()
}

// Words left over behind the prompt or the ID mean that it was not quoted: nothing is sent, instead of a part of it.
func TestCLIRefusesWordsItWouldDrop(t *testing.T) {
	r := newCLIRig(t, map[string]any{"POST /api/tasks": jm{"id": "task_1"}, "POST /api/tasks/t1/cancel": jm{"ok": true}, "GET /api/tasks/t1": jm{"id": "t1", "status": "done"}})
	for _, c := range []struct {
		text string
		args []string
	}{
		{"put the whole prompt in quotes", []string{"task", "run", "fix", "the", "login", "bug", "--planner", "node:n1", "--wait"}},
		{"one task ID at a time", []string{"task", "cancel", "t1", "t2"}},
		{"one task ID at a time", []string{"task", "get", "t1", "t2"}},
		{"--approve needs --wait", []string{"task", "run", "do it", "--approve"}},
	} {
		r.wantRun(2, c.text, c.args...)
	}
	if len(r.seen) != 0 {
		t.Errorf("sent %q", r.seen)
	}
	r.wantRun(cliOK, "task_1", "task", "run", "--planner", "auto", "fix the login bug", "")
	r.wantRun(cliOK, "cancel sent", "task", "cancel", "t1")
	r.wantRun(cliOK, "--follow does nothing", "task", "run", "do it", "--follow")
}

func TestCLIModelLoadKeepsThePool(t *testing.T) {
	load := func(model string) map[string]any {
		r := newCLIRig(t, map[string]any{
			"GET /api/state":  jm{"nodes": []jm{cliNodeJSON("n1", "main", jm{"pool": []string{"n2"}, "load_prefs": jm{"name": "big", "ctx": 8192}})}},
			"GET /api/models": jm{"models": []jm{{"name": "big", "status": "ready"}, {"name": "small", "status": "ready"}}}, "POST /api/nodes/n1/load": jm{"ok": true}})
		r.wantRun(cliOK, "loading "+model, "models", "load", model, "--node", "main", "--ctx", "16384")
		return r.posted("/api/nodes/n1/load")
	}
	if p := load("big"); fmt.Sprint(p["pool"], p["ctx"]) != "[n2] 16384" {
		t.Errorf("the same model again: %v", p)
	}
	if p := load("small"); fmt.Sprint(p["pool"]) != "[]" {
		t.Errorf("another model: %v", p)
	}
}

// While a pool's helpers start, the state still shows what the node did before.
func TestCLIWaitLoadedPassesOverAnOldFailure(t *testing.T) {
	at := func(when string, ready bool) jm {
		return jm{"nodes": []jm{cliNodeJSON("n1", "box", jm{"heartbeat": jm{"loaded_model": "m", "inference_ready": ready}})},
			"ops": jm{"n1": jm{"op": "model.load", "target": "m", "state": "failed", "error": "no memory", "updated": when}}}
	}
	for _, c := range []struct {
		last jm
		code int
	}{{at("old", true), cliOK}, {at("new", false), cliFailed}} {
		steps := []jm{at("old", false), at("old", false), c.last}
		r := newCLIRig(t, map[string]any{"GET /api/state": func(n int) any { return steps[min(n, 3)-1] }})
		cl := r.client()
		cl.oldOp = "old"
		var out strings.Builder
		if code := cl.waitLoaded("n1", "m", "", false, 20*time.Second, time.Millisecond, &out, &out); code != c.code {
			t.Errorf("exit %d, want %d: %s", code, c.code, out.String())
		}
	}
}

func TestCLIFindModelLeavesOtherKindsAlone(t *testing.T) {
	list := []cliModel{{Name: "qwen3-coder-30b-a3b-q4km", Status: "ready"}, {Name: "qwen3-embedding-0.6b-q8", Status: "ready", Embedding: true}}
	if m, err := findModel(list, "qwen3"); err != nil || m.Embedding {
		t.Errorf("%+v %v", m, err)
	}
	if m, err := findModel(list, "qwen3-embedding-0.6b-q8"); err != nil || !m.Embedding {
		t.Errorf("by its full name: %+v %v", m, err)
	}
	if _, err := findModel(list, "embedding"); err == nil || !strings.Contains(err.Error(), "full name") {
		t.Errorf("only another kind matches: %v", err)
	}
}

func TestCLIRefusedTokenAndLostConnectionExit3(t *testing.T) {
	state := jm{"nodes": []jm{cliNodeJSON("n1", "box", nil)}}
	r := newCLIRig(t, map[string]any{"GET /api/state": cliReply{401, ""}, "GET /api/projects/p/download": cliReply{403, ""}})
	r.wantRun(cliConnError, "401", "nodes", "bench", "box")
	r.wantRun(cliConnError, "403", "projects", "get", "p", "--files", t.TempDir())
	r = newCLIRig(t, map[string]any{"GET /api/state": state, "GET /api/nodes/n1/logs": cliReply{401, ""}, "GET /api/projects/p/download": cliReply{404, ""}})
	r.wantRun(cliConnError, "401", "nodes", "logs", "box")
	r.wantRun(cliFailed, "404", "projects", "get", "p", "--files", t.TempDir())
	r.wantRun(cliFailed, "", "nodes", "bench", "nosuch")
	addr := r.URL
	fp := fpOf(r.Server)
	r.Close()
	for _, args := range [][]string{{"nodes", "bench", "box"}, {"projects", "get", "p", "--files", t.TempDir()}} {
		if code, _, e := runWith(t, append(args, "--controller", addr, "--fingerprint", fp)...); code != cliConnError {
			t.Errorf("%v with nobody there: exit %d %s", args, code, e)
		}
	}
}

func TestCLIChecksumNeedsALink(t *testing.T) {
	r := newCLIRig(t, map[string]any{"POST /api/models": jm{"name": "m"}})
	r.wantRun(2, "--sha256", "models", "add", "owner/repo", "--file", "a.gguf", "--sha256", strings.Repeat("a", 64))
	r.wantRun(2, "--sha256", "models", "add", "some-id", "--sha256", strings.Repeat("a", 64))
	if len(r.seen) != 0 {
		t.Errorf("sent %q", r.seen)
	}
}

func TestCLIWaitModelEndsWhenPaused(t *testing.T) {
	model := func(status, why string) jm {
		return jm{"models": []jm{{"name": "m", "status": status, "error": why}}}
	}
	wait := func(steps ...jm) (int, string) {
		r := newCLIRig(t, map[string]any{"GET /api/models": func(n int) any { return steps[min(n, len(steps))-1] }})
		var out strings.Builder
		code := r.client().waitModel("m", 20*time.Second, 5*time.Millisecond, &out, &out)
		return code, out.String()
	}
	if code, out := wait(model("downloading", ""), model("paused", "stopped by a controller restart")); code != cliNeedsYou || !strings.Contains(out, "controller restart") {
		t.Errorf("exit %d: %s", code, out)
	}
	if code, out := wait(model("paused", ""), model("paused", ""), model("ready", "")); code != cliOK { // a restart for an update goes on by itself
		t.Errorf("exit %d: %s", code, out)
	}
	was := cliPauseWait
	cliPauseWait = 30 * time.Millisecond
	defer func() { cliPauseWait = was }()
	if code, out := wait(model("paused", "")); code != cliNeedsYou || !strings.Contains(out, "Resume") {
		t.Errorf("exit %d: %s", code, out)
	}
}
