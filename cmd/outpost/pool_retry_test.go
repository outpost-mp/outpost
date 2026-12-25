package main

import (
	"encoding/json"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// retrying makes the pool keeper's setup of node a's pool in gapPool, which ends when it is cancelled.
func retrying(c *Controller) (cancelled func() bool) {
	stop := make(chan struct{})
	p := newPipeline(nil)
	p.cancel = func() {
		select {
		case <-stop:
		default:
			close(stop)
		}
	}
	p.auto = true
	c.mu.Lock()
	c.pipelines["a"] = p
	c.mu.Unlock()
	go func() { <-stop; time.Sleep(50 * time.Millisecond); c.endPipeline("a", p) }()
	return func() bool {
		select {
		case <-p.done:
			return true
		default:
			return false
		}
	}
}

// A person's load is not refused because the pool keeper happens to try the node's failed pool again.
func TestALoadWinsOverAPoolRetry(t *testing.T) {
	c := gapPool(t)
	told := recordPoolNode(t, c, "b")
	c.models["x"] = &ModelRec{Name: "x", Status: "ready"}
	ended := retrying(c)
	c.mu.Lock()
	for _, f := range c.nodeFitsLocked(memNeed{}) {
		if f.NodeID == "a" && !f.CanLoad {
			t.Error("the Models page shows the node as busy")
		}
	}
	lv := c.liveLocked("a")
	lv.poolFails, lv.poolNext, lv.poolStale = 5, time.Now().Add(time.Hour), time.Now()
	c.nodes["a"].PoolGave = &poolGave{}
	c.mu.Unlock()
	if w := loadReq(c, "a", `{"name":"x"}`); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	if !ended() {
		t.Fatal("the load went on before the retry had stopped sending")
	}
	c.mu.Lock()
	n := c.nodes["a"]
	if n.LoadPrefs.Name != "x" || len(n.Pool) != 0 || lv.poolFails != 0 || n.PoolGave != nil || !lv.poolNext.IsZero() || !lv.poolStale.IsZero() {
		t.Errorf("prefs %v, pool %v, fails %d", n.LoadPrefs, n.Pool, lv.poolFails)
	}
	c.mu.Unlock()
	waitFor(t, func() bool { return slices.Contains(told(), "rpc.stop") }) // the pool's helper is free again
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
}

// Tries of a pool that does not load get rarer, until a node of it comes back or a person loads it.
func TestPoolRetriesGetRarer(t *testing.T) {
	var got []time.Duration
	for i := 1; i <= 8; i++ {
		got = append(got, poolRetryWait(i))
	}
	m := time.Minute
	if want := []time.Duration{90 * time.Second, 3 * m, 6 * m, 12 * m, 24 * m, 48 * m, 60 * m, 60 * m}; !slices.Equal(got, want) {
		t.Fatalf("waits %v, want %v", got, want)
	}

	c := gapPool(t) // the model is not in the library, so each try fails at once
	last := map[string]time.Time{}
	try := func() bool {
		last["a"] = time.Now().Add(-2 * time.Minute)
		was := last["a"]
		c.poolKeeperPass(last, map[string]bool{})
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
		return !last["a"].Equal(was)
	}
	set := func(f func(lv *nodeLive)) { c.mu.Lock(); f(c.liveLocked("a")); c.mu.Unlock() }
	if !try() || try() {
		t.Fatal("want one try, and none right after its failure")
	}
	c.mu.Lock()
	st := c.opResultLocked("a", "model.load", "m")
	c.mu.Unlock()
	if st == nil || !strings.Contains(st.Error, "tried again by itself in about 2 minutes") {
		t.Fatalf("the error does not say when it is tried again: %+v", st)
	}
	set(func(lv *nodeLive) { lv.poolNext = time.Now().Add(-time.Second) })
	if !try() {
		t.Fatal("not tried again when the wait was over")
	}
	set(func(lv *nodeLive) {
		if wait := time.Until(lv.poolNext); lv.poolFails != 2 || wait < 2*m || wait > 3*m {
			t.Errorf("after two failures: %d, wait %s", lv.poolFails, wait)
		}
		lv.poolFails, lv.poolStale = 6, time.Now() // a helper is back
	})
	if !try() {
		t.Fatal("not tried when a node of the pool came back")
	}
	set(func(lv *nodeLive) {
		if lv.poolFails != 1 {
			t.Errorf("failures from before the node came back still count: %d", lv.poolFails)
		}
	})
	if c.poolTried("a", nil, nil); c.peekLiveLocked("a").poolFails != 0 {
		t.Error("a pool that loaded keeps its failures")
	}
	if s := c.poolTried("d", nil, errors.New("no")); s != "" || c.peekLiveLocked("d").poolFails != 0 {
		t.Errorf("a node without a pool: %q", s)
	}
}

// A first load by a person that fails is not tried again at once, and says when it will be.
func TestAFailedPoolLoadWaits(t *testing.T) {
	c := gapPool(t)
	c.models["m"] = &ModelRec{Name: "m", Status: "ready"}
	c.nodes["b"].Hello.Runtime = nil
	recordPoolNode(t, c, "a")
	loadClaimHook = func() { c.mu.Lock(); c.lives["b"].conn = &nodeConn{}; c.mu.Unlock() }
	defer func() { loadClaimHook = nil }()
	if w := loadReq(c, "a", `{"name":"m","pool":["b"]}`); w.Code != 200 {
		t.Fatalf("status %d: %s", w.Code, w.Body)
	}
	c.mu.Lock()
	delete(c.models, "m") // whatever step it is at, it cannot go on for long
	c.mu.Unlock()
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	c.mu.Lock()
	defer c.mu.Unlock()
	if lv := c.liveLocked("a"); lv.poolFails != 1 || time.Until(lv.poolNext) < time.Minute {
		t.Errorf("fails %d, next in %s", lv.poolFails, time.Until(lv.poolNext))
	}
}

// Deleting a pool's model from its main node ends the pool, or the next retry would copy the model there again.
func TestDeletingAPoolsModelEndsThePool(t *testing.T) {
	del := func(c *Controller, body string) int {
		w, r := httptest.NewRecorder(), httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", "a")
		if r.SetPathValue("name", "m"); body == "" {
			c.handleRemoveNodeModel(w, r)
		} else {
			c.handleCleanupNodeModels(w, r)
		}
		return w.Code
	}
	for _, tc := range []struct {
		name, body, loaded string
		set                func(c *Controller)
		ends               bool
	}{
		{"deleted", "", "", nil, true},
		{"cleaned up", `{"names":["y","m"]}`, "", nil, true},
		{"draft model cleaned up", `{"names":["dr"]}`, "", func(c *Controller) { c.nodes["a"].LoadPrefs.Draft = "dr" }, true},
		{"another model cleaned up", `{"names":["y",""]}`, "", nil, false},
		{"loaded", "", "m", nil, false},
		{"a person is loading it", "", "", func(c *Controller) { c.pipelines["a"] = newPipeline(func() {}) }, false},
	} {
		c := gapPool(t)
		main, helper := recordPoolNode(t, c, "a"), recordPoolNode(t, c, "b")
		c.mu.Lock()
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: tc.loaded}
		if tc.set != nil {
			tc.set(c)
		}
		c.mu.Unlock()
		if code := del(c, tc.body); code != 200 {
			t.Fatalf("%s: status %d", tc.name, code)
		}
		c.mu.Lock()
		ended := c.nodes["a"].LoadPrefs == nil && len(c.nodes["a"].Pool) == 0
		c.mu.Unlock()
		if ended != tc.ends {
			t.Errorf("%s: the pool ended = %v, want %v", tc.name, ended, tc.ends)
		}
		waitFor(t, func() bool { return len(main()) > 0 })
		if tc.ends {
			waitFor(t, func() bool { return slices.Contains(helper(), "rpc.stop") })
		}
	}

	// While a retry runs: it stops first, and what it may have sent is undone before the model goes.
	c := gapPool(t)
	main := recordPoolNode(t, c, "a")
	c.liveLocked("a").hb = &Heartbeat{}
	ended := retrying(c)
	if code := del(c, ""); code != 200 || !ended() {
		t.Fatalf("status %d, retry ended %v", code, ended())
	}
	waitFor(t, func() bool { return slices.Equal(main(), []string{"model.unload", "model.remove"}) })
}

