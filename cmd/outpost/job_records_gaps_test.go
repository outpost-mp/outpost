package main

import (
	"fmt"
	"testing"
	"time"
)

// The list of kept jobs never drops one that still runs, whichever came first, and keeps exactly the limit.
func TestRunningJobsStayOnTheList(t *testing.T) {
	c := fuzzNodeController(t)
	c.jobs = map[string]*JobRec{}
	c.mu.Lock()
	defer c.mu.Unlock()
	for i := range 3 {
		c.addJobLocked(&JobRec{ID: fmt.Sprint("run", i), Status: []string{"dispatched", "running", "running"}[i]})
	}
	for i := range maxJobsKept {
		c.addJobLocked(&JobRec{ID: fmt.Sprint("done", i), Status: "succeeded"})
	}
	if len(c.jobs) != maxJobsKept || len(c.jobOrder) != maxJobsKept {
		t.Errorf("%d jobs and %d in the list, want %d", len(c.jobs), len(c.jobOrder), maxJobsKept)
	}
	for i := range 3 {
		if c.jobs[fmt.Sprint("run", i)] == nil || c.jobs[fmt.Sprint("done", i)] != nil {
			t.Errorf("job %d: running kept %v, oldest ended kept %v", i, c.jobs[fmt.Sprint("run", i)] != nil, c.jobs[fmt.Sprint("done", i)] != nil)
		}
	}
}

// A job no node reports on is given up at its time, and only then; one that has ended is left as it is.
func TestOverdueJobs(t *testing.T) {
	c := fuzzNodeController(t)
	c.liveLocked("n").conn = &nodeConn{}
	now := monoNow()
	c.jobs = map[string]*JobRec{
		"late":   {ID: "late", NodeID: "n", Status: "running", due: now - 1},
		"away":   {ID: "away", NodeID: "other", Status: "running", due: now - 1},
		"early":  {ID: "early", NodeID: "n", Status: "running", due: now + int64(time.Hour)},
		"undue":  {ID: "undue", NodeID: "n", Status: "running"},
		"ended":  {ID: "ended", NodeID: "n", Status: "succeeded", due: now - 1},
		"queued": {ID: "queued", NodeID: "n", Status: "dispatched", due: now - 1},
	}
	c.mu.Lock()
	tell := c.sweepOverdueJobsLocked()
	c.mu.Unlock()
	for id, want := range map[string]string{"late": "lost", "away": "lost", "early": "running", "undue": "running", "ended": "succeeded", "queued": "lost"} {
		if got := c.jobs[id].Status; got != want {
			t.Errorf("%s: %s, want %s", id, got, want)
		}
	}
	if len(tell) != 2 {
		t.Errorf("%d nodes are told to stop, want 2: the one that is away cannot be", len(tell))
	}
}

// A deleted item is remembered for a while, so that a job sent for it a moment later leaves no record either; the
// list of those ids cannot grow without end, and lets the old ones go first.
func TestDeletedItemsAreRemembered(t *testing.T) {
	c := fuzzNodeController(t)
	end := time.Now()
	c.jobs = map[string]*JobRec{}
	for _, j := range []*JobRec{{ID: "1", item: "gone", Ended: &end}, {ID: "2", item: "gone"}, {ID: "3", item: "other", Ended: &end}, {ID: "4", Ended: &end}} {
		c.jobs[j.ID] = j
		c.jobOrder = append(c.jobOrder, j.ID)
	}
	c.forgetJobs("") // work without an item is nobody's to delete
	if len(c.jobs) != 4 {
		t.Fatalf("%d jobs left", len(c.jobs))
	}
	c.forgetJobs("gone")
	if c.jobs["1"] != nil || c.jobs["2"] == nil || !c.jobs["2"].dropped || c.jobs["3"] == nil || c.jobs["3"].dropped || c.jobs["4"] == nil || len(c.jobOrder) != 3 {
		t.Errorf("after the delete: %v, order %v", c.jobs, c.jobOrder)
	}
	for i := range forgottenMax {
		c.forgotten[fmt.Sprint("x", i)] = time.Now()
	}
	c.forgetJobs("one too many")
	if _, ok := c.forgotten["one too many"]; ok || len(c.forgotten) > forgottenMax+1 {
		t.Errorf("the list grew to %d", len(c.forgotten))
	}
	for i := range 10 {
		c.forgotten[fmt.Sprint("x", i)] = time.Now().Add(-forgottenFor - time.Minute)
	}
	c.forgetJobs("room again")
	if _, ok := c.forgotten["room again"]; !ok {
		t.Error("no room was made by the old ones")
	}
	if _, ok := c.forgotten["x20"]; !ok {
		t.Error("a new one was let go")
	}
}
