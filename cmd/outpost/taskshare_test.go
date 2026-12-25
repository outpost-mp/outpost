package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

type shareRig struct {
	c   *Controller
	h   http.Handler
	dir string
}

func newShareRig(t *testing.T) *shareRig {
	t.Helper()
	c := authTestController(t)
	repo := filepath.Join(t.TempDir(), "repo")
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "main.py"), []byte("print('<script>alert(1)</script>')\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "blob.bin"), []byte{0, 1, 2, 3}, 0o644)
	os.MkdirAll(filepath.Join(repo, ".git"), 0o755)
	os.WriteFile(filepath.Join(repo, ".git", "config"), []byte("[remote] url = secret"), 0o644)
	os.Symlink("/etc/passwd", filepath.Join(repo, "link.txt"))
	task := &Task{ID: "tA", Owner: adminID, Title: "Demo <b>task</b>", Prompt: "p", Status: "running", Created: time.Now(), dir: filepath.Dir(repo), repo: repo,
		Messages: []TaskMessage{
			{ID: "m1", Role: "user", Kind: "text", Text: "build <img src=x onerror=alert(1)>"},
			{ID: "m2", Role: "event", Kind: "event", Text: "node secret-node-name started"},
			{ID: "m3", Role: "assistant", Kind: "plan", Plan: &Plan{Summary: "the plan", Subtasks: []PlanSubtask{{Title: "write main"}}}},
		}}
	c.tasks = map[string]*Task{"tA": task, "tB": {ID: "tB", Owner: "uB", Title: "B", dir: t.TempDir()}}
	c.users = append(c.users, &User{ID: "uB", Name: "Bea", Role: roleUser, Created: c.users[0].Created, Pw: adminRecord{Algo: "pbkdf2-sha256", Iter: 1000, Salt: "s", Hash: "h"}})
	c.sessions[sessionKey("sessA")] = savedSession{farFuture(), sessionMeta{User: adminID}}
	c.sessions[sessionKey("sessB")] = savedSession{farFuture(), sessionMeta{User: "uB"}}
	return &shareRig{c: c, h: c.scopeGate(c.controllerRoutes()), dir: repo}
}

func (s *shareRig) call(method, path, sess, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.5:1"
	if sess != "" {
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: sess})
	}
	w := httptest.NewRecorder()
	s.h.ServeHTTP(w, r)
	return w
}

func (s *shareRig) make(t *testing.T, body string) (id, path string) {
	t.Helper()
	w := s.call("POST", "/api/tasks/tA/shares", "sessA", body)
	if w.Code != 200 {
		t.Fatalf("create: %d %s", w.Code, w.Body)
	}
	var r struct{ ID, Path string }
	json.Unmarshal(w.Body.Bytes(), &r)
	if !strings.HasPrefix(r.Path, "/share/ots_") {
		t.Fatalf("path %q", r.Path)
	}
	return r.ID, r.Path
}

func TestShareLinkWorksAndStoresOnlyAHash(t *testing.T) {
	s := newShareRig(t)
	_, path := s.make(t, `{}`)
	w := s.call("GET", path, "", "")
	if w.Code != 200 {
		t.Fatalf("page: %d", w.Code)
	}
	body := w.Body.String()
	for _, bad := range []string{"<script", "<form", "<img src=x", "secret-node-name", "<b>task"} {
		if strings.Contains(body, bad) {
			t.Errorf("page contains %q", bad)
		}
	}
	for _, want := range []string{"&lt;img src=x", "write main", "main.py", "the plan"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, ".git") {
		t.Errorf("page lists .git")
	}
	if w.Header().Get("Cache-Control") != "no-store" || !strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") {
		t.Errorf("headers %v", w.Header())
	}
	saved, _ := os.ReadFile(s.c.taskSharesPath())
	if strings.Contains(string(saved), strings.TrimPrefix(path, "/share/")) {
		t.Errorf("the token is stored in the clear")
	}
	if len(s.c.shares) != 1 || s.c.shares[0].Views != 1 {
		t.Errorf("views not counted: %+v", s.c.shares)
	}
	// The default expiry is 7 days.
	if e := s.c.shares[0].Expires; e == nil || time.Until(*e) < 6*24*time.Hour || time.Until(*e) > 8*24*time.Hour {
		t.Errorf("expiry %v", e)
	}
}

func TestShareLinksCannotBeManagedByOthers(t *testing.T) {
	s := newShareRig(t)
	id, _ := s.make(t, `{}`)
	for _, c := range [][2]string{{"POST", "/api/tasks/tA/shares"}, {"GET", "/api/tasks/tA/shares"}, {"DELETE", "/api/tasks/tA/shares/" + id}} {
		if w := s.call(c[0], c[1], "sessB", "{}"); w.Code != 404 {
			t.Errorf("%s %s by another user: %d", c[0], c[1], w.Code)
		}
	}
	if w := s.call("POST", "/api/tasks/tA/shares", "", "{}"); w.Code != 401 {
		t.Errorf("signed out create: %d", w.Code)
	}
	if len(s.c.shares) != 1 {
		t.Errorf("shares changed: %d", len(s.c.shares))
	}
}