// The download that a retry had asked for stops with it, unless the new load needs that model.
func TestARetrysDownloadStopsWithIt(t *testing.T) {
	for _, tc := range []struct {
		needed string
		stops  bool
	}{{"x", true}, {"m", false}} {
		c := gapPool(t)
		c.nodes["a"].Hello.AgentVersion = Version
		main := recordPoolNode(t, c, "a")
		ended := retrying(c)
		c.setNodeOp("a", OpStatus{Op: "model.fetch", Target: "m", State: "downloading"})
		c.mu.Lock()
		p := c.pipelines["a"]
		c.mu.Unlock()
		p.cancel()
		back := make(chan struct{})
		go func() { c.endRetry("a", p, tc.needed, ""); close(back) }()
		if tc.stops {
			waitFor(t, func() bool { return slices.Equal(main(), []string{"model.fetch.stop"}) })
			select {
			case <-back:
				t.Error("went on before the node had stopped the download")
			default:
			}
			c.setNodeOp("a", OpStatus{Op: "model.fetch", Target: "m", State: "paused"})
		}
		<-back
		if !ended() || !tc.stops && len(main()) != 0 {
			t.Errorf("needs %s: retry ended %v, sent %v", tc.needed, ended(), main())
		}
	}
}

// A pool that failed does not take down another model that answers on its main node, unless something changed, and then once.
func TestAFailedPoolLeavesAnAnsweringModelAlone(t *testing.T) {
	last := map[string]time.Time{}
	var c *Controller
	try := func() bool { // the model is not in the library, so each try fails at once
		was := time.Now().Add(-2 * time.Hour)
		last["a"] = was
		c.mu.Lock()
		c.peekLiveLocked("a").poolNext = time.Time{}
		c.mu.Unlock()
		c.poolKeeperPass(last, map[string]bool{})
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
		return !last["a"].Equal(was)
	}
	once := func(what string, first bool) {
		t.Helper()
		if got := try(); got != first {
			t.Errorf("%s: tried = %v, want %v", what, got, first)
		}
		if try() {
			t.Errorf("%s: tried a second time", what)
		}
	}
	set := func(f func()) { c.mu.Lock(); f(); c.mu.Unlock() }
	fresh := func(hb *Heartbeat) {
		c = gapPool(t)
		c.nodes["a"].Hello.RunID, c.nodes["b"].Hello.RunID = "a1", "b1"
		c.liveLocked("a").hb = hb
		if s := c.poolTried("a", c.poolGaveLocked("a", c.settledBuilds(), false), errors.New("no")); !strings.Contains(s, "unless another model runs") {
			t.Errorf("the error says %q", s)
		}
	}

	fresh(&Heartbeat{LoadedModel: "x", InferenceRdy: true})
	once("nothing changed", false)
	set(func() { c.liveLocked("a").poolStale = time.Now() }) // the link of a node was lost for a moment
	once("the same run of a node connected again", false)
	set(func() {
		if lv := c.liveLocked("a"); !lv.poolStale.IsZero() || c.servesNowLocked("a") != "x" {
			t.Error("the model that answers is counted as about to be replaced")
		}
	})
	set(func() { c.nodes["b"].Hello.RunID = "b2" })
	once("a node was restarted", true)
	set(func() { c.nodes["b"].Hello.RunID = "b3" })
	once("a node was restarted again", false)
	set(func() { c.nodes["b"].Hello.AgentVersion = "9.9.9"; c.rollout = &rolloutState{} })
	once("a new version, while the others are being updated", false)
	now := time.Now()
	set(func() { c.rollout.Ended = &now })
	once("a new version", true)
	set(func() { c.settings.LlamaBuild = "b300" })
	once("another llama.cpp build", true)
	set(func() { c.nodes["a"].KeepFreeRAMGB = 4 })
	once("a node's settings", true)
	fresh(&Heartbeat{LoadedModel: "x"})
	once("the other model is still starting", false)

	// With nothing else running the pool is the wanted state, and it is tried on and on.
	for name, hb := range map[string]*Heartbeat{"nothing": {}, "the pool's own": {LoadedModel: "m", LlamaError: "no"}, "a model that stopped": {LoadedModel: "x", LlamaError: "no"}} {
		fresh(hb)
		if first, second := try(), try(); !first || !second {
			t.Errorf("%s runs: the pool is given up", name)
		}
	}

	// A node that is just back has not said yet what it loads by itself.
	fresh(&Heartbeat{recv: now.Add(-time.Hour)})
	set(func() { c.peekLiveLocked("a").conn.since = now })
	if try() {
		t.Error("tried before the first report")
	}
	set(func() { c.liveLocked("a").hb = &Heartbeat{recv: now.Add(time.Second)} })
	if !try() {
		t.Error("not tried after a report that names no model")
	}

	// It is known after a restart of the controller, and forgotten when the pool loads or a person loads something.
	b, _ := json.Marshal(c.nodes["a"])
	var n NodeRec
	if json.Unmarshal(b, &n); n.PoolGave == nil || *n.PoolGave != *c.nodes["a"].PoolGave {
		t.Errorf("not saved: %+v", n.PoolGave)
	}
	if c.poolTried("a", nil, nil); c.nodes["a"].PoolGave != nil {
		t.Error("still counted as failed after it loaded")
	}
}

