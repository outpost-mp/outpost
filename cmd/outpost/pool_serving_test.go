package main

import (
	"slices"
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
	c.mu.Lock()
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true, recv: time.Now()}
	c.pipelines["a"] = newPipeline(func() {}) // a person's Load
	c.mu.Unlock()
	if served, works := serves(); served || works {
		t.Errorf("a person's setup on the node: served %v, takes work %v", served, works)
	}
}
