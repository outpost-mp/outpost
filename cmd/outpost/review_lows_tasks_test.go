package main

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func mustWrite(t *testing.T, p, text string, mode os.FileMode) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), mode); err != nil {
		t.Fatal(err)
	}
}

func TestUndoKeepsFileModes(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Windows has no executable bit")
	}
	tk := &Task{ID: "t", Round: 1, dir: t.TempDir()}
	repo := tk.repoDir()
	for _, f := range []string{"run.sh", "gone.sh", "old.sh"} {
		mustWrite(t, filepath.Join(repo, f), "one\n", 0o755)
	}
	if err := tk.writeFile("run.sh", "two\n"); err != nil {
		t.Fatal(err)
	}
	plan := &Plan{Delete: []string{"gone.sh"}, Rename: []PlanRename{{From: "old.sh", To: "bin/new.sh"}}}
	if err := (&Controller{}).applyFileOps(tk, plan); err != nil {
		t.Fatal(err)
	}
	mode := func(f string) os.FileMode {
		st, err := os.Stat(filepath.Join(repo, f))
		if err != nil {
			t.Fatal(err)
		}
		return st.Mode().Perm()
	}
	if m := mode("bin/new.sh"); m != 0o755 {
		t.Errorf("the renamed script has mode %o", m)
	}
	if _, err := tk.undoRound(1); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{"run.sh", "gone.sh", "old.sh"} {
		if m := mode(f); m != 0o755 {
			t.Errorf("%s came back with mode %o", f, m)
		}
	}
	tk.flush()
}

// One file under two spellings is one file: the second write must not replace the copy kept for Undo.
func TestRoundCopyIgnoresPathSpelling(t *testing.T) {
	tk := &Task{ID: "t", Round: 1, dir: t.TempDir()}
	app := filepath.Join(tk.repoDir(), "src", "app.py")
	mustWrite(t, app, "one", 0o644)
	for i, p := range []string{"src//app.py", "src/x/../app.py", "src/app.py"} {
		if err := tk.writeFile(p, strings.Repeat("x", i+1)); err != nil {
			t.Fatal(err)
		}
		tk.touch(p)
	}
	if m := readManifest(tk.roundDir(1)); len(m.Files) != 1 || len(tk.Touched) != 1 {
		t.Errorf("one file is listed as %v, %v", m.Files, tk.Touched)
	}
	if _, err := tk.undoRound(1); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(app); string(b) != "one" {
		t.Errorf("undo gave %q", b)
	}
	if err := tk.writeFile("../out.py", "x"); err == nil {
		t.Error("a path outside the project was written")
	}
}

func TestFileOpsRunOncePerApproval(t *testing.T) {
	now := time.Now()
	tk := &Task{ID: "t", Round: 1, dir: t.TempDir(), Approved: &now}
	old := filepath.Join(tk.repoDir(), "old.py")
	mustWrite(t, old, "one", 0o644)
	c, plan := &Controller{}, &Plan{Delete: []string{"old.py"}}
	run := func() bool { // reports whether old.py is still there
		t.Helper()
		if err := c.applyFileOps(tk, plan); err != nil {
			t.Fatal(err)
		}
		_, err := os.Stat(old)
		return err == nil
	}
	if run() {
		t.Fatal("old.py was not deleted")
	}
	mustWrite(t, old, "put back by a fix", 0o644)
	if !run() {
		t.Error("going on with the same approval deleted a file that a fix put back")
	}
	tk.Round = 2 // a hand edit, undone again
	if err := tk.writeFile("other.py", "x"); err != nil {
		t.Fatal(err)
	}
	if _, err := tk.undoRound(2); err != nil {
		t.Fatal(err)
	}
	tk.Round = 1
	if !run() {
		t.Error("undoing a later round made the deletes run again")
	}
	later := now.Add(time.Second)
	tk.Approved = &later
	if run() {
		t.Error("a new approval does not delete")
	}
	if _, err := tk.undoRound(1); err != nil {
		t.Fatal(err)
	}
	if run() {
		t.Error("running the plan again after Undo does not delete")
	}
	tk.flush()
}

func TestDeletedTaskWritesNothing(t *testing.T) {
	tk := &Task{ID: "t", Round: 1, dir: filepath.Join(t.TempDir(), "t")}
	mustWrite(t, filepath.Join(tk.repoDir(), "a.py"), "one", 0o644)
	tk.retire()
	os.RemoveAll(tk.dir)
	if tk.writeFile("a.py", "late") == nil || tk.removeFile("a.py") == nil || tk.saveBonRecord(&bonRecord{Round: 1, Sub: "s1"}) == nil {
		t.Error("a late write to a deleted task was accepted")
	}
	if _, err := tk.saveImages([]llmImage{{Media: "image/png"}}); err == nil {
		t.Error("a late image was accepted")
	}
	(&Controller{}).startTask(tk, func(context.Context, *Task) { t.Error("a deleted task was started") })
	if _, err := os.Stat(tk.dir); !os.IsNotExist(err) {
		t.Errorf("the folder is back: %v", err)
	}
}