func TestShareLinkStopsWorking(t *testing.T) {
	s := newShareRig(t)
	id, path := s.make(t, `{}`)
	unknown := s.call("GET", "/share/ots_nonsense", "", "").Body.String()
	// revoked
	if w := s.call("DELETE", "/api/tasks/tA/shares/"+id, "sessA", ""); w.Code != 200 {
		t.Fatalf("revoke: %d", w.Code)
	}
	if w := s.call("GET", path, "", ""); w.Code != 404 || w.Body.String() != unknown {
		t.Errorf("revoked: %d", w.Code)
	}
	// expired
	_, p2 := s.make(t, `{"expires_days":1}`)
	past := time.Now().Add(-time.Minute)
	s.c.shares[0].Expires = &past
	if w := s.call("GET", p2, "", ""); w.Code != 404 {
		t.Errorf("expired: %d", w.Code)
	}
	// disabled owner
	s.c.shares[0].Expires = nil
	if w := s.call("GET", p2, "", ""); w.Code != 200 {
		t.Fatalf("never-expiring link: %d", w.Code)
	}
	s.c.users[0].Disabled = true
	if w := s.call("GET", p2, "", ""); w.Code != 404 {
		t.Errorf("disabled owner: %d", w.Code)
	}
	s.c.users[0].Disabled = false
	// deleted task
	if w := s.call("DELETE", "/api/tasks/tA", "sessA", ""); w.Code != 200 {
		t.Fatalf("delete task: %d", w.Code)
	}
	if w := s.call("GET", p2, "", ""); w.Code != 404 {
		t.Errorf("deleted task: %d", w.Code)
	}
	if len(s.c.shares) != 0 {
		t.Errorf("links of a deleted task remain")
	}
}

func TestShareFilesAreSafe(t *testing.T) {
	s := newShareRig(t)
	_, path := s.make(t, `{}`)
	get := func(rel string) *httptest.ResponseRecorder {
		return s.call("GET", path+"/file?path="+rel, "", "")
	}
	if w := get("main.py"); w.Code != 200 || strings.Contains(w.Body.String(), "<script>alert") || !strings.Contains(w.Body.String(), "&lt;script&gt;") {
		t.Errorf("text file: %d %s", w.Code, w.Body)
	}
	for _, bad := range []string{"../../etc/passwd", "/etc/passwd", "link.txt", ".git/config", "nope.txt", ""} {
		if w := get(bad); w.Code != 404 {
			t.Errorf("path %q: %d", bad, w.Code)
		}
	}
	w := get("blob.bin")
	if w.Code != 200 || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") || w.Header().Get("Content-Type") != "application/octet-stream" {
		t.Errorf("binary: %d %v", w.Code, w.Header())
	}
}

func TestShareDownloadOnlyWhenFinished(t *testing.T) {
	s := newShareRig(t)
	_, path := s.make(t, `{}`)
	if w := s.call("GET", path+"/download", "", ""); w.Code != 409 {
		t.Errorf("running task: %d", w.Code)
	}
	s.c.tasks["tA"].Status = "done"
	w := s.call("GET", path+"/download", "", "")
	if w.Code != 200 || w.Header().Get("Content-Type") != "application/zip" {
		t.Errorf("finished task: %d %v", w.Code, w.Header())
	}
}

func TestShareLimits(t *testing.T) {
	s := newShareRig(t)
	if w := s.call("POST", "/api/tasks/tA/shares", "sessA", `{"expires_days":9999}`); w.Code != 400 {
		t.Errorf("long expiry: %d", w.Code)
	}
	for i := 0; i < maxSharesPerTask; i++ {
		s.make(t, `{"expires_days":0}`)
	}
	if w := s.call("POST", "/api/tasks/tA/shares", "sessA", `{}`); w.Code != 409 {
		t.Errorf("over the cap: %d", w.Code)
	}
}

func TestSharePageSpeaksToOtherPeople(t *testing.T) {
	s := newShareRig(t)
	tk := s.c.tasks["tA"]
	tk.Messages = append(tk.Messages, TaskMessage{ID: "m4", Role: "user", Kind: "answers", Text: "Python"}, TaskMessage{ID: "m5", Role: "user", Kind: "steer", Text: "keep it small"})
	_, path := s.make(t, `{}`)
	body := s.call("GET", path, "", "").Body.String()
	for _, want := range []string{"<h3>Request</h3>", "<h3>Answers</h3>", "<h3>Note</h3>", "<h3>Assistant</h3>"} {
		if !strings.Contains(body, want) {
			t.Errorf("page lacks %q", want)
		}
	}
	if strings.Contains(body, ">You<") || strings.Contains(body, " more") {
		t.Errorf("page: %s", body)
	}
}

func TestSharePageSaysHowManyFilesItLeavesOut(t *testing.T) {
	s := newShareRig(t)
	for i := range maxShareFiles + 1 { // beside main.py and blob.bin
		if err := os.WriteFile(filepath.Join(s.dir, fmt.Sprintf("f%d.txt", i)), nil, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	files := len(listRepo(s.dir))
	_, path := s.make(t, `{}`)
	body := s.call("GET", path, "", "").Body.String()
	if want := fmt.Sprintf("And %d more.", files-maxShareFiles); files <= maxShareFiles || !strings.Contains(body, want) {
		t.Errorf("%d files, page lacks %q", files, want)
	}
	s.c.tasks["tA"].setStatus("done")
	if body = s.call("GET", path, "", "").Body.String(); !strings.Contains(body, "more, in the .zip.") {
		t.Error("a finished task's page does not say where the rest is")
	}
}

// The public page says how a task ended, not what it cost, also for results saved earlier.
func TestSharedResultLeavesOutTheCost(t *testing.T) {
	for _, usd := range []float64{0.004, 1.23, 12} {
		tk := &Task{CostUSD: usd, TestStatus: "passed", FixRounds: 2, Subtasks: []*SubtaskState{{ID: "a"}}}
		tk.Messages = []TaskMessage{{Role: "assistant", Kind: "result", Text: resultText(tk)}}
		if !strings.Contains(tk.Messages[0].Text, "cost so far $") {
			t.Fatal("setup")
		}
		if got := shareMessages(tk)[0].Text; got != "Done, and the tests pass. 1 subtask · 2 fix rounds." {
			t.Errorf("%q", got)
		}
	}
}
