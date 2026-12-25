package main

// A load that a person asked for is a goroutine of the controller (loadPipeline): it installs llama.cpp, copies the
// files and only then tells the node to load. When the controller stops before that, nothing is left that would go on,
// and the node ends up without the model. NodeRec.LoadDue remembers such a load, so that the next controller can say
// so. From the moment the node is told it is empty: the node loads the model without the controller and reports itself
// how that went. The next controller does not load by itself: a load that brought it down would do it again. (A pool has
// its keeper, PoolDue.)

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
