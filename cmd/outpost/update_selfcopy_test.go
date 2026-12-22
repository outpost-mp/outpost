package main

import (
	"os"
	"path/filepath"
	"testing"
)

// UP-2: a half-written copy left as outpost-<version>.tmp is not an installed version. On Linux and
// macOS (no file extension) it used to be listed as version "<version>.tmp", which sorts above the
// real one, so it was started at every launch.
func TestLeftoverTmpCopyIsNotAVersion(t *testing.T) {
	agent := t.TempDir()
	real := filepath.Join(agent, agentBinaryName("99.0.0"))
	os.WriteFile(real, []byte("x"), 0o755)
	os.WriteFile(real+".tmp", []byte("half"), 0o755)
	os.WriteFile(filepath.Join(agent, "outpost-99.0.0.tmp"), []byte("half"), 0o755)
	os.WriteFile(filepath.Join(agent, "outpost-99.5.0.tmp"), []byte("half"), 0o755)
	copies := installedCopies(agent)
	if len(copies) != 1 || copies[0].version != "99.0.0" {
		t.Fatalf("installed copies %+v, want only 99.0.0", copies)
	}
	if c, ok := selectTarget(agent); !ok || c.path != real {
		t.Fatalf("target %+v %v, want %s", c, ok, real)
	}
}

// The temporary file of a self copy has a name no release lists, is renamed into place on success and
// is removed when the copy cannot be finished.
func TestCopyIntoAgentDirLeavesNothingBehind(t *testing.T) {
	agent := t.TempDir()
	src := filepath.Join(t.TempDir(), "src")
	os.WriteFile(src, []byte("binary"), 0o755)
	copyIntoAgentDir(src, agent, agentBinaryName("98.0.0"))
	if copies := installedCopies(agent); len(copies) != 1 || copies[0].version != "98.0.0" {
		t.Fatalf("copies %+v", copies)
	}
	// The rename fails: the destination is a folder with something in it.
	blocked := agentBinaryName("97.0.0")
	os.MkdirAll(filepath.Join(agent, blocked, "sub"), 0o755)
	copyIntoAgentDir(src, agent, blocked)
	entries, _ := os.ReadDir(agent)
	for _, e := range entries {
		if e.Name() != agentBinaryName("98.0.0") && e.Name() != blocked {
			t.Errorf("left behind: %s", e.Name())
		}
	}
	if copies := installedCopies(agent); len(copies) != 1 {
		t.Fatalf("copies after a failed copy %+v", copies)
	}
}
