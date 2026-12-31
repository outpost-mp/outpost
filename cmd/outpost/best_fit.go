package main

import (
	"fmt"
	"regexp"
	"slices"
	"sort"
)

// The "best model for this node" ranking behind Recommended and Pick best.
//
// The pick is the biggest coding model that should still run fast on the node (worth and tiny below say what
// counts for less than its size):
//
//   - A model that fits fully in GPU memory counts as fast.
//   - A model split between GPU memory and system RAM gets a speed estimate, so
//     a sparse (mixture-of-experts) model that reads little per token can beat a
//     smaller model that fits in VRAM, while a dense one that would crawl cannot.
//   - CPU-only nodes are ranked by the memory-bandwidth estimate (cpu_speed.go).
//   - Apple Silicon runs the model on its GPU from unified memory: the same
//     estimate with a factor, which is a guess until the node is benchmarked.
//
// Sizes are checked against what is free right now (other programs' memory is
// left alone) and against the node's storage limit, not only its free disk.

const (
	minRecommendTPS  = 5.0 // a model expected to run slower than this is not recommended while anything faster fits (a lower target lowers the floor)
	slowFallbackTPS  = 3.5 // when nothing reaches the floor, the fastest models above this are still recommended, flagged slow
	splitGPUSpeedup  = 8.0 // the part of a split model in VRAM is taken to be this much faster than the CPU part
	appleGPUFactor   = 1.5 // Apple Silicon GPU over the CPU bandwidth estimate; a guess, not measured
	otherMemHeadroom = 4   // percent of a memory kept free on top of what other programs hold
)

// The order the ranking takes models in: comfortably fast, usable, fast but tiny, slow.
const (
	tierTiny = 2
	tierSlow = 3

	splitWorth  = 0.8 // a model that fits the GPU beats a split one up to a quarter bigger: faster, and it leaves the RAM free
	oneBitWorth = 0.7 // what a 1-bit build loses, against the 3 and 4-bit builds of the other models
)

var oneBitRe = regexp.MustCompile(`(?i)\biq1`)

// worth is how good the ranking takes a model to be: its size, less for a split and for a 1-bit build.
func (o *LoadOption) worth() float64 {
	w := float64(o.size())
	if o.Fit == fitSplit {
		w *= splitWorth
	}
	if oneBitRe.MatchString(o.Name) {
		w *= oneBitWorth
	}
	return w
}

// gpuWeights is the part of the weights that a GPU run puts on the GPU.
func (o *LoadOption) gpuWeights() int64 {
	if o.shape == nil {
		return o.size()
	}
	return o.size() - o.shape.EmbedBytes
}

// tiny says the model is too small to write project files usefully (tinyParams): it is a pick only when
// nothing bigger runs at a usable speed.
func (o *LoadOption) tiny() bool {
	p := guessParams(o.Name, o.Bytes)
	return p > 0 && p < tinyParams
}

func isAppleSilicon(h *Hello) bool { return h != nil && h.OS == "darwin" && h.Arch == "arm64" }

// usableNow returns the GPU memory and system RAM a new model may take on a
// node right now: the usual share of the totals, less what programs other than
// the node's own loaded model are holding. otherV and otherR are those amounts
// (zero when the node has not reported, or its own share cannot be told apart).
// c.mu must be held.
func (c *Controller) usableNow(id string, n *NodeRec, opts []LoadOption, vram, ram int64) (uv, ur, otherV, otherR int64) {
	uv, ur = n.usableMemory(vram, ram)
	hb := c.peekLiveLocked(id).hb
	if hb == nil || c.peekLiveLocked(id).conn == nil || hb.RPCEndpoint != "" {
		return uv, ur, 0, 0
	}
	var usedV int64
	if vram > 0 {
		for _, b := range hb.VRAMUsedBytes {
			usedV += int64(b)
		}
	}
	usedR := int64(hb.RAMUsedBytes)
	// Take the node's own model out of the figures: loading another one frees it.
	if hb.LoadedModel != "" && !hb.IdleUnloaded && !hb.GPUYielding {
		own := int64(-1)
		for i := range opts {
			if opts[i].Name != hb.LoadedModel {
				continue
			}
			own = opts[i].Need
			if lp := n.LoadPrefs; lp != nil && lp.Name == hb.LoadedModel && lp.Ctx > 0 && lp.Ctx != opts[i].Ctx {
				own = needOf(opts[i].Name, opts[i].Bytes, lp.Ctx, opts[i].shape).on(n.Hello).Total
			}
		}
		if own < 0 {
			return uv, ur, 0, 0 // an unknown model is loaded: its share cannot be told from other programs'
		}
		ownV := min(own, usedV)
		usedV -= ownV
		usedR -= min(own-ownV, usedR)
	}
	if left := vram - usedV - vram*otherMemHeadroom/100; vram > 0 && left < uv {
		uv, otherV = max(left, 0), usedV
	}
	if left := ram - usedR - ram*otherMemHeadroom/100; left < ur {
		ur, otherR = max(left, 0), usedR
	}
	return uv, ur, otherV, otherR
}

