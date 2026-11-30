package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// rewindTask has three requests: round 1 adds a.txt, round 2 changes it and adds b.txt, round 3 changes it again.
func rewindTask(t *testing.T) (*Controller, *Task, string) {
	dir := t.TempDir()
	task := &Task{ID: "t1", dir: dir, Round: 1, Status: "done"}
	repo := task.repoDir()
	os.MkdirAll(repo, 0o755)
	step := func(round int, writes ...[2]string) {
		task.Round = round
		for _, w := range writes {
			if err := task.writeFile(w[0], w[1]); err != nil {
				t.Fatal(err)
			}
		}
		task.Messages = append(task.Messages, TaskMessage{Role: "user", Kind: "text", Text: "r", Round: round})
	}
	step(1, [2]string{"a.txt", "v1\n"})
	step(2, [2]string{"a.txt", "v2\n"}, [2]string{"b.txt", "b\n"})
	step(3, [2]string{"a.txt", "v3\n"})
	c := &Controller{tasks: map[string]*Task{"t1": task}}
	return c, task, repo
}

func doRewind(c *Controller, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/t1/rewind", strings.NewReader(body))
	r.SetPathValue("id", "t1")
	w := httptest.NewRecorder()
	c.handleRewind(w, r)
	return w
}

func TestRewindToEarlierRequest(t *testing.T) {
	c, task, repo := rewindTask(t)
	if !task.rewindable(1) || !task.rewindable(2) || task.rewindable(3) {
		t.Fatal("rewindable: 1 and 2 yes, the latest no")
	}
	if w := doRewind(c, `{"round":1}`); w.Code != 200 {
		t.Fatalf("rewind: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "v1\n" {
		t.Fatalf("a.txt should be as after request 1: %q", b)
	}
	if _, err := os.Stat(filepath.Join(repo, "b.txt")); !os.IsNotExist(err) {
		t.Fatal("b.txt was added after request 1 and should be gone")
	}
	if got := task.roundNumbers(); len(got) != 1 || got[0] != 1 {
		t.Fatalf("round 1's copy must survive: %v", got)
	}
	for _, m := range task.Messages {
		if m.Round > 1 && m.Role == "user" && !m.Superseded {
			t.Fatalf("later request %d should be dimmed", m.Round)
		}
		if m.Round == 1 && m.Superseded {
			t.Fatal("request 1 must not be dimmed")
		}
	}
	if w := doRewind(c, `{"round":1}`); w.Code != 409 {
		t.Fatalf("nothing left to rewind should be 409, got %d", w.Code)
	}
}

func TestRewindFilesOnlyKeepsThread(t *testing.T) {
	c, task, repo := rewindTask(t)
	if w := doRewind(c, `{"round":2,"files_only":true}`); w.Code != 200 {
		t.Fatalf("rewind: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a.txt")); string(b) != "v2\n" {
		t.Fatalf("a.txt should be as after request 2: %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "b.txt")); string(b) != "b\n" {
		t.Fatalf("b.txt from request 2 must stay: %q", b)
	}
	for _, m := range task.Messages {
		if m.Superseded {
			t.Fatal("files only must leave the thread alone")
		}
	}
}

func TestRewindRefusesRunningTask(t *testing.T) {
	c, task, _ := rewindTask(t)
	task.Status = "running"
	if w := doRewind(c, `{"round":1}`); w.Code != 409 {
		t.Fatalf("a running task must be refused, got %d", w.Code)
	}
	task.Status = "done"
	if w := doRewind(c, `{"round":0}`); w.Code != 400 {
		t.Fatalf("round 0 is bad, got %d", w.Code)
	}
}
