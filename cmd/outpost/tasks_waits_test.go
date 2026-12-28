package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestStopWhileAFixWaitsForItsPlanner(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL one"}}, []string{""})
	r.c.tasks = map[string]*Task{"t1": r.task}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn = nil
		r.c.mu.Unlock()
		return nil, errf("lost", true, "the node is offline")
	}
	r.c.startTask(r.task, r.c.testAndFix)
	waitUntil(t, "the wait for the planner", func() bool {
		r.task.mu.Lock()
		defer r.task.mu.Unlock()
		return strings.Contains(r.logs(), "Waiting for it to come back")
	})
	req := httptest.NewRequest("POST", "/api/tasks/t1/cancel", nil)
	req.SetPathValue("id", "t1")
	w := httptest.NewRecorder()
	r.c.handleCancelTask(w, req)
	r.task.waitStopped()
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	kinds := ""
	for _, m := range r.task.Messages {
		kinds += m.Kind + ":" + m.Text + " | "
	}
	if r.task.Status != "cancelled" || r.task.Error != "" || strings.Contains(kinds, "error:") {
		t.Errorf("a stopped task was failed: stop answered %d, status %s, error %q, messages %s", w.Code, r.task.Status, r.task.Error, kinds)
	}
}

func TestContextSizeAfterAFailedLoad(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own"}) // own runs with Ctx 8192
	r.c.models["bigger"].Ctx = 65536
	r.fail, r.early = errNodeStayedBusy, true
	r.task(t, "t1", "running")
	for _, tc := range []struct {
		node, task string
		want       int
	}{
		{"n1", "t1", 8192}, // a task's load keeps the settings from before it
		{"n1", "", 8192},   // so does another load on a node on loan: the loan comes back (giveBackLoan)
		{"n2", "", 2048},   // otherwise the settings are the asked model's: the size of the one that runs, from the library
	} {
		if err := r.c.loadForTask(shortCtx(t), tc.node, "bigger", tc.task); err == nil {
			t.Fatal("the load did not fail")
		}
		if got := r.c.nodeCtx(tc.node); got != tc.want || r.c.hbOf(tc.node).LoadedModel != "own" {
			t.Errorf("%s, task %q: %d, want %d, while %s runs", tc.node, tc.task, got, tc.want, r.c.hbOf(tc.node).LoadedModel)
		}
	}
}

func TestAModelDownloadIsNoStall(t *testing.T) {
	tk := &Task{ID: "t9", Status: "running", dir: t.TempDir(), ModelSwaps: []ModelSwap{{Node: "n1", Model: "m", State: "loading"}}}
	t.Cleanup(tk.flush)
	tk.logf("info", "Downloading 40 GB and loading m on n1 for this task.")
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, tasks: map[string]*Task{"t9": tk}}
	n := c.checkStalled(time.Now().Add(16 * time.Minute))
	if n != 0 {
		t.Error("reported as stalled")
	}
	tk.ModelSwaps[0].State = "loaded"
	if n := c.checkStalled(time.Now().Add(16 * time.Minute)); n != 1 {
		t.Error("not reported once the load is over")
	}
}

func TestFullSearchAnswerSaysHowManyMore(t *testing.T) {
	c := &Controller{tasks: map[string]*Task{}}
	for i := range searchMaxHits + 7 {
		id := fmt.Sprint(i)
		c.tasks[id] = &Task{ID: id, Title: "pump", Created: time.Unix(int64(i), 0)}
	}
	hits := c.search(adminID, "pump")
	if len(hits) != searchMaxHits || hits[searchMaxHits-1].More != 7 || hits[0].More != 0 {
		t.Fatalf("%d hits, last says %d more, first %d", len(hits), hits[len(hits)-1].More, hits[0].More)
	}
	for i := range 7 {
		delete(c.tasks, fmt.Sprint(i))
	}
	if hits = c.search(adminID, "pump"); len(hits) != searchMaxHits || hits[searchMaxHits-1].More != 0 {
		t.Fatalf("exactly full: %d hits, %d more", len(hits), hits[len(hits)-1].More)
	}
}

// The Scheduled page shows times by the controller's clock. Each time carries the offset that is right on its own date,
// so that a run after a summer time change is not shown an hour off.
func TestScheduleTimesCarryTheirOwnOffset(t *testing.T) {
	loc, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Skip(err)
	}
	s := &Schedule{Every: "monthly", Day: 2, At: "02:00"}
	now := time.Date(2026, 10, 20, 12, 0, 0, 0, loc)
	next := s.next(now)
	tpl := &Template{ID: "a", Name: "x", Schedule: s, NextRun: &next, Runs: []TplRun{{At: now}}}
	saved, _ := json.Marshal([]*Template{tpl})
	c := &Controller{}
	if err := json.Unmarshal(saved, &c.templates); err != nil { // as after a restart
		t.Fatal(err)
	}
	b, err := c.templateViewsJSON(adminID)
	if err != nil || !strings.Contains(string(b), `"next_run":"2026-11-02T02:00:00-05:00"`) || !strings.Contains(string(b), `"at":"2026-10-20T12:00:00-04:00"`) {
		t.Fatalf("%v %s", err, b)
	}
}
