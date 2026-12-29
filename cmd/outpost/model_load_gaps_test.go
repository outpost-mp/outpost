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

// Tests for loading a model on a node that mutation testing (testing/mutate) showed were missing: the order of
// the steps, what ends a load, going back to the llama.cpp build that worked, and which copies may be removed.

// loadNode plays the node's side of a load: it keeps every message and answers those it has an answer for.
type loadNode struct {
	c      *Controller
	id     string
	mu     sync.Mutex
	msgs   []Envelope
	answer map[string]func(body json.RawMessage)
}

// playNode connects node id of a gapPool controller to a loadNode that does what a healthy node does.
func playNode(t *testing.T, c *Controller, id string) *loadNode {
	t.Helper()
	g := &loadNode{c: c, id: id, answer: map[string]func(json.RawMessage){}}
	conns := make(chan *websocket.Conn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		conns <- conn
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	ws.SetReadLimit(1 << 20)
	c.mu.Lock()
	c.liveLocked(id).conn = &nodeConn{conn: <-conns, addr: "192.0.2.1:1"}
	c.mu.Unlock()

	stores := func(op string) func(json.RawMessage) {
		return func(b json.RawMessage) {
			var m struct {
				Name  string      `json:"name"`
				Files []ModelFile `json:"files"`
			}
			json.Unmarshal(b, &m)
			g.hello(func(h *Hello) {
				h.Models = append(slices.Clone(h.Models), ModelInfo{Name: m.Name, Bytes: totalBytes(m.Files)})
			})
			g.report(op, m.Name, "done", "")
		}
	}
	g.answer["model.push"], g.answer["model.fetch"] = stores("model.push"), stores("model.fetch")
	g.answer["model.load"] = func(b json.RawMessage) {
		var ml ModelLoad
		json.Unmarshal(b, &ml)
		g.report("model.load", ml.Name, "ready", "")
	}
	g.answer["runtime.install"] = func(b json.RawMessage) {
		var ri RuntimeInstall
		json.Unmarshal(b, &ri)
		g.hello(func(h *Hello) { h.Runtime = &RuntimeInfo{Build: ri.Build, Variant: ri.Variant} })
		g.report("runtime", ri.Variant, "done", "")
	}
	g.answer["rpc.start"] = func(json.RawMessage) {
		c.mu.Lock()
		c.liveLocked(id).hb = &Heartbeat{RPCEndpoint: "192.0.2.1:50052"}
		c.mu.Unlock()
		g.report("rpc", "serve", "ready", "")
	}
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) != nil {
				continue
			}
			g.mu.Lock()
			g.msgs = append(g.msgs, env)
			f := g.answer[env.Type]
			g.mu.Unlock()
			if f != nil {
				f(env.Body)
			}
		}
	}()
	return g
}

// hello changes what the node says about itself (a copy: others may hold the old one).
func (g *loadNode) hello(f func(*Hello)) {
	g.c.mu.Lock()
	defer g.c.mu.Unlock()
	h := *g.c.nodes[g.id].Hello
	f(&h)
	g.c.nodes[g.id].Hello = &h
}

func (g *loadNode) report(op, target, state, msg string) {
	g.c.setNodeOp(g.id, OpStatus{Op: op, Target: target, State: state, Error: msg})
}

// fails makes the node answer typ with a failed op.
func (g *loadNode) fails(typ, op, target, msg string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer[typ] = func(json.RawMessage) { g.report(op, target, "failed", msg) }
}

// told lists the messages so far as "type name", with the build for an install.
func (g *loadNode) told() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	var out []string
	for _, m := range g.msgs {
		var b struct{ Name, Build string }
		json.Unmarshal(m.Body, &b)
		out = append(out, strings.TrimSpace(m.Type+" "+b.Name+b.Build))
	}
	return out
}

func (g *loadNode) body(t *testing.T, typ string, into any) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := len(g.msgs) - 1; i >= 0; i-- {
		if g.msgs[i].Type == typ {
			if err := json.Unmarshal(g.msgs[i].Body, into); err != nil {
				t.Fatal(err)
			}
			return
		}
	}
	t.Fatalf("the node was sent no %s", typ)
}

// loadFixture: node "a" runs llama.cpp b200 and holds no model; "m" is stored on the controller, "d" (small
// enough to draft for it) comes from Hugging Face.
func loadFixture(t *testing.T) (*Controller, *loadNode) {
	t.Helper()
	llamaReleases(t, nil, "b200")
	c := gapPool(t)
	c.settings.KeepModelCopies = true
	c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = nil, nil
	c.models["m"] = &ModelRec{Name: "m", Status: "ready", Storage: "controller", Repo: "org/m", HFFiles: []string{"m.gguf"},
		Files: []ModelFile{{Path: "m.gguf", Bytes: 1000}}, BytesTotal: 1000, Ctx: 8192}
	c.models["d"] = &ModelRec{Name: "d", Status: "ready", Storage: "direct", Repo: "org/d", HFFiles: []string{"q4/d 1.gguf"},
		Files: []ModelFile{{Path: "d 1.gguf", Bytes: 100}}, BytesTotal: 100}
	return c, playNode(t, c, "a")
}

