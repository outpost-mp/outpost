package main

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"time"
)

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
	hb := c.peekLiveLocked(id).hb
	return hb != nil && hb.Engine != "" && !hb.EngineManaged
}

// engineLocked reports whether something other than llama-server serves the node's model: an
// attached server or a vLLM that Outpost runs. What is built on llama-server (chat caches, memory
// pooling, tuning, switching models by itself) leaves such a node alone. c.mu must be held.
func (c *Controller) engineLocked(id string) bool {
	hb := c.peekLiveLocked(id).hb
	return hb != nil && hb.Engine != ""
}

func (c *Controller) attached(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.attachedLocked(id)
}

// handleAttachEngine: POST /api/nodes/{id}/attach {"url","key","label","model"}. Admins only. The
// node checks the address again (this machine only) and asks the server for its models before
// it changes anything. The key is passed on to the node and kept nowhere on the controller.
func (c *Controller) handleAttachEngine(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req EngineAttach
	if r.Method != http.MethodDelete {
		if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req) != nil || strings.TrimSpace(req.URL) == "" {
			writeJSON(w, 400, map[string]string{"error": "give the server's address, such as http://127.0.0.1:8000"})
			return
		}
		cfg := engineConfig{URL: req.URL, Label: req.Label, Model: req.Model}
		if err := cfg.normalize(); err != nil {
			writeJSON(w, 400, map[string]string{"error": strings.Replace(err.Error(), "unless --allow-remote is given", "from the web UI; for a server on another machine run `outpost engine attach --allow-remote` on the node", 1)})
			return
		}
		req.URL, req.Label, req.Model = cfg.URL, cfg.Label, cfg.Model
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.peekLiveLocked(id).conn
	can := n != nil && n.Hello != nil && slices.Contains(n.Hello.Features, "engine.attach")
	busy := c.pipelines[id] != nil
	hb := c.peekLiveLocked(id).hb
	working := hb != nil && hb.InferenceBusy > 0
	pooled := n != nil && len(n.Pool) > 0 || c.lendingToLocked(id) != ""
	c.mu.Unlock()
	switch {
	case n == nil:
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case !can:
		writeJSON(w, 409, map[string]string{"error": "this node runs an older Outpost; update it first, or run `outpost engine attach` on the node"})
		return
	case busy:
		writeJSON(w, 409, map[string]string{"error": "this node is setting up a model; try again when it has finished"})
		return
	case pooled && req.URL != "":
		writeJSON(w, 409, map[string]string{"error": "this node's memory is part of a pool: unload the pooled model first"})
		return
	case working && req.URL != "":
		writeJSON(w, 409, map[string]string{"error": "this node is answering a request; try again when it is idle"})
		return
	}
	c.setNodeOp(id, OpStatus{Op: "engine.attach", State: "preparing"})
	typ := "engine.attach"
	if req.URL == "" {
		typ = "engine.detach"
	}
	if err := nc.send(typ, req); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	if err := c.waitNodeOp(r.Context(), id, "engine.attach", "", 40*time.Second); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "engine.attach", c.nodeLabel(id)+": "+map[bool]string{true: "detached", false: req.Label + " at " + req.URL}[req.URL == ""])
	writeJSON(w, 200, map[string]bool{"ok": true})
}
