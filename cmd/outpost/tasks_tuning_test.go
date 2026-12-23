package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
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
