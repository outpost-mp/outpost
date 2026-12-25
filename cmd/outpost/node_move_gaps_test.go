package main

import (
	"crypto/tls"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// `outpost repin` checks the new address first, and the running node may save a new fingerprint or address in that time:
// repin changes only what it was asked to.
func TestRepinKeepsWhatTheNodeSavedMeanwhile(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "node.json")
	var meanwhile func()
	srv := httptest.NewUnstartedServer(http.NotFoundHandler())
	srv.TLS = &tls.Config{GetConfigForClient: func(*tls.ClientHelloInfo) (*tls.Config, error) { meanwhile(); return nil, nil }}
	srv.StartTLS()
	defer srv.Close()
	pin, newPin := certFingerprint(srv.Certificate().Raw), strings.Repeat("ab", 32)
	was := NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: pin, NodeID: "nd_1", NodeKey: "k"}
	for name, tc := range map[string]struct {
		file NodeConfig // written while the address is checked
		args []string
		want NodeConfig
	}{
		"a new fingerprint": {NodeConfig{was.Controller, newPin, "nd_1", "k", ""}, nil, NodeConfig{srv.URL, newPin, "nd_1", "k", ""}},
		"another address":   {NodeConfig{"https://192.0.2.7:8443", pin, "nd_1", "k", ""}, nil, NodeConfig{srv.URL, pin, "nd_1", "k", ""}},
		"the fingerprint was given, too": {NodeConfig{was.Controller, newPin, "nd_1", "k", ""}, []string{"--fingerprint", strings.ToUpper(pin)},
			NodeConfig{srv.URL, pin, "nd_1", "k", ""}},
		"nothing": {was, nil, NodeConfig{srv.URL, pin, "nd_1", "k", ""}},
	} {
		if err := writeNodeConfig(p, was); err != nil {
			t.Fatal(err)
		}
		meanwhile = func() { _ = writeNodeConfig(p, tc.file) }
		if err := runRepin(append([]string{"--data", dir, "--controller", srv.URL}, tc.args...)); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got, _, err := readNodeConfig(p); err != nil || got != tc.want {
			t.Errorf("%s: %+v (%v), want %+v", name, got, err, tc.want)
		}
	}
	for _, args := range [][]string{{"--fingerprint", "abcd"}, {"--fingerprint", strings.Repeat("a", 65)}} {
		if err := runRepin(append([]string{"--data", dir}, args...)); err == nil {
			t.Errorf("%v was taken", args)
		}
	}
	if err := runRepin([]string{"--data", t.TempDir(), "--fingerprint", pin}); err == nil || !strings.Contains(err.Error(), "no node config") {
		t.Errorf("a folder without a node: %v", err)
	}
}

// Only a whole node.json says who this node was: a damaged one leaves the word to its second copy.
func TestWhoTheNodeWasBefore(t *testing.T) {
	dir := t.TempDir()
	if joinedBeforeIn(dir) != nil {
		t.Error("a node in an empty folder")
	}
	whole := NodeConfig{Controller: "https://192.0.2.1:8443", Fingerprint: strings.Repeat("ab", 32), NodeID: "nd_1", NodeKey: "k"}
	if err := writeNodeConfig(filepath.Join(dir, "node.json.bak"), whole); err != nil {
		t.Fatal(err)
	}
	if got := joinedBeforeIn(dir); got == nil || *got != whole {
		t.Errorf("the second copy alone: %+v", got)
	}
	for _, damaged := range []string{"", "{", `{"node_id":""}`} {
		if err := os.WriteFile(filepath.Join(dir, "node.json"), []byte(damaged), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := joinedBeforeIn(dir); got == nil || got.NodeID != "nd_1" {
			t.Errorf("%q in node.json: %+v", damaged, got)
		}
	}
}

// The controller start a node saw last is read back only whole and only for the same node.
func TestLineOfTheControllerAtItsLimits(t *testing.T) {
	n := &Node{dataDir: t.TempDir(), cfg: NodeConfig{NodeID: "nd_1"}}
	longest := strings.Repeat("x", 64)
	if n.keepLine(longest); n.sawLine() != longest {
		t.Errorf("64 characters: %q", n.sawLine())
	}
	for _, text := range []string{"", "nd_1", "nd_1 " + longest + "x\n", "nd_2 abc\n"} {
		if err := os.WriteFile(n.linePath(), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if got := n.sawLine(); got != "" {
			t.Errorf("%q in the file: %q", text, got)
		}
	}
}
