package main

import (
	"slices"
	"sort"
	"strings"
)

// Fit levels for a model on one node.
const (
	fitVRAM  = "vram"  // weights, KV cache and buffers fit in GPU memory: fast
	fitSplit = "split" // spills from GPU memory into system RAM: slower
	fitRAM   = "ram"   // node has no GPU; runs from system RAM on the CPU
	fitNo    = "no"    // does not fit
)

// NodeFit is the estimate for one model on one node.
type NodeFit struct {
	NodeID  string `json:"node_id"`
	Name    string `json:"name"`
	Fit     string `json:"fit"`
	Online  bool   `json:"online"`
	CanLoad bool   `json:"can_load"` // online and free to start a load (not busy, not lending its memory)
	Need    int64  `json:"need_bytes"`
	// How well it runs there, 0 (does not fit) to 5, and the expected tok/s when known (model_rating.go).
	Rating int     `json:"rating"`
	TPS    float64 `json:"tps,omitempty"`
	// BuildNote says what the node's llama.cpp is too old for: the whole model (Fit is then "no") or its pictures.
	BuildNote string `json:"build_note,omitempty"`
}

const (
	fitOverheadBytes = 600 << 20 // compute buffers and runtime overhead
	kvBytesPerGBTok  = 12 << 10  // rough KV cache bytes per token per GB of weights
)

// overheadFor is the compute-buffer and runtime overhead for weights of this size: the full
// fitOverheadBytes for models of 1.6 GB and up, less for tiny ones so a 2 GB machine can
// still load a sub-1 GB model.
func overheadFor(weights int64) int64 {
	return min(fitOverheadBytes, 200<<20+weights/4)
}

// estimateModelBytes estimates the memory a model needs when loaded: the
// weights plus an approximate KV cache at the given context size. The KV
// size is scaled from the weights because the GGUF header is not read, so
// it is a rule of thumb, not an exact figure.
func estimateModelBytes(weights int64, ctx int) int64 {
	if ctx <= 0 {
		ctx = 8192
	}
	kv := int64(float64(weights) / (1 << 30) * float64(kvBytesPerGBTok) * float64(ctx))
	return weights + kv + overheadFor(weights) + weights/33 // about 3% for compute buffers that grow with the model
}

// nodeMemory returns the usable GPU memory and system RAM of a node. Apple
// Silicon GPUs share system RAM, so they count as RAM only.
func nodeMemory(h *Hello) (vram, ram int64) {
	if h == nil {
		return 0, 0
	}
	for _, g := range h.GPUs {
		if g.Vendor != "apple" {
			vram += int64(g.VRAMBytes)
		}
	}
	return vram, int64(h.RAMBytes)
}

// loadableMemory is nodeMemory as llama.cpp will actually use it: GPU memory
// only counts when the node gets a GPU (Vulkan) build, so a Linux node with a
// card but no Vulkan driver is sized as a CPU machine, and not when the node's
// GPU speed check found the GPU slower than its CPU. Intel Macs count their GPU
// only once the check has found it faster. ok is false when no llama.cpp build
// exists for the node's OS and CPU.
func loadableMemory(h *Hello) (vram, ram int64, ok bool) {
	if h == nil {
		return 0, 0, false
	}
	vram, ram = nodeMemory(h)
	variant, _ := nodeVariant(h)
	if variant == "" {
		return 0, ram, false
	}
	gc := h.GPUCheck
	switch {
	case gc != nil && gc.Slower:
		vram = 0
	case variant == "macos-x64-compat-metal" || variant == "macos-x64":
		// llama.cpp's Metal backend drives one GPU (seen on a 2013 Mac Pro with two), so
		// count the biggest card, and only once the check found it faster than the CPU.
		vram = 0
		if gc != nil && gc.GPUTPS > 0 {
			for _, g := range h.GPUs {
				vram = max(vram, int64(g.VRAMBytes))
			}
		}
	case !strings.HasSuffix(variant, "-vulkan") && !strings.HasSuffix(variant, "-cuda"):
		vram = 0
	}
	return vram, ram, true
}

// fitOnNode classifies a model needing `need` bytes on a node with the given
// memory. Headroom is left for the OS and the desktop.
func fitOnNode(need memNeed, vram, ram int64) string {
	return fitWith(need, vram, vram*92/100, ram*75/100)
}

// memNeed is what a loaded model takes: Total, of which RAMOnly stays in system RAM on a node with a GPU
// (the token embedding and lookup tables). OnDisk is a lookup table that llama.cpp reads from disk, not in Total.
type memNeed struct{ Total, RAMOnly, OnDisk int64 }