// What changes while a pool is being tried was not tried yet, so it is a reason for one more try. That goes for the pool
// keeper's tries and for a person's load.
func TestAChangeDuringATryIsNotCountedAsTried(t *testing.T) {
	for _, byHand := range []bool{false, true} {
		for what, tc := range map[string]struct {
			during, after func(c *Controller)
			again         bool
		}{
			"nothing":          {func(c *Controller) {}, func(c *Controller) {}, false},
			"a node restarted": {func(c *Controller) { c.nodes["b"].Hello.RunID = "b2" }, func(c *Controller) {}, true},
			"a setting":        {func(c *Controller) { c.nodes["b"].KeepFreeRAMGB = 4 }, func(c *Controller) {}, true},
			"a node dropped out and is back": {func(c *Controller) { c.liveLocked("d").conn = c.liveLocked("b").conn; c.liveLocked("b").conn = nil },
				func(c *Controller) { c.liveLocked("b").conn = c.liveLocked("d").conn }, true},
		} {
			c, a := loadFixture(t)
			playNode(t, c, "b")
			c.mu.Lock()
			c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = []string{"b"}, &ModelLoad{Name: "m"}
			c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m"}}
			c.nodes["a"].Hello.RunID, c.nodes["b"].Hello.RunID = "a1", "b1"
			c.mu.Unlock()
			if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil { // the very first load also settles on a llama.cpp build
				t.Fatal(err)
			}
			a.mu.Lock()
			a.answer["model.load"] = func(json.RawMessage) {
				c.mu.Lock()
				tc.during(c)
				c.mu.Unlock()
				a.report("model.load", "m", "failed", "no")
			}
			a.mu.Unlock()
			if byHand {
				if code, b := postTo(c.handleLoadModel, "id", "a", `{"name":"m","pool":["b"]}`); code != 200 {
					t.Fatal(code, b)
				}
			} else {
				c.poolKeeperPass(map[string]time.Time{}, map[string]bool{})
			}
			waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
			settled := c.settledBuilds()
			c.mu.Lock()
			tc.after(c)
			if c.nodes["a"].PoolGave == nil {
				t.Fatalf("%s, by hand %v: the failure is not noted; the node was told %v", what, byHand, a.told())
			}
			if got := c.poolMayWorkLocked("a", settled); got != tc.again {
				t.Errorf("%s, by hand %v: a reason to try again = %v", what, byHand, got)
			}
			c.mu.Unlock()
		}
	}
}
