package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Fixes from the line-by-line review, batch A (permissions and paid use).

func resumeAs(c *Controller, uid, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+id+"/resume", strings.NewReader(body))
	r.SetPathValue("id", id)
	c.withUser(r, c.currentUser(uid))
	w := httptest.NewRecorder()
	c.handleResumeTask(w, r)
	return w
}

// TK-1: Resume may not move a task to a paid planner without the permission, and a refused
// Resume changes nothing on the task.
func TestResumeNeedsPaidPermission(t *testing.T) {
	c := prefsController(t)
	retireTasksAtCleanup(t, c)
	enc, err := c.encrypt("key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	task := &Task{ID: "t1", Owner: "uA", Status: "done", Planner: "node:n", CapUSD: 1, Created: time.Now()}
	c.tasks["t1"] = task
	state := func() (string, float64) {
		task.mu.Lock()
		defer task.mu.Unlock()
		return task.Planner, task.CapUSD
	}
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 403 {
		t.Fatalf("a person without the paid permission switched to Claude: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "node:n" || cap != 1 {
		t.Fatalf("the refused resume changed the task: %s %v", p, cap)
	}
	// The owner lacks the permission: an admin's request is refused too (the owner's task would spend).
	if w := resumeAs(c, adminID, "t1", `{"planner":"claude"}`); w.Code != 403 {
		t.Fatalf("admin on a non-paid owner's task: %d", w.Code)
	}
	// With the permission, a task that is not paused answers 409 and still keeps its planner and cap.
	c.mu.Lock()
	c.userByIDLocked("uA").Paid = true
	c.mu.Unlock()
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 409 {
		t.Fatalf("resume of a finished task: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "node:n" || cap != 1 {
		t.Fatalf("a 409 resume changed the task: %s %v", p, cap)
	}
	// A paused task takes the change.
	task.mu.Lock()
	task.Status = "paused_cap"
	task.mu.Unlock()
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 200 {
		t.Fatalf("resume of a paused task: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "claude" || cap != 50 {
		t.Fatalf("the allowed resume did not apply: %s %v", p, cap)
	}
}

// TK-1 backstop: no cloud call is made for a task whose owner may not use paid models.
func TestPlannerCallChecksOwnersPermission(t *testing.T) {
	c := prefsController(t)
	retireTasksAtCleanup(t, c)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "stub", 500)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	enc, err := c.encrypt("key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	task := &Task{ID: "t1", Owner: "uA", Status: "planning", Planner: "claude", ClaudeModel: "claude-sonnet-5-5", CapUSD: 5, Created: time.Now()}
	c.tasks["t1"] = task
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = c.plannerCall(ctx, task, llmRequest{MaxTokens: 100})
	if err == nil || !strings.Contains(err.Error(), "permission") || hits.Load() != 0 {
		t.Fatalf("err = %v, cloud calls = %d; want a permission error and no call", err, hits.Load())
	}
}

// TK-2: "Edit plan and run" approves the plan, so a held plan needs the same right as Approve.
func TestEditPlanAndRunKeepsTheHold(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{}
	retireTasksAtCleanup(t, c)
	c.apiTokens = []apiToken{{ID: "old", Hash: hashAPIToken("old"), Scope: ""}}
	plan := &Plan{Title: "Plan", Subtasks: []PlanSubtask{{ID: "s1", Title: "One", Instructions: "Write a.txt", Files: []string{"a.txt"}}}}
	task := &Task{ID: "t1", Status: "awaiting_approval", HoldReason: "read a web page", Planner: "node:n", Plan: plan, Created: time.Now()}
	c.tasks["t1"] = task
	body := `{"run":true,"plan":{"title":"Changed","subtasks":[{"id":"s1","title":"One","instructions":"Write a.txt","files":["a.txt"]}]}}`
	r := httptest.NewRequest("POST", "/api/tasks/t1/plan/edit", strings.NewReader(body))
	r.SetPathValue("id", "t1")
	r.Header.Set("Authorization", "Bearer old")
	w := httptest.NewRecorder()
	c.handleEditPlan(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "held for a click") {
		t.Fatalf("a plain token ran a held plan through Edit plan: %d %s", w.Code, w.Body)
	}
	task.mu.Lock()
	st, ap, title := task.Status, task.Approved, task.Plan.Title
	task.mu.Unlock()
	if st != "awaiting_approval" || ap != nil || title != "Plan" {
		t.Fatalf("the refused request changed the task: %s %v %q", st, ap, title)
	}
}
