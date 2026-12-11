package main

// A node whose owner attached their own model server (vLLM, Strata, another OpenAI-compatible
// server; node_engine.go) reports that server's model as its loaded model, with Heartbeat.Engine
// set to the server's label. Routing treats it like any loaded model. What the controller must not
// do is try to load, unload or swap models there: the node would refuse, and the owner's server
// holds the GPU.

const attachedNodeMsg = "this node uses a model server its owner attached; run `outpost engine detach` on the node to load models there"

// attachedLocked reports whether the node's model is served by an attached server. c.mu must be held.
func (c *Controller) attachedLocked(id string) bool {
	hb := c.lastHB[id]
	return hb != nil && hb.Engine != ""
}

func (c *Controller) attached(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attachedLocked(id)
}
