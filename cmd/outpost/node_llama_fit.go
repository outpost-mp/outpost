package main

import (
	"log"
	"math"
	"os"
	"strconv"
	"strings"

	"outpost/internal/gguf"
)

// kvFitShare is how much of a discrete GPU's memory the KV cache may take. The
// rest is for the weights that stay on the GPU and llama.cpp's working buffers.
const kvFitShare = 0.5

// kvRAMShare is how much of the machine's RAM the KV cache may take when it
// stays in RAM.
const kvRAMShare = 0.4

// kvCacheFactor scales the 16-bit KV estimate for a quantised cache.
func kvCacheFactor(cacheType string) float64 {
	switch cacheType {
	case "q8_0":
		return 0.53
	case "q4_0", "q4_1":
		return 0.3
	}
	return 1
}

// fitKV decides where the KV cache goes so a saved context size that fit a CPU
// run does not break once a GPU appears (a 256k context at 16 bit is about
// 25 GB, which a Vulkan or CUDA llama-server puts on the GPU even with experts
// on the CPU, and then cannot create its context). It returns whether to keep
// the cache in RAM (--no-kv-offload) and the context per slot to use (0 = as
// asked). vram is the total GPU memory, ram the machine's. When the cache does
// not fit as it is and nobody chose a cache type, an 8-bit cache is tried first
// (cacheType "q8_0"): it is close to lossless and about half the size, so the
// context stays long. allowQ8 turns that off.
func fitKV(shape *gguf.Shape, ml ModelLoad, vram, ram uint64, allowQ8 bool) (noOffload bool, ctx int, cacheType string) {
	if shape == nil || ml.Ctx <= 0 || vram == 0 || ml.GPULayers == "0" {
		return false, 0, ""
	}
	for _, a := range ml.ExtraArgs {
		if a == "--no-kv-offload" || a == "-nkvo" || a == "-ctk" || a == "--cache-type-k" {
			return false, 0, ""
		}
	}
	slots := max(ml.Parallel, 1)
	kvAt := func(c int) float64 { return float64(shape.KVBytes(c*slots)) * kvCacheFactor(ml.CacheType) }
	if kvAt(ml.Ctx) <= float64(vram)*kvFitShare {
		return false, 0, ""
	}
	if allowQ8 && ml.CacheType == "" && ml.FlashAttn != "off" {
		ml.CacheType, cacheType = "q8_0", "q8_0"
		if kvAt(ml.Ctx) <= float64(vram)*kvFitShare {
			return false, 0, cacheType
		}
	}
	if kvAt(ml.Ctx) <= float64(ram)*kvRAMShare {
		return true, 0, cacheType
	}
	// Too big even for RAM: shrink the context until it fits in RAM.
	budget := float64(ram) * kvRAMShare
	if ram == 0 {
		budget = float64(vram) * kvFitShare
	}
	c := ml.Ctx
	for c > 2048 && kvAt(c) > budget {
		c = c / 2 / 256 * 256
	}
	return ram > 0, max(c, 2048), cacheType
}

// applyKVFit adjusts a load for the GPU and RAM this node has.
func (n *Node) applyKVFit(ml *ModelLoad, modelPath string, weights int64, allowAuto bool) {
	h := n.hello()
	var vram uint64
	for _, g := range h.GPUs {
		if g.Vendor == "apple" {
			return // unified memory: nothing to move
		}
		if g.Backend != "" { // a detected GPU no build uses (Intel Mac) holds nothing
			vram += g.VRAMBytes
		}
	}
	if vram == 0 || ml.Ctx <= 0 {
		return
	}
	f, err := os.Open(modelPath)
	if err != nil {
		return
	}
	defer f.Close()
	shape, err := gguf.ReadShape(f)
	if err != nil {
		return
	}
	if allowAuto {
		if m := autoMoE(shape, weights, *ml, vram); m != "" {
			ml.CPUMoe = m
			log.Printf("load %s: too big for the GPU; keeping the experts of %s layers in system RAM", ml.Name, map[bool]string{true: "all", false: m}[m == "all"])
		}
	}
	noOff, ctx, kv := fitKV(shape, *ml, vram, h.RAMBytes, allowAuto)
	if kv != "" {
		ml.CacheType = kv
		if ml.FlashAttn == "" {
			ml.FlashAttn = "on" // a compressed cache needs flash attention
		}
		log.Printf("load %s: the KV cache at full size does not fit the GPU; using an 8-bit cache", ml.Name)
	}
	if noOff {
		ml.ExtraArgs = append(ml.ExtraArgs, "--no-kv-offload")
	}
	if ctx > 0 {
		ml.Ctx = ctx
	}
	if noOff || ctx > 0 {
		log.Printf("load %s: the KV cache for the saved context does not fit the GPU; %s", ml.Name,
			strings.TrimSpace(map[bool]string{true: "keeping it in RAM. ", false: ""}[noOff]+map[bool]string{true: "context lowered to fit.", false: ""}[ctx > 0]))
	}
}

// autoMoE decides, for a mixture-of-experts model that does not fit the GPU, how many layers'
// experts to keep in system RAM (--n-cpu-moe): just enough that the rest fits, which is much
// faster than letting llama.cpp spill whole layers, because a token reads only a few experts.
// It returns "all", a layer count, or "" when the model fits, is dense, or the user chose.
func autoMoE(shape *gguf.Shape, weights int64, ml ModelLoad, vram uint64) string {
	if shape == nil || shape.ExpertBytes <= 0 || shape.Layers <= 0 || weights <= 0 || vram == 0 ||
		ml.GPULayers == "0" || ml.CPUMoe != "" || hasMoeArg(ml.ExtraArgs) || len(ml.RPC) > 0 {
		return ""
	}
	ctx := ml.Ctx
	if ctx <= 0 {
		ctx = 8192
	}
	kv := math.Min(float64(shape.KVBytes(ctx*max(ml.Parallel, 1)))*kvCacheFactor(ml.CacheType), float64(vram)*kvFitShare) // fitKV keeps the rest in RAM
	free := float64(vram)*0.9 - float64(600<<20) - kv
	if float64(weights) <= free {
		return ""
	}
	if float64(weights-shape.ExpertBytes) >= free {
		return "all" // even the shared parts are tight: every expert goes to RAM
	}
	n := int(math.Ceil((float64(weights) - free) / (float64(shape.ExpertBytes) / float64(shape.Layers))))
	if n >= shape.Layers {
		return "all"
	}
	return strconv.Itoa(max(n, 1))
}
