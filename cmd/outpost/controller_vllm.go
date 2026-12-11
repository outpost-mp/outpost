package main

// The controller's side of the optional vLLM engine (node_vllm.go, docs/plans/optional-engines.md).
// A node says in Hello.Engines whether its hardware can run vLLM and whether it is installed. An
// admin installs or removes it per node; nothing installs it automatically. A library model
// with Format "hf" (a Hugging Face folder) loads through vLLM and only on a node that has it;
// every other model keeps loading through llama.cpp.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const modelFormatHF = "hf"

// vllmKVFloor is the least GPU memory a vLLM model needs beyond its weights (its KV cache).
const vllmKVFloor = 2 << 30

// vllmUsable is the share of a card vLLM takes by default (node_vllm.go: vllmGPUFraction).
const vllmUsable = 0.92

// nodeEngine returns what the node reported about an engine, or nil.
func nodeEngine(h *Hello, name string) *EngineInfo {
	if h == nil {
		return nil
	}
	for i := range h.Engines {
		if h.Engines[i].Name == name {
			return &h.Engines[i]
		}
	}
	return nil
}

// hfWeightBytes is the size of the weights of a Hugging Face folder model.
func hfWeightBytes(files []ModelFile) int64 {
	var n int64
	for _, f := range files {
		if strings.HasSuffix(strings.ToLower(f.Path), ".safetensors") {
			n += f.Bytes
		}
	}
	return n
}

// vllmFit says whether a folder model fits the node's NVIDIA cards. vLLM cannot put part of a
// model in system RAM, so a model that almost fits does not load at all.
func vllmFit(files []ModelFile, gpus []GPUInfo) (need, have int64, ok bool) {
	var card uint64 // the largest one: a model is not split across cards yet (no --tensor-parallel-size)
	for _, g := range gpus {
		if g.Vendor == "nvidia" && !g.Integrated {
			card = max(card, g.VRAMBytes)
		}
	}
	need = hfWeightBytes(files) + vllmKVFloor
	have = int64(float64(card) * vllmUsable)
	return need, have, need <= have
}

// vllmLoadCheck says why model m cannot be loaded with vLLM on node id (nil when it can).
func (c *Controller) vllmLoadCheck(id string, m *ModelRec) error {
	c.mu.Lock()
	n := c.nodes[id]
	var h *Hello
	if n != nil {
		h = n.Hello
	}
	attached := c.attachedLocked(id)
	files := append([]ModelFile(nil), m.Files...)
	c.mu.Unlock()
	label := c.nodeLabel(id)
	if attached {
		return errors.New(attachedNodeMsg)
	}
	ei := nodeEngine(h, engineVLLM)
	switch {
	case ei == nil:
		return fmt.Errorf("%s is a vLLM model and %s cannot run vLLM (it needs Linux and an NVIDIA card with 16 GB or more)", m.Name, label)
	case ei.Version == "" && !ei.Eligible:
		return fmt.Errorf("%s is a vLLM model and %s cannot run vLLM: %s", m.Name, label, ei.Why)
	case ei.Version == "":
		return fmt.Errorf("%s is a vLLM model and vLLM is not installed on %s yet; install it from the node's details", m.Name, label)
	}
	if need, have, ok := vllmFit(files, h.GPUs); !ok {
		return fmt.Errorf("%s needs about %s of GPU memory and %s has %s for it; vLLM cannot use system RAM for the rest", m.Name, humanBytes(need), label, humanBytes(have))
	}
	return nil
}

