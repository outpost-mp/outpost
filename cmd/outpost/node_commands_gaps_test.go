package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests for what a node does with each message of the controller, found missing by breaking the code on purpose
// (testing/mutate): most of them were only ever tried on a real cluster.

// orderedNode is a real node connected to a stand-in controller that sends orders and keeps what comes back.
type orderedNode struct {
	*Node
	t    *testing.T
	mu   sync.Mutex
	conn *websocket.Conn
	got  []Envelope
	end  chan error // what the session returned
}

func newOrderedNode(t *testing.T, s NodeSettings) *orderedNode {
	t.Helper()
	o := &orderedNode{Node: testNode(t), t: t, end: make(chan error, 1)}
	ready := make(chan struct{})
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer key" || r.URL.Path != "/v1/node/ws" {
			http.Error(w, "no", 404) // also every download: nothing here is meant to succeed
			return
		}
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(8 << 20)
		for {
			_, b, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) != nil {
				continue
			}
			o.mu.Lock()
			o.got = append(o.got, env)
			first := o.conn == nil
			if first {
				o.conn = conn
			}
			o.mu.Unlock()
			if first {
				b, _ := newEnvelope("node.welcome", Welcome{Accepted: true, Protocol: ProtocolVersion, Settings: s})
				_ = conn.Write(context.Background(), websocket.MessageText, b)
				close(ready)
			}
		}
	}))
	n := o.Node
	n.workRoot = t.TempDir()
	n.hbSeconds = 3600 // heartbeats come when something changes, not by the clock
	n.rpc, n.ext, n.vllm = newRPCMgr(n), newExtEngine(n), newVLLMMgr(n)
	n.cfg = NodeConfig{NodeID: "n1", NodeKey: "key", Controller: srv.URL, Fingerprint: certFingerprint(srv.Certificate().Raw)}
	if err := writeNodeConfig(filepath.Join(n.dataDir, "node.json"), n.cfg); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, err := n.session()
		o.end <- err
	}()
	t.Cleanup(func() {
		o.mu.Lock()
		if o.conn != nil {
			o.conn.CloseNow()
		}
		o.mu.Unlock()
		<-done
		srv.Close()
	})
	select {
	case <-ready:
	case err := <-o.end:
		o.end <- err
		t.Fatalf("no connection: %v", err)
	case <-time.After(60 * time.Second):
		t.Fatal("the node never said hello")
	}
	waitUntil(t, "the node to be online", n.isOnline)
	return o
}

func (o *orderedNode) order(kind string, body any) {
	o.t.Helper()
	b, err := newEnvelope(kind, body)
	if err != nil {
		o.t.Fatal(err)
	}
	if err := o.conn.Write(context.Background(), websocket.MessageText, b); err != nil {
		o.t.Fatal(err)
	}
}

// answer waits for a message of that kind that ok accepts.
func (o *orderedNode) answer(kind string, ok func(json.RawMessage) bool) {
	o.t.Helper()
	waitUntil(o.t, kind, func() bool {
		o.mu.Lock()
		defer o.mu.Unlock()
		return slices.ContainsFunc(o.got, func(e Envelope) bool { return e.Type == kind && ok(e.Body) })
	})
}

// ends waits for the report that an operation ended in this way.
func (o *orderedNode) ends(op, target, state, why string) {
	o.t.Helper()
	o.answer("node.op_status", func(b json.RawMessage) bool {
		var s OpStatus
		return json.Unmarshal(b, &s) == nil && s.Op == op && s.Target == target && s.State == state && strings.Contains(s.Error, why)
	})
}

func (o *orderedNode) result(id string) (res JobResult) {
	o.t.Helper()
	o.answer("job.result", func(b json.RawMessage) bool { return json.Unmarshal(b, &res) == nil && res.JobID == id })
	return res
}

func (o *orderedNode) forget() {
	o.mu.Lock()
	o.got = nil
	o.mu.Unlock()
}