func runLoad(t *testing.T, c *Controller, ml ModelLoad) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	return c.loadPipeline(ctx, "a", ml)
}

func wantTold(t *testing.T, what string, g *loadNode, want ...string) {
	t.Helper()
	if got := g.told(); !slices.Equal(got, want) {
		t.Errorf("%s: the node was told %q, want %q", what, got, want)
	}
}

func TestLoadStepsInOrder(t *testing.T) {
	c, g := loadFixture(t)
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "old", Bytes: 5}}
	c.models["old"] = &ModelRec{Name: "old", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "o", Bytes: 5}}}
	if err := runLoad(t, c, ModelLoad{Name: "m", Draft: "d", Ctx: 4096, Parallel: 2}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "first load", g, "model.push m", "model.fetch d", "model.load m")
	var push ModelPush
	g.body(t, "model.push", &push)
	if len(push.Files) != 1 || push.Files[0].Path != "m.gguf" || push.Reclaim == nil || !slices.Equal(push.Reclaim.Names, []string{"old"}) {
		t.Errorf("push: %+v %+v", push, push.Reclaim)
	}
	var fetch ModelFetch
	g.body(t, "model.fetch", &fetch)
	if len(fetch.Files) != 1 || fetch.Files[0].Path != "d 1.gguf" || !strings.HasSuffix(fetch.Files[0].URL, "/org/d/resolve/main/q4/d%201.gguf?download=true") ||
		!strings.HasPrefix(fetch.Files[0].URL, fetch.Base) || fetch.Reclaim == nil || !slices.Contains(fetch.Reclaim.Names, "m") {
		t.Errorf("fetch: %+v %+v", fetch, fetch.Reclaim)
	}
	var ml ModelLoad
	g.body(t, "model.load", &ml)
	if ml.Ctx != 4096 || ml.Parallel != 2 || ml.Draft != "d" || len(ml.RPCPeers) != 0 {
		t.Errorf("load: %+v", ml)
	}
	// Everything is on the node now: only the load itself.
	if err := runLoad(t, c, ModelLoad{Name: "m", Draft: "d"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "second load", g, "model.push m", "model.fetch d", "model.load m", "model.load m")
}

// A step that fails ends the load with the reason, and nothing later is sent: a node must not be told to load a
// model whose files never arrived.
func TestLoadStopsAtTheFirstFailure(t *testing.T) {
	for _, tc := range []struct {
		name string
		set  func(c *Controller, g *loadNode)
		ml   ModelLoad
		want string
		told []string
	}{
		{"copy failed", func(c *Controller, g *loadNode) { g.fails("model.push", "model.push", "m", "disk full") }, ModelLoad{Name: "m"},
			"copying the model: disk full", []string{"model.push m"}},
		{"download failed", func(c *Controller, g *loadNode) { g.fails("model.fetch", "model.fetch", "d", "404") }, ModelLoad{Name: "d"},
			"downloading the model on the node: 404", []string{"model.fetch d"}},
		{"draft download failed", func(c *Controller, g *loadNode) { g.fails("model.fetch", "model.fetch", "d", "404") }, ModelLoad{Name: "m", Draft: "d"},
			"draft model: downloading the model on the node: 404", []string{"model.push m", "model.fetch d"}},
		{"draft gone", func(c *Controller, g *loadNode) { delete(c.models, "d") }, ModelLoad{Name: "m", Draft: "d"},
			"the draft model d is not ready", []string{"model.push m"}},
		{"draft not downloaded yet", func(c *Controller, g *loadNode) { c.models["d"].Status = "downloading" }, ModelLoad{Name: "m", Draft: "d"},
			"the draft model d is not ready", []string{"model.push m"}},
		{"found on a node that is away", func(c *Controller, g *loadNode) { c.models["d"].Repo = "" }, ModelLoad{Name: "d"},
			"it has no download address", nil},
		{"network folder away", func(c *Controller, g *loadNode) { c.models["m"].Offline = true }, ModelLoad{Name: "m"},
			"is not responding", nil},
		{"load failed", func(c *Controller, g *loadNode) { g.fails("model.load", "model.load", "m", "not enough memory") }, ModelLoad{Name: "m"},
			"not enough memory", []string{"model.push m", "model.load m"}},
		{"no llama.cpp for it", func(c *Controller, g *loadNode) { c.nodes["a"].Hello.Runtime, c.nodes["a"].Hello.Arch = nil, "mips" }, ModelLoad{Name: "m"},
			"there is no llama.cpp build for linux/mips", nil},
		{"model removed", func(c *Controller, g *loadNode) { delete(c.models, "m") }, ModelLoad{Name: "m"},
			"no longer in the library", nil},
		{"node gone", func(c *Controller, g *loadNode) { c.liveLocked("a").conn = nil }, ModelLoad{Name: "m"},
			"the node is not connected", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, g := loadFixture(t)
			c.mu.Lock()
			tc.set(c, g)
			c.mu.Unlock()
			if err := runLoad(t, c, tc.ml); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Errorf("error %v, want %q", err, tc.want)
			}
			wantTold(t, "after it", g, tc.told...)
		})
	}
}

