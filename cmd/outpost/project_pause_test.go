package main

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"outpost/internal/llm"
)

func pausedProject(t *testing.T, c *Controller) *Project {
	t.Helper()
	p := &Project{ID: "proj_pause", Name: "P", dir: t.TempDir(), slot: make(chan struct{}, 1)}
	c.mu.Lock()
	c.projects[p.ID] = p
	c.mu.Unlock()
	return p
}

func pauseTask(t *testing.T, c *Controller, id, status string) *Task {
	t.Helper()
	tk := &Task{ID: id, ProjectID: "proj_pause", dir: t.TempDir(), Planner: "node:n1", Status: status, resume: make(chan struct{}, 1)}
	c.mu.Lock()
	c.tasks[id] = tk
	c.mu.Unlock()
	return tk
}

func (t *Task) heldFrom() (bool, string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Status == "interrupted" && t.ProjectPaused, t.PausedFrom
}

// What would start in a paused project waits, and Resume sends it back to the step it was at.
func TestPausedProjectHoldsAStart(t *testing.T) {
	c := testController(t)
	p := pausedProject(t, c)
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	tk := pauseTask(t, c, "t1", "planning")
	ran := make(chan struct{}, 1)
	c.startTask(tk, func(context.Context, *Task) { ran <- struct{}{} })
	if held, from := tk.heldFrom(); !held || from != "planning" || tk.running() {
		t.Fatalf("held %v from %q", held, from)
	}
	select {
	case <-ran:
		t.Fatal("the task ran in a paused project")
	case <-time.After(20 * time.Millisecond):
	}
	// One task's own Resume does not lift the project's pause.
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", "/api/tasks/t1/resume", strings.NewReader("{}"))
	req.SetPathValue("id", tk.ID)
	c.handleResumeTask(rec, req)
	if rec.Code != 409 || !strings.Contains(rec.Body.String(), "project is paused") {
		t.Fatalf("resume: %d %s", rec.Code, rec.Body)
	}
	// A plan that waits for approval goes back to waiting for it.
	other := pauseTask(t, c, "t2", "interrupted")
	other.ProjectPaused, other.PausedFrom = true, "awaiting_approval"
	tk.mu.Lock()
	tk.PausedFrom = "awaiting_approval"
	tk.mu.Unlock()
	if err := c.resumeProject(p); err != nil {
		t.Fatal(err)
	}
	for _, x := range []*Task{tk, other} {
		x.mu.Lock()
		if x.Status != "awaiting_approval" || x.ProjectPaused {
			t.Errorf("%s after Resume: %q, held %v", x.ID, x.Status, x.ProjectPaused)
		}
		x.mu.Unlock()
	}
}

// A run under way goes on to its next step; "Stop it now" ends it at once.
func TestPauseEndsARunOnlyWhenAsked(t *testing.T) {
	c := testController(t)
	p := pausedProject(t, c)
	tk := pauseTask(t, c, "t1", "running")
	tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "running"}}
	stopped := make(chan struct{})
	c.startTask(tk, func(ctx context.Context, _ *Task) { <-ctx.Done(); close(stopped) })
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
		t.Fatal("the step under way was stopped")
	case <-time.After(20 * time.Millisecond):
	}
	if err := c.pauseProject(p, "", true); err != nil {
		t.Fatal(err)
	}
	<-stopped
	if held, from := tk.heldFrom(); !held || from != "running" || tk.Subtasks[0].Status != "pending" {
		t.Fatalf("held %v from %q, subtask %q", held, from, tk.Subtasks[0].Status)
	}
}

// The dispatch loop places nothing in a paused project and holds the task once nothing is under way.
func TestDispatchHoldsAtTheNextStep(t *testing.T) {
	c := testController(t)
	c.settings = defaultSettings()
	p := pausedProject(t, c)
	tk := pauseTask(t, c, "t1", "running")
	tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "s1", Files: []string{"a.txt"}}}}
	tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "pending"}}
	c.startTask(tk, c.executeTask) // no node: it waits for one
	time.Sleep(50 * time.Millisecond)
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { held, _ := tk.heldFrom(); return held && !tk.running() })
}

