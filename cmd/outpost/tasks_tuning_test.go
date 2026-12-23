package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAddGoMod(t *testing.T) {
	plan := func(files ...[]string) *Plan {
		p := &Plan{}
		for i, f := range files {
			p.Subtasks = append(p.Subtasks, PlanSubtask{ID: string(rune('a' + i)), Files: f, Instructions: "Write it."})
		}
		return p
	}
	repo := t.TempDir()
	p := plan([]string{"README.md"}, []string{"cache/cache.go"}, []string{"cache/cache_test.go"})
	if id := addGoMod(p, repo); id != "b" || !slices.Contains(p.Subtasks[1].Files, "go.mod") || !strings.Contains(p.Subtasks[1].Instructions, "go.mod") {
		t.Errorf("the first Go subtask should get go.mod: %q %+v", id, p.Subtasks)
	}
	if id := addGoMod(p, repo); id != "" {
		t.Errorf("a second go.mod was added to %q", id)
	}
	if id := addGoMod(plan([]string{"cache_test.go"}, []string{"cache.go"}), repo); id != "b" {
		t.Errorf("a tests-only subtask must stay that: %q", id)
	}
	if id := addGoMod(plan([]string{"main.go"}, []string{"./go.mod"}), repo); id != "" {
		t.Errorf("the plan had one: %q", id)
	}
	if id := addGoMod(plan([]string{"main.py"}), repo); id != "" {
		t.Errorf("not a Go project: %q", id)
	}
	if err := os.WriteFile(filepath.Join(repo, "old.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id := addGoMod(plan([]string{"main.go"}), repo); id != "" {
		t.Errorf("an existing project is left as it is: %q", id)
	}
	if got := usualTestCommand(repo); got != "go vet ./..." {
		t.Errorf("Go files without go.mod must still be checked, got %q", got)
	}
}

// After two calls whose thinking was thrown away, a node's model answers directly for the rest of that task only.
func TestThinkingIsTurnedOffAfterWaste(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{}}
	thinking, direct := 0, 0
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Params.NoThink {
			direct++
			return &InferenceOutput{Text: "ok", FinishReason: "stop"}, nil
		}
		thinking++
		return &InferenceOutput{FinishReason: "think_limit"}, nil
	}
	tk := agentTask(t, nil)
	call := func(tk *Task, node string) {
		t.Helper()
		if r, err := c.nodeCall(context.Background(), tk, node, llmRequest{User: "hi", MaxTokens: 1000}, false); err != nil || r.Text != "ok" {
			t.Fatalf("%+v %v", r, err)
		}
	}
	for range 5 {
		call(tk, "n1")
	}
	if thinking != maxThinkCuts || direct != 5 {
		t.Errorf("%d thinking calls and %d direct ones, want %d and 5", thinking, direct, maxThinkCuts)
	}
	call(tk, "n2")
	if thinking != maxThinkCuts+1 {
		t.Error("another node's model may still think")
	}
	call(agentTask(t, nil), "n1")
	if thinking != maxThinkCuts+2 {
		t.Error("another task may still think")
	}
}

func TestMakesProjectFile(t *testing.T) {
	for cmd, want := range map[string]bool{"go mod init cache && go test ./...": true, "npm init -y": true, "go test ./...": false, "cat go.mod": false} {
		if got := makesProjectFile.MatchString(cmd); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}

func TestAddForgottenFiles(t *testing.T) {
	repo := t.TempDir()
	for _, f := range []string{"main.go", "store.go", "README.md"} {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Files: []string{"export.go"}, Instructions: "Use `formatCents` from `store.go`.\n2. Update `main.go`'s `run` function to handle the `export` command.\nUpdate `other.go` too.\nDo not change store.go."},
		{ID: "t2", Files: []string{"README.md"}, Instructions: "Update `README.md`. It says how to change main.go."},
	}}
	if got := addForgottenFiles(p, repo); len(got) != 1 {
		t.Errorf("added %v", got)
	}
	for text, want := range map[string]bool{"Add the command to main.go.": true, "Modify the `run` function in `main.go`": true, "Edit the file main.go": true,
		"Add examples that use main.go": false, "Update the text to match main.go": false, "See main.go": false,
		"Add an exporter that formats cents with the helper in `store.go`": false, "Add a parser similar to main.go": false} {
		p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"new.go"}, Instructions: text}}}
		if got := len(addForgottenFiles(p, repo)) == 1; got != want {
			t.Errorf("%q: added %v", text, got)
		}
	}
	if want := []string{"export.go", "main.go"}; !slices.Equal(p.Subtasks[0].Files, want) || len(p.Subtasks[1].Files) != 1 {
		t.Errorf("files %v and %v, want %v and only the README", p.Subtasks[0].Files, p.Subtasks[1].Files, want)
	}
}

func TestGoPackageClash(t *testing.T) {
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "cache"), 0o755)
	if err := os.WriteFile(filepath.Join(repo, "cache", "cache.go"), []byte("package cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "cache", "a_gen.go"), []byte("//go:build ignore\n\npackage main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		file, text string
		refused    bool
	}{
		{"cache/debug.go", "package main\n", true},
		{"cache/more.go", "package cache\n", false},
		{"cache/x_test.go", "package cache_test\n", false},
		{"cache/gen.go", "//go:build ignore\n\npackage main\n", false},
		{"cmd/try/main.go", "package main\n", false},
		{"cache/notes.md", "package main\n", false},
	} {
		if got := goPackageClash(repo, c.file, c.text); (got != "") != c.refused {
			t.Errorf("%s: %q", c.file, got)
		}
	}
}

