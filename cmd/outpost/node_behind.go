package main

// Nodes on another version than the controller. Old nodes keep working (testing/e2e/mixed_drill.py runs them), but a
// node ignores what it does not know, so a setting it is too old for was saved, shown, and not obeyed, without a word.
// What a node can do is read from Hello.Features where there is a word for it; the rest came without one, and is told
// from the node's version here. A new thing a node must understand gets a feature word, not a version in this file.

import (
	"log"
	"strings"
)

// The first releases with something that no feature word tells.
const (
	sinceSandbox   = "0.9.12"
	sinceRecheck   = "0.19.1" // gpu.recheck
	sinceEmbed     = "0.19.6" // jobs of kind embed
	sinceLocalOnly = "1.5.0"  // NodeSettings.LocalOnly
	sinceSplitMode = "1.5.0"  // ModelLoad.SplitMode
	sinceMoeOff    = "1.5.1"  // ModelLoad.CPUMoe "off"
	sinceKeepFree  = "1.5.2"  // NodeSettings.KeepFreeVRAM and KeepFreeRAM
	sinceSampling  = "1.5.2"  // InferenceParams.TopK and MinP
	sinceFetchStop = "1.5.2"  // model.fetch.stop
	sinceF8Cache   = "1.5.11" // the node swaps a cache type that its llama.cpp lacks, or that Vulkan cannot run
)

// nodeBefore says whether a node runs a release from before v. A branch build counts as the release it is named after,
// and a node on the controller's own version is never old: a build made by hand says 1.0.0.
func nodeBefore(h *Hello, v string) bool {
	if h == nil || h.AgentVersion == "" || h.AgentVersion == Version {
		return false
	}
	base, _, _ := strings.Cut(h.AgentVersion, "-")
	return compareVersions(base, v) < 0
}

// versionGap is how a node's version differs from the controller's, for the Nodes page.
type versionGap struct {
	Newer   bool     `json:"newer,omitempty"`   // newer than the controller; otherwise older
	Ignored []string `json:"ignored,omitempty"` // what is set here and the node is too old to obey
}

// versionGapLocked is nil for a node on the controller's version. c.mu must be held.
func (c *Controller) versionGapLocked(n *NodeRec) *versionGap {
	h := n.Hello
	if h == nil || h.AgentVersion == "" {
		return nil
	}
	switch d := compareVersions(h.AgentVersion, Version); {
	case d == 0:
		return nil
	case d > 0:
		return &versionGap{Newer: true}
	}
	g := &versionGap{}
	ignored := func(set bool, since, what string) {
		if set && nodeBefore(h, since) {
			g.Ignored = append(g.Ignored, what)
		}
	}
	ignored(n.ExecEnabled && effectiveSandbox(c.settings.Sandbox, n.Sandbox) != "off", sinceSandbox, "the sandbox (commands run without it)")
	ignored(c.settings.LocalOnly, sinceLocalOnly, "Local-only mode (it can reach the internet)")
	ignored(n.keepFreeVRAM() > 0 || n.keepFreeRAM() > 0, sinceKeepFree, "the memory to keep free")
	if n.StorageLimitGB > 0 && !hasFeature(h.Features, "storage.limit") {
		g.Ignored = append(g.Ignored, "the storage limit")
	}
	if hb := c.peekLiveLocked(n.ID).hb; hb != nil {
		m := c.models[hb.LoadedModel]
		ignored(m != nil && m.Sampling != nil && (m.Sampling.TopK != nil || m.Sampling.MinP != nil), sinceSampling, "the top-k and min-p set for "+hb.LoadedModel)
	}
	return g
}

// tooOld says whether a node runs a release from before v.
func (c *Controller) tooOld(id, v string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[id]
	return n != nil && nodeBefore(n.Hello, v)
}

// mayLack is tooOld for something that has a safe stand-in: a branch build of v may be from before the thing was merged,
// so it counts as old too.
func (c *Controller) mayLack(id, v string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[id]
	return n != nil && (nodeBefore(n.Hello, v) || n.Hello != nil && n.Hello.AgentVersion != Version && strings.HasPrefix(n.Hello.AgentVersion, v+"-"))
}

// loadForNode replaces load options that an older node would hand to llama-server as they are, which then does not start.
func (c *Controller) loadForNode(id string, ml ModelLoad) ModelLoad {
	ml.Loan = nil // the controller's own note, also for callers that do not come through loadPipeline
	if ml.CPUMoe == moeOff && c.mayLack(id, sinceMoeOff) {
		ml.CPUMoe = ""
	}
	if ml.CacheType == cacheF8 && c.mayLack(id, sinceF8Cache) {
		log.Printf("node %s: too old to check its llama.cpp for the %s cache; %s loads with q8_0", id, cacheF8, ml.Name)
		ml.CacheType = "q8_0"
	}
	return ml
}