// Every setting of the welcome is in force before the first job, and a later change replaces it.
func TestNodeTakesItsSettings(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{ExecEnabled: true, HeartbeatS: 3000, IdleUnloadS: 600, EngineIdle: true, KeepFreeVRAM: 5, KeepFreeRAM: 6,
		StorageLimit: 7, StorageFull: "refuse"})
	type inForce struct {
		exec         bool
		hb           int
		idle, vllm   time.Duration
		vram, ram, l int64
		full         string
	}
	now := func() inForce {
		o.llama.mu.Lock()
		idle := o.llama.idleAfter
		o.llama.mu.Unlock()
		o.vllm.mu.Lock()
		vllm := o.vllm.idleAfter
		o.vllm.mu.Unlock()
		l, full := o.storageLimit()
		o.Node.mu.Lock()
		defer o.Node.mu.Unlock()
		return inForce{o.execEnabled, o.hbSeconds, idle, vllm, o.keepVRAM.Load(), o.keepRAM.Load(), l, full}
	}
	waitUntil(t, "the first settings", func() bool {
		return now() == inForce{true, 3000, 10 * time.Minute, 10 * time.Minute, 5, 6, 7, "refuse"}
	})
	if o.sandboxMode() != sandboxPlatformMode(effectiveSandbox("", "")) { // off where there is no sandbox (macOS)
		t.Errorf("sandbox %q", o.sandboxMode())
	}
	o.forget()
	o.order("node.settings", NodeSettings{IdleUnloadS: 60, KeepFreeVRAM: -5, KeepFreeRAM: -1, Sandbox: "off"})
	waitUntil(t, "the new settings", func() bool {
		return now() == inForce{false, 3000, time.Minute, 0, 0, 0, 0, ""}
	})
	o.answer("node.hello_update", func(b json.RawMessage) bool { // so that the Nodes page shows the new sandbox
		var h Hello
		return json.Unmarshal(b, &h) == nil && h.Sandbox == "off" && !h.ExecEnabled && h.RunID == procRunID && h.UptimeS > 0
	})
	// Nonsense between the messages changes nothing.
	_ = o.conn.Write(context.Background(), websocket.MessageText, []byte("{"))
	o.order("node.settings", "text")
	o.order("no.such.message", 1)
	o.order("node.ask", AskRequest{Req: "q1", Kind: "no.such.question"})
	o.answer("node.answer", func(b json.RawMessage) bool {
		var a AskAnswer
		return json.Unmarshal(b, &a) == nil && a.Req == "q1" && strings.Contains(a.Error, "does not know")
	})
	if got := now(); got.idle != time.Minute {
		t.Errorf("settings after nonsense: %+v", got)
	}
}

func TestNodeRefusesJobsItCannotDo(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	check := func(jd JobDispatch, code string, retry bool, why string) {
		t.Helper()
		o.order("job.dispatch", jd)
		r := o.result(jd.JobID)
		if r.Status != "failed" || r.Error == nil || r.Error.Code != code || r.Error.Retryable != retry || !strings.Contains(r.Error.Message, why) || r.EndedAt.Before(r.StartedAt) {
			t.Errorf("%s: %+v %+v", jd.JobID, r, r.Error)
		}
		waitUntil(t, "the job to be off the list", func() bool { return o.runningCount() == 0 })
	}
	check(JobDispatch{JobID: "a", Kind: "exec"}, "exec_disabled", false, "does not allow commands")
	check(JobDispatch{JobID: "b", Kind: "dance"}, "bad_request", false, `"dance"`)
	check(JobDispatch{JobID: "c", Kind: "exec", WorkspaceID: "../x"}, "bad_request", false, "invalid workspace")
	for why, set := range map[string]func(on bool){
		"installing an update": func(on bool) { o.updating = on },
		"restarting":           func(on bool) { o.updating, o.restarting = on, on },
	} {
		o.Node.mu.Lock()
		set(true)
		o.Node.mu.Unlock()
		for _, kind := range []string{"exec", "generate", "inference"} {
			check(JobDispatch{JobID: why[:4] + kind, Kind: kind}, "busy", true, why)
		}
		o.Node.mu.Lock()
		set(false)
		o.Node.mu.Unlock()
	}
	o.forget()
	o.order("node.pause", NodePause{Mode: "drain", Minutes: 5})
	o.answer("node.hello_update", func(json.RawMessage) bool { return true }) // the last thing a pause does
	for _, kind := range []string{"exec", "generate", "inference", "embed"} {
		check(JobDispatch{JobID: "p" + kind, Kind: kind}, "busy", true, "paused")
	}
	o.forget()
	o.order("node.pause", NodePause{Mode: "resume"})
	o.answer("node.hello_update", func(json.RawMessage) bool { return true }) // the last thing a resume does
	if o.isPaused() {
		t.Error("still paused")
	}
	if left, _ := os.ReadDir(o.workRoot); len(left) > 0 {
		t.Errorf("a refused job left %v", left)
	}
}

