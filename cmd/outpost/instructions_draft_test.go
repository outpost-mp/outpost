package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestDraftPrompt(t *testing.T) {
	dir := t.TempDir()
	if draftPrompt(dir, 5000) != "" {
		t.Fatal("an empty project must give no prompt")
	}
	os.WriteFile(filepath.Join(dir, "README.md"), []byte("# Dice\nRolls dice.\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module dice\n\ngo 1.22\n"), 0o644)
	os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\n"), 0o644)
	p := draftPrompt(dir, 5000)
	for _, want := range []string{"Project files:", "main.go", "--- README.md ---", "Rolls dice", "--- go.mod ---", "module dice"} {
		if !strings.Contains(p, want) {
			t.Errorf("prompt lacks %q:\n%s", want, p)
		}
	}
	if small := draftPrompt(dir, 600); len(small) > 1200 {
		t.Errorf("budget ignored: %d chars", len(small))
	}
}

func TestCleanDraft(t *testing.T) {
	if got := cleanDraft("```markdown\n- use tabs\n```\n"); got != "- use tabs" {
		t.Fatalf("fence not stripped: %q", got)
	}
	if got := cleanDraft("- plain"); got != "- plain" {
		t.Fatal(got)
	}
	if got := len(cleanDraft(strings.Repeat("x", 20000))); got != maxInstructions {
		t.Fatalf("clip gave %d", got)
	}
}
