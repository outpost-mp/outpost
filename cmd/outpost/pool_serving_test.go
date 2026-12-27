package main

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"
)

// While the pool keeper tries a pool that failed, the model that answers in its place is still there for questions,
// until the node really stops it. A person's own setup takes the node at once, as before.
func TestAModelAnswersWhileItsPoolIsTried(t *testing.T) {
	c := gapPool(t)
	c.mu.Lock()
	c.models["x"] = &ModelRec{Name: "x"}
	c.nodes["a"].PoolGave = &poolGave{Unreached: true}
	lv := c.liveLocked("a")
	lv.lastSeen = time.Now()
	lv.hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true, recv: time.Now()}
	c.mu.Unlock()
	serves := func() (bool, bool) {
		works := slices.Contains(c.workerNodes(), "a")
		listed := slices.ContainsFunc(c.apiModels(), func(m apiModel) bool { return m.ID == "x" && m.Loaded })
		if listed != works {
			t.Errorf("the list of models shows x as loaded: %v, and the node takes work: %v", listed, works)
		}
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.modelServedLocked("x", time.Now()), works
	}
	if served, works := serves(); !served || !works {
		t.Fatalf("before any setup: served %v, takes work %v", served, works)
	}
	try := newPipeline(func() {})
	try.auto = true
	c.mu.Lock()
	c.pipelines["a"] = try
	c.mu.Unlock()
	if served, works := serves(); !served || !works {
		t.Errorf("during the pool keeper's try, while the node still looks for its helpers: served %v, takes work %v", served, works)
	}
	for what, hb := range map[string]Heartbeat{
		"the node has stopped the model for the pool":      {},
		"the pool's model is starting":                     {LoadedModel: "m", LoadedPooled: true},
		"the model it goes back to is starting, not ready": {LoadedModel: "x"},
	} {
		hb.recv = time.Now()
		c.mu.Lock()
		c.liveLocked("a").hb = &hb
		c.mu.Unlock()
		if served, works := serves(); served || works {
			t.Errorf("%s: served %v, takes work %v", what, served, works)
		}
	}
	// A person's Load of the pool, which has not failed before.
	for _, tc := range []struct {
		what   string
		hb     Heartbeat
		change func(n *NodeRec, p *pipeline)
		serves bool
	}{
		{"while the node looks for its helpers", Heartbeat{LoadedModel: "x", InferenceRdy: true}, nil, true},
		{"the pool's model runs alone", Heartbeat{LoadedModel: "m", InferenceRdy: true}, nil, true},
		{"the node has stopped the model", Heartbeat{}, nil, false},
		{"the model is starting", Heartbeat{LoadedModel: "x"}, nil, false},
		{"the model has helpers, which go", Heartbeat{LoadedModel: "x", InferenceRdy: true, LoadedPooled: true}, nil, false},
		{"questions kept the load from starting", Heartbeat{LoadedModel: "x", InferenceRdy: true}, func(_ *NodeRec, p *pipeline) { p.alone = true }, false},
		{"a load without helpers", Heartbeat{LoadedModel: "x", InferenceRdy: true}, func(n *NodeRec, _ *pipeline) { n.Pool = nil }, false},
		{"a node too old to say whether it has helpers", Heartbeat{LoadedModel: "x", InferenceRdy: true}, func(n *NodeRec, _ *pipeline) { n.Hello.Features = nil }, false},
		{"a load for a request or a task", Heartbeat{LoadedModel: "x", InferenceRdy: true}, func(_ *NodeRec, p *pipeline) { p.byHand, p.gives = false, true }, false},
	} {
		p := newPipeline(func() {})
		p.byHand = true
		tc.hb.recv = time.Now()
		c.mu.Lock()
		n := c.nodes["a"]
		n.PoolGave, n.Pool, n.Hello.Features = nil, []string{"b"}, []string{featSaysPooled}
		if tc.change != nil {
			tc.change(n, p)
		}
		c.liveLocked("a").hb = &tc.hb
		c.pipelines["a"] = p
		got := !c.setupTakesModelLocked("a") && tc.hb.InferenceRdy
		c.mu.Unlock()
		if got != tc.serves {
			t.Errorf("a person's Load, %s: counted on = %v, want %v", tc.what, got, tc.serves)
		}
		if tc.hb.LoadedModel == "m" {
			continue // serves asks for x
		}
		if served, works := serves(); served != tc.serves || works != tc.serves {
			t.Errorf("a person's Load, %s: served %v, takes work %v, want %v", tc.what, served, works, tc.serves)
		}
	}
}

