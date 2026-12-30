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
	"context"
	"fmt"
	"slices"
	"strings"
	"time"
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

// releaseListGood is how long a look at the llama.cpp releases is taken to still hold.
const releaseListGood = 24 * time.Hour

// lookUpCompat fetches the release list, when it is old and some node is on a compatible build, so that llamaCeiling has
// something to go by. It does not wait. c.mu must not be held.
func (c *Controller) lookUpCompat() {
	c.mu.Lock()
	any := false
	for _, n := range c.nodes {
		if n.Hello != nil {
			v, _ := nodeVariant(n.Hello)
			any = any || isCompatVariant(v)
		}
	}
	c.mu.Unlock()
	if !any || c.rtCache == nil {
		return
	}
	go func() {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("lookUpCompat", p)()
			}
		}()
		_, _ = c.latestReleases(context.Background(), false)
	}()
}

// llamaCeilingLocked says how new a llama.cpp the node can get. A build held in Settings is that build. A node on one of
// Outpost's compatible builds, which come out about once a week, can get the newest of those. Every other node gets the
// newest release when a model needs it, so it has no limit; neither does one with builds from another repository, which
// may number them its own way. c.mu must be held.
func (c *Controller) llamaCeilingLocked(n *NodeRec) llamaCeiling {
	if n == nil || n.Hello == nil || (c.settings.LlamaRepo != "" && c.settings.LlamaRepo != llamaDefaultRepo) {
		return llamaCeiling{}
	}
	variant, _ := nodeVariant(n.Hello)
	pin := c.settings.LlamaBuild
	// A compatible build is never published under a b number, so a node on one stays on its own build while such a
	// number is held in Settings (compatPin).
	if pin != "" && (!isCompatVariant(variant) || versionTagRe.MatchString(pin)) {
		num, _ := llamaNumber(pin)
		return llamaCeiling{num, pin}
	}
	if !isCompatVariant(variant) {
		return llamaCeiling{}
	}
	tags := []string{n.Hello.Runtime.buildOn(variant)}
	if pin == "" {
		// Without a list of the releases that is up to date, a newer one may be out: no limit is known.
		newest := ""
		if rc := c.rtCache; rc != nil {
			rc.mu.Lock()
			if time.Since(rc.checked) < releaseListGood {
				newest, _, _, _ = newestAsset(rc.releases, variant)
			}
			rc.mu.Unlock()
		}
		if newest == "" {
			return llamaCeiling{}
		}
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
		} else if f.Fit != fitNo {
			f.BuildNote = noPicturesText(need, top)
		}
	}
}