// storageRoom says how much a node may still store under its storage limit:
// room without removing anything, and extra that removing older models would
// free (zero when the node refuses instead). limited is false when the node has
// no limit or has not reported its use yet. c.mu must be held.
func (c *Controller) storageRoom(id string, n *NodeRec) (room, extra int64, limited bool) {
	hb := c.peekLiveLocked(id).hb
	if n.StorageLimitGB <= 0 || hb == nil || hb.Storage == nil {
		return 0, 0, false
	}
	room = max(int64(n.StorageLimitGB*(1<<30))-hb.Storage.Total, 0)
	if n.StorageFull != "refuse" {
		_, _, extra = c.reclaimableLocked(n, "")
	}
	return room, extra, true
}

// benchCost is what a token costs on the model the node was benchmarked with, or nil when opts does not have it.
func (n *NodeRec) benchCost(opts []LoadOption) *modelCost {
	if n.Bench != nil {
		for i := range opts {
			if opts[i].Name == n.Bench.Model {
				mc := costOf(opts[i].Bytes, opts[i].shape)
				return &mc
			}
		}
	}
	return nil
}

// estimateSpeed fills in the expected speed (EstTPS, SpeedSrc) of a model on this node from how it fits
// (o.Fit) and the usable GPU memory uv. A model that fits in GPU memory gets none: it counts as fast.
func (n *NodeRec) estimateSpeed(o *LoadOption, uv int64, apple bool, benchCost *modelCost) {
	h := n.Hello
	cost := costOf(o.Bytes, o.shape)
	switch o.Fit {
	case fitRAM:
		sp := cpuSpeedFor(h, n.Bench, o.Name, cost, benchCost)
		if apple && (sp.Source == "estimate" || sp.Source == "bandwidth") {
			sp.TPS, sp.Source = sp.TPS*appleGPUFactor, "apple"
		}
		if r := integratedSpeedup(h); r > 1 && (sp.Source == "estimate" || sp.Source == "bandwidth") {
			sp.TPS *= r // the measured gain of this node's integrated GPU over its CPU
		}
		o.EstTPS, o.SpeedSrc, o.Unified = sp.TPS, sp.Source, apple
	case fitSplit:
		// The share in VRAM runs fast and the rest at the CPU's pace. A benchmark of
		// this very model on this node replaces the estimate.
		cpu := estimateCPUTokPerSec(h, cost)
		inV := min(float64(uv)/float64(o.Need-o.ramOnly), 1)
		o.EstTPS, o.SpeedSrc = cpu/((1-inV)+inV/gpuSpeedup(h)), "split"
		weights := o.gpuWeights()
		if t, ok := moeSplitTPS(cpu, gpuSpeedup(h), cost.Active, weights, o.shape, uv-(o.Need-o.ramOnly-weights)); ok {
			o.EstTPS, o.ExpertsInRAM = t, true
		}
		if b := n.Bench; b != nil && b.Model == o.Name && max(b.GenTPS, b.TokPerSec) > 0 {
			o.EstTPS, o.SpeedSrc = b.GenTPS, "measured"
			if o.EstTPS <= 0 {
				o.EstTPS = b.TokPerSec
			}
		}
	}
}

