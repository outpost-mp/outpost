package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func deleteNode(t *testing.T, c *Controller, id string) {
	t.Helper()
	req := httptest.NewRequest("DELETE", "/api/nodes/"+id, nil)
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.handleNodeDelete(w, req)
	if w.Code != 200 {
		t.Fatalf("removing node %s: %d %s", id, w.Code, w.Body)
	}
}

// NC-6: a node removed between the check of its key and its hello is not registered: it is
// told to leave, as a connected node is.
func TestNodeRemovedBeforeItsHelloIsNotRegistered(t *testing.T) {
	c := loadTestController(t)
	c.mu.Lock()
	c.peekLiveLocked("b").conn = nil
	c.nodes["b"].KeyHash = hashSecret("node", "key-b")
	clearLastSeen(c)
	c.mu.Unlock()
	srv := httptest.NewServer(http.HandlerFunc(c.handleNodeWS))
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
		HTTPHeader: http.Header{"Authorization": {"Bearer key-b"}}})
	if err != nil {
		t.Fatal(err) // the key was good when the connection was made
	}
	defer ws.CloseNow()
	deleteNode(t, c, "b")
	hello, _ := newEnvelope("node.hello", Hello{NodeID: "b", Protocol: supportedProtocols(), AgentVersion: Version})
	if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
		t.Fatal(err)
	}
	_, msg, err := ws.Read(ctx)
	if err != nil {
		t.Fatalf("no answer to the hello: %v", err)
	}
	var env Envelope
	if json.Unmarshal(msg, &env) != nil || env.Type != "node.remove" {
		t.Fatalf("a removed node was answered with %q, want node.remove", env.Type)
	}
	if _, _, err := ws.Read(ctx); err == nil {
		t.Error("the connection of a removed node stayed open")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").conn != nil {
		t.Error("a removed node was registered as connected")
	}
	if ok := !c.peekLiveLocked("b").lastSeen.IsZero(); ok {
		t.Error("a removed node was noted as seen")
	}
}

// NC-6, node side: told to leave in place of the welcome, the node treats it as a removal.
func TestNodeTakesRemoveInPlaceOfWelcome(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(32 << 20)
		if _, _, err := conn.Read(r.Context()); err != nil {
			return
		}
		b, _ := newEnvelope("node.remove", map[string]string{"reason": "removed in UI"})
		_ = conn.Write(r.Context(), websocket.MessageText, b)
		conn.Close(websocket.StatusPolicyViolation, "removed")
	}))
	defer srv.Close()
	n := testNode(t)
	n.workRoot = t.TempDir()
	n.rpc = newRPCMgr(n)
	n.ext = newExtEngine(n)
	n.vllm = newVLLMMgr(n)
	n.cfg.NodeID, n.cfg.NodeKey = "nd_test", "key"
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	if welcomed, err := n.session(); welcomed || !errors.Is(err, errRemoved) {
		t.Fatalf("welcomed %v, err %v; want errRemoved", welcomed, err)
	}
}

// The second copy of the node list is the save before, which still had the removed node's key.
func TestRemovedNodeLeavesItsKeyInNoFile(t *testing.T) {
	c := loadTestController(t)
	c.dataDir = t.TempDir()
	key := hashSecret("node", "key-b")
	c.mu.Lock()
	c.peekLiveLocked("b").conn = nil
	c.nodes["b"].KeyHash = key
	c.saveNodesLocked()
	c.mu.Unlock()
	if b, _ := os.ReadFile(c.nodesPath()); !strings.Contains(string(b), key) {
		t.Fatal("the key was never saved, so the test shows nothing")
	}
	deleteNode(t, c, "b")
	left, _ := os.ReadDir(c.dataDir)
	for _, e := range left {
		if b, _ := os.ReadFile(filepath.Join(c.dataDir, e.Name())); strings.Contains(string(b), key) {
			t.Errorf("%s still holds the key of the removed node", e.Name())
		}
	}
	if b, err := os.ReadFile(c.nodesPath() + ".bak"); err != nil || !strings.Contains(string(b), `"id": "a"`) {
		t.Errorf("the second copy must still be there, with the other nodes: %q, %v", b, err)
	}
}
