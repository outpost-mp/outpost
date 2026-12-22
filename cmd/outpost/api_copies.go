package main

// A second copy of a busy model, for the outside APIs. When every node that has
// a model is answering something else and an API request has waited copyWait for
// a slot, another idle node loads the same model. The request keeps waiting for
// whichever node is free first, so a copy never makes it slower.
//
// A copy is a bonus, so its rules are stricter than those of loading a model
// nobody has (planNamedModelLocked):
//   - Automatic mode, and nodes that let Outpost change their model, only;
//   - it goes on a node with no model loaded, or on one whose model was stopped
//     for idleness while another node has that model too. It never takes the
//     last copy of a model, or one that is in memory;
//   - it removes nothing from a disk. A download must be within the download
//     limit, and the request must have waited copyDownloadWait;
//   - it gets at least the context of the busy one, so a request that fits one fits both;
//   - it is expected to reach the node's target speed;
//   - one copy is loaded at a time in the whole cluster.
//
// The copy then is an ordinary loaded model: it is stopped when idle, and its
// node can be given another model by the usual rules.

import (
	"context"
	"math"
	"sort"
	"time"
)

// Fixed, not settings; tests shorten them.
var (
	copyWait         = 15 * time.Second // all of the model's nodes busy for this long: load a copy from a node's disk
	copyDownloadWait = time.Minute      // or download one
	copyRetry        = 10 * time.Minute // a copy that failed to load is not tried again for this long
)

// copyState is guarded by c.mu.
type copyState struct {
	loading bool
	settle  time.Time            // no new copy before this: the last one is only starting to take work
	failed  map[string]time.Time // model -> no new try before
}

// acquireAPINode reserves a slot for an API request: on a node with this model, or for "" on the strongest free
// node. While it waits because all of them are busy, it may have another copy loaded.
func (c *Controller) acquireAPINode(ctx context.Context, model string) (string, error) {
	watch, stop := context.WithCancel(ctx)
	defer stop()
	go c.copyWhileBusy(watch, model, copyWait)
	return c.acquireModelNode(ctx, "auto", model, apiWait)
}

// copyWhileBusy looks, once a request has waited for wait and until it stops waiting, whether a copy should be loaded.
func (c *Controller) copyWhileBusy(ctx context.Context, model string, wait time.Duration) {
	start := time.Now()
	t := time.NewTimer(wait)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
		c.startCopy(ctx, model, time.Since(start))
		t.Reset(wait / 3)
	}
}

