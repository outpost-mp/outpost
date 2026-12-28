package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// fileBefore is path as it was before the task's round changed it.
func (t *Task) fileBefore(path string, round int) fileVersion {
	return keptRound{t, round, readManifest(t.roundDir(round))}.before(path)
}

// sharedFiles is a project with finished tasks a and b that work on the same files.
func sharedFiles(t *testing.T) (c *Controller, p *Project, a, b *Task) {
	t.Helper()
	root := t.TempDir()
	p = &Project{ID: "p1", Name: "demo", slot: make(chan struct{}, 1), dir: root}
	if err := os.MkdirAll(p.repoDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	writeAt(t, filepath.Join(p.repoDir(), "app.py"), "v0\n")
	mk := func(id string) *Task {
		dir := filepath.Join(root, "tasks", id)
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		tk := &Task{ID: id, Title: "Task " + id, ProjectID: "p1", Status: "done", Round: 1, dir: dir, repo: p.repoDir()}
		t.Cleanup(tk.flush)
		return tk
	}
	a, b = mk("a"), mk("b")
	c = &Controller{dataDir: root, nodes: map[string]*NodeRec{}, projects: map[string]*Project{"p1": p}, tasks: map[string]*Task{"a": a, "b": b}}
	return c, p, a, b
}

func wrote(t *testing.T, tk *Task, rel, text string) {
	t.Helper()
	if err := tk.writeFile(rel, text); err != nil {
		t.Fatal(err)
	}
}

// askTask sends body to a handler of task id and returns the status and the error it answers with.
func askTask(h http.HandlerFunc, id, query, body string, vals ...string) (int, string) {
	req := httptest.NewRequest("POST", "/api/tasks/"+id+"?"+query, strings.NewReader(body))
	req.SetPathValue("id", id)
	for i := 0; i+1 < len(vals); i += 2 {
		req.SetPathValue(vals[i], vals[i+1])
	}
	w := httptest.NewRecorder()
	h(w, req)
	var out struct{ Error string }
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out.Error
}

func TestFilesOfAProjectStayWhileAnotherTaskWorks(t *testing.T) {
	c, p, a, _ := sharedFiles(t)
	a.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "t1", Title: "x", Instructions: "x", Files: []string{"app.py"}}}}
	a.Approved = &a.Created
	a.Planner = "node:n"
	c.nodes["n"] = &NodeRec{ID: "n"}
	a.Messages = []TaskMessage{{ID: "m1", Role: "user", Kind: "text", Text: "x", Round: 1}}
	wrote(t, a, "app.py", "from a\n")
	p.slot <- struct{}{} // b works
	app := filepath.Join(p.repoDir(), "app.py")
	for _, tc := range []struct {
		name string
		do   func() (int, string)
	}{
		{"undo", func() (int, string) { return askTask(c.handleUndoRound, "a", "round=1", "") }},
		{"edit", func() (int, string) { return askTask(c.handleEditMessage, "a", "", `{"text":"y"}`, "msg", "m1") }},
		{"save", func() (int, string) {
			return askTask(c.handleSaveTaskFile, "a", "", `{"path":"app.py","content":"by hand"}`)
		}},
		{"rerun", func() (int, string) {
			_, _, err := c.rerunWhole(a, 0, false)
			w := httptest.NewRecorder()
			if err == nil {
				return 200, ""
			}
			writeFilesErr(w, err)
			return w.Code, err.Error()
		}},
	} {
		code, why := tc.do()
		if code != 409 || !strings.Contains(why, "another task") || textAt(app) != "from a\n" || a.Round != 1 || a.Status != "done" {
			t.Fatalf("%s: %d %q, app.py %q, round %d, status %s", tc.name, code, why, textAt(app), a.Round, a.Status)
		}
	}
	a.Round = 2
	wrote(t, a, "app.py", "again\n")
	if code, _ := askTask(c.handleRewind, "a", "", `{"round":1}`); code != 409 || textAt(app) != "again\n" {
		t.Fatalf("rewind: %d, app.py %q", code, textAt(app))
	}
	<-p.slot
	if code, why := askTask(c.handleRewind, "a", "", `{"round":1}`); code != 200 || textAt(app) != "from a\n" {
		t.Fatalf("rewind of a free project: %d %q", code, why)
	}
	if len(p.slot) != 0 {
		t.Fatal("the project was not given back")
	}
}

