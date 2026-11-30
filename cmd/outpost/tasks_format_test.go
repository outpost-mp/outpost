package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func formatController(t *testing.T, fmtCmd string) (*Controller, *Task) {
	c := &Controller{projects: map[string]*Project{}}
	c.projects["p1"] = &Project{ID: "p1", FormatCommand: fmtCmd, slot: make(chan struct{}, 1)}
	task := &Task{ID: "t1", dir: t.TempDir(), ProjectID: "p1"}
	os.MkdirAll(task.repoDir(), 0o755)
	return c, task
}

func TestEffectiveTestCommand(t *testing.T) {
	c, task := formatController(t, "")
	plan := &Plan{TestCommand: " go test ./... "}
	if cmd, f := c.effectiveTestCommand(task, plan); cmd != "go test ./..." || f != "" {
		t.Fatalf("no check: %q %q", cmd, f)
	}
	c, task = formatController(t, ` test -z "$(gofmt -l .)" `)
	os.WriteFile(filepath.Join(task.repoDir(), "a_test.go"), []byte("package a\n"), 0o644)
	cmd, f := c.effectiveTestCommand(task, plan)
	if cmd != `test -z "$(gofmt -l .)" && go test ./...` || f != `test -z "$(gofmt -l .)"` {
		t.Fatalf("check in front: %q %q", cmd, f)
	}
	if cmd, _ := c.effectiveTestCommand(task, &Plan{}); cmd != f {
		t.Fatalf("a plan with no tests still gets the check: %q", cmd)
	}
	// A project with a test runner but no test files runs only the check.
	os.Remove(filepath.Join(task.repoDir(), "a_test.go"))
	if cmd, _ := c.effectiveTestCommand(task, plan); cmd != f {
		t.Fatalf("no test files: %q", cmd)
	}
	if got := withFormatNote("a && b", f); !strings.Contains(got, "format/lint check") || withFormatNote("x", "") != "x" {
		t.Fatalf("note: %q", got)
	}
}
