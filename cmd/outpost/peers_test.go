package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func peerNode(models ...string) *NodeRec {
	h := &Hello{Peer: &PeerInfo{Port: 8444, Fingerprint: "ab"}}
	for _, m := range models {
		h.Models = append(h.Models, ModelInfo{Name: m})
	}
	return &NodeRec{Hello: h}
}

func TestPickPeers(t *testing.T) {
	c := &Controller{
		nodes: map[string]*NodeRec{
			"self": peerNode("m"), "idle": peerNode("m"), "busy": peerNode("m"),
			"nomodel": peerNode("other"), "offline": peerNode("m"), "bad": peerNode("m"),
			"nopeer": {Hello: &Hello{Models: []ModelInfo{{Name: "m"}}}},
		},
		conns:     map[string]*nodeConn{},
		pipelines: map[string]*pipeline{},
		lives:     map[string]*nodeLive{"bad": {peerBad: time.Now().Add(time.Hour)}},
	}
	for _, id := range []string{"self", "idle", "busy", "nomodel", "bad", "nopeer"} {
		c.conns[id] = &nodeConn{addr: "192.0.2.5:5555"}
	}
	c.pipelines["busy"] = &pipeline{}
	got := c.pickPeers("self", "m")
	if len(got) != 2 || got[0].Name != "idle" || got[1].Name != "busy" {
		t.Fatalf("peers: %+v", got)
	}
	if got[0].Addr != "192.0.2.5:8444" {
		t.Fatalf("addr %s", got[0].Addr)
	}
	c.liveLocked("bad").peerBad = time.Now().Add(-time.Second) // skip period over
	if len(c.pickPeers("self", "m")) != 3 {
		t.Fatal("expired skip should allow the node again")
	}
}

// A model file with no SHA-256 is never copied from another node: nothing is sent to the
// source or the target. With a hash, the same set-up hands out the transfer token (GD-2).
func TestCopyFromPeersNeedsHashes(t *testing.T) {
	c := sleepController(t)
	c.models = map[string]*ModelRec{}
	c.nodes["b"].Hello.Peer = &PeerInfo{Stream: true, Fingerprint: "ab", Port: 8444}
	c.nodes["b"].Hello.Models = []ModelInfo{{Name: "m"}}
	recordingNode(t, c, "a")
	source := recordingNode(t, c, "b")
	if len(c.pickPeers("a", "m")) != 1 {
		t.Fatal("test set-up: node b is not a usable source for m")
	}
	// A context that is already over stops a copy after the token went out and before the
	// wait for the node, so both calls return at once.
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	markers := 0
	grants := func() int {
		t.Helper()
		markers++
		// Messages arrive in order: once the marker is seen, every earlier one was counted.
		c.mu.Lock()
		pc := c.conns["b"]
		c.mu.Unlock()
		if err := pc.send("test.marker", struct{}{}); err != nil {
			t.Fatal(err)
		}
		n := 0
		waitFor(t, func() bool {
			n = 0
			seen := 0
			for _, typ := range source() {
				if typ == "peer.grant" {
					n++
				}
				if typ == "test.marker" {
					seen++
				}
			}
			return seen == markers
		})
		return n
	}
	m := &ModelRec{Name: "m", Files: []ModelFile{{Path: "a.gguf", Bytes: 5}}} // no SHA-256: never trust peers
	if err := c.copyFromPeers(ctx, "a", m); err != nil {
		t.Fatalf("a model with no hash: %v, want nil (not tried)", err)
	}
	if n := grants(); n != 0 {
		t.Fatalf("a model with no hash had %d transfer tokens sent to the source", n)
	}
	m.Files[0].SHA256 = strings.Repeat("ab", 32)
	if err := c.copyFromPeers(ctx, "a", m); err == nil {
		t.Fatal("test set-up: the copy with a hash was not tried")
	}
	if n := grants(); n != 2 { // handed out, then taken back
		t.Fatalf("a model with a hash: %d token messages to the source, want 2", n)
	}
}

// A node only serves files listed in a model's manifest, by validated name.
func TestResolvePeerFile(t *testing.T) {
	dir := t.TempDir()
	n := &Node{dataDir: dir}
	md := filepath.Join(n.modelsDir(), "m")
	os.MkdirAll(md, 0o755)
	os.WriteFile(filepath.Join(md, "a.gguf"), []byte("x"), 0o644)
	os.WriteFile(filepath.Join(md, "manifest.json"), []byte(`{"name":"m","files":[{"path":"a.gguf","sha256":"","bytes":1}]}`), 0o644)
	os.WriteFile(filepath.Join(md, "secret.txt"), []byte("s"), 0o644)
	if p, ok := n.resolvePeerFile("m/a.gguf"); !ok || p != filepath.Join(md, "a.gguf") {
		t.Fatalf("got %q %v", p, ok)
	}
	for _, id := range []string{"m/manifest.json", "m/secret.txt", "m/../../x", "../m/a.gguf", "m", "nope/a.gguf", "m/a.gguf.part"} {
		if _, ok := n.resolvePeerFile(id); ok {
			t.Fatalf("%q should not be served", id)
		}
	}
}

