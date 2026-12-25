package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestValidateFileOps(t *testing.T) {
	ok := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Title: "x", Files: []string{"new.go"}, Instructions: "i"}},
		Delete: []string{"./old.go", "old.go", " "}, Rename: []PlanRename{{From: "a.go", To: "b/a.go"}, {From: "same", To: "same"}}}
	if err := validatePlan(ok); err != nil {
		t.Fatal(err)
	}
	if len(ok.Delete) != 1 || ok.Delete[0] != "old.go" || len(ok.Rename) != 1 {
		t.Fatalf("not cleaned: %+v %+v", ok.Delete, ok.Rename)
	}
	for name, p := range map[string]*Plan{
		"delete a written file": {Subtasks: []PlanSubtask{{ID: "t1", Title: "x", Files: []string{"a.go"}}}, Delete: []string{"a.go"}},
		"escape":                {Delete: []string{"../etc/passwd"}},
		"rename away a written": {Subtasks: []PlanSubtask{{ID: "t1", Title: "x", Files: []string{"a.go"}}}, Rename: []PlanRename{{From: "a.go", To: "c.go"}}},
		"twice":                 {Delete: []string{"a.go"}, Rename: []PlanRename{{From: "a.go", To: "c.go"}}},
	} {
		if err := validatePlan(p); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if err := validatePlan(&Plan{Delete: []string{"junk.txt"}}); err != nil {
		t.Fatalf("a plan that only deletes must be allowed: %v", err)
	}
}

func TestApplyFileOpsAndUndo(t *testing.T) {
	dir := t.TempDir()
	tk := &Task{ID: "t", Round: 2, dir: dir}
	repo := tk.repoDir()
	os.MkdirAll(filepath.Join(repo, "pkg"), 0o755)
	os.WriteFile(filepath.Join(repo, "old.go"), []byte("old"), 0o644)
	os.WriteFile(filepath.Join(repo, "pkg", "a.go"), []byte("package a"), 0o644)
	plan := &Plan{Delete: []string{"old.go", "missing.go"}, Rename: []PlanRename{{From: "pkg/a.go", To: "lib/a.go"}}}
	c := &Controller{}
	if err := c.applyFileOps(tk, plan); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(repo, "old.go")); !os.IsNotExist(err) {
		t.Fatal("old.go not deleted")
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "lib", "a.go")); string(b) != "package a" {
		t.Fatalf("renamed content %q", b)
	}
	if _, err := os.Stat(filepath.Join(repo, "pkg")); !os.IsNotExist(err) {
		t.Fatal("empty folder left behind")
	}
	// Running it again (a resumed round) changes nothing.
	if err := c.applyFileOps(tk, plan); err != nil {
		t.Fatal(err)
	}
	m := readManifest(tk.roundDir(2))
	b, _ := json.Marshal(m.Files)
	if m.Files["old.go"] != "deleted" || m.Files["pkg/a.go"] != "deleted" || m.Files["lib/a.go"] != "added" {
		t.Fatalf("manifest %s", b)
	}
	if _, err := tk.undoRound(2); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "old.go")); string(b) != "old" {
		t.Fatal("undo did not restore old.go")
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "pkg", "a.go")); string(b) != "package a" {
		t.Fatal("undo did not restore pkg/a.go")
	}
	if _, err := os.Stat(filepath.Join(repo, "lib", "a.go")); !os.IsNotExist(err) {
		t.Fatal("undo left the renamed copy")
	}
	if !strings.Contains(string(planSchema), "rename") || !json.Valid(planSchema) {
		t.Fatal("plan schema")
	}
	tk.flush()
}

// A plan may delete or rename a folder: its files go one by one, so Undo brings them all back.
func TestPlanDeletesAndRenamesFolders(t *testing.T) {
	c := testController(t)
	tk := &Task{ID: "t", Round: 1, dir: t.TempDir(), Status: "running", Approved: &[]time.Time{time.Now()}[0]}
	repo := tk.repoDir()
	before := map[string]string{"legacy/a.go": "a", "legacy/deep/b.go": "b", "legacy/keep.go": "old", "legacy/moved.go": "m", "src/old/x.sh": "x", "src/old/sub/y.go": "y", "main.go": "main"}
	for f, s := range before {
		writeAt(t, filepath.Join(repo, f), s)
	}
	os.Chmod(filepath.Join(repo, "src/old/x.sh"), 0o755)
	tk.Plan = &Plan{Delete: []string{"legacy/"}, Rename: []PlanRename{{From: "src/old/", To: "src/new"}, {From: "legacy/moved.go", To: "legacy/here.go"}},
		Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"legacy/keep.go"}}}}
	if err := validatePlan(tk.Plan); err != nil {
		t.Fatal(err)
	}
	if err := c.applyFileOps(tk, tk.Plan); err != nil {
		t.Fatal(err)
	}
	have := func() string {
		var out []string
		for _, f := range listRepo(repo) {
			out = append(out, f.Path)
		}
		return strings.Join(out, " ")
	}
	if got := have(); got != "legacy/here.go legacy/keep.go main.go src/new/sub/y.go src/new/x.sh" {
		t.Errorf("after: %s", got)
	}
	if st, err := os.Stat(filepath.Join(repo, "src/new/x.sh")); err != nil || st.Mode().Perm()&0o100 == 0 {
		t.Error("the script is not executable any more")
	}
	if got := strings.Join(tk.deletedFiles(), " "); got != "legacy/a.go legacy/deep/b.go" { // the others moved
		t.Errorf("deleted: %s", got)
	}
	if _, err := tk.rewindTo(0); err != nil {
		t.Fatal(err)
	}
	for f, s := range before {
		if textAt(filepath.Join(repo, f)) != s {
			t.Errorf("%s did not come back", f)
		}
	}
	if len(listRepo(repo)) != len(before) {
		t.Errorf("after undo: %s", have())
	}
}

// What cannot be done to a folder is refused before anything changes, and while the plan is made.
func TestFolderOpsThatAreRefused(t *testing.T) {
	repo := t.TempDir()
	writeAt(t, filepath.Join(repo, "src/a.go"), "a")
	for i := range maxFolderOps + 1 {
		writeAt(t, filepath.Join(repo, "many", fmt.Sprint(i)), "")
	}
	for want, p := range map[string]*Plan{
		"whole project":    {Delete: []string{"."}},
		"whole project ":   {Rename: []PlanRename{{From: "src/..", To: "x"}}},
		"into itself":      {Rename: []PlanRename{{From: "src", To: "src/old"}}},
		"at most 500 can":  {Delete: []string{"many"}},
		"leaves the works": {Delete: []string{"../x"}},
	} {
		if _, _, err := expandFileOps(repo, p); err == nil || !strings.Contains(err.Error(), strings.TrimSpace(want)) {
			t.Errorf("%s: %v", want, err)
		}
	}
	p := &Plan{Rename: []PlanRename{{From: "src/", To: "lib"}}, Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"src/a.go"}}}}
	if err := validatePlan(p); err == nil || !strings.Contains(err.Error(), "renamed away") {
		t.Errorf("a subtask writes into the renamed folder: %v", err)
	}
}
