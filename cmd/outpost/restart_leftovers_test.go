package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// What a restart must not leave marked as under way (docs/roadmap/restart-leftovers.md).

func TestLoadChatsStopsCutOffResearch(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	os.MkdirAll(c.chatsDir(), 0o755)
	ch := &Chat{ID: "chat_r", Owner: adminID, Created: time.Now(), dir: c.chatsDir(), Messages: []ChatMsg{
		{ID: "m1", Role: "user", Text: "look into it"},
		{ID: "m2", Role: "assistant", Research: &ResearchRun{Stage: "lanes", Lanes: []ResearchLane{{Q: "a", Status: "done"}, {Q: "b", Status: "working"}, {Q: "c", Status: "waiting"}}}},
		{ID: "m3", Role: "assistant", Research: &ResearchRun{Stage: "done", Lanes: []ResearchLane{{Q: "a", Status: "done"}}}},
	}}
	ch.saveLocked()
	c.loadChats()
	got := c.chats["chat_r"]
	if got == nil || len(got.Messages) != 3 {
		t.Fatalf("chat: %+v", got)
	}
	cut, whole := got.Messages[1], got.Messages[2]
	if cut.Research.Stage != "stopped" || cut.Research.Lanes[0].Status != "done" || cut.Research.Lanes[1].Status != "stopped" || cut.Research.Lanes[2].Status != "stopped" || cut.Error == "" {
		t.Fatalf("research that was cut off still shows as working: %+v, error %q", cut.Research, cut.Error)
	}
	if whole.Research.Stage != "done" || whole.Error != "" {
		t.Fatalf("finished research was touched: %+v", whole.Research)
	}
}

func TestStoppedTaskKeepsNoSubtaskUnderWay(t *testing.T) {
	subs := func() []*SubtaskState {
		return []*SubtaskState{{ID: "a", Status: "running"}, {ID: "b", Status: "written"}, {ID: "c", Status: "reviewing"}, {ID: "d", Status: "failed"}, {ID: "e", Status: "done"}}
	}
	want := map[string]string{"a": "pending", "b": "done", "c": "done", "d": "failed", "e": "done"}
	check := func(what string, tk *Task) {
		t.Helper()
		tk.mu.Lock()
		defer tk.mu.Unlock()
		for _, s := range tk.Subtasks {
			if s.Status != want[s.ID] {
				t.Errorf("%s: subtask %s is %q, want %q", what, s.ID, s.Status, want[s.ID])
			}
		}
	}
	// Saved as stopped with subtasks under way, then a restart.
	c := &Controller{dataDir: t.TempDir()}
	for _, status := range []string{"cancelled", "failed"} {
		dir := filepath.Join(c.tasksDir(), status)
		os.MkdirAll(dir, 0o755)
		tk := &Task{ID: status, Planner: "claude", Status: status, dir: dir, Subtasks: subs(),
			ModelSwaps: []ModelSwap{{Node: "n1", Model: "m", State: "loading"}}}
		tk.saveLocked()
	}
	c.loadTasks()
	check("after a restart, cancelled", c.tasks["cancelled"])
	check("after a restart, failed", c.tasks["failed"])
	// A run that ends with the task stopped settles them without a restart.
	c2 := chatController(t)
	c2.tasks = map[string]*Task{}
	tk := &Task{ID: "t1", dir: t.TempDir(), Subtasks: subs()}
	c2.startTask(tk, func(_ context.Context, tk *Task) { tk.setStatus("cancelled") })
	tk.mu.Lock()
	done := tk.done
	tk.mu.Unlock()
	<-done
	check("after Stop", tk)
	// A task that is only waiting (not ended) keeps its rows: its run is not over.
	tk2 := &Task{ID: "t2", dir: t.TempDir(), Subtasks: subs()}
	c2.startTask(tk2, func(_ context.Context, tk *Task) { tk.setStatus("awaiting_answers") })
	tk2.mu.Lock()
	done = tk2.done
	tk2.mu.Unlock()
	<-done
	if tk2.Subtasks[0].Status != "running" {
		t.Fatal("a task that is not over had its subtasks settled")
	}
}

