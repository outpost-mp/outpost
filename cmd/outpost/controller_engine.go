package main

// A node whose owner attached their own model server (vLLM, Strata, another OpenAI-compatible
// server; node_engine.go) reports that server's model as its loaded model, with Heartbeat.Engine
// set to the server's label. Routing treats it like any loaded model. What the controller must not
// do is try to load, unload or swap models there: the node would refuse, and the owner's server
// holds the GPU.

const attachedNodeMsg = "this node uses a model server its owner attached; run `outpost engine detach` on the node to load models there"

// attachedLocked reports whether the node's model is served by a server its owner attached. A vLLM
// that Outpost runs itself (Heartbeat.EngineManaged, controller_vllm.go) is not that: the
// controller loads and unloads there. c.mu must be held.
func (c *Controller) attachedLocked(id string) bool {
	hb := c.lastHB[id]
	return hb != nil && hb.Engine != "" && !hb.EngineManaged
}

// engineLocked reports whether something other than llama-server serves the node's model: an
// attached server or a vLLM that Outpost runs. What is built on llama-server (chat caches, memory
// pooling, tuning, switching models by itself) leaves such a node alone. c.mu must be held.
func (c *Controller) engineLocked(id string) bool {
	hb := c.lastHB[id]
	return hb != nil && hb.Engine != ""
}

func (c *Controller) attached(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attachedLocked(id)
}
