package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPromptWasCut(t *testing.T) {
	if promptWasCut("fine") || !promptWasCut("x\n…(truncated)\n") || !promptWasCut("(omitted to fit the context window)") {
		t.Fatal("cut detection wrong")
	}
}

func TestExistingFilesWarning(t *testing.T) {
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "big.go"), []byte(strings.Repeat("x", 40000)), 0o644)
	spec := PlanSubtask{ID: "s1", Files: []string{"big.go", "new.go"}}
	if w := existingFilesWarning(dir, spec, 60000); w == "" {
		t.Fatal("40 KB into a 30 KB share should warn")
	}
	if w := existingFilesWarning(dir, spec, 200000); w != "" {
		t.Fatalf("fits, got %q", w)
	}
}

// restOfProject shortens large files to its own limit whatever the context, so that is no reason to say the model's
// context is too small (a 22 KB project got the warning on a node with a 64K context).
func TestAShortenedOtherFileIsNoContextWarning(t *testing.T) {
	r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, sub("s1", []string{"a.py"}))
	writeAt(t, filepath.Join(r.task.repoDir(), "data.txt"), strings.Repeat("row\n", 2000))
	r.c.executeTask(shortCtx(t), r.task)
	if !strings.Contains(r.asks["s1"], "data.txt (shortened)") || !strings.Contains(r.asks["s1"], "…(truncated)") {
		t.Fatalf("the worker was not shown a shortened file:\n%s", r.asks["s1"])
	}
	if strings.Contains(r.logs(), "some file content was cut") {
		t.Errorf("warned:\n%s", r.logs())
	}
}
