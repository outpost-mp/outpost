package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Changing the instructions or the planner leaves a notice for the conversation; other edits and no-op saves do not.
func TestProjectEventsOnUpdate(t *testing.T) {
	c := testController(t)
	p := testProjectIn(t, c, "proj_ev", "ev")
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/projects/{id}", c.handleUpdateProject)
	post := func(body string) {
		t.Helper()
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/proj_ev", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("update %s: %d %s", body, w.Code, w.Body)
		}
	}
	post(`{"pinned":true}`)
	post(`{"instructions":"use pytest"}`)
	post(`{"instructions":"use pytest"}`) // unchanged: no second notice
	post(`{"planner":"auto"}`)
	ev := p.projectEventsCopy()
	if len(ev) != 2 || ev[0].Kind != "instructions" || ev[1].Kind != "planner" || ev[1].Text != "Planner changed to Auto" {
		t.Fatalf("events = %+v", ev)
	}
	for i := 0; i < maxProjectEvents+5; i++ {
		c.projectEvent(p, "upload", "Uploaded 1 file")
	}
	if n := len(p.projectEventsCopy()); n != maxProjectEvents {
		t.Fatalf("kept %d notices, want %d", n, maxProjectEvents)
	}
}

// PJ-3: a refused settings request changes nothing on the project, and an
// empty branch name on a git project keeps the branch it has.
func TestRefusedProjectUpdateChangesNothing(t *testing.T) {
	c := testController(t)
	p := testProjectIn(t, c, "proj_rf", "rf")
	p.GitURL, p.GitBranch, p.Instructions = "https://example.local/a/b.git", "outpost", "old rules"
	mux := http.NewServeMux()
	mux.HandleFunc("POST /api/projects/{id}", c.handleUpdateProject)
	post := func(id, body string) int {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/projects/"+id, strings.NewReader(body)))
		return w.Code
	}
	if code := post("proj_rf", `{"git_branch":"my branch","instructions":"new rules","planner":"auto","git_push":true}`); code != 400 {
		t.Fatalf("a bad branch name: %d", code)
	}
	if p.GitBranch != "outpost" || p.Instructions != "old rules" || p.Planner != "" || p.GitPush {
		t.Fatalf("the refused request was applied: branch %q instructions %q planner %q push %v", p.GitBranch, p.Instructions, p.Planner, p.GitPush)
	}
	if code := post("proj_rf", `{"git_branch":"  ","instructions":"new rules"}`); code != 200 || p.GitBranch != "outpost" || p.Instructions != "new rules" {
		t.Fatalf("an empty branch should keep the old one: %d %q %q", code, p.GitBranch, p.Instructions)
	}
	if code := post("proj_rf", `{"git_branch":"feature/x"}`); code != 200 || p.GitBranch != "feature/x" {
		t.Fatalf("a good branch: %d %q", code, p.GitBranch)
	}
	// A folder project cannot push.
	f := testProjectIn(t, c, "proj_fd", "fd")
	if code := post("proj_fd", `{"git_push":true,"instructions":"x"}`); code != 400 || f.GitPush || f.Instructions != "" {
		t.Fatalf("push without a git URL: %d push %v instructions %q", code, f.GitPush, f.Instructions)
	}
}

// A planner that names nothing is refused, and a note saved with a node's id reads as words.
func TestPlannerNames(t *testing.T) {
	c := testController(t)
	c.nodes = map[string]*NodeRec{"nd_a": {ID: "nd_a", Name: "gpu-box"}}
	for p, ok := range map[string]bool{"": true, "auto": true, "auto_api": true, "claude": true, "openrouter": true, "node:nd_a": true,
		"nd_a": false, "node:nd_gone": false, "local": false} {
		if err := c.knownPlanner(p); (err == nil) != ok {
			t.Errorf("%q: %v", p, err)
		}
	}
	got := c.readablePlannerNotes([]ProjectEvent{
		{Kind: "planner", Text: "Planner changed to nd_a"}, {Kind: "planner", Text: "Planner changed to node:nd_a"},
		{Kind: "planner", Text: "Planner changed to node:nd_gone"}, {Kind: "planner", Text: "Planner changed to m on gpu-box"},
		{Kind: "planner", Text: "Planner changed to claude"}, {Kind: "upload", Text: "nd_a"}})
	for i, want := range []string{"the local model on gpu-box", "the local model on gpu-box", "a node that has since been removed", "m on gpu-box", "Claude"} {
		if got[i].Text != "Planner changed to "+want {
			t.Errorf("%q, want %q", got[i].Text, want)
		}
	}
}
