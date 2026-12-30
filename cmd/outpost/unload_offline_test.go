package main

import (
	"encoding/json"
	"net/http/httptest"
	"slices"
	"testing"
	"time"
)

func unloadOf(c *Controller, id string) int {
	r := httptest.NewRequest("POST", "/x", nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.handleUnloadModel(w, r)
	return w.Code
}

// Unload on a node that is away for a moment, or whose connection ends just then, is refused, and the node keeps its
// model. Its saved load settings were cleared all the same, and a task's loan with them: back again, it ran the task's
// model for good. Found by the drill of December 30.
func TestRefusedUnloadKeepsTheLoan(t *testing.T) {
	for _, tc := range []struct {
		name string
		away bool
		code int
	}{{"offline", true, 409}, {"connection lost at the send", false, 502}} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLoanRig(t, map[string]string{"n1": "own"})
			tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
			r.borrow(t, "n1", "task-model", "t1")
			if tc.away {
				r.c.mu.Lock()
				r.c.liveLocked("n1").conn = nil
				r.c.mu.Unlock()
			}
			if code := unloadOf(r.c, "n1"); code != tc.code {
				t.Fatalf("unload said %d", code)
			}
			if r.loan("n1") == nil || r.c.isTurnedDown("n1", "task-model") {
				t.Fatalf("settings %q, loan %+v, turned down %v", r.prefs("n1"), r.loan("n1"), r.c.isTurnedDown("n1", "task-model"))
			}
			if n := savedNode(r.c, "n1"); n.LoadPrefs == nil || n.LoadPrefs.Loan == nil {
				t.Errorf("on disk: %+v", n.LoadPrefs)
			}
			r.online("n1", "task-model")
			setStatus(tk, "done")
			r.c.settleSwaps(tk)
			r.pass(t, time.Now())
			if r.prefs("n1") != "own 8192" || swapStates(tk) != "restored" {
				t.Errorf("the node was not given back: %q, card %q", r.prefs("n1"), swapStates(tk))
			}
		})
	}
}

// The same for a pool: it stands as long as its main node was not told, and its helpers go on lending.
func TestRefusedUnloadKeepsThePool(t *testing.T) {
	for _, tc := range []struct {
		name  string
		do    func(c *Controller)
		pool  bool
		prefs string
	}{
		{"offline", func(c *Controller) { c.liveLocked("a").conn = nil }, true, "m"},
		{"connection lost at the send", func(c *Controller) { c.liveLocked("a").conn = &nodeConn{} }, true, "m"},
		{"lost while a model was being copied to the node", func(c *Controller) {
			c.liveLocked("a").conn = &nodeConn{}
			p := newPipeline(func() {})
			p.release = true
			c.pipelines["a"] = p
		}, true, "m"},
		{"lost while the setup of the pool ran", func(c *Controller) {
			c.liveLocked("a").conn = &nodeConn{}
			p := newPipeline(func() {})
			p.before = &ModelLoad{Name: "own"}
			p.finish()
			c.pipelines["a"] = p
		}, false, "own"},
		{"lost, and the helper runs its own model now", func(c *Controller) {
			c.liveLocked("a").conn = &nodeConn{}
			c.nodes["b"].LoadPrefs = &ModelLoad{Name: "x"}
		}, false, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := loadTestController(t)
			told := recordingNode(t, c, "b")
			c.mu.Lock()
			c.nodes["a"] = &NodeRec{ID: "a", Pool: []string{"b"}, PoolDue: true, LoadPrefs: &ModelLoad{Name: "m"}}
			c.nodes["b"] = &NodeRec{ID: "b"}
			tc.do(c)
			c.mu.Unlock()
			if code := unloadOf(c, "a"); code == 200 {
				t.Fatal("said it worked")
			}
			c.mu.Lock()
			n := *c.nodes["a"]
			c.mu.Unlock()
			prefs := ""
			if n.LoadPrefs != nil {
				prefs = n.LoadPrefs.Name
			}
			if len(n.Pool) == 1 != tc.pool || n.PoolDue != tc.pool || prefs != tc.prefs {
				t.Errorf("pool %v (due %v), settings %q", n.Pool, n.PoolDue, prefs)
			}
			if tc.pool {
				time.Sleep(50 * time.Millisecond)
				if slices.Contains(told(), "rpc.stop") {
					t.Error("the helper was told to stop lending")
				}
			} else {
				waitUntil(t, "the helper's release", func() bool { return slices.Contains(told(), "rpc.stop") })
			}
		})
	}
}

