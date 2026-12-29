package main

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A file saved from the preview panel is in no kept copy: an undo of the task's work used to write over it
// without a word.
func TestUndoSaysOnceBeforeItDropsAHandSavedFile(t *testing.T) {
	c, p, _, mate := placeRig(t, "z.txt", "zip")
	writeAt(t, filepath.Join(p.repoDir(), "a.txt"), "before")
	tk := mate("t2")
	if err := tk.writeFile("a.txt", "by the task"); err != nil {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond) // past the step of a coarse clock
	b, _ := json.Marshal(map[string]string{"path": "a.txt", "content": "by hand"})
	r := httptest.NewRequest("POST", "/x", bytes.NewReader(b))
	r.SetPathValue("id", p.ID)
	w := httptest.NewRecorder()
	c.handleProjectSaveFile(w, r)
	if w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	read := func() string {
		b, err := os.ReadFile(filepath.Join(p.repoDir(), "a.txt"))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	tk.GitBranch = "outpost-own" // a task with files of its own never writes the project's
	if err := c.handSavedErr(tk, keptRounds(tk), false, "put back"); err != nil {
		t.Errorf("own files: %v", err)
	}
	tk.GitBranch = ""
	if _, err := c.putBack(tk, 0); err == nil || !strings.Contains(err.Error(), "you saved a.txt") || read() != "by hand" {
		t.Fatalf("first undo: %v, file %q", err, read())
	}
	if _, err := c.putBack(tk, 0); err != nil || read() != "before" {
		t.Fatalf("second undo: %v, file %q", err, read())
	}
}

func TestDroppingASaveTwiceBeforeItsWriterStartsDoesNotHang(t *testing.T) {
	var a asyncFiles
	path := filepath.Join(t.TempDir(), "f")
	// The writer has not taken the first save: busy only holds its place.
	placeholder := &pendingWrite{done: []*saveResult{{done: make(chan struct{})}}}
	a.pend = map[string]*pendingWrite{path: placeholder}
	a.busy = map[string]*pendingWrite{path: placeholder}
	a.drop(path)
	again := &saveResult{done: make(chan struct{})}
	a.pend[path] = &pendingWrite{done: []*saveResult{again}} // saved again, the writer still not started
	a.drop(path)
	select {
	case <-again.done:
	default:
		t.Fatal("the wait for the second save never ends")
	}
}

func TestLateCostOfADeletedTaskKeepsNoTitle(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	c.forgetJobs("task_gone") // the task is deleted while the first call's cost is being looked up
	c.forgetJobs("proj_gone")
	for _, id := range []string{"task_gone", "projchat_proj_gone", "projdraft_proj_gone", "prreview_proj_gone"} {
		if err := c.recordSpendFor("openrouter", id, "My private words", "OpenRouter", &llmResponse{CostUSD: 1}); err != nil {
			t.Fatal(err)
		}
	}
	b, err := os.ReadFile(c.spendLedger().path)
	if err != nil || strings.Contains(string(b), "private words") || !strings.Contains(string(b), "task_gone") {
		t.Fatalf("ledger: %v %s", err, b)
	}
}

// A task that used both providers counted all its cost for the one used last, in one person's view.
func TestPersonsSpendIsSplitByProvider(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	for _, call := range []struct {
		provider, label string
		usd             float64
	}{{"claude", "Claude Sonnet", 2}, {"openrouter", "OpenRouter · x", 0.5}} {
		if err := c.recordSpendFor(call.provider, "t", "Title", call.label, &llmResponse{CostUSD: call.usd}, "u1"); err != nil {
			t.Fatal(err)
		}
	}
	if v := c.spendViewFor("", time.Now(), "u1"); v.Claude != 2 || v.OpenRouter != 0.5 || v.Total != 2.5 {
		t.Errorf("Claude %v, OpenRouter %v, total %v", v.Claude, v.OpenRouter, v.Total)
	}
	old := spendTask{Planner: "Claude Sonnet", USD: 3, ORUSD: 1} // one call more on an entry from an older version
	if claude, or := old.spendSplit(); claude != 2 || or != 1 {
		t.Errorf("older entry: %v %v", claude, or)
	}
}
