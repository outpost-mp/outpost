package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func listProjects(t *testing.T, c *Controller, uid string) []projectView {
	t.Helper()
	var out []projectView
	if err := json.Unmarshal(mustJSON(t, c.projectList(uid)), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// The Inbox comes first in the project list, counts the signed-in user's unfiled tasks and nobody else's.
func TestInboxListedFirstAndScopedToOwner(t *testing.T) {
	c := testController(t)
	c.tasks["t1"] = &Task{ID: "t1", Owner: "u1"}
	c.tasks["t2"] = &Task{ID: "t2", Owner: "u1"}
	c.tasks["t3"] = &Task{ID: "t3", Owner: "u2"}
	c.tasks["t4"] = &Task{ID: "t4", Owner: "u1", ProjectID: "proj_a"}
	c.tasks["t5"] = &Task{ID: "t5"} // saved before users existed: the admin's
	c.projects["proj_a"] = &Project{ID: "proj_a", Name: "A", Owner: "u1", slot: make(chan struct{}, 1)}
	c.projects["proj_b"] = &Project{ID: "proj_b", Name: "B", Owner: "u2", slot: make(chan struct{}, 1)}

	l := listProjects(t, c, "u1")
	if len(l) != 2 || l[0].ID != "inbox" || l[0].Name != "Inbox" || !l[0].Virtual || l[0].Tasks != 2 || l[1].ID != "proj_a" || l[1].Tasks != 1 {
		t.Fatalf("u1 sees %+v", l)
	}
	if l := listProjects(t, c, "u2"); len(l) != 2 || l[0].Tasks != 1 || l[1].ID != "proj_b" {
		t.Fatalf("u2 sees %+v", l)
	}
	if l := listProjects(t, c, adminID); l[0].Tasks != 1 || len(l) != 1 {
		t.Fatalf("admin sees %+v", l)
	}
	// The unfiled tasks are the ones the task list calls the Inbox: empty project id, only the owner's.
	var mine []string
	for _, s := range c.taskSummaries("u1") {
		if s.ProjectID == "" {
			mine = append(mine, s.ID)
		}
	}
	if len(mine) != 2 {
		t.Fatalf("u1 unfiled tasks %v", mine)
	}
}

func TestInboxCannotBeChanged(t *testing.T) {
	c := testController(t)
	// The handlers are wrapped by c.auth in the real router; call them directly.
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/projects/{id}", c.handleUpdateProject)
	mux.HandleFunc("DELETE /api/projects/{id}", c.handleDeleteProject)
	mux.HandleFunc("POST /api/projects/{id}/duplicate", c.handleDuplicateProject)
	for _, tc := range []struct{ method, path, body string }{
		{"POST", "/api/projects/inbox", `{"name":"Mine"}`},
		{"POST", "/api/projects/inbox", `{"pinned":true}`},
		{"DELETE", "/api/projects/inbox", ""},
		{"POST", "/api/projects/inbox/duplicate", ""},
	} {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest(tc.method, tc.path, strings.NewReader(tc.body)))
		if w.Code != 400 || !strings.Contains(w.Body.String(), "Inbox") {
			t.Errorf("%s %s: %d %s", tc.method, tc.path, w.Code, w.Body)
		}
	}
	if len(c.projects) != 0 {
		t.Fatal("a project appeared")
	}
}

// A new task that names the Inbox is stored unfiled (empty project id), the way tasks were before projects.
func TestInboxIsNoProject(t *testing.T) {
	for in, want := range map[string]string{"inbox": "", " inbox ": "", "": "", "proj_x": "proj_x"} {
		if got := normProjectID(in); got != want {
			t.Errorf("normProjectID(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestStartProjectFromTaskFiles(t *testing.T) {
	c := testController(t)
	dir := filepath.Join(c.tasksDir(), "t1")
	tk := &Task{ID: "t1", Owner: "u1", Title: "Dice roller", Status: "done", dir: dir}
	os.MkdirAll(filepath.Join(dir, "repo", "src"), 0o755)
	os.WriteFile(filepath.Join(dir, "repo", "main.py"), []byte("print(1)\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "repo", "src", "a.py"), []byte("a\n"), 0o644)
	c.tasks["t1"] = tk
	c.tasks["t2"] = &Task{ID: "t2", Owner: "u1", Status: "done", dir: filepath.Join(c.tasksDir(), "t2")}
	c.tasks["t3"] = &Task{ID: "t3", Owner: "u1", Status: "running", dir: dir}
	c.tasks["t4"] = &Task{ID: "t4", Owner: "u1", Status: "done", ProjectID: "proj_a", dir: dir}
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/tasks/{id}/project", c.handleTaskStartProject)
	call := func(id, uid string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/api/tasks/"+id+"/project", nil)
		c.withUser(r, &User{ID: uid, Role: roleUser})
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w
	}
	if w := call("t1", "u2"); w.Code != 404 {
		t.Fatalf("another user: %d", w.Code)
	}
	for _, id := range []string{"t2", "t3", "t4"} { // no files, still working, already filed
		if w := call(id, "u1"); w.Code < 400 {
			t.Fatalf("%s: %d %s", id, w.Code, w.Body)
		}
	}
	w := call("t1", "u1")
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var out struct {
		ID, Name string
		Files    int
	}
	json.Unmarshal(w.Body.Bytes(), &out)
	p := c.getProject(out.ID)
	if p == nil || p.Owner != "u1" || p.Name != "Dice roller" || out.Files != 2 {
		t.Fatalf("project %+v out %+v", p, out)
	}
	if b, _ := os.ReadFile(filepath.Join(p.repoDir(), "src", "a.py")); string(b) != "a\n" {
		t.Fatal("file not copied")
	}
	if _, err := os.Stat(filepath.Join(dir, "repo", "main.py")); err != nil || tk.ProjectID != "" {
		t.Fatal("the task was changed")
	}
}
