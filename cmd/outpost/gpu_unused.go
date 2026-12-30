package main

// A graphics card that a node missed for a while (node_gpulook.go), seen from the controller: the node keeps its
// llama.cpp build while the card is missing, and its model is loaded again once the card is back.

import (
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"time"
)

func gpuBuild(variant string) bool {
	return strings.HasSuffix(variant, "-vulkan") || strings.HasSuffix(variant, "-cuda")
}

// buildForMissingGPU is the build a node that misses its graphics card keeps: the one it has (rt), when that is one for
// a card. It runs on the processor as well, so nothing is won by replacing it, and the card may be back in a minute.
// "" means that the usual choice applies.
func buildForMissingGPU(h *Hello, rt *RuntimeInfo) string {
	switch {
	case len(h.GPUs) > 0 || len(h.MissingGPUs) == 0 || rt == nil || !gpuBuild(rt.Variant):
		return ""
	case h.OS == "linux" && !h.VulkanAvailable:
		return "" // its driver is gone too: that build may not start
	case h.CUDABlocked && strings.HasSuffix(rt.Variant, "-cuda"):
		return strings.TrimSuffix(rt.Variant, "-cuda") + "-vulkan"
	}
	return rt.Variant
}

// noteGPUsLocked puts a graphics card that went missing, or came back, into the node's history. c.mu must be held.
func (c *Controller) noteGPUsLocked(id string, was, is *Hello) {
	missed := was != nil && len(was.MissingGPUs) > 0
	troubled := was != nil && was.GPUTrouble != ""
	switch {
	case is.GPUTrouble != "":
		if !troubled || was.GPUTrouble != is.GPUTrouble {
			c.recordNodeEvent(id, "note", "Graphics card not usable. "+is.GPUTrouble, "")
		}
	case !missed && len(is.MissingGPUs) > 0:
		c.recordNodeEvent(id, "note", "Graphics card not found: "+gpuNames(is.MissingGPUs)+". The node keeps looking", "")
	case (missed || troubled) && len(is.GPUs) > 0 && len(is.MissingGPUs) == 0:
		c.recordNodeEvent(id, "note", "Graphics card found again: "+gpuNames(is.GPUs), "")
		c.forgetNoRunLocked(id)
	}
}

// gpuTryWait is how long after a try the model is not loaded again for its graphics card; it doubles with each try in
// a row, up to a day.
const gpuTryWait = time.Hour