// A pause for Claude being unavailable is not lifted by the project's Resume, and it asks nothing while the project
// is paused.
func TestProjectPauseAndClaudePause(t *testing.T) {
	defer func(w func(int) time.Duration, s time.Duration) { awayWait, llm.RetryStep = w, s }(awayWait, llm.RetryStep)
	llm.RetryStep = time.Millisecond
	awayWait = func(int) time.Duration { return 10 * time.Millisecond }
	calls, mended := awayStub(t, 529, `{"error":{"type":"overloaded_error","message":"Overloaded"}}`)
	c, tk := awayTask(t, "running")
	p := pausedProject(t, c)
	tk.ProjectID = p.ID
	done := planCall(context.Background(), c, tk)
	waitFor(t, func() bool { return tk.pausedAs("down") })
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	// A try that was let go just before the pause may still be under way, on a busy machine for longer than any sleep:
	time.Sleep(50 * time.Millisecond)
	waitFor(t, func() bool { return tk.pausedAs("down") }) // it has failed and the task waits again
	n := calls.Load()
	mended.Store(true)
	time.Sleep(50 * time.Millisecond)
	if calls.Load() != n || !tk.pausedAs("down") {
		t.Fatalf("asked %d more times while the project was paused", calls.Load()-n)
	}
	if err := c.resumeProject(p); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// A schedule in a paused project skips its time and says why.
func TestScheduleSkipsAPausedProject(t *testing.T) {
	c := testController(t)
	c.settings = defaultSettings()
	p := pausedProject(t, c)
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	due := now.Add(-time.Minute)
	tpl := &Template{ID: "tpl1", Request: createReq{Project: p.ID, Prompt: "x"}, Schedule: &Schedule{Every: "daily", At: due.Format("15:04")}, NextRun: &due}
	c.templates = []*Template{tpl}
	c.runDue(now)
	if len(c.tasks) != 0 || len(tpl.Runs) != 1 || tpl.Runs[0].Kind != "skipped" {
		t.Fatalf("%d tasks, runs %+v", len(c.tasks), tpl.Runs)
	}
}

// Outpost starts no answer of its own in a paused project: the caller says the result without a model.
func TestPausedProjectAsksNoModelOnItsOwn(t *testing.T) {
	c := testController(t)
	p := pausedProject(t, c)
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	ch := &Chat{ID: "chat_pause", ProjectID: p.ID}
	c.chats = map[string]*Chat{ch.ID: ch}
	if c.continueProjectStatus(ch.ID, "Task finished", "done", false, nil) || len(ch.Messages) != 0 {
		t.Fatalf("an answer was started: %+v", ch.Messages)
	}
}

// A message to a held task is a note for it, not a follow-up that drops its plan.
func TestNoteToAHeldTaskKeepsThePlan(t *testing.T) {
	c := testController(t)
	pausedProject(t, c)
	tk := pauseTask(t, c, "t1", "interrupted")
	tk.ProjectPaused, tk.PausedFrom = true, "running"
	now := time.Now()
	tk.Plan, tk.Approved = &Plan{}, &now
	if _, ok := c.takeTaskMessage(tk, "interrupted", "use tabs", nil); !ok || tk.Plan == nil || len(tk.Steering) != 1 || tk.Status != "interrupted" {
		t.Fatalf("ok %v, plan %v, steering %v, status %q", ok, tk.Plan, tk.Steering, tk.Status)
	}
}

// A CI fix that a pause catches before it changed anything goes back to the watch, and its attempt is not counted.
func TestPauseTakesBackACIFixThatChangedNothing(t *testing.T) {
	c := testController(t)
	p := pausedProject(t, c)
	tk := pauseTask(t, c, "t1", "queued")
	tk.Round, tk.CIFixRun, tk.CIFixes = 1, 1, 1
	tk.ciPending = &ciPending{p: p, sha: "abc", round: 1}
	if err := c.pauseProject(p, "", false); err != nil {
		t.Fatal(err)
	}
	if !c.holdForProject(tk) {
		t.Fatal("not held")
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Status != "done" || tk.ProjectPaused || tk.CIFixRun != 0 || tk.CIFixes != 0 {
		t.Fatalf("status %q, held %v, run %d, fixes %d", tk.Status, tk.ProjectPaused, tk.CIFixRun, tk.CIFixes)
	}
}
