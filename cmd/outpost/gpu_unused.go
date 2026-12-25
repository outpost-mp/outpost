package main

// A graphics card that a node missed for a while (node_gpulook.go), seen from the controller: the node keeps its
// llama.cpp build while the card is missing, and its model is loaded again once the card is back.

import (
	"context"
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
	switch {
	case !missed && len(is.MissingGPUs) > 0:
		c.recordNodeEvent(id, "note", "Graphics card not found: "+gpuNames(is.MissingGPUs)+". The node keeps looking", "")
	case missed && len(is.GPUs) > 0:
		c.recordNodeEvent(id, "note", "Graphics card found again: "+gpuNames(is.GPUs), "")
	}
}

// gpuTryWait is how long after a try the model is not loaded again for its graphics card; it doubles with each try in
// a row, up to a day.
const gpuTryWait = time.Hour

// noteGPUUnusedLocked looks in a node's report for a model that runs on the processor although the node has a graphics
// card: it was loaded before the card was found, or on a llama.cpp build for machines without one. The model is loaded
// again when nothing uses the node. c.mu must be held.
func (c *Controller) noteGPUUnusedLocked(id string, hb *Heartbeat) {
	n, lv := c.nodes[id], c.peekLiveLocked(id)
	if n == nil || n.Hello == nil || n.Hello.Runtime == nil || n.LoadPrefs == nil || len(n.Pool) > 0 || c.models[n.LoadPrefs.Name] == nil ||
		!slices.ContainsFunc(n.Hello.GPUs, func(g GPUInfo) bool { return g.Vendor != "apple" }) {
		return
	}
	want, _ := nodeVariant(n.Hello)
	wrongBuild := gpuBuild(want) && strings.HasSuffix(n.Hello.Runtime.Variant, "-cpu")
	if !wrongBuild && !hb.LoadedWithoutGPU {
		return
	}
	switch {
	case hb.LoadedModel != n.LoadPrefs.Name || !hb.InferenceRdy || hb.Engine != "" || n.LoadPrefs.GPULayers == "0":
		return // another model, not up, another engine, or the processor was asked for
	case hb.IdleUnloaded && !wrongBuild:
		return // the next question loads it, with the card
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
	c.recordNodeEvent(id, "note", "Loading "+ml.Name+" again to use the graphics card", "")
	go func() {
		defer c.endPipeline(id, p)
		err := c.loadPipeline(ctx, id, ml)
		if err == nil || ctx.Err() != nil {
			return
		}
		log.Printf("%s: %s could not be loaded on the graphics card: %v", name, ml.Name, explainErr(err))
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		up := hb != nil && hb.InferenceRdy && hb.LoadedModel == ml.Name
		c.mu.Unlock()
		if !up { // it answered before this: better slowly than not at all
			slow := c.loadForNode(id, ml)
			slow.GPULayers = "0"
			if c.loadAgain(ctx, id, slow) == nil {
				c.recordNodeEvent(id, "note", ml.Name+" did not load on the graphics card and runs on the processor", explainErr(err))
				return
			}
			if ctx.Err() != nil {
				return
			}
		}
		c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: c.withBuildHint(id, ml.Name, err)})
	}()
}
