package main

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// Planning again with a paid planner needs the permission twice: of the person who asks and of the task's owner. A node
// needs neither.
func TestWhoMayPlanAgainWithAPaidPlanner(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(400) }))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	for _, x := range []struct {
		who, owner, planner string
		code                int
	}{
		{"uFree", "uPaid", "claude", 403},
		{"uPaid", "uFree", "claude", 403},
		{adminID, "uFree", "claude", 403},
		{"uPaid", adminID, "claude", 200},
		{"uPaid", "uPaid", "claude", 200},
		{"uFree", "uFree", "node:n1", 200},
	} {
		r := lifeRig(t, "awaiting_approval")
		withClaudeKey(t, r.c)
		r.c.users = []*User{{ID: adminID, Role: roleAdmin}, {ID: "uPaid", Role: roleUser, Paid: true}, {ID: "uFree", Role: roleUser}}
		r.task.Owner = x.owner
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"planner":"`+x.planner+`"}`))
		req.SetPathValue("id", "t1")
		for _, u := range r.c.users {
			if u.ID == x.who {
				r.c.withUser(req, u)
			}
		}
		w := httptest.NewRecorder()
		r.c.handleReplanTask(w, req)
		r.task.mu.Lock()
		if took := r.task.Planner == x.planner && r.task.Status != "awaiting_approval"; w.Code != x.code || took != (x.code == 200) {
			t.Errorf("%s for a task of %s with %s: %d %s", x.who, x.owner, x.planner, w.Code, w.Body)
		}
		r.task.mu.Unlock()
	}
}

// What the next planner is told, and with which model.
func TestWhatPlanningAgainTellsThePlanner(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) { w.WriteHeader(400) }))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	for _, x := range []struct{ body, feedback, model, log string }{
		{`{"feedback":" smaller\nplease "}`, "smaller\nplease", "claude-before", "Revising the plan: "},
		{`{"feedback":"smaller","planner":"claude","claude_model":"claude-opus-5-6"}`, "smaller", "claude-opus-5-6", "Revising the plan: smaller"},
		{`{"planner":"node:n1"}`, "Make this plan again from the start.", "claude-before", "Making the plan again with another planner."},
	} {
		r := lifeRig(t, "failed")
		withClaudeKey(t, r.c)
		r.task.ClaudeModel = "claude-before"
		if w := post(r.c, r.c.handleReplanTask, "t1", x.body); w.Code != 200 {
			t.Fatalf("%s: %d %s", x.body, w.Code, w.Body)
		}
		r.task.mu.Lock()
		said := false
		for _, m := range r.task.Messages {
			said = said || m.Role == "user" && m.Text == x.feedback
		}
		if !said || r.task.ClaudeModel != x.model || !strings.Contains(r.logs(), x.log) {
			t.Errorf("%s: in the conversation %v, model %s, log %s", x.body, said, r.task.ClaudeModel, r.logs())
		}
		r.task.mu.Unlock()
	}
	// The plan on the person's screen is still the newest one.
	r := lifeRig(t, "awaiting_approval")
	r.task.Messages = []TaskMessage{{ID: "old", Kind: "plan", Superseded: true}, {ID: "new", Kind: "plan"}}
	if w := post(r.c, r.c.handleReplanTask, "t1", `{"feedback":"x","seen":"old"}`); w.Code != 409 || r.task.statusNow() != "awaiting_approval" {
		t.Errorf("an older plan: %d %s", w.Code, w.Body)
	}
	if w := post(r.c, r.c.handleReplanTask, "t1", `{"feedback":"x","seen":"new"}`); w.Code != 200 {
		t.Errorf("the newest plan: %d %s", w.Code, w.Body)
	}
}