// on is the need on one node. With only integrated graphics and a GPU build, llama.cpp cannot map model files,
// so the whole lookup table is read into RAM (llama-model.cpp turns its lazy mode off).
func (m memNeed) on(h *Hello) memNeed {
	if m.OnDisk == 0 || h == nil || len(h.IntegratedGPUs) == 0 || slices.ContainsFunc(h.GPUs, func(g GPUInfo) bool { return g.Vendor != "apple" }) {
		return m
	}
	if v, _ := nodeVariant(h); strings.Contains(v, "cpu") {
		return m
	}
	return memNeed{Total: m.Total + m.OnDisk, RAMOnly: m.RAMOnly + m.OnDisk}
}

// needOf is the memory a model takes when loaded with a ctx-token context. bytes is its size on disk;
// without a header (shape) the context's share is a rule of thumb.
func needOf(name string, bytes int64, ctx int, shape *ModelShape) memNeed {
	disk := shape.OnDiskBytes()
	if disk >= bytes {
		disk = 0 // a header that claims more than the file holds
	}
	resident := min(memBytes(name, bytes), bytes-disk)
	if shape == nil || ctx <= 0 {
		return memNeed{Total: estimateModelBytes(resident, ctx), OnDisk: disk}
	}
	return memNeed{Total: resident + shape.KVBytes(ctx) + overheadFor(resident), RAMOnly: min(shape.RAMOnlyBytes(), resident), OnDisk: disk}
}

// fitWith is fitOnNode with the usable amounts given, so the ranking can pass
// what is free right now instead of the node's totals.
func fitWith(need memNeed, vram, usableVRAM, usableRAM int64) string {
	switch {
	case vram > 0 && need.RAMOnly > usableRAM:
		return fitNo
	case vram > 0 && need.Total-need.RAMOnly <= usableVRAM:
		return fitVRAM
	case vram > 0 && need.Total <= usableVRAM+usableRAM:
		return fitSplit
	case vram == 0 && need.Total <= usableRAM:
		return fitRAM
	}
	return fitNo
}

// fitRank orders fit levels from best to worst.
func fitRank(f string) int {
	switch f {
	case fitVRAM:
		return 0
	case fitSplit:
		return 1
	case fitRAM:
		return 2
	}
	return 3
}

// nodeFitsLocked estimates one model on every node. c.mu must be held.
func (c *Controller) nodeFitsLocked(need memNeed) []NodeFit {
	out := []NodeFit{}
	lenders := c.lendersLocked()
	for id, n := range c.nodes {
		vram, ram, ok := n.loadableMemory()
		online := c.peekLiveLocked(id).conn != nil
		fit := fitNo
		if ok {
			fit = n.fitFor(need, vram, ram)
		}
		out = append(out, NodeFit{
			NodeID: id, Name: displayName(n), Fit: fit, Online: online, Need: need.Total,
			CanLoad: online && n.Hello != nil && !c.setupHoldsLocked(id) && lenders[id] == "" && !c.attachedLocked(id),
		})
	}
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i].Name) < strings.ToLower(out[j].Name) })
	return out
}

// suggestion is a catalog entry ranked for this cluster.
type suggestion struct {
	ID   string    `json:"id"`
	Fits []NodeFit `json:"fits"`
	Best string    `json:"best"` // best fit level over all nodes
}

// suggestCoding ranks the coding models in the catalog by how well they fit
// the cluster: models that run fully in VRAM somewhere first, bigger models
// ahead of smaller ones within a level. Models that fit nowhere are left out.
// fits maps catalog ID to its per-node estimate.
func suggestCoding(catalog []CatalogEntry, fits map[string][]NodeFit, limit int) []suggestion {
	var out []suggestion
	for _, e := range catalog {
		if !e.Coding || e.Hidden {
			continue
		}
		best := fitNo
		for _, f := range fits[e.ID] {
			if fitRank(f.Fit) < fitRank(best) {
				best = f.Fit
			}
		}
		if best != fitNo {
			out = append(out, suggestion{ID: e.ID, Fits: fits[e.ID], Best: best})
		}
	}
	size := map[string]int64{}
	for _, e := range catalog {
		size[e.ID] = e.Bytes
	}
	sort.SliceStable(out, func(i, j int) bool {
		if ri, rj := fitRank(out[i].Best), fitRank(out[j].Best); ri != rj {
			return ri < rj
		}
		return size[out[i].ID] > size[out[j].ID]
	})
	if limit > 0 && len(out) > limit {
		out = out[:limit]
	}
	return out
}
