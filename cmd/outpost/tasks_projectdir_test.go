package main

import (
	"os"
	"path/filepath"
	"testing"
)

// A task inside a project keeps its working files in the project's folder, so its own folder has to be
// made at creation: otherwise task.json is never written and the task is gone after a restart.
func TestProjectTaskIsSavedAtCreation(t *testing.T) {
	data := t.TempDir()
	projRepo := filepath.Join(data, "projects", "proj_x", "repo")
	for _, tc := range []struct{ name, repo string }{{"project task", projRepo}, {"plain task", ""}} {
		task := &Task{ID: "task_" + tc.name[:5], Title: tc.name, repo: tc.repo}
		task.dir = filepath.Join(data, "tasks", task.ID)
		if err := task.makeDirs(); err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		task.mu.Lock()
		task.saveLocked()
		task.mu.Unlock()
		if _, err := os.Stat(filepath.Join(task.dir, "task.json")); err != nil {
			t.Fatalf("%s: task.json was not saved: %v", tc.name, err)
		}
		if _, err := os.Stat(task.repoDir()); err != nil {
			t.Fatalf("%s: working files folder missing: %v", tc.name, err)
		}
	}
}

// retireTasksAtCleanup stops every task the test started before its temporary folder is removed. A project task
// saves into that folder from its own goroutine, and a save landing during the removal fails the test with
// "directory not empty". Call it right after the controller is made (after its t.TempDir()).
func retireTasksAtCleanup(t *testing.T, c *Controller) {
	t.Helper()
	t.Cleanup(func() {
		c.mu.Lock()
		var all []*Task
		for _, tk := range c.tasks {
			all = append(all, tk)
		}
		c.mu.Unlock()
		for _, tk := range all {
			tk.retire()
		}
	})
}
