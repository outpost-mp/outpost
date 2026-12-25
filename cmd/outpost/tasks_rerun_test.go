package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func samplePlan() *Plan {
	return &Plan{Title: "Dice", Note: "keep me", Subtasks: []PlanSubtask{
		{ID: "s1", Title: "Core", Files: []string{"dice.py"}, Instructions: "roll"},
		{ID: "s2", Title: "CLI", Files: []string{"cli.py"}, DependsOn: []string{"s1"}, Instructions: "args"},
	}}
}

func TestCleanEditedPlan(t *testing.T) {
	cur := samplePlan()
	in := samplePlan()
	in.Note = "changed"
	in.Subtasks[1].Title = "  Command line "
	p, err := cleanEditedPlan(cur, in)
	if err != nil || p.Note != "keep me" || p.Subtasks[1].Title != "Command line" {
		t.Fatalf("got %+v %v", p, err)
	}
	bad := map[string]func(*Plan){
		"title":  func(p *Plan) { p.Title = " " },
		"empty":  func(p *Plan) { p.Subtasks[0].Instructions = "" },
		"dep":    func(p *Plan) { p.Subtasks[1].DependsOn = []string{"nope"} },
		"cycle":  func(p *Plan) { p.Subtasks[0].DependsOn = []string{"s2"} },
		"path":   func(p *Plan) { p.Subtasks[0].Files = []string{"../x"} },
		"nofile": func(p *Plan) { p.Subtasks[0].Files = nil },
		"dupe":   func(p *Plan) { p.Subtasks[1].Files = []string{"dice.py"} },
	}
	for name, f := range bad {
		in := samplePlan()
		f(in)
		if _, err := cleanEditedPlan(cur, in); err == nil {
			t.Errorf("%s: expected an error", name)
		}
	}
}

func rerunController(t *testing.T, tk *Task) *Controller {
	c := &Controller{dataDir: t.TempDir()}
	retireTasksAtCleanup(t, c) // a rerun starts the task's goroutine, which saves into the temp folder (GE-2)
	tk.dir = filepath.Join(c.tasksDir(), tk.ID)
	os.MkdirAll(tk.dir, 0o755)
	c.tasks = map[string]*Task{tk.ID: tk}
	c.nodes = map[string]*NodeRec{"n1": {}}
	return c
}