// buildRefusal is why a load of this model on this node is not started at all, or nil. helpers are the other nodes of
// its pool: every node of a pool runs one build, so each of them must be able to get one that is new enough.
func (c *Controller) buildRefusal(ctx context.Context, id, model string, helpers ...string) error {
	members := append([]string{id}, helpers...)
	c.mu.Lock()
	compat := false
	for _, m := range members {
		if n := c.nodes[m]; n != nil && n.Hello != nil && c.llamaNeedLocked(model).load > 0 {
			v, _ := nodeVariant(n.Hello)
			compat = compat || isCompatVariant(v)
		}
	}
	c.mu.Unlock()
	if compat && c.rtCache != nil {
		_, _ = c.latestReleases(ctx, false) // a refusal is never made from an old list
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	need := c.llamaNeedLocked(model)
	for _, m := range members {
		n := c.nodes[m]
		top := c.llamaCeilingLocked(n)
		why := cannotLoadText(need, top)
		if why == "" {
			continue
		}
		if len(helpers) == 0 {
			return fmt.Errorf("%s was not copied or loaded: it %s. Choose another node or another model", model, why)
		}
		held := ""
		if c.settings.LlamaBuild == top.tag {
			held = " (the build held under Settings → Updates)"
		}
		return fmt.Errorf("%s was not copied or loaded: it needs llama.cpp b%d or newer, and %s, one of the machines in this pool, can get only %s%s. Choose other machines or another model",
			model, need.load, displayName(n), top.tag, held)
	}
	return nil
}

// poolBuildFor is build, the one a pool would load on, or a newer one when the model needs it: the settled build of a
// pool is usually a week old. Every member installs the answer before the model loads. members[0] is the main node.
// A build that is new enough and already in use (the one the pool passed on, or all its nodes run) comes before the
// newest release, so that a pool does not move to every new release until the settled build has caught up.
func (c *Controller) poolBuildFor(ctx context.Context, members []string, model, build string, need llamaNeed) (string, error) {
	have, known := llamaNumber(build)
	if !known || have >= need.top() {
		return build, nil
	}
	var variants, names []string
	noCUDA := map[string]bool{}
	for _, m := range members {
		noCUDA[m] = c.cudaBlocked(m)
	}
	c.mu.Lock()
	shared, own := c.sharedBuildLocked(members), ""
	if n := c.nodes[members[0]]; n != nil {
		own = n.PoolBuild
	}
	for _, m := range members {
		if n := c.nodes[m]; n != nil && n.Hello != nil {
			h := *n.Hello
			h.CUDABlocked = noCUDA[m]
			names = append(names, displayName(n))
			if v, _ := nodeVariant(&h); v != "" && !slices.Contains(variants, v) {
				variants = append(variants, v)
			}
		}
	}
	c.mu.Unlock()
	refuse := func(why string) (string, error) {
		if have >= need.load {
			return build, nil // only its pictures need more: it loads without them
		}
		return "", fmt.Errorf("%s was not copied or loaded: it needs llama.cpp b%d or newer, and %s (%s)", model, need.load, why, strings.Join(names, ", "))
	}
	if c.llamaPin() == build {
		return refuse("Settings → Updates holds this pool's machines to " + build + ": clear that, or choose another model")
	}
	rels, relErr := c.latestReleases(ctx, false)
	failedTrial := func(tag string) bool {
		return slices.ContainsFunc(variants, func(v string) bool { return c.settledFailed(v, tag) })
	}
	// inUse is a build the pool has already, when it is newer than build and at least want; else "".
	inUse := func(want int) string {
		for _, b := range []string{own, shared} {
			n, ok := llamaNumber(b)
			if !ok || n <= have || n < want || failedTrial(b) || b != own && c.poolFailed(b) != "" {
				continue
			}
			if b == shared || c.releaseHasAll(ctx, rels, variants, b, false) {
				return b
			}
		}
		return ""
	}
	// newest is the newest release for all members that is at least want, else "". One that failed in a pool is taken
	// only with again.
	newest := func(want int, again bool) string {
		var usable []ghRelease
		for _, r := range rels {
			if !failedTrial(r.TagName) && (again || c.poolFailed(r.TagName) == "") {
				usable = append(usable, r)
			}
		}
		b := commonBuild(usable, variants)
		if n, ok := llamaNumber(b); b == "" || ok && n < want {
			return ""
		}
		return b
	}
	if b := firstNonEmpty(inUse(need.top()), newest(need.top(), false), inUse(need.load)); b != "" {
		return b, nil
	}
	if have >= need.load {
		return build, nil // only its pictures need more: it loads without them
	}
	if b := firstNonEmpty(newest(need.load, false), newest(need.load, true)); b != "" {
		return b, nil
	}
	if relErr != nil {
		return refuse(fmt.Sprintf("the llama.cpp releases could not be looked up for this pool (%v): check the controller's internet connection, then try again", relErr))
	}
	return refuse("no build that new, and not known to fail, is there for all the machines of this pool: load it on one node, or choose another model")
}

// poolNeed is what a pooled load of model asks of its build; nothing for builds from another repository, which may
// number them their own way.
func (c *Controller) poolNeed(model string) llamaNeed {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.LlamaRepo != "" && c.settings.LlamaRepo != llamaDefaultRepo {
		return llamaNeed{}
	}
	return c.llamaNeedLocked(model)
}

// noPicturesLocked says that the node runs this model without its picture part, or did so before on the llama.cpp it has
// now, or that two nodes on that llama.cpp did: asked again it would only fail again. c.mu must be held.
func (c *Controller) noPicturesLocked(id, model string) bool {
	if hb := c.peekLiveLocked(id).hb; hb != nil && hb.NoPictures && hb.LoadedModel == model {
		return true
	}
	seen := c.picFail[model+"\x00"+c.buildOfLocked(id)]
	return seen[id] || len(seen) >= 2
}

// notePicturesLocked remembers a report of a model that runs without its pictures, until the controller restarts.
func (c *Controller) notePicturesLocked(id string, hb *Heartbeat) {
	if !hb.NoPictures || hb.LoadedModel == "" {
		return
	}
	key := hb.LoadedModel + "\x00" + c.buildOfLocked(id)
	if c.picFail == nil {
		c.picFail = map[string]map[string]bool{}
	}
	if c.picFail[key] == nil {
		c.picFail[key] = map[string]bool{}
	}
	c.picFail[key][id] = true
}

func (c *Controller) buildOfLocked(id string) string {
	if n := c.nodes[id]; n != nil && n.Hello != nil && n.Hello.Runtime != nil {
		return n.Hello.Runtime.Build
	}
	return ""
}

func (c *Controller) cameUpWithoutPictures(plan *chatLoadPlan) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.noPicturesLocked(plan.Node, plan.Model)
}