// A person presses Load for a pool on a node whose model answers. Until the node stops that model, a question for it is
// answered there and not loaded onto another node; and however many questions come, the pool is loaded in the end.
func TestQuestionsDuringAPersonsPooledLoad(t *testing.T) {
	for _, tc := range []struct {
		name          string
		blocked, busy bool
		long          int // an answer that began before the load goes on for this many of its tries
		runs          string
		tries         int
	}{
		{"a helper behind a firewall", true, false, 0, "x", 1},
		{"helpers that are reached", false, false, 0, "m", 1},
		{"questions without a gap", false, true, 0, "m", 2},
		{"questions without a gap, and one long answer", false, true, 3, "m", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pause := pastAnswersPause
			pastAnswersPause = 10 * time.Millisecond
			t.Cleanup(func() { pastAnswersPause = pause })
			w := newOrderWorld(t, 1, "a", "b", "c")
			w.rest()
			w.load("a", "x", nil)
			w.load("c", "m", nil) // a node that would load x over its own model
			w.settle(1)
			w.set("b", tc.blocked, false)
			w.mu.Lock()
			a, asked := w.nodes["a"], 0
			before, others := a.loads, w.nodes["c"].loads
			if tc.busy { // it answers for as long as the controller sends it questions
				long := tc.long
				a.busy = func() bool {
					if slices.Contains(w.c.workerNodes(), "a") {
						return true
					}
					long--
					return long >= 0
				}
			}
			w.also = func(n *orderNode, env Envelope) {
				if n != a || env.Type != "model.load" || asked > 0 {
					return
				}
				asked++
				ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
				defer cancel()
				if err := w.c.ensureModelReady(ctx, "x", false); err != nil {
					t.Errorf("a question for x while the node looks for its helpers: %v", err)
				}
				if !slices.Contains(w.c.workerNodes(), "a") {
					t.Error("the node whose model still answers gets no questions")
				}
			}
			w.mu.Unlock()
			if !w.load("a", "m", []string{"b"}) {
				t.Fatal("the load was refused")
			}
			w.rest()
			failures := uint64(1)
			if !tc.blocked {
				failures = 0
			}
			w.c.mu.Lock()
			if got := w.c.whyLocked("a").loadFailures; got != failures {
				t.Errorf("%d loads were noted as failed, want %d", got, failures)
			}
			w.c.mu.Unlock()
			w.mu.Lock()
			defer w.mu.Unlock()
			if asked == 0 || a.loaded != tc.runs || a.err != "" || a.loads-before != tc.tries {
				t.Errorf("asked %d times; the node runs %q (%s) after %d loads, want %q after %d", asked, a.loaded, a.err, a.loads-before, tc.runs, tc.tries)
			}
			if c := w.nodes["c"]; c.loads != others || c.loaded != "m" {
				t.Errorf("another node was given a load for the question: it runs %q", c.loaded)
			}
		})
	}
}

// A node that never stops answering ends a person's pooled Load with that reason, noted once as a failure.
func TestAPersonsPooledLoadGivesUpOnAnEndlessAnswer(t *testing.T) {
	pause, long := pastAnswersPause, pastAnswersFor
	pastAnswersPause, pastAnswersFor = 10*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { pastAnswersPause, pastAnswersFor = pause, long })
	if got := advised(errAnswering.Error()); got != errAnswering.Error() {
		t.Errorf("a node reports %q, which refusedForAnswersLocked does not know", got)
	}
	w := newOrderWorld(t, 1, "a", "b")
	w.rest()
	w.load("a", "x", nil)
	w.settle(1)
	w.mu.Lock()
	w.nodes["a"].busy = func() bool { return true }
	w.mu.Unlock()
	if !w.load("a", "m", []string{"b"}) {
		t.Fatal("the load was refused")
	}
	w.rest()
	w.c.mu.Lock()
	op, failures := w.c.peekLiveLocked("a").op, w.c.whyLocked("a").loadFailures
	w.c.mu.Unlock()
	if op == nil || op.State != "failed" || !strings.Contains(op.Error, errAnswering.Error()) || failures != 1 {
		t.Errorf("the node shows %+v, with %d failures noted", op, failures)
	}
	if !slices.Contains(w.c.workerNodes(), "a") {
		t.Error("the node gets no questions after the load was given up")
	}
}