// rankBestFit marks the best coding models for a node in opts (Rank, Group,
// Reason and the speed fields), best first. c.mu must be held.
func (c *Controller) rankBestFit(id string, n *NodeRec, opts []LoadOption, vram, ram, diskFree int64, maxRecommended int, target float64) {
	if n.Hello == nil {
		return
	}
	h := n.Hello
	target = effectiveTarget(target)
	uv, ur, otherV, otherR := c.usableNow(id, n, opts, vram, ram)
	room, extra, limited := c.storageRoom(id, n)
	apple := isAppleSilicon(h) && vram == 0
	benchCost := n.benchCost(opts)
	var cand []int
	for i := range opts {
		o := &opts[i]
		if !o.Coding || o.Fit == fitNo || c.manualOnlyLocked(o.Name) {
			continue
		}
		fit := fitWith(o.need(), vram, uv, ur)
		if fit == fitNo {
			continue // fits the machine, but not beside what other programs hold right now
		}
		if !o.OnNode {
			if diskFree > 0 && o.Bytes > diskFree {
				continue // would not fit on the node's disk
			}
			if limited && o.Bytes > room+extra {
				continue // would pass the node's storage limit
			}
			o.Evicts = limited && o.Bytes > room
		}
		o.Fit = fit
		n.estimateSpeed(o, uv, apple, benchCost)
		o.SpeedLow = o.EstTPS > 0 && o.EstTPS < target/2
		if o.EstTPS > 0 && o.EstTPS < min(slowFallbackTPS, target) {
			continue // too slow to suggest; still listed in the Load dialog, with its warning
		}
		cand = append(cand, i)
	}
	// Models under the floor are suggested only when nothing reaches it (the slow fallback).
	floor := min(minRecommendTPS, target)
	if reaches := slices.ContainsFunc(cand, func(i int) bool { return opts[i].EstTPS <= 0 || opts[i].EstTPS >= floor }); reaches {
		cand = slices.DeleteFunc(cand, func(i int) bool { return opts[i].EstTPS > 0 && opts[i].EstTPS < floor })
	}
	tier := func(o LoadOption) int {
		t := 0
		if o.Fit != fitVRAM && o.EstTPS > 0 {
			if t = speedTier(o.EstTPS, target); t == 2 {
				t = tierSlow
			}
		}
		if t < tierSlow && o.tiny() {
			return tierTiny
		}
		return t
	}
	sort.SliceStable(cand, func(a, b int) bool {
		oa, ob := opts[cand[a]], opts[cand[b]]
		ta, tb := tier(oa), tier(ob)
		if ta != tb {
			return ta < tb
		}
		if ta == tierSlow && oa.EstTPS != ob.EstTPS { // nothing is usable: the fastest wins
			return oa.EstTPS > ob.EstTPS
		}
		if wa, wb := oa.worth(), ob.worth(); wa != wb {
			return wa > wb
		}
		if ra, rb := fitRank(oa.Fit), fitRank(ob.Fit); ra != rb {
			return ra < rb
		}
		return oa.Name < ob.Name
	})
	if maxRecommended > 0 && len(cand) > maxRecommended {
		cand = cand[:maxRecommended]
	}
	for r, i := range cand {
		o := &opts[i]
		o.Rank, o.Group = r+1, "recommended"
		o.Reason = bestFitReason(o, r == 0, vram, ram, uv, apple)
		if o.EstTPS > 0 {
			o.SpeedNote = speedNote(o, target)
		}
		switch {
		case o.Fit != fitRAM && otherV > 0:
			o.Reason += fmt.Sprintf("; other programs hold %s of VRAM right now", humanBytes(otherV))
		case o.Fit != fitVRAM && otherR > 0:
			o.Reason += fmt.Sprintf("; other programs hold %s of RAM right now", humanBytes(otherR))
		}
		if o.Evicts {
			o.Reason += "; older models on this node are removed to stay under its storage limit"
		}
	}
}

// bestFitReason is the one-line "why this one" of a ranked pick. Only the top
// pick may be called the best or the fastest.
func bestFitReason(o *LoadOption, top bool, vram, ram, usableVRAM int64, apple bool) string {
	need := humanBytes(o.Need)
	switch o.Fit {
	case fitVRAM:
		s := fmt.Sprintf("Fits in this node's %s of VRAM (needs about %s)", humanBytes(vram), humanBytes(o.Need-o.ramOnly))
		if top {
			s += ", best coding pick that fits"
		}
		return s
	case fitSplit:
		how := fmt.Sprintf("(needs about %s: %s in VRAM, the rest in system RAM)", need, humanBytes(min(usableVRAM, o.Need-o.ramOnly)))
		if o.ExpertsInRAM {
			how = fmt.Sprintf("(needs about %s: the shared parts and what fits of the experts in VRAM, the other experts in system RAM, where only a few are read per token)", need)
		}
		switch {
		case top && !o.SpeedLow:
			return "Best coding model that should stay fast on this node with part of it in system RAM " + how
		case top:
			return "Fastest coding model that fits this node, and only by spilling into system RAM " + how
		case !o.SpeedLow:
			return "Also runs at a usable speed split between VRAM and system RAM " + how
		}
		return "Fits VRAM plus system RAM, but slow " + how
	}
	where, mem := "this node's CPU", fmt.Sprintf("(needs about %s of %s RAM)", need, humanBytes(ram))
	if apple {
		where, mem = "this Mac's GPU", fmt.Sprintf("(needs about %s of %s unified memory)", need, humanBytes(ram))
	}
	switch {
	case top && !o.SpeedLow:
		return fmt.Sprintf("Best coding model that should run at a usable speed on %s %s", where, mem)
	case top:
		return fmt.Sprintf("Fastest coding model that fits %s %s", where, mem)
	case !o.SpeedLow:
		return fmt.Sprintf("Also runs at a usable speed on %s %s", where, mem)
	}
	return fmt.Sprintf("Fits this node's memory, but slow on %s %s", map[bool]string{true: "its GPU", false: "its CPU"}[apple], mem)
}