// End to end between two Node structs: node A serves, node B pushes from it,
// and a tampered copy on A is rejected and reported by name.
func TestPushModelFromPeer(t *testing.T) {
	data := make([]byte, 3<<20+17)
	for i := range data {
		data[i] = byte(i * 7)
	}
	sum := sha256.Sum256(data)
	hexSum := hex.EncodeToString(sum[:])

	serve := func(content []byte) (*Node, PeerSource) {
		a := newTestPeerNode(t)
		md := filepath.Join(a.modelsDir(), "m")
		os.MkdirAll(md, 0o755)
		os.WriteFile(filepath.Join(md, "a.gguf"), content, 0o644)
		os.WriteFile(filepath.Join(md, "manifest.json"), []byte(`{"name":"m","files":[{"path":"a.gguf","bytes":1}]}`), 0o644)
		t.Setenv("OUTPOST_PEER_PORT", "0")
		a.startPeerServer()
		info := a.peerInfo()
		if info == nil {
			t.Fatal("peer server did not start")
		}
		a.peerGrant(PeerGrant{Token: "tok", TTLSeconds: 60})
		return a, PeerSource{Name: "A", Addr: "127.0.0.1:" + strconv.Itoa(info.Port), Fingerprint: info.Fingerprint}
	}

	_, good := serve(data)
	b := newTestPeerNode(t)
	files := []ModelFile{{Path: "a.gguf", SHA256: hexSum, Bytes: int64(len(data))}}
	b.pushModel(ModelPush{Name: "m", Files: files, Peers: []PeerSource{good}, PeerToken: "tok"})
	got, err := os.ReadFile(filepath.Join(b.modelsDir(), "m", "a.gguf"))
	if err != nil || string(got) != string(data) {
		t.Fatalf("model not copied: %v", err)
	}

	bad := append([]byte(nil), data...)
	bad[1000] ^= 1
	_, evil := serve(bad)
	evil.Name = "evil"
	c := newTestPeerNode(t)
	c.pushModel(ModelPush{Name: "m", Files: files, Peers: []PeerSource{evil}, PeerToken: "tok"})
	if _, err := os.Stat(filepath.Join(c.modelsDir(), "m", "a.gguf")); err == nil {
		t.Fatal("tampered file was stored")
	}
	if _, err := os.Stat(filepath.Join(c.modelsDir(), "m", "manifest.json")); err == nil {
		t.Fatal("tampered model was registered")
	}
}

func newTestPeerNode(t *testing.T) *Node {
	n := &Node{dataDir: t.TempDir(), workRoot: t.TempDir(), stats: newStatSampler()}
	n.llama = newLlamaMgr(n)
	n.rpc = newRPCMgr(n)
	return n
}

// NC-5: while a node copies a model from another node, that source is kept awake, and no
// longer than the copy runs.
func TestPeerCopyKeepsItsSourceAwake(t *testing.T) {
	c := sleepController(t)
	c.models = map[string]*ModelRec{}
	c.nodes["b"].Hello.Peer = &PeerInfo{Stream: true, Fingerprint: "ab", Port: 8444}
	c.nodes["b"].Hello.Models = []ModelInfo{{Name: "m"}}
	c.nodes["b"].SleepAfter = c.nodes["a"].SleepAfter
	recordingNode(t, c, "a")
	recordingNode(t, c, "b")
	m := &ModelRec{Name: "m", Files: []ModelFile{{Path: "a.gguf", Bytes: 5, SHA256: strings.Repeat("ab", 32)}}}
	refusal := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.sleepRefusalLocked(c.nodes["b"], time.Now())
	}
	if got := refusal(); got != "" {
		t.Fatalf("test set-up: the source may not sleep even with no copy running: %s", got)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.copyFromPeers(ctx, "a", m) }()
	waitFor(t, func() bool { return strings.Contains(refusal(), "copying a model from this node") })
	cancel() // the copy ends (here: given up)
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("copyFromPeers did not return")
	}
	if got := refusal(); got != "" {
		t.Fatalf("the source is still kept awake after the copy ended: %s", got)
	}
}