// noteGPUUnusedLocked looks in a node's report for a model that runs on the processor although the node has a graphics
// card: it was loaded before the card was found, after a load on the card failed, or on a llama.cpp build for machines
// without one. The model is loaded
// again when nothing uses the node. c.mu must be held.
func (c *Controller) noteGPUUnusedLocked(id string, hb *Heartbeat) {
	n := c.nodes[id]
	if n == nil || n.Hello == nil || n.Hello.Runtime == nil || n.LoadPrefs == nil || len(n.Pool) > 0 || c.models[n.LoadPrefs.Name] == nil ||
		!slices.ContainsFunc(n.Hello.GPUs, func(g GPUInfo) bool { return g.Vendor != "apple" }) {
		return
	}
	want, _ := nodeVariant(n.Hello)
	wrongBuild := gpuBuild(want) && strings.HasSuffix(n.Hello.Runtime.Variant, "-cpu")
	if !wrongBuild && !hb.LoadedWithoutGPU {
		return
	}
	lv := c.liveLocked(id)
	if r := c.rollout; r != nil && r.State != "done" && r.State != "failed" {
		return // an update is being checked with a question to the model: loading it now would fail that check
	}
	switch {
	case hb.LoadedModel != n.LoadPrefs.Name || !hb.InferenceRdy || hb.Engine != "" || n.LoadPrefs.GPULayers == "0":
		return // another model, not up, another engine, or the processor was asked for
	case hb.IdleUnloaded && !wrongBuild:
		return // the next question loads it, with the card
	case c.otherCopyLocked(id, c.models[n.LoadPrefs.Name]) || c.otherCopyLocked(id, c.models[n.LoadPrefs.Draft]):
		return // the library's file under this name is another one: only a person's load replaces the node's
	case hb.InferenceBusy > 0 || len(hb.RunningJobs) > 0 || lv.reserved > 0 || hb.Paused || hb.GPUYielding || hb.RPCEndpoint != "" || hb.ImageServer:
		return // in use: a later report tells
	case c.pipelines[id] != nil || lv.placing != nil || len(lv.loanBack) > 0 || n.Benching || lv.tune != nil && lv.tune.State == "running":
		return // something else is being done there
	}
	for _, j := range c.jobs {
		if j.NodeID == id && j.active() {
			return
		}
	}
	since := time.Since(lv.gpuTry)
	if lv.gpuTry.IsZero() || since > 48*time.Hour {
		lv.gpuTries = 0
	} else if since < min(gpuTryWait<<min(lv.gpuTries-1, 5), 24*time.Hour) {
		return
	}
	lv.gpuTry = time.Now()
	lv.gpuTries++
	ml, name := *n.LoadPrefs, displayName(n)
	ctx, cancel := context.WithCancel(context.Background())
	p := newPipeline(cancel)
	c.pipelines[id] = p
	log.Printf("%s: %s runs on the processor although the node has a graphics card (%s); loading it again", name, ml.Name, gpuNames(n.Hello.GPUs))
	go func() {
		defer c.endPipeline(id, p)
		c.loadOnGPU(ctx, id, name, ml, wrongBuild)
	}()
}

// gpuBuildWait is how long the node's word that it has the new build is waited for: its hello follows the report that
// the install is done.
var gpuBuildWait = 30 * time.Second

// loadOnGPU loads a model again that runs on the processor. install: the node needs another llama.cpp build for its card.
func (c *Controller) loadOnGPU(ctx context.Context, id, name string, ml ModelLoad, install bool) {
	if install {
		// By itself first: when the node has to stay on its build (no internet, or the other one does not run there), the
		// model is left alone.
		err := c.installRuntimeOn(c.runtimeCtxFor(ctx, ml.Name), id, "")
		has := false
		for end := time.Now().Add(gpuBuildWait); err == nil && ctx.Err() == nil && !has && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			c.mu.Lock()
			n := c.nodes[id]
			has = n != nil && n.Hello != nil && n.Hello.Runtime != nil && gpuBuild(n.Hello.Runtime.Variant)
			c.mu.Unlock()
		}
		if ctx.Err() != nil {
			return
		}
		if !has && c.modelUp(id, ml.Name) {
			log.Printf("%s: no llama.cpp build for its graphics card could be installed; %s stays on the processor", name, ml.Name)
			return
		}
	}
	c.recordNodeEvent(id, "note", "Loading "+ml.Name+" again to use the graphics card", "")
	err := c.loadPipeline(ctx, id, ml)
	if err == nil || ctx.Err() != nil {
		return
	}
	log.Printf("%s: %s could not be loaded on the graphics card: %v", name, ml.Name, explainErr(err))
	if !errors.Is(err, errNodeAway) && !c.modelUp(id, ml.Name) { // a node that was away says nothing about its card, and loads its model by itself
		slow := c.loadForNode(id, ml) // it answered before this: better slowly than not at all
		slow.GPULayers, slow.GPUFailed = "0", true
		if c.loadAgain(ctx, id, slow) == nil {
			c.recordNodeEvent(id, "note", ml.Name+" did not load on the graphics card and runs on the processor", explainErr(err))
			return
		}
		if ctx.Err() != nil {
			return
		}
	}
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: c.withBuildHint(id, ml.Name, err)})
}

// modelUp says whether the node's last report has that model ready.
func (c *Controller) modelUp(id, model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hb := c.peekLiveLocked(id).hb
	return hb != nil && hb.InferenceRdy && hb.LoadedModel == model
}