// speedNote is the speed hint shown with a recommendation that has an estimate.
func speedNote(o *LoadOption, target float64) string {
	tps := fmt.Sprintf("%.0f", o.EstTPS)
	if o.EstTPS < 10 {
		tps = fmt.Sprintf("%.1f", o.EstTPS)
	}
	how := map[string]string{
		"measured":   "measured on this node",
		"calibrated": "scaled from this node's benchmark",
		"bandwidth":  "from this node's memory speed, not yet benchmarked",
		"split":      "a rough estimate for a model split between VRAM and system RAM, not yet benchmarked",
		"apple":      "a guess for Apple Silicon, not yet benchmarked on this Mac",
	}[o.SpeedSrc]
	if how == "" {
		how = "rough guess; this node has not reported its memory speed yet"
	}
	s := fmt.Sprintf("Expect ~%s tok/s (%s)", tps, how)
	switch {
	case o.EstTPS < 2 && o.Fit == fitRAM && !o.Unified:
		s += ". That is very slow: this node's memory is a poor fit for local models, and a GPU node would do better"
	case o.EstTPS < 2:
		s += ". That is very slow"
	case o.EstTPS < target/2:
		s += ". That is slow; it suits background tasks, not waiting on replies"
	case o.EstTPS < target:
		s += fmt.Sprintf(". That is under your target of %.0f tok/s", target)
	}
	return s
}

// integratedSpeedup is how much faster a node's integrated GPU generated than its CPU in the
// speed check (1..3: it shares the CPU's memory bandwidth, so big gains are not expected), or 1
// when there is none, it was slower, or it was not measured.
func integratedSpeedup(h *Hello) float64 {
	if h == nil || len(h.GPUs) > 0 || len(h.IntegratedGPUs) == 0 || h.GPUCheck == nil || h.GPUCheck.Slower || h.GPUCheck.GPUTPS <= 0 || h.GPUCheck.CPUTPS <= 0 {
		return 1
	}
	return min(max(h.GPUCheck.GPUTPS/h.GPUCheck.CPUTPS, 1), 3)
}

// gpuSpeedup is how much faster the node's GPU generates than its CPU: measured by the
// node's GPU speed check when there is one (clamped to 1..20), else splitGPUSpeedup.
func gpuSpeedup(h *Hello) float64 {
	if h != nil && h.GPUCheck != nil && h.GPUCheck.GPUTPS > 0 && h.GPUCheck.CPUTPS > 0 {
		return min(max(h.GPUCheck.GPUTPS/h.GPUCheck.CPUTPS, 1), 20)
	}
	return splitGPUSpeedup
}

// moeSplitTPS estimates a mixture-of-experts model that is too big for the card. The node keeps the shared
// parts on the GPU with as many experts as fit, and the rest of the experts in system RAM (autoMoEFree): each
// token reads its few active experts at the CPU's pace or the GPU's, by where they are, and the shared parts at
// the GPU's. cpuTPS is the speed of reading the model's active bytes on the CPU alone, weights the model's bytes
// that a GPU run puts on the GPU, and room the GPU memory left for them. ok is false for a dense model or one
// whose shared parts do not fit.
func moeSplitTPS(cpuTPS, speedup float64, active, weights int64, s *ModelShape, room int64) (float64, bool) {
	if s == nil || s.ExpertBytes <= 0 || cpuTPS <= 0 || speedup <= 0 {
		return 0, false
	}
	shared := weights - s.ExpertBytes
	if shared <= 0 || shared > room {
		return 0, false
	}
	onGPU := min(float64(room-shared)/float64(s.ExpertBytes), 1)
	activeExp := float64(max(active-shared, active/10))
	bw := cpuTPS * float64(active) // bytes a second the CPU reads
	return 1 / (activeExp*(1-onGPU)/bw + (float64(shared)+activeExp*onGPU)/(bw*speedup)), true
}