func TestRedoUnknownSubtaskAddsNothing(t *testing.T) {
	now := time.Now()
	tk := &Task{ID: "t1", Status: "done", Round: 1, Approved: &now, Plan: samplePlan(), Subtasks: []*SubtaskState{{ID: "s1"}, {ID: "s2"}}}
	c := rerunController(t, tk)
	if w := post(c, c.handleRedoSubtask, "t1", `{}`); w.Code != 404 {
		t.Errorf("answered %d", w.Code)
	}
	tk.subtask("s9").ReviewNote = "late" // a worker of a round that is over
	if len(tk.Subtasks) != 2 {
		t.Errorf("the task has %d subtasks now", len(tk.Subtasks))
	}
}

func TestTaskWaitingForAnAnswerIsNotStalled(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	tk := &Task{ID: "t1", Status: "running", Created: old, dir: t.TempDir(), asks: map[string]chan string{"m1": make(chan string, 1)}}
	c := testController(t)
	c.tasks = map[string]*Task{"t1": tk}
	if n := c.checkStalled(time.Now()); n != 0 || tk.Stalled {
		t.Error("a task that waits for the person counts as stalled")
	}
	tk.asks = nil
	if n := c.checkStalled(time.Now()); n != 1 {
		t.Error("the same task without the question does not")
	}
	tk.flush()
}

func TestModelsArePickedAgainOnlyAfterTheTaskEnded(t *testing.T) {
	c := testController(t)
	for _, tc := range []struct {
		states string
		again  bool
	}{{"", true}, {"restored kept failed", true}, {"loading", true}} {
		tk := &Task{ID: "t1", Status: "done", AutoModels: true, dir: t.TempDir(), ModelSwaps: []ModelSwap{}}
		for _, s := range strings.Fields(tc.states) {
			tk.ModelSwaps = append(tk.ModelSwaps, ModelSwap{State: s})
		}
		if c.settleSwaps(tk); tk.SwapsOver != tc.again {
			t.Errorf("%q: picks again = %v", tc.states, tk.SwapsOver)
		}
	}
	if swapsOver([]ModelSwap{{State: "restored"}, {State: "loaded"}}) {
		t.Error("a model still on a node counts as put back")
	}
	// Going on after a controller restart: a load that failed is not tried again.
	tk := &Task{ID: "t1", AutoModels: true, dir: t.TempDir(), ModelSwaps: []ModelSwap{{State: "failed"}}}
	if c.prepareTaskModels(context.Background(), tk); len(tk.ModelSwaps) != 1 {
		t.Error("a resume picked again")
	}
}

func TestImagesForAWorkingTaskAreNotKept(t *testing.T) {
	tk := &Task{ID: "t1", Status: "queued", Round: 1}
	c := rerunController(t, tk)
	if w := post(c, c.handleTaskMessage, "t1", `{"text":"look","images":[{"name":"a.png","data":"iVBORw0KGgo="}]}`); w.Code != 409 {
		t.Errorf("answered %d", w.Code)
	}
	if _, err := os.Stat(tk.imagesDir()); err == nil {
		t.Error("the refused image was kept")
	}
}

func TestSavedTaskFailureGoesToItsOwner(t *testing.T) {
	c := testController(t)
	c.deliverNotificationTo("u_alice", "failed", "Scheduled task", "Did not start.", "")
	if len(c.nt.recent) != 1 || c.nt.recent[0].Owner != "u_alice" {
		t.Errorf("got %+v", c.nt.recent)
	}
}

func TestCopyProjectFilesCopiesEverything(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	mustWrite(t, filepath.Join(src, "d", "data.tmp"), "x", 0o644)
	mustWrite(t, filepath.Join(src, "run.sh"), "x", 0o755)
	if err := copyProjectFiles(src, dst); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dst, "d", "data.tmp")); err != nil {
		t.Error(err)
	}
	if st, err := os.Stat(filepath.Join(dst, "run.sh")); err != nil || runtime.GOOS != "windows" && st.Mode().Perm() != 0o755 {
		t.Errorf("run.sh: %v %v", st, err)
	}
	if copyProjectFiles(filepath.Join(src, "missing"), dst) == nil {
		t.Error("a folder that cannot be read was not reported")
	}
}