// startCopy loads another copy of model ("" = the strongest busy one that can be copied) when all of its nodes
// are busy and a node is free for it. waited is how long the request has been waiting.
func (c *Controller) startCopy(ctx context.Context, model string, waited time.Duration) {
	c.mu.Lock()
	busy := c.busyModelsLocked(model, time.Now())
	c.mu.Unlock()
	if len(busy) == 0 {
		return
	}
	// A sleeping node that has the model loaded is the better second copy: wake it instead.
	var has func(string) bool
	if model != "" {
		has = func(id string) bool { return c.chatNodeModel(id) == model }
	}
	if c.wakeSleepersFor("auto", has) {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if ctx.Err() != nil {
		return // the request has its slot, or gave up
	}
	for _, name := range c.busyModelsLocked(model, time.Now()) { // again: the lock was let go
		plan := c.planCopyLocked(name, waited >= copyDownloadWait)
		if plan == nil {
			continue
		}
		plan.Why = "second copy: every node with it was busy"
		c.copies.loading = true
		c.startAPILoadLocked(plan, func(err error) {
			c.copies.loading = false
			c.copies.settle = time.Now().Add(copyWait)
			if err != nil {
				if c.copies.failed == nil {
					c.copies.failed = map[string]time.Time{}
				}
				c.copies.failed[plan.Model] = time.Now().Add(copyRetry)
			}
		})
		return
	}
}

// busyModelsLocked lists the models worth copying for a request that wants model ("" = any): their nodes are all
// answering something. It is empty when a node is about to be free for the request, when a copy or another load of
// the model is on its way, and outside Automatic mode. The strongest model comes first. c.mu must be held.
func (c *Controller) busyModelsLocked(model string, now time.Time) []string {
	if placementMode(c.settings) != placeAuto || c.copies.loading || now.Before(c.copies.settle) {
		return nil
	}
	if model == "" && (len(c.apiLoads) > 0 || len(c.placing) > 0) {
		return nil // whatever is being loaded can answer it too
	}
	size := map[string]int64{}
	for id, n := range c.nodes {
		hb := c.lastHB[id]
		if c.conns[id] == nil || hb == nil || hb.Paused || hb.LoadedModel == "" || !hb.InferenceRdy || !n.Hours.open(now) {
			continue
		}
		if model != "" && hb.LoadedModel != model {
			continue
		}
		if n.Benching || c.pipelines[id] != nil || c.restartingLocked(id, now) || c.reserved[id] < c.slotsLocked(id) && !c.nodeMakingPicture(id) {
			return nil // free, or free again without a copy
		}
		size[hb.LoadedModel] = max(size[hb.LoadedModel], c.loadedModelBytesLocked(id))
	}
	var out []string
	for name := range size {
		if now.Before(c.copies.failed[name]) || c.apiLoads[name] != nil || c.loadingLocked(name) != nil {
			continue
		}
		out = append(out, name)
	}
	sort.Slice(out, func(i, j int) bool {
		if size[out[i]] != size[out[j]] {
			return size[out[i]] > size[out[j]]
		}
		return out[i] < out[j]
	})
	return out
}

// planCopyLocked finds the best idle node for another copy of a loaded library model, or nil. c.mu must be held.
func (c *Controller) planCopyLocked(name string, mayDownload bool) *chatLoadPlan {
	m := c.models[name]
	if m == nil || m.Status != "ready" || notChatModel(m) || m.Format != "" {
		return nil
	}
	ctx := m.Ctx
	for id := range c.nodes {
		if n, hb := c.nodes[id], c.lastHB[id]; c.conns[id] != nil && hb != nil && hb.LoadedModel == name && n.LoadPrefs != nil && n.LoadPrefs.Name == name {
			ctx = max(ctx, n.LoadPrefs.Ctx)
		}
	}
	shape := pickShape(m.Shape, c.catShapes[name])
	now := time.Now()
	helpers := c.helperNodesLocked()
	var best *chatLoadPlan
	var bestOpt LoadOption
	for id, n := range c.nodes {
		if !c.apiMayLoadOnLocked(id, n, helpers) || !c.idleForCopyLocked(id, n, now) {
			continue
		}
		vram, ram, buildOK := n.loadableMemory()
		if !buildOK {
			continue
		}
		o := LoadOption{Name: name, Bytes: m.BytesTotal, Ctx: ctx, OnNode: nodeHasModel(n, name), Need: loadNeed(name, m.BytesTotal, ctx, shape), shape: shape}
		if !o.OnNode && (!mayDownload || o.Bytes > placementAutoBytes(c.settings) || o.Bytes > c.freeForModelsLocked(id, n)) {
			continue
		}
		uv, ur, _, _ := c.usableNow(id, n, nil, vram, ram) // no model of the node's own is in memory
		if o.Fit = fitWith(o.Need, vram, uv, ur); o.Fit == fitNo {
			continue
		}
		n.estimateSpeed(&o, uv, isAppleSilicon(n.Hello) && vram == 0, c.benchCostLocked(n))
		if o.Fit != fitVRAM && o.EstTPS < effectiveTarget(n.TargetTPS) {
			continue // too slow to be worth sending requests to
		}
		p := &chatLoadPlan{Node: id, NodeName: c.nodeLabelLocked(id), Model: name, Label: firstNonEmpty(m.Label, name), Bytes: m.BytesTotal,
			Download: !o.OnNode, Prev: c.lastHB[id].LoadedModel, Ctx: ctx}
		if best == nil || betterCopy(p, best, o, bestOpt) {
			best, bestOpt = p, o
		}
	}
	return best
}

// betterCopy: on disk before a download, then an empty node, then the faster one.
func betterCopy(a, b *chatLoadPlan, oa, ob LoadOption) bool {
	switch {
	case a.Download != b.Download:
		return !a.Download
	case (a.Prev == "") != (b.Prev == ""):
		return a.Prev == ""
	case (oa.Fit == fitVRAM) != (ob.Fit == fitVRAM):
		return oa.Fit == fitVRAM
	case oa.EstTPS != ob.EstTPS:
		return oa.EstTPS > ob.EstTPS
	}
	return a.Node < b.Node
}

// idleForCopyLocked: nothing uses the node and nothing would miss its model. It has none, or its model was stopped
// for idleness and another node has it too. A node that is loading its model back is not empty. c.mu must be held.
func (c *Controller) idleForCopyLocked(id string, n *NodeRec, now time.Time) bool {
	hb := c.lastHB[id]
	if hb.Paused || hb.GPUYielding || hb.InferenceBusy != 0 || n.Benching || c.reserved[id] > 0 || c.pipelines[id] != nil || c.claimedLocked(id) ||
		!n.Hours.open(now) || c.nodeMakingPicture(id) || now.Before(c.cooldown[id]) || c.restartingLocked(id, now) {
		return false
	}
	if hb.LoadedModel == "" {
		return c.modelComingBackLocked(id, now) == ""
	}
	return hb.IdleUnloaded && now.Sub(c.chatSw.switchedAt(id)) >= chatSwitchCool && c.servedElsewhereLocked(id, hb.LoadedModel, now)
}

// servedElsewhereLocked: another online node has the model and is not about to change it. c.mu must be held.
func (c *Controller) servedElsewhereLocked(not, model string, now time.Time) bool {
	for id, n := range c.nodes {
		hb := c.lastHB[id]
		if id != not && c.conns[id] != nil && hb != nil && !hb.Paused && hb.InferenceRdy && hb.LoadedModel == model && n.Hours.open(now) &&
			c.pipelines[id] == nil && !c.claimedLocked(id) {
			return true
		}
	}
	return false
}

// benchCostLocked is benchCost against the library. c.mu must be held.
func (c *Controller) benchCostLocked(n *NodeRec) *modelCost {
	if n.Bench == nil {
		return nil
	}
	m := c.models[n.Bench.Model]
	if m == nil {
		return nil
	}
	return n.benchCost([]LoadOption{{Name: m.Name, Bytes: m.BytesTotal, shape: pickShape(m.Shape, c.catShapes[m.Name])}})
}

// speedClassLocked is a node's measured speed with its loaded model in steps of two times (0 = not measured), so
// that two alike machines keep their order from one request to the next, and with it the prompts they have cached.
// c.mu must be held.
func (c *Controller) speedClassLocked(id string) int {
	s := c.scoreLocked(id).Speed
	if s < 1 {
		return 0
	}
	return 1 + int(math.Log2(s))
}
