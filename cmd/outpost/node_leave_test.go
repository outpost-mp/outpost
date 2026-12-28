package main

import (
	"os"
	"path/filepath"
	"strconv"
	"testing"
)

// A node that joins another controller without being removed from the first (the tray's "Join a different
// controller", or a new join code given to the install command) must not carry over what the first cluster kept on
// it: the key an admin there typed for an attached server, the chats' saved caches, the task caches, and what to
// load and lend.
func TestJoiningAnotherControllerWipesTheOldClustersThings(t *testing.T) {
	dir := t.TempDir()
	n := &Node{dataDir: dir, cfg: NodeConfig{NodeID: "node-one", NodeKey: "k1", Controller: "https://192.0.2.10:8443"}}
	put := func(rel, text string) string {
		t.Helper()
		p := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	fill := func() []string {
		key := put("engine.key", "typed-in-the-old-web-ui\n")
		return []string{
			key,
			put("engine.json", `{"url":"http://127.0.0.1:8000","key_file":`+strconv.Quote(key)+`}`),
			put(filepath.Join("kvcache", "0123456789abcdef0123456789abcdef.kv"), "sealed"),
			put(filepath.Join("cache", "task1", "gomod", "x"), "x"),
			n.rpcConfigPath(), n.autoloadPath(),
		}
	}
	old := fill()
	put(filepath.Join("llama", "rpc.json"), "{}")
	put(filepath.Join("llama", "autoload.json"), `{"name":"m"}`)
	model := put(filepath.Join("models", "m", "m.gguf"), "weights")

	n.leaveOldCluster() // the first start that knows the check: nothing says there was another join
	for _, p := range old {
		if _, err := os.Stat(p); err != nil {
			t.Fatalf("the first start must keep %s: %v", p, err)
		}
	}
	n.leaveOldCluster() // an ordinary restart
	if _, err := os.Stat(old[0]); err != nil {
		t.Fatalf("a restart of the same node must keep the typed key: %v", err)
	}

	n.cfg = NodeConfig{NodeID: "node-two", NodeKey: "k2", Controller: "https://192.0.2.20:8443"}
	n.otherCfg = &NodeConfig{NodeID: "node-one"} // the two copies of node.json differ: which join holds is not known yet
	n.leaveOldCluster()
	if _, err := os.Stat(old[0]); err != nil {
		t.Fatalf("nothing may be wiped while the copies of node.json differ: %v", err)
	}
	n.otherCfg = nil
	if err := os.WriteFile(n.joinedAsPath(), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	n.leaveOldCluster() // an emptied file says nothing about another join
	if _, err := os.Stat(old[0]); err != nil {
		t.Fatalf("an empty joined-as must not wipe anything: %v", err)
	}
	if err := os.WriteFile(n.joinedAsPath(), []byte("node-one\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	n.leaveOldCluster() // the start after joining another controller
	for _, p := range old {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s of the cluster the node left is still there", p)
		}
	}
	if _, err := os.Stat(model); err != nil {
		t.Errorf("models stay on the node: %v", err)
	}
	if b, _ := os.ReadFile(n.joinedAsPath()); string(b) != "node-two\n" {
		t.Errorf("joined-as holds %q", b)
	}
}