func TestUndoKeepsLaterWorkOfOtherTasks(t *testing.T) {
	app := func(p *Project) string { return textAt(filepath.Join(p.repoDir(), "app.py")) }
	undo := func(c *Controller, id string) (int, string) { return askTask(c.handleUndoRound, id, "round=1", "") }

	t.Run("refused, then b first", func(t *testing.T) {
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, b, "app.py", "from a and b\n")
		if code, why := undo(c, "a"); code != 409 || !strings.Contains(why, "Task b") || !strings.Contains(why, "app.py") || app(p) != "from a and b\n" {
			t.Fatalf("%d %q, app.py %q", code, why, app(p))
		}
		b.Owner = "someone"
		if _, why := undo(c, "a"); strings.Contains(why, "Task b") {
			t.Errorf("the title of another person's task is shown: %q", why)
		}
		b.Owner = ""
		if code, why := undo(c, "b"); code != 200 || app(p) != "from a\n" {
			t.Fatalf("b: %d %q, app.py %q", code, why, app(p))
		}
		if code, why := undo(c, "a"); code != 200 || app(p) != "v0\n" {
			t.Fatalf("a after b: %d %q, app.py %q", code, why, app(p))
		}
	})
	t.Run("other files", func(t *testing.T) {
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, b, "other.py", "b\n")
		if code, why := undo(c, "a"); code != 200 || app(p) != "v0\n" {
			t.Fatalf("%d %q", code, why)
		}
	})
	t.Run("earlier work of b", func(t *testing.T) {
		c, p, a, b := sharedFiles(t)
		wrote(t, b, "app.py", "from b\n")
		wrote(t, a, "app.py", "from b and a\n")
		if code, why := undo(c, "a"); code != 200 || app(p) != "from b\n" {
			t.Fatalf("%d %q", code, why)
		}
	})
	t.Run("b left it as it was", func(t *testing.T) {
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, b, "app.py", "try\n")
		b.Round = 2
		wrote(t, b, "app.py", "from a\n")
		if code, why := undo(c, "a"); code != 200 || app(p) != "v0\n" {
			t.Fatalf("%d %q", code, why)
		}
	})
	t.Run("a wrote again after b", func(t *testing.T) { // Try again, Retry and Redo write in the same round
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, b, "app.py", "from b\n")
		wrote(t, a, "app.py", "from a, newer\n")
		if code, why := undo(c, "b"); code != 409 || !strings.Contains(why, "Task a") || app(p) != "from a, newer\n" {
			t.Fatalf("%d %q, app.py %q", code, why, app(p))
		}
		if b := a.fileBefore("app.py", 1); b.content != "v0\n" {
			t.Fatalf("a's kept copy: %q", b.content)
		}
	})
	t.Run("a wrote twice before b", func(t *testing.T) {
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, a, "app.py", "from a, newer\n")
		wrote(t, b, "app.py", "from b\n")
		if code, why := undo(c, "b"); code != 200 || app(p) != "from a, newer\n" {
			t.Fatalf("%d %q, app.py %q", code, why, app(p))
		}
	})
	t.Run("copies without times", func(t *testing.T) { // of an older version: nothing says which came first
		c, p, a, b := sharedFiles(t)
		wrote(t, a, "app.py", "from a\n")
		wrote(t, b, "app.py", "from b\n")
		m := readManifest(b.roundDir(1))
		m.Times, m.Last = nil, nil
		writeManifest(b.roundDir(1), m)
		if code, why := undo(c, "a"); code != 200 || app(p) != "v0\n" {
			t.Fatalf("%d %q", code, why)
		}
	})
}

func TestEditedPlanIsNotSavedWhenItMayNotRun(t *testing.T) {
	c, p, a, _ := sharedFiles(t)
	a.Plan = &Plan{Title: "old", Subtasks: []PlanSubtask{{ID: "t1", Title: "x", Instructions: "x", Files: []string{"app.py"}, Difficulty: "easy"}}}
	a.Approved = &a.Created
	a.Planner = "node:n"
	c.nodes["n"] = &NodeRec{ID: "n"}
	c.liveLocked("n").conn, c.liveLocked("n").hb = &nodeConn{}, &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	wrote(t, a, "app.py", "from a\n")
	p.slot <- struct{}{} // b works
	code, why := askTask(c.handleEditPlan, "a", "", `{"run":true,"plan":{"title":"new","subtasks":[{"id":"t1","title":"x","instructions":"x","files":["app.py"]}]}}`)
	if code != 409 || !strings.Contains(why, "another task") || a.Plan.Title != "old" {
		t.Fatalf("%d %q, plan %q", code, why, a.Plan.Title)
	}
}

