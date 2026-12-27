package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// A pool that does not load is tried again by the pool keeper (controller_models_pool.go), as long as all its nodes
// are there. What is here keeps those tries out of a person's way: they get rarer, they give way to a load a person
// asks for (pipeline.auto), they do not bring back what a person deleted, and they leave a model alone that answers in the
// place of the pool.

const (
	poolRetryFirst = 90 * time.Second // the wait after the first failure; each further one doubles it
	poolRetryMost  = time.Hour
)

// poolNow is the time for everything that decides when a pool is tried again. A test of many orders of events moves it.
var poolNow = time.Now

// poolRetryWait is how long a pool that failed to load so many times in a row is left alone.
func poolRetryWait(fails int) time.Duration {
	d := poolRetryFirst
	for i := 1; i < fails && d < poolRetryMost; i++ {
		d *= 2
	}
	return min(d, poolRetryMost)
}

// poolGave is what a pool failed to load with. While another model answers on its main node (one the node loaded by
// itself after a restart, or that ran on because the pool failed early), that model is not taken down for a new try,
// unless something here has changed since: then once.
type poolGave struct {
	As   string `json:"as"`             // the versions of its nodes, the llama.cpp builds and the settings
	Runs string `json:"runs"`           // its nodes as they were then: another one was restarted, or was away and is back
	Back bool   `json:"back,omitempty"` // with this As, it was already tried again over another model because a node was back
	// The main node did not reach a helper (helperUnreached). A node that looks for its helpers before it stops its
	// model loses nothing by another try, so this pool is tried in its turn although another model answers: what
	// stood in the way (a firewall rule, say) can go away without the controller seeing a change.
	Unreached bool `json:"unreached,omitempty"`
}

// settledBuilds names the llama.cpp builds that nodes are held to now.
func (c *Controller) settledBuilds() string {
	if c.rtCache == nil {
		return ""
	}
	c.rtCache.stMu.Lock()
	defer c.rtCache.stMu.Unlock()
	st := c.settledLockedLoad()
	out := []string{st.Build}
	for v, t := range st.Compat {
		if t != nil {
			out = append(out, v+"="+t.Build)
		}
	}
	slices.Sort(out)
	return strings.Join(out, " ")
}

// poolGaveLocked describes the pool of main as it is now. retry says that the pool keeper is about to try it over another
// model. settled is from settledBuilds.
func (c *Controller) poolGaveLocked(main, settled string, retry bool) *poolGave {
	n, set := c.nodes[main], c.settings
	as := fmt.Sprintf("%s|%s|%s|%v", settled, set.LlamaBuild, set.LlamaRepo, set.LocalOnly)
	runs := ""
	for _, id := range append([]string{main}, n.Pool...) {
		m := c.nodes[id]
		if m == nil || m.Hello == nil {
			continue
		}
		as += fmt.Sprintf("|%s %s %g %g %g %s", id, m.Hello.AgentVersion, m.KeepFreeVRAMGB, m.KeepFreeRAMGB, m.StorageLimitGB, m.StorageFull)
		runs += "|" + m.Hello.RunID
		if c.peekLiveLocked(id).conn == nil {
			runs += " away"
		}
	}
	g := &poolGave{As: as, Runs: runs}
	if old := n.PoolGave; old != nil && old.As == as {
		g.Back = old.Back || retry
	}
	return g
}

// poolMayWorkLocked says whether there is a reason to think that a pool which failed loads now, and the reason was not
// tried yet. Never during an update of the nodes, which would give a new one with every node.
func (c *Controller) poolMayWorkLocked(main, settled string) bool {
	was, now := c.nodes[main].PoolGave, c.poolGaveLocked(main, settled, false)
	return !c.rollout.running() && (was.As != now.As || was.Runs != now.Runs && !was.Back)
}

// poolRestsLocked says whether main has a pool that failed to load, and another model answers there or is starting.
func (c *Controller) poolRestsLocked(main string) bool {
	n, hb := c.nodes[main], c.peekLiveLocked(main).hb
	return n != nil && len(n.Pool) > 0 && n.PoolGave != nil && n.LoadPrefs != nil && c.poolingOnLocked() && c.peekLiveLocked(main).conn != nil && hb != nil &&
		hb.LoadedModel != "" && (hb.LoadedModel != n.LoadPrefs.Name || c.plainCopyLocked(main)) && (hb.InferenceRdy || hb.LlamaError == "")
}

