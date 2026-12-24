package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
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
		c.liveLocked(id).conn = &nodeConn{conn: conn, addr: "127.0.0.1:1"}
		c.mu.Unlock()
		holdConn(conn)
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
	waitUntil(t, "the node's connection", func() bool { // the real one, not a stand-in the test put there before
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.peekLiveLocked(id).conn != nil && c.peekLiveLocked(id).conn.conn != nil
	})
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
		c.liveLocked(id).conn = &nodeConn{}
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
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := c.ensureModelOnNode(ctx, "a", m); err != context.Canceled {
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
	setOps(c, map[string]*nodeOpView{"h": {OpStatus: OpStatus{Op: "rpc", Target: "serve", State: "done"}}})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.waitNodeOpState(ctx, "h", "rpc", "serve", time.Minute, "ready"); err == nil {
		t.Fatal(`"done" must not end the wait for "ready"`)
	}
	c.liveLocked("h").op = &nodeOpView{OpStatus: OpStatus{Op: "rpc", Target: "serve", State: "ready"}}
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
	waitUntil(t, "the unload message", func() bool { return len(got()) > 0 })
	time.Sleep(100 * time.Millisecond) // nothing may follow it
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
	setConns(c, map[string]*nodeConn{"main": {}, "helper": {}})
	setHB(c, map[string]*Heartbeat{"main": {}}) // the helper has not reported RPCEndpoint yet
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
	if err := c.checkPool("a", []string{"h"}); err == nil || err.Error() != displayName(c.nodes["h"])+" runs an older Outpost that cannot pool memory: update it on the Nodes page first" {
		t.Fatalf("old helper: %v", err)
	}
	c.nodes["h"].Hello = c.nodes["a"].Hello
	c.nodes["a"].Hello = &Hello{}
	if err := c.checkPool("a", []string{"h"}); err == nil || err.Error() != displayName(c.nodes["a"])+" runs an older Outpost that cannot pool memory: update it on the Nodes page first" {
		t.Fatalf("old main: %v", err)
	}
}

// A load a newer request replaced on the node ends its waiter at once, without a failure to show or send.
func TestReplacedLoadEndsWaiterQuietly(t *testing.T) {
	c := loadTestController(t)
	clearOps(c)
	c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "loading"})
	go func() {
		time.Sleep(100 * time.Millisecond)
		c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "failed", Error: opReplaced})
	}()
	start := time.Now()
	err := c.waitNodeOp(context.Background(), "a", "model.load", "m", time.Minute)
	if err == nil || err.Error() != opReplaced {
		t.Fatalf("waiter got %v, want the replaced reason", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Fatal("the waiter did not end promptly")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("a").op.LastFailure != nil {
		t.Fatal("a replaced load counted as a failure")
	}
}

// The replaced report of an old load does not overwrite what another operation shows on the node card.
func TestReplacedLoadKeepsOtherStatus(t *testing.T) {
	c := loadTestController(t)
	clearOps(c)
	c.setNodeOp("a", OpStatus{Op: "model.load", Target: "other", State: "loading"})
	c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "failed", Error: opReplaced})
	c.mu.Lock()
	defer c.mu.Unlock()
	if st := c.peekLiveLocked("a").op; st.Target != "other" || st.State != "loading" {
		t.Fatalf("card status changed to %+v", st.OpStatus)
	}
	if r := c.opResultLocked("a", "model.load", "m"); r == nil || r.State != "failed" {
		t.Fatalf("the replaced load's waiter would not see its result: %+v", r)
	}
}

// Only the newest request being a load of the same model silences the replaced report on the node.
func TestNewestLoadGuard(t *testing.T) {
	l := &llamaMgr{}
	l.beginLoad("m")
	l.beginLoad("m") // a second load of the same model replaces the first and reports for itself
	if !l.newestLoadIs("m") {
		t.Fatal("newest load of m not recognised")
	}
	l.begin() // an unload or anything else
	if l.newestLoadIs("m") {
		t.Fatal("an unload after the load still counts as a newer load of m")
	}
	l.beginLoad("other")
	if l.newestLoadIs("m") {
		t.Fatal("a load of another model counts as a newer load of m")
	}
}

