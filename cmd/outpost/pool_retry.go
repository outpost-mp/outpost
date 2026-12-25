package main

import (
	"context"
	"fmt"
	"log"
	"slices"
	"time"
)

// A pool that does not load is tried again by the pool keeper (controller_models_pool.go), as long as all its nodes
// are there. What is here keeps those tries out of a person's way: they get rarer, they give way to a load a person
// asks for (pipeline.auto), and they do not bring back what a person deleted.

const (
	poolRetryFirst = 90 * time.Second // the wait after the first failure; each further one doubles it
	poolRetryMost  = time.Hour
)

// poolRetryWait is how long a pool that failed to load so many times in a row is left alone.
func poolRetryWait(fails int) time.Duration {
	d := poolRetryFirst
	for i := 1; i < fails && d < poolRetryMost; i++ {
		d *= 2
	}
	return min(d, poolRetryMost)
}

// poolTried notes how a try to load a node's pool ended. After a failure it returns what to add to the error: when
// the pool is tried again. For a node without a pool it does nothing.
func (c *Controller) poolTried(main string, err error) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[main]; n == nil || len(n.Pool) == 0 {
		return ""
	}
	if err == nil {
		c.poolFreshLocked(main)
		return ""
	}
	lv := c.liveLocked(main)
	lv.poolFails++
	wait := poolRetryWait(lv.poolFails)
	lv.poolNext = time.Now().Add(wait)
	return fmt.Sprintf(" (tried again by itself in about %d minutes; load it yourself to try sooner)", int((wait + time.Minute - 1).Minutes()))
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
	return p != nil && !p.auto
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
	nc, pool, model := lv.conn, n.Pool, n.LoadPrefs.Name
	n.LoadPrefs, n.Pool = nil, nil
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