func post(c *Controller, h func(w http.ResponseWriter, r *http.Request), id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestEditPlanBeforeApproval(t *testing.T) {
	tk := &Task{ID: "t1", Status: "awaiting_approval", Round: 1, Plan: samplePlan(), Subtasks: []*SubtaskState{{ID: "s1"}, {ID: "s2"}}}
	tk.Messages = []TaskMessage{{ID: "m1", Kind: "plan", Plan: samplePlan(), Round: 1}}
	c := rerunController(t, tk)
	body := `{"plan":{"title":"Dice 2","subtasks":[{"id":"s1","title":"Core","files":["dice.py"],"instructions":"roll"}]}}`
	if w := post(c, c.handleEditPlan, "t1", body); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if tk.Plan.Title != "Dice 2" || len(tk.Subtasks) != 1 || tk.Status != "awaiting_approval" || tk.Approved != nil {
		t.Fatalf("plan not replaced: %+v", tk)
	}
	if !tk.Messages[0].Superseded || len(tk.Messages) != 2 || !tk.Messages[1].Edited {
		t.Fatalf("old plan should be superseded and the new one marked edited: %+v", tk.Messages)
	}
}

func TestEditAndRerunRefusedWhileRunning(t *testing.T) {
	tk := &Task{ID: "t1", Status: "running", Round: 1, Plan: samplePlan()}
	c := rerunController(t, tk)
	if w := post(c, c.handleEditPlan, "t1", `{"plan":{"title":"x"}}`); w.Code != 409 {
		t.Errorf("edit: %d", w.Code)
	}
	if w := post(c, c.handleRerunPlan, "t1", `{}`); w.Code != 409 {
		t.Errorf("rerun: %d", w.Code)
	}
}

func TestRerunWholePutsFilesBack(t *testing.T) {
	tk := &Task{ID: "t1", Status: "done", Round: 1, Plan: samplePlan(), Planner: "node:n1", Approved: &[]time.Time{time.Now()}[0],
		Subtasks: []*SubtaskState{{ID: "s1", Status: "done"}, {ID: "s2", Status: "failed"}}}
	c := rerunController(t, tk)
	os.MkdirAll(tk.repoDir(), 0o755)
	os.WriteFile(filepath.Join(tk.repoDir(), "dice.py"), []byte("old"), 0o644)
	if err := tk.writeFile("dice.py", "new"); err != nil {
		t.Fatal(err)
	}
	w := post(c, c.handleRerunPlan, "t1", `{}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "dice.py")); string(b) != "old" {
		t.Errorf("file not restored: %q", b)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Round != 2 || tk.Status != "running" || tk.Subtasks[1].Status != "pending" {
		t.Errorf("round/status/subtasks wrong: %d %s %+v", tk.Round, tk.Status, tk.Subtasks[1])
	}
	if tk.cancel != nil {
		tk.cancel()
	}
}

// TK-10: Re-run plan after a hand edit puts the plan's own files back (and the
// hand edit with them), instead of undoing only the hand edit and running the
// plan on top of its earlier output.
func TestRerunWholeAfterHandEditUndoesThePlansFiles(t *testing.T) {
	tk := &Task{ID: "t1", Status: "done", Round: 1, Plan: samplePlan(), Planner: "node:n1", Approved: &[]time.Time{time.Now()}[0],
		Subtasks: []*SubtaskState{{ID: "s1", Status: "done"}, {ID: "s2", Status: "done"}}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: samplePlan(), Round: 1}}
	c := rerunController(t, tk)
	os.MkdirAll(tk.repoDir(), 0o755)
	os.WriteFile(filepath.Join(tk.repoDir(), "dice.py"), []byte("before the plan"), 0o644)
	// Round 1: the plan writes two files.
	if err := tk.writeFile("dice.py", "written by the plan"); err != nil {
		t.Fatal(err)
	}
	if err := tk.writeFile("cli.py", "added by the plan"); err != nil {
		t.Fatal(err)
	}
	// Round 2: the person edits one of them by hand.
	if w := post(c, c.handleSaveTaskFile, "t1", `{"path":"dice.py","content":"edited by hand"}`); w.Code != 200 {
		t.Fatalf("hand edit: %d %s", w.Code, w.Body)
	}
	if tk.Round != 2 {
		t.Fatalf("the hand edit should start round 2, got %d", tk.Round)
	}
	w := post(c, c.handleRerunPlan, "t1", `{}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	tk.mu.Lock()
	if tk.cancel != nil {
		tk.cancel()
	}
	done := tk.done
	note := ""
	for _, m := range tk.Messages {
		if m.Kind == "event" && strings.Contains(m.Text, "approved the plan again") {
			note = m.Text
		}
	}
	tk.mu.Unlock()
	<-done
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "dice.py")); string(b) != "before the plan" {
		t.Errorf("dice.py is %q, want the state before the plan ran", b)
	}
	if _, err := os.Stat(filepath.Join(tk.repoDir(), "cli.py")); err == nil {
		t.Error("cli.py, added by the plan, is still there")
	}
	if !strings.Contains(note, "before request 1") || !strings.Contains(note, "edits by hand") {
		t.Errorf("note: %q", note)
	}
}

