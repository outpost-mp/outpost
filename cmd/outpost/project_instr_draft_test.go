package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInstrDraftInput(t *testing.T) {
	dir := t.TempDir()
	repo := filepath.Join(dir, "repo")
	os.MkdirAll(repo, 0o755)
	os.WriteFile(filepath.Join(repo, "go.mod"), []byte("module example.local/app\n\ngo 1.24\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "main.go"), []byte("package main\n"), 0o644)
	os.WriteFile(filepath.Join(repo, "CLAUDE.md"), []byte("Never touch vendor/.\n"), 0o644)
	p := &Project{dir: dir, TestCommand: "go test ./...", Instructions: "Use tabs."}
	in := instrDraftInput(p)
	for _, want := range []string{"go test ./...", "Use tabs.", "main.go", "--- go.mod ---", "module example.local/app", "--- CLAUDE.md ---", "Never touch vendor/."} {
		if !strings.Contains(in, want) {
			t.Errorf("input lacks %q:\n%s", want, in)
		}
	}
	if strings.Contains(in, "--- README.md ---") {
		t.Error("a missing file must not be listed")
	}
	if len(in) > instrDraftBudget+6000 {
		t.Errorf("input too long: %d", len(in))
	}
}

func TestCleanInstrDraft(t *testing.T) {
	got := cleanInstrDraft("```\n- Use Go 1.24\n- Tests: go test ./...  \n```")
	if got != "- Use Go 1.24\n- Tests: go test ./..." {
		t.Fatalf("got %q", got)
	}
	if long := cleanInstrDraft(strings.Repeat("- x\n", 5000)); len(long) > maxInstructions {
		t.Fatalf("not clipped: %d", len(long))
	}
	if cleanInstrDraft("  \n") != "" {
		t.Fatal("blank stays blank")
	}
}
