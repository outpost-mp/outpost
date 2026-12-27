package main

import (
	"context"
	"net"
	"slices"
	"strings"
	"testing"
	"time"
)

// impatient makes a load that finds the model answering give up at once.
func impatient(t *testing.T) {
	was := answerPatience
	t.Cleanup(func() { answerPatience = was })
	answerPatience = 0
}

// A pool that cannot form because a helper is not reached leaves the running model alone. One that fails later has taken
// it down, and the controller's model.back loads it again.
func TestAFailedPoolGivesTheModelBack(t *testing.T) {
	was := helperPatience
	t.Cleanup(func() { helperPatience = was })
	helperPatience = 0
	s, ml, _ := poolNode(t, "")
	s.model("x", "x.gguf")
	sent := recordNodeSends(t, s.Node)
	s.loadAsked(ModelLoad{Name: "x", GPULayers: "0"}, s.llama.beginLoad("x"))
	runs := func() bool { m, ready, _, e := s.llama.status(); return m == "x" && ready && e == "" }
	if !runs() {
		t.Fatalf("x did not load: %s", s.lastErr())
	}
	gone, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	gone.Close()
	away := ml
	away.RPCPeers = []RPCPeer{ml.RPCPeers[0]}
	away.RPCPeers[0].Addr = gone.Addr().String()
	s.started()
	s.loadAsked(away, s.llama.beginLoad(ml.Name))
	if !runs() || strings.Join(s.started(), "") != "" {
		t.Fatal("a helper that is not reached took the running model down")
	}
	waitFor(t, func() bool {
		return slices.ContainsFunc(statusesOf(sent(), "model.load"), func(x string) bool {
			return strings.Contains(x, "cannot reach") && strings.Contains(x, helperUnreached) // the controller goes by that: such a pool is tried again in its turn
		})
	})

	bad := ml
	bad.RPCPeers = []RPCPeer{streamHelper(t, "tok", onlyGreets)}
	s.loadAsked(bad, s.llama.beginLoad(ml.Name))
	if m, _, _, _ := s.llama.status(); m != "" {
		t.Fatalf("this pool should have failed after it took the card: %q", m)
	}
	s.loadBack(nextTicket())
	waitFor(t, runs)
	s.started()
	s.loadBack(nextTicket()) // a model runs: nothing to do
	time.Sleep(200 * time.Millisecond)
	if !runs() || strings.Join(s.started(), "") != "" {
		t.Error("a running model was loaded again")
	}
	s.unloadAsked(s.beginBoth())
	s.loadBack(nextTicket())
	time.Sleep(200 * time.Millisecond)
	if m, _, _, _ := s.llama.status(); m != "" {
		t.Errorf("%q came back after a person unloaded it", m)
	}
}

// For some seconds after an answer the node still saves the chat's cache: a load waits for that.
func TestALoadWaitsForTheEndOfAnAnswer(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.model("b", "b.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	take := func() {
		if e := s.llama.takeTurn("m"); e != nil {
			t.Error(e.Message)
		}
		time.AfterFunc(300*time.Millisecond, func() { s.llama.mu.Lock(); s.llama.busy--; s.llama.mu.Unlock() })
	}
	take()                                                  // still busy when the load begins
	s.llama.pause = once("load:checked", func() { take() }) // and again when it is about to stop the server
	s.llama.load(ModelLoad{Name: "b", GPULayers: "0"})
	if m, ready, _, e := s.llama.status(); m != "b" || !ready {
		t.Errorf("model %q, ready %v: %s", m, ready, e)
	}
}

// An unload that comes while a load waits for the answer is not held up, and the load ends without an error of its own.
func TestAnUnloadEndsALoadThatWaitsForAnAnswer(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	s.model("b", "b.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if e := s.llama.takeTurn("m"); e != nil {
		t.Fatal(e.Message)
	}
	done := make(chan struct{})
	want := s.llama.beginLoad("b")
	go func() { defer close(done); s.loadAsked(ModelLoad{Name: "b", GPULayers: "0"}, want) }()
	time.Sleep(200 * time.Millisecond)
	s.unloadAsked(s.beginBoth())
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("the load still waits")
	}
	if m, _, _, e := s.llama.status(); m != "" || e != "" {
		t.Errorf("model %q, error %q", m, e)
	}
	waitFor(t, func() bool { return len(statusesOf(sent(), "model.load")) > 0 })
	if st := statusesOf(sent(), "model.load"); strings.Contains(strings.Join(st, "\n"), "answering") {
		t.Errorf("the controller heard %q", st)
	}
}

// After its own try of a pool failed, the pool keeper has the node load the earlier model again; not when a person took over.
func TestThePoolKeeperGivesTheModelBack(t *testing.T) {
	c := gapPool(t) // the model is not in the library, so the try fails at once
	told := recordPoolNode(t, c, "a")
	c.poolKeeperPass(map[string]time.Time{}, map[string]bool{})
	waitFor(t, func() bool { return slices.Contains(told(), "model.back") })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	n := len(told())
	c.loadBackAfterTry(ctx, "a")
	time.Sleep(50 * time.Millisecond)
	if len(told()) != n {
		t.Error("sent after the try was cancelled")
	}
}
