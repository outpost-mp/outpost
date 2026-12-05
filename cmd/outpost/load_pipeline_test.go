package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"net/http"
)

// recordingNode connects a real WebSocket pair for node id and records the type of every
// message the controller sends to it.
func recordingNode(t *testing.T, c *Controller, id string) func() []string {
	t.Helper()
	var mu sync.Mutex
	var types []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		c.mu.Lock()
		c.conns[id] = &nodeConn{conn: conn, addr: "127.0.0.1:1"}
		c.mu.Unlock()
		<-r.Context().Done()
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) == nil {
				mu.Lock()
				types = append(types, env.Type)
				mu.Unlock()
			}
		}
	}()
	for i := 0; i < 100; i++ { // wait for the server side to register the connection
		c.mu.Lock()
		ok := c.conns[id] != nil
		c.mu.Unlock()
		if ok {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		return append([]string(nil), types...)
	}
}

func loadReq(c *Controller, id, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest("POST", "/api/nodes/"+id+"/model/load", bytes.NewBufferString(body))
	req.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.handleLoadModel(w, req)
	return w
}

func loadTestController(t *testing.T) *Controller {
	c := poolTestController(t)
	c.settings = defaultSettings()
	on := true
	c.settings.PoolingEnabled = &on
	c.models["m"] = &ModelRec{Name: "m", Status: "ready"}
	for _, id := range []string{"a", "b", "h"} {
		c.nodes[id] = &NodeRec{ID: id, Hello: &Hello{Peer: &PeerInfo{Stream: true, Fingerprint: "ab", Port: 1}}}
		c.conns[id] = &nodeConn{}
	}
	return c
}

// A node claimed by someone else between the first checks and the claim is refused, and the
// other claim is not overwritten (Unload must still be able to cancel it).
func TestLoadClaimRechecksBusyNode(t *testing.T) {
	c := loadTestController(t)
	other := newPipeline(func() {})
	loadClaimHook = func() { c.mu.Lock(); c.pipelines["a"] = other; c.mu.Unlock() }
	defer func() { loadClaimHook = nil }()
	w := loadReq(c, "a", `{"name":"m"}`)
	if w.Code != 409 {
		t.Fatalf("status %d, want 409: %s", w.Code, w.Body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pipelines["a"] != other {
		t.Fatal("the first claim was overwritten")
	}
	if c.nodes["a"].LoadPrefs != nil {
		t.Fatal("a refused request changed the node")
	}
}

// Two main nodes cannot claim one helper: the second claim sees the first.
func TestLoadClaimRechecksHelper(t *testing.T) {
	c := loadTestController(t)
	loadClaimHook = func() { c.mu.Lock(); c.nodes["b"].Pool = []string{"h"}; c.mu.Unlock() }
	defer func() { loadClaimHook = nil }()
	w := loadReq(c, "a", `{"name":"m","pool":["h"]}`)
	if w.Code != 409 || !strings.Contains(w.Body.String(), "already lends") {
		t.Fatalf("status %d, want 409 'already lends': %s", w.Code, w.Body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.nodes["a"].Pool) != 0 || c.pipelines["a"] != nil {
		t.Fatal("a refused request changed the node")
	}
}

// A setup cancelled by an unload sends nothing more to the node.
func TestCancelledSetupSendsNothing(t *testing.T) {
	c := loadTestController(t)
	got := recordingNode(t, c, "a")
	m := &ModelRec{Name: "d", Status: "ready", Storage: "direct", Repo: "x/y", HFFiles: []string{"f.gguf"}, Files: []ModelFile{{Path: "f.gguf", Bytes: 1}}}
	c.mu.Lock()
	nc := c.conns["a"]
	c.mu.Unlock()
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.ensureModelOnNode(ctx, "a", nc, m); err != context.Canceled {
		t.Fatalf("err = %v, want context.Canceled", err)
	}
	time.Sleep(150 * time.Millisecond)
	if msgs := got(); len(msgs) != 0 {
		t.Fatalf("a cancelled setup sent %v", msgs)
	}
}

// "done" is what a helper says after rpc.stop; it must not satisfy the wait for lending.
func TestLendingWaitNeedsReady(t *testing.T) {
	c := loadTestController(t)
	c.nodeOps = map[string]*nodeOpView{"h": {OpStatus: OpStatus{Op: "rpc", Target: "serve", State: "done"}}}
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.waitNodeOpState(ctx, "h", "rpc", "serve", time.Minute, "ready"); err == nil {
		t.Fatal(`"done" must not end the wait for "ready"`)
	}
	c.nodeOps["h"] = &nodeOpView{OpStatus: OpStatus{Op: "rpc", Target: "serve", State: "ready"}}
	if err := c.waitNodeOpState(context.Background(), "h", "rpc", "serve", time.Minute, "ready"); err != nil {
		t.Fatal(err)
	}
	if err := c.waitNodeOp(context.Background(), "h", "rpc", "serve", time.Minute); err != nil {
		t.Fatal("waitNodeOp still accepts ready:", err)
	}
}

// Unload waits for the cancelled setup to finish before it sends its own stop.
func TestUnloadWaitsForSetup(t *testing.T) {
	c := loadTestController(t)
	got := recordingNode(t, c, "a")
	p := newPipeline(func() {})
	c.mu.Lock()
	c.pipelines["a"] = p
	c.mu.Unlock()
	done := make(chan struct{})
	go func() {
		req := httptest.NewRequest("POST", "/api/nodes/a/model/unload", nil)
		req.SetPathValue("id", "a")
		c.handleUnloadModel(httptest.NewRecorder(), req)
		close(done)
	}()
	time.Sleep(200 * time.Millisecond)
	if msgs := got(); len(msgs) != 0 {
		t.Fatalf("unload sent %v before the setup finished", msgs)
	}
	p.finish()
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("unload did not continue after the setup finished")
	}
	time.Sleep(100 * time.Millisecond)
	if msgs := got(); len(msgs) != 1 || msgs[0] != "model.unload" {
		t.Fatalf("messages after the setup finished: %v", msgs)
	}
}

// A node that is configured as a helper counts as pooling before its first heartbeat says so.
func TestExecNodesSkipConfiguredHelper(t *testing.T) {
	c := chatController(t)
	c.nodes = map[string]*NodeRec{
		"main":   {ID: "main", ExecEnabled: true, Pool: []string{"helper"}, Sandbox: "strict"},
		"helper": {ID: "helper", ExecEnabled: true},
	}
	c.conns = map[string]*nodeConn{"main": {}, "helper": {}}
	c.lastHB = map[string]*Heartbeat{"main": {}} // the helper has not reported RPCEndpoint yet
	c.settings.Sandbox = "basic"
	got, pooled := c.execNodesSplit()
	if strings.Join(got, ",") != "main" || strings.Join(pooled, ",") != "helper" {
		t.Fatalf("exec %v pooled %v", got, pooled)
	}
}

// A node too old for TLS pooling is refused with a message that names it (T2-4).
func TestPoolRefusesNodeWithoutTLS(t *testing.T) {
	c := loadTestController(t)
	c.nodes["h"].Hello = &Hello{}
	if err := c.checkPool("a", []string{"h"}); err == nil || err.Error() != "update "+displayName(c.nodes["h"])+" to pool memory" {
		t.Fatalf("old helper: %v", err)
	}
	c.nodes["h"].Hello = c.nodes["a"].Hello
	c.nodes["a"].Hello = &Hello{}
	if err := c.checkPool("a", []string{"h"}); err == nil || err.Error() != "update "+displayName(c.nodes["a"])+" to pool memory" {
		t.Fatalf("old main: %v", err)
	}
}