// loadVLLMPipeline is loadPipeline for a Hugging Face folder model: no llama.cpp build, no pool,
// the files straight from their source, then vllm serve on the node.
func (c *Controller) loadVLLMPipeline(ctx context.Context, id string, nc *nodeConn, m *ModelRec, ml ModelLoad) error {
	if err := c.vllmLoadCheck(id, m); err != nil {
		return err
	}
	c.mu.Lock()
	pooled := c.nodes[id] != nil && len(c.nodes[id].Pool) > 0
	c.mu.Unlock()
	if pooled {
		return errors.New("vLLM models cannot use memory pooling")
	}
	if err := c.ensureModelOnNode(ctx, id, nc, m); err != nil {
		return err
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	ml = ModelLoad{Name: ml.Name, Engine: engineVLLM, Ctx: ml.Ctx, Parallel: ml.Parallel}
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"})
	if err := nc.send("model.load", ml); err != nil {
		return err
	}
	return c.waitNodeOp(ctx, id, "model.load", ml.Name, 20*time.Minute)
}

// installEngineOn asks a node to install the pinned vLLM. A node without uv gets it from the
// controller first, in the same message.
func (c *Controller) installEngineOn(ctx context.Context, id string) error {
	c.mu.Lock()
	var hello Hello
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		hello = *n.Hello
	}
	nc := c.conns[id]
	c.mu.Unlock()
	if nc == nil {
		return fmt.Errorf("%s is offline", c.nodeLabel(id))
	}
	ei := EngineInstall{Engine: engineVLLM, Version: vllmVersion}
	if !hasTool(hello.Tools, "uv") {
		rec, err := c.ensureToolArchive(ctx, "uv", hello.OS, hello.Arch)
		if err != nil {
			return fmt.Errorf("getting uv, which installs vLLM: %w", err)
		}
		ei.Uv = &ToolInstall{Tool: "uv", Version: rec.Version, Archive: rec.Archive, SHA256: rec.SHA256, Bytes: rec.Bytes}
	}
	return nc.send("engine.install", ei)
}

// handleInstallEngine: POST /api/nodes/{id}/engine {"engine":"vllm"}. Admins only; the node
// downloads about 9 GB from PyPI into its own data folder.
func (c *Controller) handleInstallEngine(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Engine string `json:"engine"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req) != nil || req.Engine != engineVLLM {
		writeJSON(w, 400, map[string]string{"error": "the only engine Outpost can install is vllm"})
		return
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.conns[id]
	var ei *EngineInfo
	if n != nil {
		ei = nodeEngine(n.Hello, engineVLLM)
	}
	op := c.nodeOps[id]
	switch {
	case n == nil:
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": "no such node"})
		return
	case nc == nil:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "node is offline"})
		return
	case ei == nil:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node cannot run vLLM: it needs Linux and an NVIDIA card with 16 GB or more"})
		return
	case !ei.Eligible:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this node cannot run vLLM: " + ei.Why})
		return
	case ei.Installing || (op != nil && op.Op == "engine" && op.State == "preparing"):
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "vLLM is already being installed on this node"})
		return
	case ei.Version == vllmVersion:
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "vLLM " + vllmVersion + " is already installed on this node"})
		return
	}
	// Claimed in the same locked section as the check above, so two requests cannot both pass.
	c.recordNodeOpLocked(id, OpStatus{Op: "engine", Target: engineVLLM, State: "preparing"})
	c.mu.Unlock()
	go func() {
		if err := c.installEngineOn(context.Background(), id); err != nil {
			c.setNodeOp(id, OpStatus{Op: "engine", Target: engineVLLM, State: "failed", Error: err.Error()})
		}
	}()
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// handleRemoveEngine: DELETE /api/nodes/{id}/engine/{engine}. The node unloads a vLLM model and
// deletes the engine's folder.
func (c *Controller) handleRemoveEngine(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if r.PathValue("engine") != engineVLLM {
		writeJSON(w, 400, map[string]string{"error": "unknown engine"})
		return
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.conns[id]
	busy := c.pipelines[id] != nil
	c.mu.Unlock()
	switch {
	case n == nil:
		writeJSON(w, 404, map[string]string{"error": "no such node"})
		return
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": "node is offline"})
		return
	case busy:
		writeJSON(w, 409, map[string]string{"error": "this node is setting up a model; try again when it has finished"})
		return
	}
	if err := nc.send("engine.remove", EngineRemove{Engine: engineVLLM}); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	c.mu.Lock()
	if hb := c.lastHB[id]; hb != nil && hb.EngineManaged {
		n.LoadPrefs = nil // the vLLM model goes with the engine
		c.saveNodesLocked()
	}
	c.mu.Unlock()
	writeJSON(w, 202, map[string]bool{"ok": true})
}
