package main

import (
	"fmt"
	"strings"
	"testing"
)

func TestWorkersSeeTheRestOfTheProject(t *testing.T) {
	big := "def one(a):\n    return a\n" + strings.Repeat("# filler line\n", 2000)
	files := map[string]string{
		"store.go": "package main\n\ntype Expense struct {\n\tCents int\n}\n", "main.go": "package main\n\nfunc main() {}\n",
		"main_test.go": "package main\n", "expenses.json": `[{"cents": 120}]`, "old/tool.py": big, "README.md": "# expenses\n",
	}
	tk := agentTask(t, files)
	plan := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Files: []string{"export.go"}},
		{ID: "t2", Files: []string{"main.go"}, DependsOn: []string{"t1"}},
		{ID: "t3", Files: []string{"README.md"}},
	}}
	got := restOfProject(tk.repoDir(), plan, plan.Subtasks[0], 20000)
	for _, want := range []string{"Cents int", `{"cents": 120}`, "=== main.go (another subtask changes this file) ===", "=== old/tool.py (shortened) ===\ndef one(a)"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing %q in\n%s", want, got)
		}
	}
	if strings.Index(got, "store.go") > strings.Index(got, "expenses.json") || strings.Index(got, "expenses.json") > strings.Index(got, "main_test.go") {
		t.Errorf("order: same language, other files, tests:\n%s", got)
	}
	if len(got) > restOfProjectMax+300 || strings.Contains(got, "filler line") {
		t.Errorf("%d characters", len(got))
	}
	// Its own files and its dependencies' files are shown elsewhere in the prompt.
	if got := restOfProject(tk.repoDir(), plan, PlanSubtask{Files: []string{"main.go"}, DependsOn: []string{"t3"}}, 20000); strings.Contains(got, "=== main.go") || strings.Contains(got, "README.md") {
		t.Errorf("repeated files:\n%s", got)
	}
	for _, room := range []int{-50, 0, 60} {
		if got := restOfProject(tk.repoDir(), plan, plan.Subtasks[0], room); got != "" {
			t.Errorf("room %d: %q", room, got)
		}
	}
	if got := restOfProject(tk.repoDir(), plan, plan.Subtasks[0], 220); !strings.Contains(got, "not shown") {
		t.Errorf("says nothing about files left out: %q", got)
	}
	if got := restOfProject(agentTask(t, nil).repoDir(), plan, plan.Subtasks[0], 20000); got != "" {
		t.Errorf("a new project: %q", got)
	}
}

func TestGoFilesOfOneFolderShareAPackage(t *testing.T) {
	repo := agentTask(t, map[string]string{"cache/lru.go": "package lru\n", "cache/x_test.go": "package lru_test\n"}).repoDir()
	plan := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"roman.go", "roman_test.go"}}, {ID: "t2", Files: []string{"main.go"}}, {ID: "t3", Files: []string{"cache/ttl.go"}}, {ID: "t4", Files: []string{"new/a.go", "b.py"}}}}
	want := []string{"`package main`", "`package main`", "cache/ belong to one package: start them with `package lru`", ""}
	for i, s := range plan.Subtasks {
		got := goPackageNote(repo, plan, s.Files)
		if (want[i] == "") != (got == "") || !strings.Contains(got, want[i]) || strings.Count(got, "\n") > 1 {
			t.Errorf("%s: %q", fmt.Sprint(s.Files), got)
		}
	}
}