// A failed pooled load stops its helpers; a cancelled one and a successful one do not.
func TestHelpersReleasedAfterFailedLoad(t *testing.T) {
	c := loadTestController(t)
	got := recordingNode(t, c, "h")
	live := context.Background()
	c.releaseAfterFailedLoad(live, []string{"h"}, nil)
	cancelled, cancel := context.WithCancel(context.Background())
	cancel()
	c.releaseAfterFailedLoad(cancelled, []string{"h"}, context.Canceled)
	time.Sleep(150 * time.Millisecond)
	if msgs := got(); len(msgs) != 0 {
		t.Fatalf("helper told %v after a success or a cancel", msgs)
	}
	c.releaseAfterFailedLoad(live, []string{"h"}, errors.New("boom"))
	for i := 0; i < 100 && len(got()) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if msgs := got(); len(msgs) != 1 || msgs[0] != "rpc.stop" {
		t.Fatalf("helper messages after a failed load: %v", msgs)
	}
}

// loadPipeline must keep releasing helpers through the tested function.
func TestLoadPipelineReleasesHelpers(t *testing.T) {
	src, err := os.ReadFile("controller_models_nodeops.go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(src), "defer func() { c.releaseAfterFailedLoad(ctx, pool, err) }()") {
		t.Fatal("loadPipeline no longer releases helpers with releaseAfterFailedLoad")
	}
}

// Removing a node forgets the last final status of its operations.
func TestNodeRemovalClearsOpFinal(t *testing.T) {
	c := loadTestController(t)
	clearOps(c)
	c.mu.Lock()
	c.peekLiveLocked("b").conn = nil // no live connection: handleNodeDelete would close it later
	c.mu.Unlock()
	c.setNodeOp("b", OpStatus{Op: "runtime", Target: "v", State: "done"})
	c.mu.Lock()
	if c.peekLiveLocked("b").opFinal == nil {
		c.mu.Unlock()
		t.Fatal("setup: no final status recorded")
	}
	c.mu.Unlock()
	req := httptest.NewRequest("DELETE", "/api/nodes/b", nil)
	req.SetPathValue("id", "b")
	c.handleNodeDelete(httptest.NewRecorder(), req)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lives["b"] != nil {
		t.Fatal("a removed node's record was kept, and its operation results with it")
	}
}

// PL-4: a helper that was offline when its pool was unloaded lends again after its restart. With pooling
// on and no pool naming it, its heartbeat makes the controller tell it to stop; a helper of a pool is left.
func TestHeartbeatStopsLendingNodeNoPoolNames(t *testing.T) {
	c := chatController(t)
	on := true
	c.mu.Lock()
	c.settings.PoolingEnabled = &on
	c.nodes["a"] = &NodeRec{ID: "a", Pool: []string{"h"}}
	c.nodes["h"] = &NodeRec{ID: "h"}
	c.mu.Unlock()
	got := recordingNode(t, c, "h")
	hb, _ := json.Marshal(Heartbeat{RPCEndpoint: "192.0.2.10:50052"})

	c.handleNodeMessage("h", &Envelope{Type: "node.heartbeat", Body: hb})
	time.Sleep(150 * time.Millisecond)
	if msgs := got(); len(msgs) != 0 {
		t.Fatalf("a helper of a pool was told %v", msgs)
	}

	c.mu.Lock()
	c.nodes["a"].Pool = nil // unloaded while h was away
	c.mu.Unlock()
	c.handleNodeMessage("h", &Envelope{Type: "node.heartbeat", Body: hb})
	for i := 0; i < 100 && len(got()) == 0; i++ {
		time.Sleep(20 * time.Millisecond)
	}
	if msgs := got(); len(msgs) != 1 || msgs[0] != "rpc.stop" {
		t.Fatalf("messages to a node that lends to no pool: %v", msgs)
	}
}
