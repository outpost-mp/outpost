package main

import (
	"slices"
	"time"
)

// The rules of a pool, in one place. docs/pool-rules.md lists every state and event of a pool and the rules that hold
// whatever the order of events; pool_orders_test.go runs random orders against them. What is here:
//
//   - poolLook and its step: what the pool keeper does with a pool at one look, decided from facts alone;
//   - poolBeginsLocked and poolEndsLocked: the only two places where a pool comes to be and ends, so that no note of a
//     pool outlives it;
//   - poolNodeBackLocked: what a node of a pool that connects again means for the pool.
//
// What the controller keeps about the pool of a main node:
//
//	NodeRec.Pool, LoadPrefs   the helpers and the model: what a person asked for. Only a person, Settings (pooling off),
//	                          a model server the node's owner attached and the removal of a node change them.
//	NodeRec.PoolDue           the pool is being set up, or was, and has not been loaded since. Saved.
//	NodeRec.PoolGave          its last try failed, and with what (pool_retry.go). Saved.
//	nodeLive.poolStale        a node of it came back with nothing of the pool left: load it now.
//	nodeLive.poolFails, poolNext   how often it failed in a row, and until when it is left alone.
//	pipelines[main]           a setup that runs now: a person's (byHand) or the pool keeper's (auto).

// poolStep is what the pool keeper does with a pool at one look.
type poolStep int

const (
	poolStepLeave  poolStep = iota // nothing now
	poolStepForget                 // nothing, and what came back is forgotten: the model that answers in the pool's place stays
	poolStepWarn                   // it cannot be tried until a person does something: say so once
	poolStepTry                    // load it
)

// poolLook is all that the pool keeper's step rests on, for a pool that is to be loaded (it has helpers and a model,
// pooling is on, the main node is online and no setup runs on it).
type poolLook struct {
	runs      bool          // the pooled model answers on the main node, or is starting
	rests     bool          // its last try failed, and another model answers there or is starting (poolRestsLocked)
	failed    bool          // its last try failed
	back      bool          // a node of the pool came back since the last try, and the pool went with it
	justBack  bool          // the main node connected a moment ago and has not yet said what it loads by itself
	changed   bool          // since the failure something changed that was not tried yet (poolMayWorkLocked)
	harmless  bool          // a try that fails as the last one did leaves the model that answers alone (poolGave.Unreached)
	all       bool          // every helper is online
	sinceTry  time.Duration // since the pool keeper's last try
	untilNext time.Duration // how long it is still left alone after its failures; zero or less: not at all
	warning   string        // why only a person can go on from here; "" when nothing stands in the way
}

// step decides. The order of the cases is the order of the rules:
//  1. a pool that answers is left alone, unless one of its nodes came back without its part of it;
//  2. a node that is just back says first whether it loads another model by itself;
//  3. a model that answers in the place of a pool that failed is not taken down, unless something changed: then once.
//     A pool that failed because a helper was not reached is tried in its turn all the same: the node looks for the
//     helpers first, and stops its model only when it reaches them;
//  4. no try without every helper;
//  5. after a failure the pool is left alone for a time that grows; a node that came back ends the wait;
//  6. what only a person can solve is said, not tried.
func (l poolLook) step() poolStep {
	switch {
	case l.runs && !l.back:
		return poolStepLeave
	case l.failed && l.justBack:
		return poolStepLeave
	case l.rests && !l.changed && !l.harmless:
		if l.back {
			return poolStepForget
		}
		return poolStepLeave
	case !l.all:
		return poolStepLeave
	case !l.back && (l.sinceTry < poolRetryFirst || l.untilNext > 0):
		return poolStepLeave
	case l.warning != "":
		return poolStepWarn
	}
	return poolStepTry
}

// featSaysPooled is the node feature "my reports say whether the model I run uses helpers" (Heartbeat.LoadedPooled).
const featSaysPooled = "hb.pooled"

// poolAnswersLocked says whether the pooled model of main answers there or is starting, by the node's last report.
func (c *Controller) poolAnswersLocked(main string) bool {
	n, hb, online := c.nodes[main], c.peekLiveLocked(main).hb, c.peekLiveLocked(main).conn != nil
	return n != nil && n.LoadPrefs != nil && online && hb != nil && hb.LoadedModel == n.LoadPrefs.Name && (hb.InferenceRdy || hb.LlamaError == "") &&
		!c.plainCopyLocked(main)
}

// plainCopyLocked says whether main runs the model of its pool without the pool: a person ran the model alone, loaded
// it again with helpers, that failed, and the node went back to what it ran before. By name alone that looked like the
// pool at work, which then was never tried again, and was loaded over the answering model whenever a node came back.
// A node too old to say it is taken to run the pool, as before.
func (c *Controller) plainCopyLocked(main string) bool {
	n, hb := c.nodes[main], c.peekLiveLocked(main).hb
	return n != nil && len(n.Pool) > 0 && n.LoadPrefs != nil && hb != nil && hb.LoadedModel == n.LoadPrefs.Name && !hb.LoadedPooled &&
		n.Hello != nil && slices.Contains(n.Hello.Features, featSaysPooled)
}

