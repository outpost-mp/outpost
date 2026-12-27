package main

import (
	"slices"
	"time"
)

// A load that a person asked for is a goroutine of the controller (loadPipeline): it installs llama.cpp, copies the
// files and only then tells the node to load. When the controller stops before that, nothing is left that would go on,
// and the node ends up without the model. NodeRec.LoadDue remembers such a load, so that the next controller can say
// so. From the moment the node is told it is empty: the node loads the model without the controller and reports itself
// how that went. The next controller does not load by itself: a load that brought it down would do it again. (A pool has
// its keeper, PoolDue.)

// A node that had been told loads on by itself, and can be at it for a long time: it waits for the answers it is
// writing, or checks a big file. Meanwhile it reports the model from before. The new controller has no pipeline for that
// load, so it goes by what the node says as it connects: without it, a task took the node for free and put the model from
// before back afterwards, in place of the one the person asked for.

// noteLoadingLocked: the node connected; hello names what it is at work on. c.mu must be held.
func (c *Controller) noteLoadingLocked(n *NodeRec, hello *Hello) {
	name := ""
	if p := n.LoadPrefs; p != nil && slices.Contains(hello.Ops, opKey("model.load", p.Name)) {
		name = p.Name
	}
	if name == "" {
		c.loadingEndedLocked(n.ID) // it may have ended while the node was away
		return
	}
	c.liveLocked(n.ID).loading = name
}

// loadingEndedLocked: that load is over. The node's last report may still name the model from before (reportIsOldLocked).
// c.mu must be held.
func (c *Controller) loadingEndedLocked(id string) {
	if c.peekLiveLocked(id).loading != "" {
		lv := c.liveLocked(id)
		lv.loading, lv.setupEnd = "", time.Now()
	}
}

// stillLoadingLocked: the node is still loading the model of its load settings, from before this connection. c.mu must be
// held.
func (c *Controller) stillLoadingLocked(id string) bool {
	n, name := c.nodes[id], c.peekLiveLocked(id).loading
	return name != "" && c.peekLiveLocked(id).conn != nil && n != nil && n.LoadPrefs != nil && n.LoadPrefs.Name == name
}

// modelStillLoadingLocked: some node is still loading this model, from before its connection. c.mu must be held.
func (c *Controller) modelStillLoadingLocked(model string) bool {
	for id := range c.nodes {
		if c.stillLoadingLocked(id) && c.nodes[id].LoadPrefs.Name == model {
			return true
		}
	}
	return false
}

// setupOnLocked: something is being set up on the node: a model by this controller or from before it started, or a copy
// to the node. c.mu must be held.
func (c *Controller) setupOnLocked(id string) bool {
	return c.pipelines[id] != nil || c.stillLoadingLocked(id)
}

// dropLoadDueLocked: the node's load ended, or the node was told of it. c.mu must be held.
func (c *Controller) dropLoadDueLocked(id string) bool {
	n := c.nodes[id]
	if n == nil || n.LoadDue == "" {
		return false
	}
	n.LoadDue = ""
	c.saveNodesSoonLocked()
	return true
}

// lostLoads reports the loads that an earlier run of the controller did not get to the node. Called once, at start-up.
func (c *Controller) lostLoads() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, n := range c.nodes {
		name := n.LoadDue
		if !c.dropLoadDueLocked(id) {
			continue
		}
		c.recordNodeOpLocked(id, OpStatus{Op: "model.load", Target: name, State: "failed",
			Error: "the controller stopped while it was setting up this model. Load it again to go on; what is already downloaded is kept"})
	}
}

// dropEndedLoads forgets the loads that failed while this controller was closing, when it goes on after all: what went
// wrong was reported then.
func (c *Controller) dropEndedLoads() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range c.nodes {
		if p := c.pipelines[id]; p == nil || !p.byHand {
			c.dropLoadDueLocked(id)
		}
	}
}
