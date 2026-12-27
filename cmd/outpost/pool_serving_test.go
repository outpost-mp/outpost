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
	c.mu.Lock()
	c.liveLocked("a").hb = &Heartbeat{recv: time.Now()} // the node reached its helpers and stopped the model
	c.mu.Unlock()
	if served, works := serves(); served || works {
		t.Errorf("the node has stopped the model for the pool: served %v, takes work %v", served, works)
	}
	c.mu.Lock()
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true, recv: time.Now()}
	c.pipelines["a"] = newPipeline(func() {}) // a person's Load
	c.mu.Unlock()
	if served, works := serves(); served || works {
		t.Errorf("a person's setup on the node: served %v, takes work %v", served, works)
	}
}
