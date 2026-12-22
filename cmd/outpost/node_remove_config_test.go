package main

import (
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
