package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// waitPosted waits for a status post in the chat with a line holding every one of the words.
func waitPosted(t *testing.T, ch *Chat, words ...string) StatusItem {
	t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		ch.mu.Lock()
		for _, m := range ch.Messages {
			if m.Status == nil {
				continue
			}
			for _, si := range m.Status.Items {
				ok := true
				for _, w := range words {
					ok = ok && strings.Contains(si.Line, w)
				}
				if ok {
					ch.mu.Unlock()
					return si
				}
			}
		}
		ch.mu.Unlock()
	}
	t.Fatalf("nothing posted with %q", words)
	return StatusItem{}
}

// A task that stops at a cap or for a restart says so in the project chat, in a thread or not, without a model call.
func TestPausedTaskIsToldInTheProjectChat(t *testing.T) {
	c, p, main, ths, specs := projectWithThreads(t, "Build the parser")
	add := func(id, chat string) *Task {
		tk := &Task{ID: id, Title: id, ProjectID: p.ID, ChatID: chat, Owner: p.Owner, Status: "paused_cap", CapUSD: 2, dir: t.TempDir()}
		c.mu.Lock()
		c.tasks[id] = tk
		c.mu.Unlock()
		return tk
	}
	// The thread's own report is in the chat first, so that it does not share the batch.
	waitFor(t, func() bool {
		main.mu.Lock()
		defer main.mu.Unlock()
		return len(main.Unreported) == 0 && main.Busy == ""
	})
	calls := len(*specs)

	c.sayCapPause(add("in_thread", ths[0].ID), 0.12, "", 1.92, 2)
	if si := waitPosted(t, main, "would pass the $2.00 cap (spent $1.92)"); si.Kind != "thread" || si.State != "needs" {
		t.Fatalf("thread item: %+v", si)
	}
	c.sayCapPause(add("on_its_own", ""), 0.12, "", 2.5, 3)
	if si := waitPosted(t, main, "would pass the $3.00 cap"); si.Kind != "task" || si.ID != "on_its_own" {
		t.Fatalf("task item: %+v", si)
	}
	if len(*specs) != calls {
		t.Fatalf("a model was asked: %d calls, had %d", len(*specs), calls)
	}

	// After a restart, a task that waits for Resume is told too. loadTasks does that.
	tk := add("restarted", "")
	tk.mu.Lock()
	tk.Status, tk.dir = "running", filepath.Join(c.tasksDir(), tk.ID)
	c.settings.AutoResumeOff = true
	if err := os.MkdirAll(tk.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	tk.saveLocked()
	tk.mu.Unlock()
	c.loadTasks()
	c.tellStopped()
	waitPosted(t, main, "Click Resume")
}
