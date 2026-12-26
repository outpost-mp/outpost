//go:build linux || darwin

package main

import (
	"os"
	"path/filepath"
	"testing"
)

// The tray that is already running changes to the node's version after an update, once for each version.
func TestTrayFollowsTheNodesVersion(t *testing.T) {
	dir := t.TempDir()
	agent := filepath.Join(dir, "agent")
	if err := os.MkdirAll(agent, 0o755); err != nil {
		t.Fatal(err)
	}
	next := filepath.Join(agent, agentBinaryName("99.0.0"))
	if err := os.WriteFile(next, []byte("x"), 0o755); err != nil {
		t.Fatal(err)
	}
	var ran []string
	old := execProgram
	t.Cleanup(func() { execProgram = old })
	execProgram = func(path string, argv, _ []string) error {
		ran = append(ran, path)
		if len(argv) != 4 || argv[1] != "tray" || argv[3] != dir {
			t.Errorf("started with %q", argv)
		}
		return os.ErrPermission // a real one does not come back
	}
	tr := &trayApp{dataDir: dir, args: []string{"--data", dir}}
	for _, v := range []string{Version, "99.0.0", "99.0.0"} {
		tr.follow(v)
	}
	if len(ran) != 1 || ran[0] != next {
		t.Errorf("started %q, want %s once", ran, next)
	}
}
