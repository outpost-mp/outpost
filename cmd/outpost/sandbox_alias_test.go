package main

import (
	"os"
	"testing"
)

// The test binary doubles as the sandbox child, the same way the real binary
// does (main.go dispatches "sandbox-child"). Node exec tests that run with the
// sandbox on re-execute this binary, so without this they would re-run the
// whole suite instead of the child.
func TestMain(m *testing.M) {
	if len(os.Args) > 1 && os.Args[1] == "sandbox-child" {
		runSandboxChild(os.Args[2:])
		return
	}
	// Tests delete their temporary folders as soon as they end; a state file
	// still being written in the background would break that, so tests write
	// in place. asyncwrite_test.go tests the background writer directly.
	asyncStateWrites = false
	autoTitleOff = true // chat tests count the model calls; chat_title_test.go turns it on
	// The fit and placement tests use the small Qwen2.5-Coder models as stand-ins for "a coding model that
	// fits a small node"; the catalog hides them from suggestions (hidden_models_test.go checks that).
	for i := range modelCatalog {
		modelCatalog[i].Hidden = false
	}
	os.Exit(m.Run())
}

func TestWithSandboxNote(t *testing.T) {
	out := &ExecOutput{SandboxDenied: true, SandboxNote: "net off"}
	if got := withSandboxNote("boom", out); got == "boom" {
		t.Errorf("note missing: %q", got)
	}
	if withSandboxNote("boom", &ExecOutput{}) != "boom" || withSandboxNote("boom", nil) != "boom" {
		t.Error("no note expected when the sandbox did not block anything")
	}
}
