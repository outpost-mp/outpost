package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Deleting a task that is still running must not let its goroutine save into the removed
// folder (a failed save counts toward the "cannot save" banner, and a save could recreate the
// folder).
func TestDeleteRunningTaskDoesNotSaveAfterRemoval(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	tk := &Task{ID: "task_del", Status: "running", dir: filepath.Join(c.tasksDir(), "task_del")}
	if err := os.MkdirAll(tk.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	c.tasks[tk.ID] = tk
	started := make(chan struct{})
	c.startTask(tk, func(ctx context.Context, t *Task) {
		close(started)
		<-ctx.Done()
		time.Sleep(100 * time.Millisecond) // still working when the delete has begun
		t.mu.Lock()
		t.saveLocked()
		t.mu.Unlock()
	})
	<-started
	r := httptest.NewRequest("DELETE", "/api/tasks/task_del", nil)
	r.SetPathValue("id", tk.ID)
	w := httptest.NewRecorder()
	c.handleDeleteTask(w, r)
	if w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if _, err := os.Stat(tk.dir); !os.IsNotExist(err) {
		t.Fatalf("task folder still there or recreated: %v", err)
	}
	select {
	case <-tk.done:
	default:
		t.Fatal("delete returned before the task's goroutine ended")
	}
}

// A task whose own folder is missing (a project task made before the folder was created at creation)
// makes the folder again on its next save instead of failing every save until a restart loses it.
func TestSaveRecreatesMissingTaskFolder(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tasks", "task_nofolder")
	tk := &Task{ID: "task_nofolder", Status: "running", dir: dir}
	tk.mu.Lock()
	tk.saveLocked()
	tk.mu.Unlock()
	if _, err := os.Stat(filepath.Join(dir, "task.json")); err != nil {
		t.Fatalf("task.json not written into a missing folder: %v", err)
	}
	// A deleted task still writes nothing.
	gone := &Task{ID: "task_gone", dir: filepath.Join(t.TempDir(), "tasks", "task_gone"), deleted: true}
	gone.mu.Lock()
	gone.saveLocked()
	gone.mu.Unlock()
	if _, err := os.Stat(gone.dir); !os.IsNotExist(err) {
		t.Fatalf("a deleted task's folder was made again: %v", err)
	}
}