// poolTried notes how a try to load a node's pool ended. After a failure it returns what to add to the error: when
// the pool is tried again. For a node without a pool it does nothing. with is poolGaveLocked from when the try began, so
// that what changed while it ran still counts as a change.
func (c *Controller) poolTried(main string, with *poolGave, err error) string {
	settled := c.settledBuilds()
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[main]
	if n == nil || len(n.Pool) == 0 {
		return ""
	}
	if err == nil {
		c.poolFreshLocked(main)
		if n.PoolGave != nil {
			n.PoolGave = nil
			c.saveNodesSoonLocked()
		}
		return ""
	}
	gave := *with
	if now := c.poolGaveLocked(main, settled, false); strings.Contains(now.Runs, " away") {
		gave.Runs = now.Runs // a node dropped out during the try: that it is back, in the same run too, is a change
	}
	gave.Unreached = strings.Contains(err.Error(), helperUnreached)
	n.PoolGave = &gave
	c.saveNodesSoonLocked()
	lv := c.liveLocked(main)
	lv.poolFails++
	wait := poolRetryWait(lv.poolFails)
	lv.poolNext = poolNow().Add(wait)
	if gave.Unreached {
		return fmt.Sprintf(" (tried again by itself in about %d minutes; a model running on the node keeps running until the helper is reached; load this model yourself to try sooner)", int((wait + time.Minute - 1).Minutes()))
	}
	return fmt.Sprintf(" (tried again by itself in about %d minutes, unless another model runs on the node then; load it yourself to try sooner)", int((wait + time.Minute - 1).Minutes()))
}

// loadBackAfterTry has the main node load the model again that its own try of the pool took down, if it did: the node
// knows which one, and does nothing while a model runs there. An older node ignores it. It is part of the try (ctx), so a
// load or an unload that takes the node over waits until this is sent (waitPipeline), and wins.
func (c *Controller) loadBackAfterTry(ctx context.Context, main string) {
	c.mu.Lock()
	nc := c.peekLiveLocked(main).conn
	c.mu.Unlock()
	if nc != nil && ctx.Err() == nil {
		_ = nc.send("model.back", struct{}{})
	}
}

// poolFreshLocked forgets a pool's failures: it loaded, a person loads it, or one of its nodes is back.
func (c *Controller) poolFreshLocked(main string) {
	c.peekLiveLocked(main).poolFails = 0
	c.peekLiveLocked(main).poolNext = time.Time{}
}

// setupHoldsLocked says whether a model setup on the node keeps a person from loading another one there. A try of the
// pool keeper does not.
func (c *Controller) setupHoldsLocked(id string) bool {
	p := c.pipelines[id]
	return p != nil && !p.auto && !p.gives
}

// endRetry waits until the pool keeper's cancelled try on a node (nil: there was none) has sent its last message, so what
// is sent next comes after it, and stops the download it had asked the node for, unless that model is still needed.
func (c *Controller) endRetry(id string, p *pipeline, needed ...string) {
	if p == nil {
		return
	}
	waitPipeline(p, 5*time.Second)
	c.mu.Lock()
	op, nc := c.peekLiveLocked(id).op, c.peekLiveLocked(id).conn
	target := ""
	var had, total int64
	if op != nil && op.Op == "model.fetch" && op.State == "downloading" && !slices.Contains(needed, op.Target) {
		target, had, total = op.Target, op.BytesDone, op.BytesTotal
	}
	c.mu.Unlock()
	if target == "" || nc == nil || c.tooOld(id, sinceFetchStop) {
		return
	}
	c.setNodeOp(id, OpStatus{Op: "model.fetch", Target: target, State: "downloading", BytesDone: had, BytesTotal: total}) // an older result is not taken for this one's
	if nc.send("model.fetch.stop", ModelFetchStop{Name: target}) != nil {
		return
	}
	_ = c.waitNodeOpState(context.Background(), id, "model.fetch", target, 5*time.Second, "done") // until then its files count as in use
}

// endPoolOfDeleted ends the pool of a node whose pooled model a person is about to delete there, as Unload does.
// Otherwise the pool keeper would copy the model to the node again. Only while the model is not loaded: one that is
// loaded or loading is kept by the node.
func (c *Controller) endPoolOfDeleted(id string, names []string) {
	c.mu.Lock()
	n, lv, p := c.nodes[id], c.peekLiveLocked(id), c.pipelines[id]
	if n == nil || len(n.Pool) == 0 || n.LoadPrefs == nil || lv.conn == nil || lv.hb == nil || lv.hb.LoadedModel == n.LoadPrefs.Name ||
		!slices.ContainsFunc(names, func(s string) bool { return s != "" && (s == n.LoadPrefs.Name || s == n.LoadPrefs.Draft) }) || c.setupHoldsLocked(id) {
		c.mu.Unlock()
		return
	}
	if p != nil {
		p.cancel()
	}
	nc, model := lv.conn, n.LoadPrefs.Name
	pool := c.poolEndsLocked(id)
	n.LoadPrefs = nil
	c.saveNodesLocked()
	c.mu.Unlock()
	log.Printf("%s: the pool of %s ended, because the model was deleted there", c.nodeLabel(id), model)
	c.endRetry(id, p)
	c.releaseHelpers(pool, nil)
	if p != nil {
		_ = nc.send("model.unload", struct{}{}) // a load that it may just have sent
	}
	c.nodesSavedNow()
}
