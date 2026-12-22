package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// NC-2: a node removed in the web UI must not come back from the copy kept beside node.json.
func TestRemovedNodeLeavesNoConfigToRestore(t *testing.T) {
	cfgPath := filepath.Join(t.TempDir(), "node.json")
	// Two saves (a join, then a new certificate pin): the second keeps the first as node.json.bak.
	if err := writeNodeConfig(cfgPath, NodeConfig{Controller: "https://192.0.2.10:8443", NodeID: "nd_1", NodeKey: "k1", Fingerprint: "aa"}); err != nil {
		t.Fatal(err)
	}
	if err := writeNodeConfig(cfgPath, NodeConfig{Controller: "https://192.0.2.10:8443", NodeID: "nd_1", NodeKey: "k1", Fingerprint: "bb"}); err != nil {
		t.Fatal(err)
	}
	var cfg NodeConfig
	if _, err := readWithBackup(cfgPath+".bak", func(b []byte) error { return nil }); err != nil {
		t.Fatalf("test set-up: no kept copy beside the config: %v", err)
	}
	if nodeConfigMissing(cfgPath) {
		t.Fatal("a joined node has a config")
	}
	removeNodeConfig(cfgPath)
	if !nodeConfigMissing(cfgPath) {
		t.Fatal("after removal the next start would still find a config")
	}
	if usedBak, err := readWithBackup(cfgPath, func(b []byte) error { cfg = NodeConfig{NodeKey: "restored"}; return nil }); err == nil || usedBak || cfg.NodeKey != "" {
		t.Fatalf("the removed node's config was restored from the kept copy (used copy %v, err %v)", usedBak, err)
	}
}

// Removed in the web UI, a node must stay stopped: its service starts it again after any other exit, and every few
// seconds was how it went on for good. A missing config alone (a disk not mounted yet) must still be tried again.
func TestRemovedNodeStaysStopped(t *testing.T) {
	if dir := os.Getenv("OUTPOST_TEST_REMOVED_NODE"); dir != "" {
		if err := runNode([]string{"--data", dir}); err != nil {
			os.Exit(1)
		}
		os.Exit(0)
	}
	dir := t.TempDir()
	cfgPath := filepath.Join(dir, "node.json")
	start := func() int {
		cmd := exec.Command(os.Args[0], "-test.run=^TestRemovedNodeStaysStopped$")
		cmd.Env = append(os.Environ(), "OUTPOST_TEST_REMOVED_NODE="+dir)
		_ = cmd.Run()
		return cmd.ProcessState.ExitCode()
	}
	if got := start(); got != 1 {
		t.Fatalf("no config: exit %d, want 1 so the service tries again", got)
	}
	if err := writeNodeConfig(cfgPath, NodeConfig{NodeID: "nd_x"}); err != nil {
		t.Fatal(err)
	}
	markNodeRemoved(cfgPath)
	if got, want := start(), quitCode(); got != want {
		t.Fatalf("removed: exit %d, want %d (stay stopped)", got, want)
	}
	if err := writeNodeConfig(cfgPath, NodeConfig{NodeID: "nd_y"}); err != nil {
		t.Fatal(err)
	}
	if nodeWasRemoved(cfgPath) {
		t.Fatal("a node that joined again still counts as removed")
	}
}