// A download that the node goes on with when it is back needs the setup that waits for it.
func TestPausingADownloadOnAnOfflineNodeKeepsItsSetup(t *testing.T) {
	c := loadTestController(t)
	stopped := false
	p := newPipeline(func() { stopped = true })
	p.finish()
	c.mu.Lock()
	c.nodes["a"] = &NodeRec{ID: "a", Hello: &Hello{AgentVersion: Version}}
	c.pipelines["a"] = p
	c.liveLocked("a").conn = nil
	c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "model.fetch", Target: "m", State: "downloading"}}
	c.mu.Unlock()
	r := httptest.NewRequest("POST", "/x", nil)
	r.SetPathValue("id", "a")
	w := httptest.NewRecorder()
	c.handlePauseNodeDownload(w, r)
	if w.Code != 409 || stopped {
		t.Errorf("%d %s, setup stopped: %v", w.Code, w.Body, stopped)
	}
}

// Undoing an automatic load is an Unload too.
func TestUndoThatDoesNotReachTheNodeKeepsItsSettings(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	if err := r.c.unloadUndone(&PlaceEvent{Node: "n1", Action: "load", Model: "own"}); err == nil {
		t.Fatal("said it worked")
	}
	if r.prefs("n1") != "own 8192" || r.c.isTurnedDown("n1", "own") {
		t.Errorf("settings %q, turned down %v", r.prefs("n1"), r.c.isTurnedDown("n1", "own"))
	}
}

// What came in while the node could not be reached yet undid the way back.
func TestHelperGoesOnLendingWhileItsPoolIsBeingEnded(t *testing.T) {
	c := loadTestController(t)
	told := recordingNode(t, c, "b")
	c.mu.Lock()
	c.nodes["a"] = &NodeRec{ID: "a", Pool: []string{"b"}, LoadPrefs: &ModelLoad{Name: "m"}}
	c.nodes["b"] = &NodeRec{ID: "b"}
	c.liveLocked("a").conn = &nodeConn{}
	p := newPipeline(func() {}) // a setup that takes its time to stop: the window is 5 s
	p.auto = true
	c.pipelines["a"] = p
	c.mu.Unlock()
	go func() {
		time.Sleep(time.Second)
		b, _ := json.Marshal(Heartbeat{RPCEndpoint: "192.0.2.2:50052"})
		c.handleNodeMessage("b", &Envelope{Type: "node.heartbeat", Body: b})
	}()
	unloadOf(c, "a")
	time.Sleep(200 * time.Millisecond)
	c.mu.Lock()
	n := *c.nodes["a"]
	c.mu.Unlock()
	if len(n.Pool) != 1 || slices.Contains(told(), "rpc.stop") {
		t.Errorf("pool %v, the helper was told %v", n.Pool, told())
	}
}

func TestTwoRefusedUnloadsKeepTheSettings(t *testing.T) {
	c := loadTestController(t)
	c.mu.Lock()
	c.nodes["a"] = &NodeRec{ID: "a", LoadPrefs: &ModelLoad{Name: "m"}}
	c.liveLocked("a").conn = &nodeConn{}
	p := newPipeline(func() {})
	p.auto = true
	c.pipelines["a"] = p
	c.mu.Unlock()
	done := make(chan int)
	go func() { done <- unloadOf(c, "a") }()
	time.Sleep(500 * time.Millisecond)
	unloadOf(c, "a")
	<-done
	c.mu.Lock()
	n := *c.nodes["a"]
	c.mu.Unlock()
	if n.LoadPrefs == nil {
		t.Error("both refused, settings erased")
	}
}
