package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/coder/websocket"
)

// recordNodeSends gives n a real WebSocket to a test server and returns what the node sent on it.
func recordNodeSends(t *testing.T, n *Node) func() []Envelope {
	t.Helper()
	var mu sync.Mutex
	var got []Envelope
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		for {
			_, b, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) == nil {
				mu.Lock()
				got = append(got, env)
				mu.Unlock()
			}
		}
	}))
	t.Cleanup(srv.Close)
	ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ws.CloseNow() })
	n.connMu.Lock()
	n.conn = ws
	n.connMu.Unlock()
	return func() []Envelope {
		mu.Lock()
		defer mu.Unlock()
		return append([]Envelope(nil), got...)
	}
}

// PL-1: a llama-server that did not start must be reported as failed, also on the first load of a
// model, when a speed check for drafting would follow a good start.
func TestLoadThatDidNotStartIsNotReportedReady(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	n := l.n
	n.vllm = newVLLMMgr(n)
	sent := recordNodeSends(t, n)

	rt.Build, rt.Variant = "b1", "ubuntu-x64"
	b, _ := json.Marshal(rt)
	os.MkdirAll(n.llamaDir(), 0o755)
	if err := os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	n.specHelp = map[string]map[string]bool{rt.ServerPath: {specTypeNgram: true}} // this build can draft: a check is due
	n.moeHelp = map[string]bool{}
	for _, f := range []string{moeCacheFlag, moeCacheFitFlag, loadModeFlag, "--slot-save-path", "--fit-target", cacheF8} { // answered here: the stand-in server has no --help
		n.moeHelp[rt.ServerPath+"\x00"+f] = false
	}
	dir := filepath.Join(n.modelsDir(), "m1")
	os.MkdirAll(dir, 0o755)
	data := []byte("not a real model")
	os.WriteFile(filepath.Join(dir, "a.gguf"), data, 0o644)
	sum := sha256.Sum256(data)
	mb, _ := json.Marshal(modelManifest{Name: "m1", Files: []ModelFile{{Path: "a.gguf", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))}}})
	os.WriteFile(filepath.Join(dir, "manifest.json"), mb, 0o644)

	// "-hf" is an argument Outpost refuses, so start fails before any process exists.
	ml := ModelLoad{Name: "m1", GPULayers: "0", ExtraArgs: []string{"-hf", "acme/model"}}
	if typ, _ := n.specCandidate(rt, ml, filepath.Join(dir, "a.gguf"), int64(len(data))); typ == "" {
		t.Fatal("test set-up: no speed check is due, so the load would not reach the branch under test")
	}
	if !l.loadAt(ml, l.beginLoad(ml.Name)) {
		t.Fatal("the load was not replaced, so it must report")
	}
	if _, _, _, lastErr := l.status(); lastErr == "" {
		t.Error("a load that did not start left no error")
	}
	var states []string
	waitFor(t, func() bool {
		states = states[:0]
		for _, env := range sent() {
			var st OpStatus
			if env.Type == "node.op_status" && json.Unmarshal(env.Body, &st) == nil && st.Op == "model.load" && st.Target == "m1" {
				states = append(states, st.State)
			}
		}
		return len(states) > 0 && (states[len(states)-1] == "failed" || states[len(states)-1] == "ready")
	})
	for _, s := range states {
		if s == "ready" {
			t.Fatalf("a load that did not start was reported ready: %v", states)
		}
	}
	if states[len(states)-1] != "failed" {
		t.Fatalf("want a failed report, got %v", states)
	}
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("stray llama-server: %v", p)
	}
}
