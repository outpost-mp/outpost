package main

// Stuck task detector: a running task that has shown no sign of life for
// taskStallAfter (no event in its log, no model output or prompt progress) is
// marked once with a warning in its log and a "stalled" notification. It is not
// stopped: a slow node reading a long prompt can be silent for a while, so the
// owner decides (Stop, or Redo on the subtask). The mark clears by itself when
// the task shows life again.
//
// A test run that is under way and still within its time limit is not a stall:
// the task is silent while the tests run, and the project may allow far more
// than taskStallAfter for them (Task.testLimit). testUnderWay marks such a run;
// once every marked run is past its limit the normal rule applies again.

import (
	"fmt"
	"slices"
	"time"
)

const (
	taskStallAfter = 15 * time.Minute
	taskStallTick  = time.Minute
	testStallGrace = time.Minute // a run stopped at its limit needs a moment to end and report
)

// testWaits are the test runs under way, each with the time it is allowed to
// take, and when the last one ended. Guarded by Task.mu, memory only.
type testWaits struct {
	until map[int]time.Time
	seq   int
	ended time.Time
}

// runningLocked says whether a run is still within its limit. t.mu must be held.
func (w *testWaits) runningLocked(now time.Time) bool {
	for _, until := range w.until {
		if until.After(now) {
			return true
		}
	}
	return false
}

// testUnderWay says that a test run of this task is under way and may take
// limit without being taken for a stall. The returned func ends it; several may
// run at once (parallel subtasks). The end of a run counts as a sign of life,
// so that the model call after a long silent run is not taken for a stall.
func (t *Task) testUnderWay(limit time.Duration) (done func()) {
	t.mu.Lock()
	t.quietRuns.seq++
	id := t.quietRuns.seq
	if t.quietRuns.until == nil {
		t.quietRuns.until = map[int]time.Time{}
	}
	t.quietRuns.until[id] = time.Now().Add(limit + testStallGrace)
	t.mu.Unlock()
	return func() {
		t.mu.Lock()
		delete(t.quietRuns.until, id)
		t.quietRuns.ended = time.Now()
		t.mu.Unlock()
	}
}

// activeStatus says whether a task is working (not waiting on the owner).
func activeStatus(s string) bool {
	switch s {
	case "planning", "running", "testing", "building", "fixing":
		return true
	}
	return false
}

// workingLocked is activeStatus without the time a task waits for its project before its attached files go in
// (placeStart): nothing of it runs then, and the task ahead may wait for a person for days. t.mu must be held.
func (t *Task) workingLocked() bool {
	return activeStatus(t.Status) && t.projectWaits == 0
}

// lastSign is the newest sign of life: the last log event, or output from a
// live model call.
func lastSign(t *Task, now time.Time) time.Time {
	var last time.Time
	for i := len(t.Events) - 1; i >= 0; i-- {
		// Our own warning is not a sign of life. Matched by time and level: on Windows the clock is coarse
		// enough that a real event can carry the very same time.
		if !t.stallNote.IsZero() && t.Events[i].Time.Equal(t.stallNote) && t.Events[i].Level == "warn" {
			continue
		}
		last = t.Events[i].Time
		break
	}
	if last.IsZero() {
		last = t.Created
	}
	if t.quietRuns.ended.After(last) {
		last = t.quietRuns.ended // a test run just ended
	}
	if idle := taskLive.idleFor(t.ID); idle > 0 {
		if out := now.Add(-idle); out.After(last) {
			last = out
		}
	} else if taskLive.hasCalls(t.ID) {
		last = now // a call just started
	}
	return last
}

// stalledText is what the owner is told when a task shows no sign of life.
func stalledText(quiet time.Duration) string {
	return fmt.Sprintf("No progress for %d minutes.", int(quiet/time.Minute))
}

// loadingModelsLocked says whether a model is being downloaded or loaded for the task: that takes long without a sign,
// and prepareTaskModels has its own limit for it. t.mu must be held.
func (t *Task) loadingModelsLocked() bool {
	return slices.ContainsFunc(t.ModelSwaps, func(s ModelSwap) bool { return s.State == "loading" })
}

// checkStalled marks and reports stalled tasks; returns how many it marked.
func (c *Controller) checkStalled(now time.Time) int {
	c.mu.Lock()
	list := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		list = append(list, t)
	}
	c.mu.Unlock()
	marked := 0
	for _, t := range list {
		t.mu.Lock()
		if !t.workingLocked() || len(t.asks) > 0 || t.loadingModelsLocked() || t.quietRuns.runningLocked(now) { // an agent that asked something waits for the person; so does a test run within its limit
			t.Stalled = false
			t.mu.Unlock()
			continue
		}
		quiet := now.Sub(lastSign(t, now))
		was := t.Stalled
		t.Stalled = quiet >= taskStallAfter
		mark := t.Stalled && !was
		t.mu.Unlock()
		if mark {
			marked++
			note := time.Now()
			t.mu.Lock()
			t.stallNote = note
			t.Events = append(t.Events, TaskEvent{Time: note, Level: "warn", Text: fmt.Sprintf("No progress for %d minutes. A node may be hung or very slow; Stop the task, or Redo the subtask on another node.", int(quiet/time.Minute))})
			t.saveSoonLocked()
			t.mu.Unlock()
			c.notifyTask(t, "stalled", stalledText(quiet))
		}
	}
	return marked
}

func (c *Controller) stallLoop() {
	for {
		time.Sleep(taskStallTick)
		c.checkStalled(time.Now())
	}
}
