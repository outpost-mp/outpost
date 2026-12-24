//go:build linux

package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// The child half of TestEngineStatusReadsNoFileTheNodeCannot: it gives up root, so it runs in a process of its own.
func TestEngineStatusAsRootChild(t *testing.T) {
	data := os.Getenv("OUTPOST_TEST_ENGINE_STATUS")
	if data == "" {
		t.Skip("run by TestEngineStatusReadsNoFileTheNodeCannot")
	}
	var out strings.Builder
	err := runEngineCmd([]string{"status", "--data", data}, &out)
	t.Logf("status said: %s (error: %v)", out.String(), err)
}

// `sudo outpost engine status` must not read a file with root's rights because engine.json, which the node's own
// account can write, names it as the key file, nor send it to the address named there.
func TestEngineStatusReadsNoFileTheNodeCannot(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the fault is root reading a file for another account")
	}
	const nobody = 65534
	var mu sync.Mutex
	var sent []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		sent = append(sent, r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = w.Write([]byte(`{"data":[{"id":"m"}]}`))
	}))
	defer srv.Close()

	secret := filepath.Join(t.TempDir(), "root-only") // t.TempDir is root's alone: the node's account cannot enter it
	if err := os.WriteFile(secret, []byte("only-root-may-read-this\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	data, err := os.MkdirTemp("", "outpost-node-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(data) })
	// node.json stays root's: `sudo outpost repin` used to leave it so, and the account that owns the folder can give
	// any file of root's in it that name. The folder's owner is what says which account the node runs as.
	if err := os.WriteFile(filepath.Join(data, "node.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(data, "engine.json") // what someone with the node's account wrote
	if err := os.WriteFile(engine, []byte(`{"url":"`+srv.URL+`","key_file":"`+secret+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(engine, nobody, nobody); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(data, nobody, nobody); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(data, 0o755); err != nil {
		t.Fatal(err)
	}
	// The test program may sit in a folder only root can enter: the child starts as root and gives its rights up itself.
	cmd := exec.Command(os.Args[0], "-test.run=^TestEngineStatusAsRootChild$", "-test.v")
	cmd.Env = append(os.Environ(), "OUTPOST_TEST_ENGINE_STATUS="+data)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("child: %v\n%s", err, out)
	}
	mu.Lock()
	defer mu.Unlock()
	for _, a := range sent {
		if strings.Contains(a, "only-root-may-read-this") {
			t.Fatalf("the command read root's file and sent it to the address in engine.json\n%s", out)
		}
	}
	if !strings.Contains(string(out), "key file cannot be read") {
		t.Fatalf("status should say that the node cannot read the key file, got:\n%s", out)
	}
}

// `sudo outpost repin` for a node that runs as an ordinary account must leave node.json readable by that account.
func TestRepinAsRootKeepsTheNodesOwner(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const nobody = 65534
	data := t.TempDir()
	if err := os.Chown(data, nobody, nobody); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(data, "node.json")
	if err := writeNodeConfig(p, NodeConfig{Controller: "https://192.0.2.10:8443", NodeID: "n", NodeKey: "k", Fingerprint: strings.Repeat("a", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := runRepin([]string{"--data", data, "--fingerprint", strings.Repeat("b", 64)}); err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{p, p + ".bak"} {
		st, err := os.Lstat(f)
		if err != nil {
			t.Fatal(err)
		}
		if uid, _, _ := fileOwner(st); uid != nobody {
			t.Errorf("%s belongs to uid %d after the command; the node (uid %d) cannot read it", f, uid, nobody)
		}
	}
}