// Orders that end at once say how: what a person waits for in the web UI must never stay "running".
func TestNodeAnswersEveryOrder(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	o.order("runtime.install", RuntimeInstall{Build: "../x", Variant: "v"})
	o.ends("runtime", "v", "failed", "does not understand")
	o.order("runtime.install", RuntimeInstall{Runtime: "sd", Build: "../x", Variant: "w"})
	o.ends("runtime.sd", "w", "failed", "")
	o.order("toolchain.install", ToolInstall{Tool: "go", Version: "1", Archive: "../x"})
	o.ends("toolchain", "go", "failed", "bad toolchain request")
	o.order("engine.install", EngineInstall{Engine: "odd", Version: "1"})
	o.ends("engine", engineVLLM, "failed", "bad engine request")
	os.MkdirAll(filepath.Join(o.vllm.root(), "old"), 0o755)
	o.order("engine.remove", EngineRemove{Engine: "odd"})
	o.order("engine.remove", EngineRemove{Engine: engineVLLM})
	o.ends("engine", engineVLLM, "done", "")
	if exists(o.vllm.root()) {
		t.Error("vLLM is still on the disk")
	}
	o.order("engine.attach", EngineAttach{URL: "http://192.0.2.9:8000"})
	o.ends("engine.attach", "", "failed", "outpost engine attach")
	o.order("model.adopt", ModelAdopt{Name: "nothing"})
	o.ends("model.adopt", "nothing", "failed", "not a loose model")
	o.order("model.push", ModelPush{Name: "../m"})
	o.ends("model.push", "../m", "failed", "")
	o.order("model.fetch", ModelFetch{Name: "../f"})
	o.ends("model.fetch", "../f", "failed", "")
	o.order("model.load", ModelLoad{Name: "m", Engine: "odd"})
	o.ends("model.load", "m", "failed", `does not know the engine odd`)
	o.order("model.load", ModelLoad{Name: "absent"})
	o.ends("model.load", "absent", "failed", "")
	writeStoredModel(t, o.Node, "old", 100, true)
	o.saveAutoload(&ModelLoad{Name: "old"})
	o.order("model.remove", ModelRemove{Name: "old"})
	o.ends("model.remove", "old", "failed", "in use")
	o.order("model.unload", nil)
	o.ends("model.unload", "", "done", "")
	if o.savedAutoload() != nil {
		t.Error("the unloaded model would come back after a restart")
	}
	o.order("model.remove", ModelRemove{Name: "old"})
	o.ends("model.remove", "old", "done", "")
	if exists(filepath.Join(o.modelsDir(), "old")) {
		t.Error("the removed model is still on the disk")
	}
	o.order("rpc.stop", nil)
	o.ends("rpc", "serve", "done", "")
	o.order("model.cleanup", ModelCleanup{Names: []string{"old"}})
	o.ends("model.cleanup", "", "done", "")
	waitUntil(t, "no operation to be under way", func() bool { return len(o.opsUnderWay()) == 0 })
}