func TestSubtaskGoesWhereItsFilesFit(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "tiny": "mid-14b"})
	r.c.nodes["big"].LoadPrefs, r.c.nodes["tiny"].LoadPrefs = &ModelLoad{Ctx: 65536}, &ModelLoad{Ctx: 4096}
	os.MkdirAll(r.task.repoDir(), 0o755)
	if err := os.WriteFile(filepath.Join(r.task.repoDir(), "dice.py"), []byte(strings.Repeat("x = 1\n", 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	all := []nodeScore{{ID: "big"}, {ID: "tiny"}}
	tiny := all[1:]
	if got := r.c.roomyNodes(r.task, r.spec, tiny, all, 0); len(got) != 0 {
		t.Errorf("6 KB do not fit in 4096 tokens beside the answer: %v", got)
	}
	if got := r.c.roomyNodes(r.task, r.spec, all, all, 0); len(got) != 1 || got[0].ID != "big" {
		t.Errorf("want only the roomy node: %v", got)
	}
	if got := r.c.roomyNodes(r.task, r.spec, tiny, tiny, 0); len(got) != 1 {
		t.Error("with no roomy node ready there is nothing to wait for")
	}
	if got := r.c.roomyNodes(r.task, r.spec, tiny, all, weakWait); len(got) != 1 {
		t.Error("the wait must end")
	}
	strong := []nodeScore{{ID: "big", Tier: tierSmall}, {ID: "tiny", Tier: tierLarge}}
	if got := r.c.roomyNodes(r.task, r.spec, strong, strong, 0); len(got) != 2 {
		t.Errorf("room does not make a small model the better choice: %v", got)
	}
	if got := r.c.roomyNodes(r.task, PlanSubtask{ID: "n", Files: []string{"new.py"}}, tiny, all, 0); len(got) != 1 {
		t.Error("a new file needs no room for old text")
	}
	// In a large project the worker sees only the declarations of what it builds on.
	if err := os.WriteFile(filepath.Join(r.task.repoDir(), "large.py"), []byte("def roll():\n"+strings.Repeat("    x = 1\n", 8000)), 0o644); err != nil {
		t.Fatal(err)
	}
	r.task.Plan.Subtasks = append(r.task.Plan.Subtasks, PlanSubtask{ID: "l", Files: []string{"large.py"}})
	if got := r.c.roomyNodes(r.task, PlanSubtask{ID: "n", Files: []string{"new.py"}, DependsOn: []string{"l"}}, tiny, all, 0); len(got) != 1 {
		t.Error("declarations of a large file fit anywhere")
	}
}

// A model that twice leaves the file out hands the subtask to a stronger one instead of trying a third time.
func TestWeakModelHandsOver(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "small": "small-1b"})
	r.spec.Difficulty = "easy"
	r.task.Plan.Subtasks[0].Difficulty = "easy"
	r.task.Subtasks[0].Status = "pending"
	r.c.nodes["small"].Bench.TokPerSec = 90
	var asked []string
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		asked = append(asked, node)
		if node == "small" {
			return &InferenceOutput{Text: "Sure, here is how.", FinishReason: "stop"}, nil
		}
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nroll = 4\n<<<END>>>", FinishReason: "stop"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.c.executeTask(ctx, r.task)
	if len(asked) < 3 || !slices.Equal(asked[:3], []string{"small", "small", "big"}) {
		t.Errorf("asked %v\n%s", asked, r.logs())
	}
	if got := r.written(t); got != "roll = 4\n" {
		t.Errorf("wrote %q", got)
	}
}

// A mockup plan may only have its mockup files, so nothing is added to it: it would be refused for a file it never listed.
func TestMockupPlanGetsNoExtraFiles(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	tk := r.task
	tk.Planner, tk.Status, tk.Round, tk.Plan, tk.Subtasks, tk.Mockup = "node:n1", "planning", 1, nil, nil, true
	tk.Messages = []TaskMessage{{ID: "m1", Round: 1, Role: "user", Kind: "text", Text: "show me a sticky header"}}
	r.c.tasks = map[string]*Task{tk.ID: tk}
	os.MkdirAll(tk.repoDir(), 0o755)
	if err := os.WriteFile(filepath.Join(tk.repoDir(), "index.html"), []byte("<h1>x</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{Text: `{"title":"Header","summary":"s","language":"html","subtasks":[
			{"id":"t1","title":"a","files":["mockups/a.html"],"instructions":"Change the header in index.html to a sticky bar."},
			{"id":"t2","title":"b","files":["mockups/b.html"],"instructions":"Change the header in index.html to a side bar."}]}`}, nil
	}
	r.c.startTask(tk, r.c.planTask)
	t.Cleanup(func() { stopTaskAndWait(tk) })
	for range 300 {
		tk.mu.Lock()
		status, plan := tk.Status, tk.Plan
		tk.mu.Unlock()
		if status == "awaiting_approval" {
			if got := plan.Subtasks[0].Files; len(got) != 1 {
				t.Errorf("files %v", got)
			}
			return
		}
		if status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the plan was not accepted: %s", r.logs())
}
