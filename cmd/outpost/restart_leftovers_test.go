package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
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
		tk := &Task{ID: status, Planner: "claude", Status: status, dir: dir, Subtasks: subs()}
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
	// Also when the run ended with an internal error (crash.go): the task is failed, no row keeps its spinner.
	stubCrashExit(t)
	tk3 := &Task{ID: "t3", dir: t.TempDir(), Subtasks: subs()}
	c2.startTask(tk3, func(context.Context, *Task) { panic("boom") })
	tk3.mu.Lock()
	done = tk3.done
	tk3.mu.Unlock()
	<-done
	check("after an internal error", tk3)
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
	// A controller that took the place of a running one leaves them: the old one's git may still hold them.
	t.Setenv(replacedRunningEnv, "1")
	if n := dropGitLocks(repo); n != 0 {
		t.Fatalf("removed %d lock(s) after an update in place", n)
	}
	t.Setenv(replacedRunningEnv, "")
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

// On Windows a new process takes the place of the old one too, by one of two ways, and both must say so. Read from the
// source, because this file only builds there.
func TestAWindowsRestartIsMarkedAsAReplacement(t *testing.T) {
	b, err := os.ReadFile("relaunch_windows.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"case \"relaunch\":\n\t\t\t\t_ = os.Setenv(replacedRunningEnv, \"1\")", // the launcher, for the child it starts next
		"cmd.Env = append(os.Environ(), replacedRunningEnv+\"=1\")",            // a controller without a launcher
	} {
		if !strings.Contains(string(b), want) {
			t.Errorf("relaunch_windows.go no longer has %q", want)
		}
	}
}

// A rename cut off between writing the new file and removing the old one is finished by the next run, and Undo still
// brings the old file back. A new path that somebody else's file is at stays refused, also when it was the same text.
func TestARenameThatWasCutOffIsFinished(t *testing.T) {
	at := time.Now()
	plan := &Plan{Rename: []PlanRename{{From: "a.txt", To: "sub/b.txt"}}}
	rig := func() (*Task, string) {
		tk := &Task{ID: "t", Round: 1, dir: t.TempDir(), Approved: &at, Plan: plan}
		t.Cleanup(tk.flush)
		writeAt(t, filepath.Join(tk.repoDir(), "a.txt"), "text")
		return tk, tk.repoDir()
	}
	tk, repo := rig()
	if err := tk.writeFile("sub/b.txt", "text"); err != nil { // and here the controller ended
		t.Fatal(err)
	}
	if err := (&Controller{}).applyFileOps(tk, plan); err != nil || there(filepath.Join(repo, "a.txt")) || textAt(filepath.Join(repo, "sub/b.txt")) != "text" {
		t.Fatalf("%v, a.txt still there: %v", err, there(filepath.Join(repo, "a.txt")))
	}
	if _, err := tk.rewindTo(0); err != nil || textAt(filepath.Join(repo, "a.txt")) != "text" || there(filepath.Join(repo, "sub/b.txt")) {
		t.Errorf("undone: %v, a.txt %q", err, textAt(filepath.Join(repo, "a.txt")))
	}
	for _, own := range []bool{false, true} { // a file that was there before the round; one this round added, changed since
		tk, repo = rig()
		text := "text"
		if own {
			if err := tk.writeFile("sub/b.txt", "text"); err != nil {
				t.Fatal(err)
			}
			text = "changed"
		}
		writeAt(t, filepath.Join(repo, "sub/b.txt"), text)
		if err := (&Controller{}).applyFileOps(tk, plan); err == nil || !strings.Contains(err.Error(), "already exists") || !there(filepath.Join(repo, "a.txt")) || textAt(filepath.Join(repo, "sub/b.txt")) != text {
			t.Errorf("own %v: %v", own, err)
		}
	}
}
