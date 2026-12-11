package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The tray may be allowed to list the node's folder without being allowed to open node.json, so it
// checks for the file by name.
func TestDirHasFile(t *testing.T) {
	d := t.TempDir()
	if dirHasFile(d, "node.json") {
		t.Fatal("found a file that is not there")
	}
	os.WriteFile(filepath.Join(d, "node.json"), []byte("{}"), 0o600)
	os.Mkdir(filepath.Join(d, "other.json"), 0o700)
	if !dirHasFile(d, "node.json") || dirHasFile(d, "other.json") || dirHasFile(filepath.Join(d, "nope"), "node.json") {
		t.Fatal("dirHasFile is wrong")
	}
}

// On a Mac the node's folder is mode 0711: the menu bar item (another user) can pass through but not
// list it, and must still find node.json (2026-12-11 hand test: "no node config ... join first").
func TestDirHasFileWithoutListing(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can list any folder")
	}
	d := t.TempDir()
	os.WriteFile(filepath.Join(d, "node.json"), []byte("{}"), 0o600)
	if err := os.Chmod(d, 0o311); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(d, 0o700)
	if _, err := os.ReadDir(d); err == nil {
		t.Skip("this system lets the owner list a folder without the read bit")
	}
	if !dirHasFile(d, "node.json") {
		t.Fatal("node.json not found in a folder that can be passed through but not listed")
	}
}

// A copy the service does not trust (planted by another account, review P2-16) is never picked as the
// program to start, even when it carries the highest version.
func TestSelectTargetSkipsUntrustedCopies(t *testing.T) {
	agent := t.TempDir()
	for _, v := range []string{"99.0.0", "98.0.0"} {
		os.WriteFile(filepath.Join(agent, agentBinaryName(v)), []byte("x"), 0o755)
	}
	old := trustedCopy
	defer func() { trustedCopy = old }()
	trustedCopy = func(p string) bool { return filepath.Base(p) != agentBinaryName("99.0.0") }
	c, ok := selectTarget(agent)
	if !ok || c.version != "98.0.0" {
		t.Fatalf("got %+v %v, want 98.0.0", c, ok)
	}
	trustedCopy = func(string) bool { return false }
	if c, ok := selectTarget(agent); ok {
		t.Fatalf("no copy is trusted, but %s was chosen", c.version)
	}
}

// A pinned rollback copy the service does not trust must not be started and must not cost the rollback
// state (the pin and held/ stay for a person to look at).
func TestUntrustedPinnedCopyKeepsRollbackState(t *testing.T) {
	agent := t.TempDir()
	for _, v := range []string{"99.0.0", "98.0.0"} {
		os.WriteFile(filepath.Join(agent, agentBinaryName(v)), []byte("x"), 0o755)
	}
	os.WriteFile(pinPath(agent), []byte("98.0.0\n"), 0o644)
	os.MkdirAll(heldDir(agent), 0o755)
	old := trustedCopy
	defer func() { trustedCopy = old }()
	trustedCopy = func(p string) bool { return filepath.Base(p) != agentBinaryName("98.0.0") }
	if c, ok := selectTarget(agent); ok {
		t.Fatalf("started %s although the pinned copy is untrusted", c.version)
	}
	if _, err := os.Stat(pinPath(agent)); err != nil {
		t.Fatal("the pin was deleted")
	}
	if _, err := os.Stat(heldDir(agent)); err != nil {
		t.Fatal("held/ was deleted")
	}
}
