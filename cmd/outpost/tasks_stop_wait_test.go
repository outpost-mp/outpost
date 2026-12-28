package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// stopAndTryAgain runs s1 on a node that answers its first call only when hold is closed (a call that does not end
// with Stop), stops the task in the middle of it and starts it again, as Stop and Try again do. seen gets what a.py
// had in it at each later call.
func stopAndTryAgain(t *testing.T, hold chan struct{}) (r *workRig, seen func() []string) {
	t.Helper()
	r = newWorkRig(t, map[string]string{"n1": "m", "n2": "m"}, sub("s1", []string{"a.py"}))
	asked := make(chan struct{})
	calls := 0
	var had []string
	r.answer = func(string, string) (*InferenceOutput, error) {
		r.mu.Lock()
		calls++
		first := calls == 1
		if !first {
			had = append(had, r.file("a.py"))
		}
		r.mu.Unlock()
		text := "new\n"
		if first {
			close(asked)
			<-hold
			text = "old\n"
		}
		return &InferenceOutput{Text: blocksFor([]string{"a.py"}, text), FinishReason: "stop"}, nil
	}
	r.c.startTask(r.task, r.c.executeTask)
	<-asked
	r.task.mu.Lock()
	r.task.cancel()
	r.task.mu.Unlock()
	r.task.setStatus("cancelled")
	r.task.setStatus("running")
	r.c.startTask(r.task, r.c.executeTask)
	return r, func() []string {
		r.mu.Lock()
		defer r.mu.Unlock()
		return slices.Clone(had)
	}
}

// A run that was stopped may still have a subtask whose call has not ended. A run started in that moment waits for
// it, and what the old call brings is not written.
func TestANewRunWaitsForTheSubtasksOfTheStoppedOne(t *testing.T) {
	hold := make(chan struct{})
	r, seen := stopAndTryAgain(t, hold)
	time.Sleep(300 * time.Millisecond)
	if got := seen(); len(got) != 0 {
		t.Errorf("the new run began s1 while the old one still worked on it: %q", got)
	}
	close(hold)
	r.task.waitStopped()
	if got := seen(); len(got) != 1 || !strings.HasPrefix(got[0], "(") {
		t.Errorf("the new run's calls found a.py with %q, want one call and no file yet", got)
	}
	if got := r.states(); got != "done s1=done" || r.file("a.py") != "new\n" {
		t.Errorf("%s, a.py %q\n%s", got, r.file("a.py"), r.logs())
	}
}

// A subtask that never ends does not hold up Stop, or the next run, for good.
func TestAStuckSubtaskHoldsTheNextRunOnlySoLong(t *testing.T) {
	was, wasWork := subtaskStopWait, workStopWait
	subtaskStopWait, workStopWait = 100*time.Millisecond, 200*time.Millisecond
	hold := make(chan struct{})
	r, _ := stopAndTryAgain(t, hold)
	r.task.waitStopped()
	if got := r.states(); got != "done s1=done" || r.file("a.py") != "new\n" {
		t.Errorf("%s, a.py %q\n%s", got, r.file("a.py"), r.logs())
	}
	close(hold)
	waitUntil(t, "the stuck subtask to give its node back", func() bool { return !r.c.isReserved("n1") && !r.c.isReserved("n2") })
	if got := r.states(); got != "done s1=done" || r.file("a.py") != "new\n" {
		t.Errorf("after the late answer: %s, a.py %q", got, r.file("a.py"))
	}
	subtaskStopWait, workStopWait = was, wasWork
}

// An answer that comes after Stop is not written, and the subtask is not marked as done.
func TestAnAnswerAfterStopIsNotWritten(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "m"}, sub("s1", []string{"a.py"}))
	ctx, stop := context.WithCancel(context.Background())
	r.answer = func(string, string) (*InferenceOutput, error) { stop(); return nil, nil }
	if err := r.c.runSubtask(ctx, r.task, r.task.Plan.Subtasks[0], "n1"); !errors.Is(err, errCancelled) || r.file("a.py") != r.file("no such file") || r.states() != "running s1=pending" {
		t.Errorf("%v, %s, a.py %q", err, r.states(), r.file("a.py"))
	}
}
