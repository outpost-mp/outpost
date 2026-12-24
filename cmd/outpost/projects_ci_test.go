package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// ciStub serves a GitHub check-runs and status API. state is "pending", "pass", "fail" or "forbidden".
func ciStub(t *testing.T, state *atomic.Value) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st, _ := state.Load().(string)
		switch {
		case st == "forbidden":
			w.WriteHeader(403)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			switch st {
			case "pending":
				fmt.Fprint(w, `{"check_runs":[{"id":1,"name":"build","status":"in_progress"}]}`)
			case "pass":
				fmt.Fprint(w, `{"check_runs":[{"id":1,"name":"build","status":"completed","conclusion":"success"}]}`)
			case "fail":
				fmt.Fprint(w, `{"check_runs":[{"id":7,"name":"build","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"output":{"title":"build failed"}},{"id":8,"name":"lint","status":"completed","conclusion":"success"}]}`)
			default:
				fmt.Fprint(w, `{"check_runs":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"statuses":[]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/jobs/7/logs"):
			fmt.Fprint(w, "step 3\nundefined: Foo\nexit status 2\n")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
}

func TestCIChecks(t *testing.T) {
	var state atomic.Value
	ciStub(t, &state)
	ctx := context.Background()
	for _, tc := range []struct {
		state string
		check func(ciResult, error) bool
	}{
		{"pending", func(r ciResult, e error) bool { return e == nil && r.Pending && len(r.Failed) == 0 }},
		{"pass", func(r ciResult, e error) bool { return e == nil && !r.Pending && !r.None && len(r.Failed) == 0 }},
		{"none", func(r ciResult, e error) bool { return e == nil && r.None }},
		{"forbidden", func(r ciResult, e error) bool { return e == errCIUnreadable }},
		{"fail", func(r ciResult, e error) bool {
			return e == nil && len(r.Failed) == 1 && r.Failed[0].Name == "build" && strings.Contains(r.Failed[0].Text, "undefined: Foo")
		}},
	} {
		state.Store(tc.state)
		r, err := ciChecks(ctx, "o/r", "tok", "abc")
		if !tc.check(r, err) {
			t.Errorf("%s: got %+v, %v", tc.state, r, err)
		}
	}
}

func TestCIOutputClips(t *testing.T) {
	names, text := ciOutput([]ciFailure{{"a", strings.Repeat("x", 9000)}, {"b", "boom"}})
	if names != "a, b" || !strings.Contains(text, "=== Failing check: b ===") || len(text) > 12100 {
		t.Fatalf("names=%q len=%d", names, len(text))
	}
}

func ciProject(t *testing.T) (*Controller, *Project, *Task) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	enc, err := c.encrypt("tok")
	if err != nil {
		t.Fatal(err)
	}
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitTokenEnc: enc, slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	task := &Task{ID: "t1", dir: t.TempDir(), ProjectID: p.ID, Round: 1, Status: "done"}
	return c, p, task
}

func hasEvent(task *Task, sub string) bool {
	task.mu.Lock()
	defer task.mu.Unlock()
	for _, m := range task.Messages {
		if m.Kind == "event" && strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}

func TestWatchCIPassesAndUnreadable(t *testing.T) {
	ciPoll = 10 * time.Millisecond
	t.Cleanup(func() { ciPoll = 30 * time.Second })
	var state atomic.Value
	ciStub(t, &state)
	c, p, task := ciProject(t)
	state.Store("pending")
	go func() { // the checks pass once the watch has said that it waits: a fixed 60 ms was too short on a slow race run
		for i := 0; i < 1000 && !hasEvent(task, "watching the checks"); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		state.Store("pass")
	}()
	c.watchCI(task, p, "abcdef123456", 1)
	if !hasEvent(task, "watching the checks") || !hasEvent(task, "passed") {
		t.Fatalf("events: %+v", task.Messages)
	}
	task2 := &Task{ID: "t2", dir: t.TempDir(), ProjectID: p.ID, Round: 1, Status: "done"}
	state.Store("forbidden")
	c.watchCI(task2, p, "abcdef123456", 1)
	if !hasEvent(task2, "Not watching") {
		t.Fatalf("events: %+v", task2.Messages)
	}
}

func TestWatchCIStopsWhenTaskMovesOn(t *testing.T) {
	ciPoll = 10 * time.Millisecond
	t.Cleanup(func() { ciPoll = 30 * time.Second })
	var state atomic.Value
	ciStub(t, &state)
	state.Store("pending")
	c, p, task := ciProject(t)
	task.Round = 2 // a follow-up started
	done := make(chan struct{})
	go func() { c.watchCI(task, p, "abc", 1); close(done) }()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the watcher kept running after the round changed")
	}
}

func TestCIFixCap(t *testing.T) {
	c, p, task := ciProject(t)
	task.Plan = nil // ciFixRun stops at once, so no model is needed
	note := func(string, string, ...any) {}
	c.ciFailed(task, p, "abc", 1, "build", "log", note)
	stopTaskAndWait(task) // it still writes into the test's folder, and the next run would replace it unwaited
	c.ciFailed(task, p, "abc", 1, "build", "log", note)
	stopTaskAndWait(task) // it still writes into the test's folder, and the next run would replace it unwaited
	task.mu.Lock()
	n := task.CIFixes
	task.mu.Unlock()
	if n != maxCIFixes {
		t.Fatalf("CIFixes = %d", n)
	}
	var msg string
	c.ciFailed(task, p, "abc", 1, "build", "log", func(_, f string, a ...any) { msg = fmt.Sprintf(f, a...) })
	if !strings.Contains(msg, "stopped") {
		t.Fatalf("third failure should stop: %q", msg)
	}
	// A new round starts the count again.
	c.ciFailed(task, p, "abc", 2, "build", "log", note)
	stopTaskAndWait(task) // it still writes into the test's folder, and the next run would replace it unwaited
	task.mu.Lock()
	n = task.CIFixes
	task.mu.Unlock()
	if n != 1 {
		t.Fatalf("new round count = %d", n)
	}
}
