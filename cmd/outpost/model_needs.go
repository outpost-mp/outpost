package main

// The llama.cpp a model needs. A new kind of model loads only in a llama.cpp build that knows it, and its picture part
// can need a newer one still: Muse Glimmer 1.5 30B answers from b10353 on, and reads pictures from b13489 on. The
// controller knows this before it offers, picks or downloads a model for a node. Every number below is the first
// llama.cpp release whose source has the name, read from llama.cpp's own history (src/llama-arch.cpp for models,
// tools/mtmd for picture parts), so none is a guess.
//
// A build that cannot be read is never a reason to refuse: the load is tried, and the node loads the model without
// pictures when only they fail (picturesFailed, node_llama.go).

import (
	"fmt"
	"strings"
)

// archBuilds is the first llama.cpp build that loads a model of an architecture (general.architecture in the file). An
// architecture that is not listed is older than any build a node can be on, or not known here: neither refuses anything.
// What a new kind of model needs that this program was built before is said by its catalog entry (MinBuild).
var archBuilds = map[string]int{
	"gpt-oss":        6096,
	"qwen3moe":       5092,
	"qwen3vl":        6887,
	"qwen3next":      7186,
	"mistral3":       7216,
	"nemotron_h_moe": 7418,
	"qwen35":         7990,
	"qwen35moe":      7990,
	"glm-dsa":        8036,
	"gemma4":         8637,
	"muse-glimmer":   10353,
	"qwen4exp":       10660,
	"glm5-next":      11279,
	"flint":          11803,
	"deepseek41":     11870,
	"inkling2_loop":  12600,
	"hy_v4_flash":    12755,
	"nemochonk":      13445,
}

// versionBuilds is the b number of each llama.cpp version tag, which is what Outpost's compatible builds are called.
var versionBuilds = map[string]int{
	"v0.1.0": 10463, "v0.1.1": 10470, "v0.1.2": 10485, "v0.2.0": 10566, "v0.3.0": 10621, "v0.4.0": 10809, "v0.4.1": 10964,
	"v0.5.0": 11146, "v0.6.0": 11429, "v0.7.0": 11669, "v0.8.0": 11960, "v0.9.0": 12110, "v1.0.0": 12359, "v1.1.0": 12774,
	"v1.1.1": 12977, "v1.2.0": 13368,
}

// llamaNumber is the b number of a llama.cpp tag, when it is known. A version newer than the ones listed is not: it is
// only known to be at least as new as the newest of them.
func llamaNumber(tag string) (int, bool) {
	tag = strings.TrimSpace(tag)
	if n := buildNumber(tag); n >= 0 && strings.HasPrefix(tag, "b") {
		return n, true
	}
	n, ok := versionBuilds[tag]
	return n, ok
}

// llamaNeed is what a model needs: load to run at all, pictures for its picture and sound part. 0 is nothing special.
type llamaNeed struct{ load, pictures int }

// top is the newer of the two.
func (n llamaNeed) top() int { return max(n.load, n.pictures) }

// llamaNeedLocked is what a library model or a catalog entry needs. c.mu must be held.
func (c *Controller) llamaNeedLocked(name string) (need llamaNeed) {
	shape := c.catShapes[name]
	if m := c.models[name]; m != nil {
		if m.Format != "" {
			return llamaNeed{} // a folder model: vLLM serves it, not llama.cpp
		}
		shape = pickShape(m.Shape, shape)
	}
	if shape != nil {
		need.load = archBuilds[shape.Arch]
	}
	if e := catalogEntry(name); e != nil {
		need.load = max(need.load, e.MinBuild)
		need.pictures = e.PicturesBuild
	}
	return need
}

// llamaCeiling is the newest llama.cpp a load on a node can run.
type llamaCeiling struct {
	n   int // 0: no limit that is known
	tag string
}

func (l llamaCeiling) lacks(need int) bool { return l.n > 0 && need > l.n }

// llamaCeilingLocked says how new a llama.cpp the node can get. A build held in Settings is that build. A node on one of
// Outpost's compatible builds, which come out about once a week, can get the newest of those. Every other node gets the
// newest release when a model needs it, so it has no limit; neither does one with builds from another repository, which
// may number them its own way. c.mu must be held.
func (c *Controller) llamaCeilingLocked(n *NodeRec) llamaCeiling {
	if n == nil || n.Hello == nil || (c.settings.LlamaRepo != "" && c.settings.LlamaRepo != llamaDefaultRepo) {
		return llamaCeiling{}
	}
	if pin := c.settings.LlamaBuild; pin != "" {
		num, _ := llamaNumber(pin)
		return llamaCeiling{num, pin}
	}
	variant, _ := nodeVariant(n.Hello)
	if !isCompatVariant(variant) {
		return llamaCeiling{}
	}
	tags := []string{n.Hello.Runtime.buildOn(variant)}
	if rc := c.rtCache; rc != nil {
		rc.mu.Lock()
		newest, _, _, _ := newestAsset(rc.releases, variant)
		rc.mu.Unlock()
		tags = append(tags, newest)
	}
	var top llamaCeiling
	for _, tag := range tags {
		if tag == "" {
			continue
		}
		num, ok := llamaNumber(tag)
		if !ok {
			return llamaCeiling{} // a version newer than this program knows of
		}
		if num > top.n {
			top = llamaCeiling{num, tag}
		}
	}
	return top
}

// cannotLoadText says why a model cannot run on a node; "" when it can.
func cannotLoadText(need llamaNeed, top llamaCeiling) string {
	if !top.lacks(need.load) {
		return ""
	}
	return fmt.Sprintf("needs llama.cpp b%d or newer, and this node can get only %s", need.load, top.tag)
}

// noPicturesText says why a model would run on a node without pictures; "" when pictures work, or it does not run at all.
func noPicturesText(need llamaNeed, top llamaCeiling) string {
	if top.lacks(need.load) || !top.lacks(need.pictures) {
		return ""
	}
	return fmt.Sprintf("no pictures on this node: they need llama.cpp b%d or newer, and it can get only %s", need.pictures, top.tag)
}

// noteBuildsLocked marks the nodes of a model's fit list that cannot get a llama.cpp new enough for it. c.mu must be held.
func (c *Controller) noteBuildsLocked(fits []NodeFit, name string) {
	need := c.llamaNeedLocked(name)
	if need.top() == 0 {
		return
	}
	for i := range fits {
		f := &fits[i]
		top := c.llamaCeilingLocked(c.nodes[f.NodeID])
		if why := cannotLoadText(need, top); why != "" {
			f.Fit, f.CanLoad, f.BuildNote = fitNo, false, why
		} else {
			f.BuildNote = noPicturesText(need, top)
		}
	}
}

// buildRefusal is why a load of this model on this node is not started at all, or nil.
func (c *Controller) buildRefusal(id, model string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if why := cannotLoadText(c.llamaNeedLocked(model), c.llamaCeilingLocked(c.nodes[id])); why != "" {
		return fmt.Errorf("%s was not copied or loaded: it %s. Choose another node or another model", model, why)
	}
	return nil
}

// noPicturesLocked says that the node runs this model without its picture part: it did not load there. c.mu must be held.
func (c *Controller) noPicturesLocked(id, model string) bool {
	hb := c.peekLiveLocked(id).hb
	return hb != nil && hb.NoPictures && hb.LoadedModel == model
}