// poolLookLocked gathers the facts for one look at the pool of main. tried is when the pool keeper last tried it,
// settled is from settledBuilds.
func (c *Controller) poolLookLocked(main string, tried time.Time, settled string) poolLook {
	n, now := c.nodes[main], poolNow()
	stale, next, hb, since := c.peekLiveLocked(main).poolStale, c.peekLiveLocked(main).poolNext, c.peekLiveLocked(main).hb, c.peekLiveLocked(main).conn.since
	l := poolLook{
		runs:      c.poolAnswersLocked(main),
		rests:     c.poolRestsLocked(main),
		failed:    n.PoolGave != nil,
		back:      !stale.IsZero() && stale.After(tried),
		all:       !slices.ContainsFunc(n.Pool, func(h string) bool { return c.peekLiveLocked(h).conn == nil }),
		sinceTry:  now.Sub(tried),
		untilNext: next.Sub(now),
	}
	if time.Since(since) < 30*time.Second && (hb == nil || hb.recv.Before(since)) {
		l.justBack = true
	}
	if l.rests {
		l.changed = c.poolMayWorkLocked(main, settled)
		// featSaysPooled came after the look for helpers before the model is stopped, so a node with it has both.
		l.harmless = n.PoolGave.Unreached && n.Hello != nil && slices.Contains(n.Hello.Features, featSaysPooled)
	}
	if old := c.poolTLSBlockerLocked(main, n.Pool); old != "" {
		// A pool saved before pools were TLS only, with a node too old for it.
		l.warning = old + " runs an older Outpost that cannot pool memory: update it on the Nodes page first"
		return l
	}
	for _, name := range []string{n.LoadPrefs.Name, n.LoadPrefs.Draft} {
		if c.otherCopyLocked(main, c.models[name]) { // only a person's load replaces the file the node has
			l.warning = otherCopyErr(displayName(n), name).Error()
			break
		}
		// Deleted from the library, and the node has no copy: no try can bring it. It used to fail once an hour for
		// good, with a line in the controller's log and nothing on the Nodes page.
		if name != "" && c.models[name] == nil && n.Hello != nil && !nodeHasModel(n, name) {
			l.warning = name + " is not in the library any more, and " + displayName(n) + " has no copy of it: add the model again, or unload it here"
			break
		}
	}
	return l
}

// poolBeginsLocked makes helpers the pool of main, for a load that a person asked for (none: the node loads alone). It
// returns the helpers the node had before. Every note of an earlier pool goes: this load starts with the nodes as
// they are now.
func (c *Controller) poolBeginsLocked(main string, helpers []string) (before []string) {
	n := c.nodes[main]
	before = c.poolEndsLocked(main)
	n.Pool, n.PoolDue = slices.Clone(helpers), len(helpers) > 0
	for _, h := range helpers {
		if hn := c.nodes[h]; hn != nil {
			hn.LoadPrefs = nil // a helper lends memory instead of running its own model
		}
	}
	return before
}

// poolEndsLocked ends the pool of main and returns the helpers it had, for the caller to release (releaseHelpers). The
// node's model (LoadPrefs) is the caller's to change. Nothing that was noted about the pool stays: a note that outlived
// its pool was read as the next pool's (a failure from before, a wait until the next try).
func (c *Controller) poolEndsLocked(main string) (helpers []string) {
	n := c.nodes[main]
	if n == nil {
		return nil
	}
	helpers, n.Pool = n.Pool, nil
	n.PoolDue, n.PoolGave = false, nil
	// (poolBack stays: it limits how often this node's pools go back to an earlier llama.cpp build, whichever pool.)
	if c.peekLiveLocked(main).poolFails != 0 || !c.peekLiveLocked(main).poolNext.IsZero() || !c.peekLiveLocked(main).poolStale.IsZero() {
		lv := c.liveLocked(main)
		lv.poolFails, lv.poolNext, lv.poolStale = 0, time.Time{}, time.Time{}
	}
	return helpers
}

// poolNodeBackLocked is called when node id has said hello again. sameRun: its program ran on while the connection
// was away. seenBefore: this run of the controller had it connected before. loaded: the model it says it has.
//
// A main node that is back without a model has lost the pool. A helper whose program started anew has stopped
// lending, and the main node's llama-server ended with that. A helper whose program ran on still lends: llama-server
// on the main node talks to it directly and never used this connection, so the pool is left as it is: when it does
// not answer, the main node says so and the pool keeper tries it in its turn. Loading a pooled model again takes
// minutes, and a short cut between a helper and the controller used to cost that each time.
func (c *Controller) poolNodeBackLocked(id string, sameRun, seenBefore bool, loaded string) {
	if n := c.nodes[id]; len(n.Pool) > 0 && n.LoadPrefs != nil && loaded == "" {
		c.liveLocked(id).poolStale = poolNow()
	}
	main := c.lendingToLocked(id)
	if main == "" {
		return
	}
	// Not the same run: also a node too old to say which run it is. A new controller cannot tell what happened while
	// the last one was away from a pool that was not whole then (PoolDue), so that one is loaded again too.
	// A pool whose last try failed is not whole either: there the helper that is back is the reason to try at once.
	if m := c.nodes[main]; !sameRun || !seenBefore && m.PoolDue || m.PoolGave != nil {
		c.liveLocked(main).poolStale = poolNow()
	}
}