// A node that drops out ends the wait at once, not after the 24 hours a copy may take.
func TestLoadEndsWhenTheNodeGoesAway(t *testing.T) {
	c, g := loadFixture(t)
	g.mu.Lock()
	g.answer["model.push"] = func(json.RawMessage) {
		c.mu.Lock()
		c.peekLiveLocked("a").conn = nil
		c.mu.Unlock()
	}
	g.mu.Unlock()
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "copying the model: node went offline") {
		t.Errorf("error %v", err)
	}
	wantTold(t, "the node", g, "model.push m")
}

func TestPooledLoad(t *testing.T) {
	setup := func(t *testing.T) (*Controller, *loadNode, *loadNode) {
		c, a := loadFixture(t)
		c.nodes["a"].Pool = []string{"b"}
		c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m"}}
		return c, a, playNode(t, c, "b")
	}
	c, a, b := setup(t)
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "helper", b, "rpc.start")
	var ml ModelLoad
	a.body(t, "model.load", &ml)
	var rs RPCStart
	b.body(t, "rpc.start", &rs)
	if len(ml.RPCPeers) != 1 || ml.RPCPeers[0].Token == "" || ml.RPCPeers[0].Token != rs.Token || ml.RPCPeers[0].Fingerprint != "ab" {
		t.Errorf("the main node was told to reach %+v; the helper was given token %q", ml.RPCPeers, rs.Token)
	}

	// The main node could not load: the helper gets its memory back.
	c, a, b = setup(t)
	a.fails("model.load", "model.load", "m", "llama-server exited (1)")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Fatal("a failed load was reported as good")
	}
	waitFor(t, func() bool { return slices.Equal(b.told(), []string{"rpc.start", "rpc.stop"}) })

	// The helper could not lend: the main node is not told to load half a pool.
	c, a, b = setup(t)
	b.fails("rpc.start", "rpc", "serve", "port in use")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "port in use") {
		t.Errorf("helper failed: %v", err)
	}
	wantTold(t, "main after a helper failed", a)

	c, a, b = setup(t)
	off := false
	c.settings.PoolingEnabled = &off
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "memory pooling is off") {
		t.Errorf("pooling off: %v", err)
	}
	wantTold(t, "main with pooling off", a)
	wantTold(t, "helper with pooling off", b)
}

// rollbackFixture: node "a" is on b200 and Settings hold b300, so a load installs b300 first. Both builds are on
// the controller's disk.
func rollbackFixture(t *testing.T) (*Controller, *loadNode, string) {
	t.Helper()
	c, g := loadFixture(t)
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m"}}
	c.settings.LlamaBuild = "b300"
	v := c.nodes["a"].Hello.Runtime.Variant
	dir := filepath.Join(c.runtimeDir(), v)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	for _, b := range []string{"b200", "b300"} {
		rec := &RuntimeRec{Build: b, Variant: v, Repo: llamaDefaultRepo, Archive: "llama-" + b + ".tar.gz"}
		if err := os.WriteFile(filepath.Join(dir, rec.Archive), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		c.saveKeptRec(rec)
	}
	return c, g, v
}

// loadsOnlyOn makes the node's llama-server exit unless it runs one of builds.
func (g *loadNode) loadsOnlyOn(why string, builds ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.answer["model.load"] = func(json.RawMessage) {
		g.c.mu.Lock()
		on := g.c.nodes[g.id].Hello.Runtime.Build
		g.c.mu.Unlock()
		if slices.Contains(builds, on) {
			g.report("model.load", "m", "ready", "")
		} else {
			g.report("model.load", "m", "failed", why+" on "+on)
		}
	}
}

func notified(c *Controller, event string) int {
	c.nt.mu.Lock()
	defer c.nt.mu.Unlock()
	n := 0
	for _, x := range c.nt.recent {
		if x.Event == event {
			n++
		}
	}
	return n
}

// A new llama.cpp build that cannot run the model is taken back by itself: the person's model keeps working.
func TestLoadGoesBackToTheBuildThatWorked(t *testing.T) {
	c, g, v := rollbackFixture(t)
	g.loadsOnlyOn("llama-server exited (1)", "b200")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "bad new build", g, "runtime.install b300", "model.load m", "runtime.install b200", "model.load m")
	if c.runtimeBlocked("a", v, "b300") == "" {
		t.Error("the build that failed would be installed again on the next load")
	}
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
}