// TK-10: after a Rewind the newest live plan message belongs to an earlier
// request. Re-run plan must not step back over that request and undo its work.
func TestRerunWholeAfterRewindKeepsEarlierRequests(t *testing.T) {
	tk := &Task{ID: "t1", Status: "done", Round: 1, Plan: samplePlan(), Planner: "node:n1", Approved: &[]time.Time{time.Now()}[0],
		Subtasks: []*SubtaskState{{ID: "s1", Status: "done"}, {ID: "s2", Status: "done"}}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: samplePlan(), Round: 1}}
	c := rerunController(t, tk)
	os.MkdirAll(tk.repoDir(), 0o755)
	if err := tk.writeFile("app.py", "round one"); err != nil {
		t.Fatal(err)
	}
	// Request 2 with its own plan.
	tk.mu.Lock()
	tk.Round = 2
	tk.Messages = append(tk.Messages, TaskMessage{ID: "m2", Role: "assistant", Kind: "plan", Plan: samplePlan(), Round: 2})
	tk.mu.Unlock()
	if err := tk.writeFile("app.py", "round two"); err != nil {
		t.Fatal(err)
	}
	if w := post(c, c.handleRewind, "t1", `{"round":1}`); w.Code != 200 {
		t.Fatalf("rewind: %d %s", w.Code, w.Body)
	}
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "app.py")); string(b) != "round one" {
		t.Fatalf("after the rewind app.py is %q", b)
	}
	if w := post(c, c.handleRerunPlan, "t1", `{}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	tk.mu.Lock()
	if tk.cancel != nil {
		tk.cancel()
	}
	done := tk.done
	tk.mu.Unlock()
	<-done
	if b, _ := os.ReadFile(filepath.Join(tk.repoDir(), "app.py")); string(b) != "round one" {
		t.Errorf("app.py is %q: request 1's work was undone by Re-run plan", b)
	}
}

// After a rewind the plan that runs again is the one the thread still shows, not the one taken back.
func TestRewindBringsBackTheEarlierPlan(t *testing.T) {
	make2 := func(t *testing.T) (*Controller, *Task) {
		one, two := samplePlan(), samplePlan()
		one.Title, two.Title = "ONE", "TWO"
		now := time.Now()
		tk := &Task{ID: "t1", Status: "failed", Round: 1, Planner: "node:n1", Approved: &now, Plan: one}
		tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: one, Round: 1}}
		c := rerunController(t, tk)
		os.MkdirAll(tk.repoDir(), 0o755)
		wrote(t, tk, one.Subtasks[0].Files[0], "one")
		tk.Round, tk.Plan = 2, two
		tk.Subtasks = []*SubtaskState{{ID: "s1", Status: "failed"}, {ID: "s2", Status: "failed"}}
		tk.Messages = append(tk.Messages, TaskMessage{ID: "m2", Role: "assistant", Kind: "plan", Plan: two, Round: 2})
		wrote(t, tk, one.Subtasks[0].Files[0], "two")
		return c, tk
	}
	c, tk := make2(t)
	if w := post(c, c.handleRewind, "t1", `{"round":1}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	if tk.Plan.Title != "ONE" || tk.Approved == nil || len(tk.Subtasks) != 2 || tk.Subtasks[0].Status != "done" || tk.Subtasks[1].Status != "pending" {
		t.Errorf("plan %q approved %v, subtasks %+v %+v: s1 wrote its file, s2 did not", tk.Plan.Title, tk.Approved, *tk.Subtasks[0], *tk.Subtasks[1])
	}
	if w := post(c, c.handleRerunPlan, "t1", `{}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	tk.mu.Lock()
	tk.cancel()
	ran, done := tk.Plan.Title, tk.done
	tk.mu.Unlock()
	<-done
	if ran != "ONE" {
		t.Errorf("%q runs", ran)
	}

	c, tk = make2(t) // the thread keeps request 2, and so does the task
	if w := post(c, c.handleRewind, "t1", `{"round":1,"files_only":true}`); w.Code != 200 || tk.Plan.Title != "TWO" {
		t.Errorf("files only: %d, plan %q", w.Code, tk.Plan.Title)
	}

	c, tk = make2(t) // plan 1 was only proposed: it is not taken as approved
	os.RemoveAll(tk.roundDir(1))
	if w := post(c, c.handleRewind, "t1", `{"round":1}`); w.Code != 200 || tk.Plan.Title != "ONE" || tk.Approved != nil {
		t.Errorf("never run: %d, plan %q, approved %v", w.Code, tk.Plan.Title, tk.Approved)
	}

	c, tk = make2(t) // no plan before request 2
	tk.Messages = tk.Messages[1:]
	if w := post(c, c.handleRewind, "t1", `{"round":1}`); w.Code != 200 || tk.Plan != nil || tk.Approved != nil || len(tk.Subtasks) != 0 {
		t.Errorf("no plan left: %d, %+v", w.Code, tk.Plan)
	}
}