func TestInterruptedTaskDropsALoadThatWasUnderWay(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	dir := filepath.Join(c.tasksDir(), "t")
	os.MkdirAll(dir, 0o755)
	tk := &Task{ID: "t", Planner: "claude", Status: "running", dir: dir, AutoModels: true,
		ModelSwaps: []ModelSwap{{Node: "n1", Model: "m", State: "loading"}, {Node: "n2", Model: "m", State: "loaded"}}}
	tk.saveLocked()
	c.loadTasks()
	got := c.tasks["t"].ModelSwaps
	if got[0].State != "failed" || got[0].Error == "" || got[1].State != "loaded" {
		t.Fatalf("swaps after a restart: %+v", got)
	}
}

// A task that had ended while its model was still on a node: after the restart the model is put
// back once the node has reported, not marked "changed by hand" because the node is not back yet.
func TestRestartPutsBackTheModelsOfEndedTasks(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n1": {ID: "n1"}}, tasks: map[string]*Task{}}
	tk := &Task{ID: "t", Status: "cancelled", AutoModels: true, dir: t.TempDir(),
		ModelSwaps: []ModelSwap{{Node: "n1", Model: "task-model", Prev: "old", State: "loaded"}}}
	over := &Task{ID: "o", Status: "done", AutoModels: true, dir: t.TempDir(), SwapsOver: true,
		ModelSwaps: []ModelSwap{{Node: "n1", Model: "x", State: "restored"}}}
	c.tasks["t"], c.tasks["o"] = tk, over
	done := make(chan struct{})
	go func() { c.restoreSwapsAfterRestart(10*time.Second, 5*time.Millisecond); close(done) }()
	time.Sleep(60 * time.Millisecond)
	tk.mu.Lock()
	early := tk.ModelSwaps[0].State
	tk.mu.Unlock()
	if early != "loaded" {
		t.Fatalf("decided before the node reported: %q", early)
	}
	// The node comes back with another model: somebody changed it, so it is left, and the task's card ends.
	c.mu.Lock()
	c.liveLocked("n1").hb = &Heartbeat{LoadedModel: "picked-by-hand"}
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the node reported and nothing happened")
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.ModelSwaps[0].State != "kept" || !tk.SwapsOver {
		t.Fatalf("swap %+v, over %v", tk.ModelSwaps[0], tk.SwapsOver)
	}
}

func TestStaleGitLocksAreRemovedAtStart(t *testing.T) {
	repo := t.TempDir()
	if n := dropGitLocks(repo); n != 0 {
		t.Fatalf("a folder that is no repository: %d", n)
	}
	git := filepath.Join(repo, ".git")
	os.MkdirAll(filepath.Join(git, "refs", "heads", "feature"), 0o755)
	keep := []string{filepath.Join(git, "index"), filepath.Join(git, "HEAD"), filepath.Join(git, "refs", "heads", "main"), filepath.Join(repo, "index.lock"), filepath.Join(repo, "yarn.lock")}
	locks := []string{filepath.Join(git, "index.lock"), filepath.Join(git, "HEAD.lock"), filepath.Join(git, "refs", "heads", "main.lock"), filepath.Join(git, "refs", "heads", "feature", "x.lock")}
	for _, f := range append(keep, locks...) {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if n := dropGitLocks(repo); n != len(locks) {
		t.Fatalf("removed %d, want %d", n, len(locks))
	}
	for _, f := range keep {
		if _, err := os.Stat(f); err != nil {
			t.Errorf("%s is gone", f)
		}
	}
	for _, f := range locks {
		if _, err := os.Stat(f); err == nil {
			t.Errorf("%s is still there", f)
		}
	}
}
