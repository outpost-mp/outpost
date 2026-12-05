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