func TestLoadKeepsTheNewBuildWhenItIsNotTheCause(t *testing.T) {
	// The older build does not help: the model is the problem, so the node returns to the new build.
	c, g, v := rollbackFixture(t)
	g.loadsOnlyOn("llama-server exited (1)")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "on b300") {
		t.Errorf("the first failure is the one to report: %v", err)
	}
	wantTold(t, "bad model", g, "runtime.install b300", "model.load m", "runtime.install b200", "model.load m", "runtime.install b300")
	if msg := c.runtimeBlocked("a", v, "b300"); msg != "" {
		t.Errorf("the new build stays blocked although it was not the cause: %s", msg)
	}
	if notified(c, "update_failed") != 0 {
		t.Error("a message says the build went back, but it did not")
	}
	// Failures that say nothing about the build, and a build the node had before, are not a reason to go back.
	c, g, _ = rollbackFixture(t)
	g.loadsOnlyOn("the model is answering a request")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Error("no error")
	}
	wantTold(t, "another failure", g, "runtime.install b300", "model.load m")
	c, g, _ = rollbackFixture(t)
	c.settings.LlamaBuild = "b200"
	g.loadsOnlyOn("llama-server exited (1)")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Error("no error")
	}
	wantTold(t, "same build as before", g, "model.load m")
	// The older build cannot be installed again: the first failure is reported and nothing more is tried.
	c, g, v = rollbackFixture(t)
	g.loadsOnlyOn("llama-server exited (1)", "b200")
	if err := os.Remove(filepath.Join(c.runtimeDir(), v, "rec-b200.json")); err != nil {
		t.Fatal(err)
	}
	c.runtimes[v].Build = "b300"
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "on b300") {
		t.Errorf("no older build: %v", err)
	}
	wantTold(t, "no older build", g, "runtime.install b300", "model.load m")
}

