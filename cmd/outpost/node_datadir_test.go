package main

import (
	"os"
	"path/filepath"
	"testing"
)

// SB-9: a node started with a relative --data must use absolute folders (the sandbox rules depend on it).
func TestAbsDataDir(t *testing.T) {
	wd, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	got := absDataDir(filepath.Join(".outpost", "node"))
	if !filepath.IsAbs(got) || got != filepath.Join(wd, ".outpost", "node") {
		t.Fatalf("absDataDir = %q, want it under %q", got, wd)
	}
	abs := filepath.Join(t.TempDir(), "node")
	if got := absDataDir(abs); got != abs {
		t.Fatalf("an absolute folder changed: %q", got)
	}
}