// While the owner's own server is attached, its graphics card is not Outpost's to load models on or to lend.
func TestNodeWithAnAttachedServerRefusesLoads(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	engine := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"data":[{"id":"theirs"}]}`))
	}))
	defer engine.Close()
	o.order("engine.attach", EngineAttach{URL: engine.URL, Key: "k", Label: "mine"})
	o.ends("engine.attach", "", "done", "")
	o.order("model.load", ModelLoad{Name: "m"})
	o.ends("model.load", "m", "failed", engineAttachedMsg)
	o.order("rpc.start", RPCStart{})
	o.ends("rpc", "serve", "failed", "another model server uses this node's memory")
	o.answer("node.hello_update", func(b json.RawMessage) bool {
		var h Hello
		return json.Unmarshal(b, &h) == nil && h.Attach != nil && h.Attach.Label == "mine" && h.Attach.HasKey && !strings.Contains(string(b), `"key"`)
	})
	o.answer("node.heartbeat", func(b json.RawMessage) bool {
		var hb Heartbeat
		return json.Unmarshal(b, &hb) == nil && hb.LoadedModel == "theirs"
	})
	o.forget()
	o.order("engine.detach", nil)
	o.ends("engine.attach", "", "done", "")
	waitUntil(t, "the server to be detached", func() bool { return !o.ext.attached() })
	if exists(engineConfigPath(o.dataDir)) || exists(engineKeyPath(o.dataDir)) {
		t.Error("the address or the key is still on the disk")
	}
}

// The upkeep orders: workspaces, caches, tools, another certificate, and the end of the node.
func TestNodeUpkeepOrders(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	mk := func(p string) string {
		os.MkdirAll(p, 0o755)
		os.WriteFile(filepath.Join(p, "f"), []byte("12345"), 0o600)
		return p
	}
	gone := func(what, p string) {
		t.Helper()
		waitUntil(t, what+" to be deleted", func() bool { return !exists(p) })
	}
	ws, other := mk(filepath.Join(o.workRoot, "ws_1")), mk(filepath.Join(o.workRoot, "ws_2"))
	o.order("ws.close", WSClose{WorkspaceID: "../" + filepath.Base(o.workRoot)})
	o.order("ws.close", WSClose{WorkspaceID: "ws_1"})
	o.answer("ws.closed", func(b json.RawMessage) bool {
		var c WSClosed
		return json.Unmarshal(b, &c) == nil && c == WSClosed{WorkspaceID: "ws_1", Reason: "closed", BytesFreed: 5}
	})
	gone("the workspace", ws)
	if !exists(other) {
		t.Error("another workspace was deleted")
	}
	store := mk(o.pkgStoreDir())
	o.setStoreBytes(5)
	o.order("cache.clear", nil)
	gone("the package store", store)
	waitUntil(t, "the size of the store to be 0", func() bool { return o.buildHeartbeat().PackageStoreBytes == 0 })
	scope := filepath.Join(o.cacheRoot(), "task_1")
	os.MkdirAll(scope, 0o755)
	o.order("cache.close", CacheClose{Scope: "task_1"})
	gone("the task's cache", scope)
	tool := mk(filepath.Join(o.toolchainDir(), "uv"))
	o.order("toolchain.remove", ToolInstall{Tool: "uv"})
	gone("the tool", tool)

	old := o.pin()
	o.order("node.repin", map[string]string{"fingerprint": "abc"}) // too short
	pin := strings.Repeat("AB", 32)
	o.order("node.repin", map[string]string{"fingerprint": pin})
	o.answer("node.repin_ack", func(b json.RawMessage) bool { return strings.Contains(string(b), pin) })
	cfg, _, err := readNodeConfig(filepath.Join(o.dataDir, "node.json"))
	if err != nil || cfg.Fingerprint != strings.ToLower(pin) || o.pin() != cfg.Fingerprint || old == cfg.Fingerprint {
		t.Errorf("pin %q, saved %q, %v", o.pin(), cfg.Fingerprint, err)
	}
	o.order("node.remove", nil)
	select {
	case err := <-o.end:
		o.end <- err
		if err != errRemoved {
			t.Errorf("a removed node ended with %v", err)
		}
	case <-time.After(20 * time.Second):
		t.Error("a removed node stayed connected")
	}
	waitUntil(t, "the node to be offline", func() bool { return !o.isOnline() })
}

// A job that is cancelled stops, and its report is not kept for later.
func TestNodeStopsACancelledJob(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	stopped := make(chan string, 2)
	o.Node.mu.Lock()
	o.jobs["one"], o.jobs["two"] = func() { stopped <- "one" }, func() { stopped <- "two" }
	o.Node.mu.Unlock()
	o.order("job.cancel", JobCancel{JobID: "unknown"})
	o.order("job.cancel", JobCancel{JobID: "two"})
	select {
	case id := <-stopped:
		if id != "two" {
			t.Fatalf("stopped %q", id)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the job was not stopped")
	}
	if len(stopped) != 0 {
		t.Fatal("another job was stopped too")
	}
	o.cancelAll()
	if len(stopped) != 2 {
		t.Fatalf("stopping everything stopped %d of 2", len(stopped))
	}
}