// What the Load button stores and refuses.
func TestLoadRequest(t *testing.T) {
	c, g := loadFixture(t)
	c.nodes["a"].Pool = []string{"d"} // lends to a now
	c.nodes["b"].LoadPrefs = &ModelLoad{Name: "own"}
	b, d := playNode(t, c, "b"), playNode(t, c, "d")
	w := loadReq(c, "a", `{"name":"m","pool":["b"],"gpu_layers":"20","threads":3,"extra_args":" --mlock  -x ","cpu_moe":"4","cache_type":"q8_0","flash_attn":"on","parallel":2}`)
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	waitFor(t, func() bool { return slices.Contains(g.told(), "model.load m") && slices.Contains(d.told(), "rpc.stop") })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	if slices.Contains(b.told(), "rpc.stop") {
		t.Error("the new helper was told to stop")
	}
	a := savedNode(c, "a")
	if a == nil || a.LoadPrefs == nil || !slices.Equal(a.Pool, []string{"b"}) {
		t.Fatalf("the choice does not survive a restart: %+v", a)
	}
	p := a.LoadPrefs
	if p.Name != "m" || p.Ctx != 8192 || p.GPULayers != "20" || p.Threads != 3 || !slices.Equal(p.ExtraArgs, []string{"--mlock", "-x"}) || p.CPUMoe != "4" ||
		p.CacheType != "q8_0" || p.FlashAttn != "on" || p.Parallel != 2 || p.Engine != "" {
		t.Errorf("saved settings: %+v", p)
	}
	if h := savedNode(c, "b"); h == nil || h.LoadPrefs != nil {
		t.Error("the helper would load its own model again after a restart")
	}

	// A load that fails in the background shows on the node's card, and the node is free again.
	g.fails("model.load", "model.load", "m", "boom")
	c.nodes["a"].Pool = nil
	if w := loadReq(c, "a", `{"name":"m","ctx":2048}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	c.mu.Lock()
	op := c.peekLiveLocked("a").op
	c.mu.Unlock()
	if op.State != "failed" || op.LastFailure == nil || op.LastFailure.Error != "boom" {
		t.Errorf("after a failed load the card says %+v", op)
	}
	if a := savedNode(c, "a"); a.LoadPrefs.Ctx != 2048 {
		t.Errorf("context %d, want the one asked for", a.LoadPrefs.Ctx)
	}

	gpu := GPUInfo{Vendor: "nvidia", Backend: "vulkan", VRAMBytes: 8 << 30}
	for _, tc := range []struct {
		name, body string
		set        func()
		code       int
		want       string
	}{
		{"no name", `{}`, nil, 400, "give the model's name"},
		{"not JSON", `{`, nil, 400, "give the model's name"},
		{"unknown model", `{"name":"x"}`, nil, 409, "not ready in the library"},
		{"still downloading", `{"name":"m"}`, func() { c.models["m"].Status = "downloading" }, 409, "not ready in the library"},
		{"offline", `{"name":"m"}`, func() { c.liveLocked("a").conn = nil }, 409, msgNodeOffline},
		{"bad cache type", `{"name":"m","cache_type":"q2"}`, nil, 400, "unknown cache type"},
		{"bad experts", `{"name":"m","cpu_moe":"some"}`, nil, 400, "experts in RAM"},
		{"bad split", `{"name":"m","split_mode":"diagonal"}`, nil, 400, "split across GPUs"},
		{"tensor split, one GPU", `{"name":"m","split_mode":"tensor"}`, func() { c.nodes["a"].Hello.GPUs = []GPUInfo{gpu} }, 400, "fewer than two GPUs"},
		{"tensor split, compressed cache", `{"name":"m","split_mode":"tensor","cache_type":"q8_0"}`, func() { c.nodes["a"].Hello.GPUs = []GPUInfo{gpu, gpu} }, 400, "needs flash attention"},
		{"tensor split, flash off", `{"name":"m","split_mode":"tensor","flash_attn":"off"}`, func() { c.nodes["a"].Hello.GPUs = []GPUInfo{gpu, gpu} }, 400, "needs flash attention"},
		{"tensor split, pool", `{"name":"m","split_mode":"tensor","pool":["b"]}`, func() { c.nodes["a"].Hello.GPUs = []GPUInfo{gpu, gpu} }, 400, "not with a pool"},
	} {
		c, _ = loadFixture(t)
		if tc.set != nil {
			tc.set()
		}
		w := loadReq(c, "a", tc.body)
		if w.Code != tc.code || !strings.Contains(w.Body.String(), tc.want) {
			t.Errorf("%s: %d %s, want %d %q", tc.name, w.Code, w.Body, tc.code, tc.want)
		}
		c.mu.Lock()
		if c.pipelines["a"] != nil || c.nodes["a"].LoadPrefs != nil {
			t.Errorf("%s: a refused request changed the node", tc.name)
		}
		c.mu.Unlock()
	}
	c, g = loadFixture(t)
	c.nodes["a"].Hello.GPUs = []GPUInfo{gpu, gpu}
	if w := loadReq(c, "a", `{"name":"m","split_mode":"tensor"}`); w.Code != 200 {
		t.Errorf("tensor split on two GPUs: %d %s", w.Code, w.Body)
	}
	waitFor(t, func() bool { return slices.Contains(g.told(), "model.load m") })
	// The load saves once more after that: wait for its end, or the test's folder is removed under it.
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
}

// A folder model goes to vLLM with a context its own config allows and none of llama.cpp's options.
func TestLoadRequestForVLLM(t *testing.T) {
	c, g := loadFixture(t)
	n := c.nodes["a"]
	n.Hello.GPUs = []GPUInfo{{Vendor: "nvidia", Backend: "vulkan", VRAMBytes: 24 << 30}}
	n.Hello.Engines = []EngineInfo{{Name: engineVLLM, Version: "0.35.0", Eligible: true}}
	n.Hello.Models = []ModelInfo{{Name: "f"}}
	c.models["f"] = &ModelRec{Name: "f", Status: "ready", Format: modelFormatHF, Storage: "direct", MaxCtx: 32768, Ctx: 16384,
		Files: []ModelFile{{Path: "config.json", Bytes: 900}, {Path: "model.safetensors", Bytes: 4 << 30}}}
	for _, tc := range []struct {
		ask  string
		want int
	}{{`"ctx":999999`, 32768}, {`"ctx":32768`, 32768}, {`"ctx":4096`, 4096}, {`"ctx":0`, 16384}} {
		if w := loadReq(c, "a", `{"name":"f",`+tc.ask+`,"parallel":3,"gpu_layers":"9","extra_args":"--mlock","cache_type":"q2","cpu_moe":"x"}`); w.Code != 200 {
			t.Fatalf("%s: %d %s", tc.ask, w.Code, w.Body)
		}
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
		var ml ModelLoad
		g.body(t, "model.load", &ml)
		if ml.Engine != engineVLLM || ml.Ctx != tc.want || ml.Parallel != 0 {
			t.Errorf("%s: sent %+v, want context %d", tc.ask, ml, tc.want)
		}
		if p := savedNode(c, "a").LoadPrefs; p.Engine != engineVLLM || p.GPULayers != "" || len(p.ExtraArgs) != 0 || p.CacheType != "" || p.CPUMoe != "" || p.Parallel != 0 {
			t.Errorf("%s: saved %+v", tc.ask, p)
		}
	}
	for _, m := range g.told() {
		if m != "model.load f" {
			t.Errorf("a vLLM load sent %s", m)
		}
	}
}

func TestUnloadPauseRemoveAndCleanUp(t *testing.T) {
	c, g := loadFixture(t)
	do := func(h http.HandlerFunc, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/x", strings.NewReader(body))
		r.SetPathValue("id", "a")
		r.SetPathValue("name", "m")
		w := httptest.NewRecorder()
		h(w, r)
		return w
	}
	b := playNode(t, c, "b")
	c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = []string{"b"}, &ModelLoad{Name: "m"}
	stopped := false
	p := newPipeline(func() { stopped = true })
	p.finish()
	c.pipelines["a"] = p
	if w := do(c.handleUnloadModel, ""); w.Code != 200 {
		t.Fatal(w.Body)
	}
	waitFor(t, func() bool {
		return slices.Contains(g.told(), "model.unload") && slices.Contains(b.told(), "rpc.stop")
	})
	if n := savedNode(c, "a"); !stopped || n.LoadPrefs != nil || len(n.Pool) != 0 {
		t.Errorf("setup stopped: %v; after a restart the node would load %+v with %v", stopped, n.LoadPrefs, n.Pool)
	}

	// Pausing works only on a download that is running.
	for _, op := range []OpStatus{{}, {Op: "model.push", Target: "m", State: "downloading"}, {Op: "model.fetch", Target: "m", State: "done"}} {
		stopped = false
		setOps(c, map[string]*nodeOpView{"a": {OpStatus: op}})
		if w := do(c.handlePauseNodeDownload, ""); w.Code != 409 || stopped {
			t.Errorf("pausing %+v: %d, setup stopped: %v", op, w.Code, stopped)
		}
	}
	c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "model.fetch", Target: "m", State: "downloading"}}
	if w := do(c.handlePauseNodeDownload, ""); w.Code != 200 || !stopped {
		t.Errorf("pause: %d %s, setup stopped: %v", w.Code, w.Body, stopped)
	}
	delete(c.pipelines, "a")
	if w := do(c.handlePauseNodeDownload, ""); w.Code != 200 { // the setup had just ended
		t.Errorf("pause without a setup: %d %s", w.Code, w.Body)
	}

	if w := do(c.handleRemoveNodeModel, ""); w.Code != 200 {
		t.Error(w.Body)
	}
	for body, code := range map[string]int{`{}`: 400, `{`: 400, `{"names":[]}`: 400, `{"names":["m"]}`: 200, `{"incomplete":true}`: 200} {
		if w := do(c.handleCleanupNodeModels, body); w.Code != code {
			t.Errorf("clean up %s: %d, want %d", body, w.Code, code)
		}
	}
	waitFor(t, func() bool { return len(g.told()) >= 6 })
	wantTold(t, "all of it", g, "model.unload", "model.fetch.stop m", "model.fetch.stop m", "model.remove m", "model.cleanup", "model.cleanup")

	g.c.mu.Lock()
	c.liveLocked("a").conn = &nodeConn{} // a connection that is closing
	g.c.mu.Unlock()
	if w := do(c.handleRemoveNodeModel, ""); w.Code != 502 {
		t.Errorf("a message that could not be sent: %d", w.Code)
	}
	c.peekLiveLocked("a").conn = nil
	if w := do(c.handleRemoveNodeModel, ""); w.Code != 409 {
		t.Errorf("offline: %d", w.Code)
	}
}

// What a node's report does to its card, its history, the counters and the messages a person gets.
func TestNodeReportsAreCountedOnce(t *testing.T) {
	kinds := func(c *Controller) []string {
		var out []string
		e := c.nodeEventsStore()
		e.mu.Lock()
		defer e.mu.Unlock()
		for _, ev := range e.events["a"] {
			out = append(out, ev.Kind)
		}
		return out
	}
	for _, tc := range []struct {
		op, state string
		kind      string // in the node's history
		card      bool   // shows as a failure on the card
		notify    bool
		counted   uint64
	}{
		{"model.load", "failed", "load_failed", true, true, 1},
		{"model.push", "failed", "load_failed", true, true, 0},
		{"model.fetch", "failed", "load_failed", true, false, 0},
		{"runtime", "failed", "load_failed", true, true, 0},
		{"bench", "failed", "", false, false, 0},
		{"model.load", "ready", "load", false, false, 0},
		{"model.load", "done", "load", false, false, 0},
		{"model.load", "loading", "", false, false, 0},
		{"model.push", "done", "", false, false, 0},
		{"model.unload", "done", "unload", false, false, 0},
		{"model.unload", "ready", "unload", false, false, 0},
		{"model.unload", "stopping", "", false, false, 0},
	} {
		c := gapPool(t)
		for range 2 { // said twice: it still happened once
			c.setNodeOp("a", OpStatus{Op: tc.op, Target: "m", State: tc.state, Error: "why"})
		}
		name := tc.op + " " + tc.state
		var want []string
		if tc.kind != "" {
			want = []string{tc.kind}
		}
		if got := kinds(c); !slices.Equal(got, want) {
			t.Errorf("%s: history %v, want %v", name, got, want)
		}
		c.mu.Lock()
		if f := c.peekLiveLocked("a").op.LastFailure; (f != nil) != tc.card {
			t.Errorf("%s: failure on the card: %+v", name, f)
		}
		if n := c.whyLocked("a").loadFailures; n != tc.counted {
			t.Errorf("%s: counted %d load failures, want %d", name, n, tc.counted)
		}
		c.mu.Unlock()
		if tc.notify {
			waitFor(t, func() bool { return notified(c, "model_failed") > 0 })
		}
		time.Sleep(20 * time.Millisecond) // for a message that must not come
		if n := notified(c, "model_failed"); n > 1 || (n == 1) != tc.notify {
			t.Errorf("%s: %d messages", name, n)
		}
		c.trig.init()
		if n := len(c.trig.ch); (n == 1) != (tc.notify && tc.op != "runtime") || n > 1 {
			t.Errorf("%s: %d events for saved tasks", name, n)
		}
	}

	// A failure stays on the card through the retry, counts up, and goes when a load works.
	c := gapPool(t)
	step := func(op, target, state string) *opFailure {
		c.setNodeOp("a", OpStatus{Op: op, Target: target, State: state, Error: "why"})
		return c.peekLiveLocked("a").op.LastFailure
	}
	step("model.load", "m", "failed")
	if f := step("model.load", "m", "loading"); f == nil || f.Count != 1 {
		t.Errorf("during a retry: %+v", f)
	}
	if f := step("model.load", "m", "failed"); f == nil || f.Count != 2 {
		t.Errorf("second failure: %+v", f)
	}
	if f := step("model.push", "m", "done"); f == nil {
		t.Error("a finished copy cleared the failed load")
	}
	if f := step("model.load", "m", "ready"); f != nil {
		t.Errorf("after a good load: %+v", f)
	}
	step("model.load", "m", "failed")
	if f := step("model.unload", "", "done"); f != nil {
		t.Errorf("after an unload: %+v", f)
	}

	// Another model's failure is news, also right after the first one's.
	c = gapPool(t)
	step("model.load", "m", "failed")
	step("model.load", "m2", "failed")
	waitFor(t, func() bool { return notified(c, "model_failed") == 2 })

	// The result of an operation is still there when the next one has taken the card.
	c = gapPool(t)
	step("model.push", "m", "done")
	step("model.load", "m", "loading")
	if r := c.opResultLocked("a", "model.push", "m"); r == nil || r.State != "done" {
		t.Errorf("the copy's result: %+v", r)
	}
	if r := c.opResultLocked("a", "model.push", "other"); r != nil {
		t.Errorf("a result for a copy that never ran: %+v", r)
	}
	step("model.push", "m", "downloading") // copied again: the old "done" must not end the new wait
	step("model.load", "x", "loading")
	if r := c.opResultLocked("a", "model.push", "m"); r != nil {
		t.Errorf("a stale result: %+v", r)
	}
}

// Which stored models a node may delete to make room. A wrong yes here deletes the only copy.
func TestOnlyReplaceableModelsMakeRoom(t *testing.T) {
	c, _ := loadFixture(t)
	f := []ModelFile{{Path: "x", Bytes: 1}}
	c.models = map[string]*ModelRec{
		"stored":        {Files: f, Storage: "controller", Status: "ready"},
		"stored-half":   {Files: f, Storage: "controller", Status: "downloading"},
		"stored-pinned": {Files: f, Storage: "controller", Status: "ready", Pinned: true},
		"hf":            {Files: f, Storage: "direct", Repo: "o/r", HFFiles: []string{"x"}, Status: "ready"},
		"hf-pinned":     {Files: f, Storage: "direct", Repo: "o/r", HFFiles: []string{"x"}, Status: "ready", Pinned: true},
		"found":         {Files: f, Storage: "direct", Status: "ready"},                                 // only on nodes: no address to get it from again
		"hf-part":       {Files: f, Storage: "direct", Repo: "o/r", Status: "ready"},                    // its addresses are not known
		"empty":         {Storage: "controller", Status: "ready"},                                       // nothing recorded to restore
		"target":        {Files: f, Storage: "direct", Repo: "o/r", HFFiles: []string{"x"}, Status: ""}, // the one being loaded
	}
	h := c.nodes["a"].Hello
	h.Models = []ModelInfo{{Name: "unknown", Bytes: 1 << 20}}
	for name, m := range c.models {
		m.Name = name
		h.Models = append(h.Models, ModelInfo{Name: name, Bytes: 10})
	}
	names, direct, total := c.reclaimableLocked(c.nodes["a"], "target")
	if !slices.Equal(names, []string{"stored"}) || !slices.Equal(direct, []string{"hf"}) || total != 20 {
		t.Errorf("may be removed: %v and %v, %d bytes", names, direct, total)
	}
	// Copies that could not be had again now.
	c.settings.LocalOnly = true
	if names, direct, _ := c.reclaimableLocked(c.nodes["a"], "target"); !slices.Equal(names, []string{"stored"}) || len(direct) != 0 {
		t.Errorf("in Local-only mode: %v and %v", names, direct)
	}
	c.settings.LocalOnly = false
	c.models["stored"].Share, c.models["stored"].Offline = "s1", true
	if names, _, _ := c.reclaimableLocked(c.nodes["a"], "target"); len(names) != 0 {
		t.Errorf("its network folder is offline: %v", names)
	}
	c.models["stored"].Share, c.models["stored"].Offline = "", false
	for i := range h.Models { // another file under the names, from models that were removed from the library
		h.Models[i].Files = []ModelFile{{Path: "x", Bytes: 7}}
	}
	c.models["stored"].CheckCopies, c.models["hf"].CheckCopies = true, true
	if names, direct, _ := c.reclaimableLocked(c.nodes["a"], "target"); len(names)+len(direct) != 0 {
		t.Errorf("not the library's file: %v and %v", names, direct)
	}
	c.models["stored"].CheckCopies, c.models["hf"].CheckCopies = false, false
	if n, d, b := c.reclaimableLocked(nil, ""); n != nil || d != nil || b != 0 {
		t.Error("an unknown node")
	}
	if n, d, b := c.reclaimableLocked(&NodeRec{}, ""); n != nil || d != nil || b != 0 {
		t.Error("a node that never connected")
	}

	// The clean-up setting and a node's own storage limit.
	if r := c.reclaimFor("a", "target"); !r.Enabled || len(r.Names) != 1 || len(r.Direct) != 1 {
		t.Errorf("on: %+v", r)
	}
	c.settings.AutoFreeOff = true
	if r := c.reclaimFor("a", "target"); r.Enabled || len(r.Names)+len(r.Direct) != 0 {
		t.Errorf("off: %+v", r)
	}
	c.nodes["a"].StorageLimitGB = 5
	if r := c.reclaimFor("a", "target"); r.Enabled || len(r.Names) != 1 {
		t.Errorf("off, with a limit on the node: %+v", r)
	}
	c.nodes["new"] = &NodeRec{ID: "new", StorageLimitGB: 5}
	for _, id := range []string{"new", "gone"} {
		if r := c.reclaimFor(id, ""); r == nil || len(r.Names)+len(r.Direct) != 0 {
			t.Errorf("%s: %+v", id, r)
		}
	}
}

// The controller's own copy goes only when the model can be fetched again and nobody is reading the file.
func TestControllerCopyIsKeptWhileNeeded(t *testing.T) {
	for name, set := range map[string]func(c *Controller){
		"no Hugging Face source": func(c *Controller) { c.models["m"].Repo = "" },
		"in a network folder":    func(c *Controller) { c.models["m"].Share = "s1" },
		"not complete":           func(c *Controller) { c.models["m"].Status = "downloading" },
		"being read by a node":   func(c *Controller) { c.modelServes = map[string]int{"m": 1} },
		"being released":         func(c *Controller) { c.releasing = map[string]string{"m": "b"} },
		"on its way to another node": func(c *Controller) {
			c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "m", State: "verifying"}}
		},
	} {
		c, _ := loadFixture(t)
		c.settings.KeepModelCopies = false
		c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m"}}
		set(c)
		c.freeControllerCopy("a", "m")
		if c.models["m"].Storage != "controller" {
			t.Errorf("%s: the copy was removed", name)
		}
	}
}