func TestPatchLeavesOutOtherTasksOfTheProject(t *testing.T) {
	c, p, a, b := sharedFiles(t)
	wrote(t, a, "app.py", "v0\nfrom a\n")
	wrote(t, b, "app.py", "v0\nfrom a\nfrom b\n")
	get := func(id, q string) string {
		req := httptest.NewRequest("GET", "/api/tasks/"+id+"/patch?"+q, nil)
		req.SetPathValue("id", id)
		w := httptest.NewRecorder()
		c.handleTaskPatch(w, req)
		return w.Body.String()
	}
	if s := get("a", "round=1"); !strings.Contains(s, "+from a") || strings.Contains(s, "from b") {
		t.Errorf("a's patch:\n%s", s)
	}
	if s := get("b", "round=1"); !strings.Contains(s, "+from b") || strings.Contains(s, "+from a") {
		t.Errorf("b's patch:\n%s", s)
	}
	a.Round = 2
	wrote(t, a, "app.py", "v0\nfrom a\nfrom b\nmore a\n")
	wrote(t, a, "z.txt", "z\n")
	if s := get("a", "round=2"); strings.Contains(s, "+from b") || strings.HasPrefix(s, "#") {
		t.Errorf("a's second patch:\n%s", s)
	}
	all := get("a", "")
	if !strings.HasPrefix(all, `# "app.py" also has`) || strings.Count(all, "# ") != 1 {
		t.Errorf("nothing says that the whole patch holds b's change:\n%s", all)
	}
	git, err := exec.LookPath("git")
	if err != nil {
		t.Skip("no git")
	}
	fresh := t.TempDir()
	writeAt(t, filepath.Join(fresh, "app.py"), "v0\n")
	cmd := exec.Command(git, "-c", "core.autocrlf=false", "apply", "-") // Git for Windows turns it on
	cmd.Dir, cmd.Stdin = fresh, strings.NewReader(all)
	if out, err := cmd.CombinedOutput(); err != nil || textAt(filepath.Join(fresh, "app.py")) != textAt(filepath.Join(p.repoDir(), "app.py")) {
		t.Errorf("git apply: %v %s", err, out)
	}
}

// Picking another version of a best-of subtask writes project files, so it keeps to the rules of an undo.
func TestPickingAVersionSparesOtherTasks(t *testing.T) {
	c, p, a, b := sharedFiles(t)
	app := filepath.Join(p.repoDir(), "app.py")
	a.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "s1", Title: "x", Files: []string{"app.py"}}}}
	a.Subtasks = []*SubtaskState{{ID: "s1", Status: "done", BestOfN: 2, BestOfRound: 1}}
	wrote(t, a, "app.py", "A\n")
	if err := a.saveBonRecord(&bonRecord{Sub: "s1", Title: "x", Round: 1, Files: []string{"app.py"}, Winner: "A",
		Cands: []bonRecordCand{{Label: "A", Files: map[string]string{"app.py": "A\n"}}, {Label: "B", Files: map[string]string{"app.py": "B\n"}}}}); err != nil {
		t.Fatal(err)
	}
	pick := func() (int, string) { return askTask(c.handleBestOfPick, "a", "", `{"label":"B"}`, "sid", "s1") }
	p.slot <- struct{}{} // b works
	if code, msg := pick(); code != 409 || !strings.Contains(msg, "another task") || textAt(app) != "A\n" {
		t.Errorf("while b works: %d %s, %q", code, msg, textAt(app))
	}
	<-p.slot
	wrote(t, b, "app.py", "from b\n")
	if code, msg := pick(); code != 409 || !strings.Contains(msg, "Task b") || textAt(app) != "from b\n" || len(p.slot) != 0 {
		t.Errorf("after b's work: %d %s, %q", code, msg, textAt(app))
	}
	if _, err := b.rewindTo(0); err != nil {
		t.Fatal(err)
	}
	if code, msg := pick(); code != 200 || textAt(app) != "B\n" || len(p.slot) != 0 {
		t.Errorf("free: %d %s, %q", code, msg, textAt(app))
	}
}
