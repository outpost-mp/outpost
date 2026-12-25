package main

// Models the lineup leaves alone on one node: a load that failed there, or one that a person undid. Without this an
// "Always ready" role that nothing serves tried the same model on the same empty node every 3 minutes.
//
// A failed load is tried again after a wait that doubles (benchTry), and at once when something changed that may make it
// work: the node's program restarted, its llama.cpp build or its copy of the model is another one, or the library's copy
// is. A load that was undone stays undone until a person loads the model there or saves the lineup. Either ends when the
// lineup is saved. Only fillLineup goes by this: a chat, a task or an API request that asks for the model still loads it.
// An API request takes a node where it did not fail first (failedThereLocked), and a load of its own that fails is noted here too.
// It is kept in memory only, so a restart of the controller tries everything again.

import (
	"errors"
	"time"
)

type turnedDown struct {
	benchTry           // of a load that failed there
	undone   bool      // a person undid its load
	was      loadFacts // when it failed
}

// loadFacts is what a failed load depends on, as far as the controller can see.
type loadFacts struct {
	runtime RuntimeInfo // the node's llama.cpp
	added   time.Time   // the library's record of the model
	gen     int         // and its last download
	bytes   int64       // the node's copy; 0 = none
}

// loadFactsLocked are the facts for a node and model now. c.mu must be held.
func (c *Controller) loadFactsLocked(id, model string) (f loadFacts) {
	if m := c.models[model]; m != nil {
		f.added, f.gen = m.Added, m.gen
	}
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		if n.Hello.Runtime != nil {
			f.runtime = *n.Hello.Runtime
		}
		f.bytes = helloModelBytes(n.Hello, model)
	}
	return f
}

func helloModelBytes(h *Hello, model string) int64 {
	for _, m := range h.Models {
		if m.Name == model {
			return max(m.Bytes, 1)
		}
	}
	return 0
}

// turnedDownLocked says whether the lineup leaves the model alone on the node for now. c.mu must be held.
func (c *Controller) turnedDownLocked(id, model string, now time.Time) bool {
	t, ok := c.peekLiveLocked(id).turnedDown[model]
	if !ok || t.undone {
		return ok
	}
	return c.sameFactsLocked(id, model, t) && !t.due(now)
}

func (c *Controller) sameFactsLocked(id, model string, t turnedDown) bool {
	f := c.loadFactsLocked(id, model)
	if f.bytes == 0 {
		f.bytes = t.was.bytes // a copy that is gone (a node deletes a damaged one) is no reason to hope; a new one is
	}
	return f == t.was
}

// failedThereLocked is when the model last failed to load on the node, if nothing changed since that may make it work;
// else zero. c.mu must be held.
func (c *Controller) failedThereLocked(id, model string) time.Time {
	t, ok := c.peekLiveLocked(id).turnedDown[model]
	if !ok || t.at.IsZero() || !c.sameFactsLocked(id, model, t) {
		return time.Time{}
	}
	return t.at
}

// noteLoadFailed has the lineup leave the model alone there for a while. A load that never got its turn says nothing about it.
func (c *Controller) noteLoadFailed(id, model string, err error) {
	if errors.Is(err, errNodeSettingUp) || errors.Is(err, errNodeStayedBusy) || errors.Is(err, errNodeAway) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes[id] == nil || c.peekLiveLocked(id).conn == nil {
		return
	}
	t := c.peekLiveLocked(id).turnedDown[model]
	t.benchTry, t.was = t.next(time.Now()), c.loadFactsLocked(id, model)
	c.setTurnedDownLocked(id, model, t)
}

func (c *Controller) setTurnedDownLocked(id, model string, t turnedDown) {
	lv := c.liveLocked(id)
	if lv.turnedDown == nil {
		lv.turnedDown = map[string]turnedDown{}
	}
	lv.turnedDown[model] = t
}

// noteUndoneLocked: a person undid the model's load there. c.mu must be held.
func (c *Controller) noteUndoneLocked(id, model string) {
	t := c.peekLiveLocked(id).turnedDown[model]
	t.undone = true
	c.setTurnedDownLocked(id, model, t)
}

// liftUndoLocked: a person asks for the model there again. That it failed there stays noted until it loads. c.mu must be held.
func (c *Controller) liftUndoLocked(id, model string) {
	t, ok := c.peekLiveLocked(id).turnedDown[model]
	if !ok {
		return
	}
	if t.undone = false; t.at.IsZero() {
		delete(c.peekLiveLocked(id).turnedDown, model)
		return
	}
	c.setTurnedDownLocked(id, model, t)
}

// loadWorkedLocked: the model loaded there, whoever asked. c.mu must be held.
func (c *Controller) loadWorkedLocked(id, model string) {
	if t, ok := c.peekLiveLocked(id).turnedDown[model]; ok && !t.undone {
		delete(c.peekLiveLocked(id).turnedDown, model)
	}
}

// turnedDownHelloLocked: the node said which models it holds. c.mu must be held.
func (c *Controller) turnedDownHelloLocked(id string, h *Hello, sameRun bool) {
	down := c.peekLiveLocked(id).turnedDown
	for model, t := range down {
		switch {
		case !sameRun && !t.undone:
			delete(down, model)
		case !sameRun:
			down[model] = turnedDown{undone: true}
		case helloModelBytes(h, model) == 0 && t.was.bytes != 0: // so that the same file, fetched again, counts as a new one
			t.was.bytes = 0
			down[model] = t
		}
	}
}

// retryLoadsLocked forgets the loads that failed, on every node, and keeps what was undone. c.mu must be held.
func (c *Controller) retryLoadsLocked() {
	for _, lv := range c.lives {
		for model, t := range lv.turnedDown {
			if t.undone {
				lv.turnedDown[model] = turnedDown{undone: true}
			} else {
				delete(lv.turnedDown, model)
			}
		}
	}
}

// forgetTurnedDownLocked: the lineup was saved, so all of it is tried again. c.mu must be held.
func (c *Controller) forgetTurnedDownLocked() {
	for _, lv := range c.lives {
		lv.turnedDown = nil
	}
}
