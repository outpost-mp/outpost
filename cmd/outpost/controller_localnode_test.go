package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestLocalNodeURL(t *testing.T) {
	for in, want := range map[string]string{
		":8443": "https://127.0.0.1:8443", "0.0.0.0:9000": "https://127.0.0.1:9000",
		"192.0.2.5:8443": "https://192.0.2.5:8443", "garbage": "https://127.0.0.1:8443",
	} {
		if got := localNodeURL(in); got != want {
			t.Errorf("localNodeURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestLocalNodeRAM(t *testing.T) {
	if got := localNodeRAM(16 << 30); got != 14<<30 {
		t.Errorf("16 GiB -> %d", got)
	}
	if got := localNodeRAM(3 << 30); got != (3<<30)/2 {
		t.Errorf("3 GiB -> %d", got)
	}
}

func TestEnsureLocalNodeRec(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, listen: ":8443", fingerprint: "ab"}
	id1, err := c.ensureLocalNodeRec()
	if err != nil {
		t.Fatal(err)
	}
	var cfg NodeConfig
	if _, err := readWithBackup(filepath.Join(c.localNodeDir(), "node.json"), func(b []byte) error { return json.Unmarshal(b, &cfg) }); err != nil {
		t.Fatal(err)
	}
	if cfg.NodeID != id1 || cfg.Controller != "https://127.0.0.1:8443" || cfg.Fingerprint != "ab" {
		t.Fatalf("bad config %+v", cfg)
	}
	if c.nodes[id1].KeyHash != hashSecret("node", cfg.NodeKey) || !c.nodes[id1].Local {
		t.Fatal("record does not match the config")
	}
	id2, _ := c.ensureLocalNodeRec()
	if id2 != id1 || len(c.nodes) != 1 {
		t.Fatal("a second call must reuse the same record")
	}
	if c.updateCandidateLocked(c.nodes[id1]) != nil {
		t.Fatal("the built-in node is not offered updates")
	}
	_ = os.RemoveAll(c.dataDir)
}
