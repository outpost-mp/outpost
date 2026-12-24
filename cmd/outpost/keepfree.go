package main

// Keep memory free on a node: the owner can leave some GPU memory and RAM for other programs on the
// machine (a game on the gaming desktop). The controller treats the node as that much smaller when it
// ranks models and places them, and the node leaves the same amount free when it loads a model. It only
// applies at load time: changing it never unloads a running model.

import "math"

const keepFreeMaxGB = 1024

func gbBytes(gb float64) int64 {
	if gb <= 0 || math.IsNaN(gb) {
		return 0
	}
	return int64(gb * (1 << 30))
}

func (n *NodeRec) keepFreeVRAM() int64 { return gbBytes(n.KeepFreeVRAMGB) }
func (n *NodeRec) keepFreeRAM() int64  { return gbBytes(n.KeepFreeRAMGB) }

// loadableMemory is loadableMemory with the node's GPU reserve applied: a reserve as big as the
// card leaves no GPU memory at all, so the node counts as a CPU machine.
func (n *NodeRec) loadableMemory() (vram, ram int64, ok bool) {
	vram, ram, ok = loadableMemory(n.Hello)
	if keep := n.keepFreeVRAM(); keep > 0 && vram > 0 && keep >= vram {
		vram = 0
	}
	return vram, ram, ok
}

// usableMemory is what a model may take of vram and ram: the usual share (92% of GPU memory, 75% of
// RAM, headroom for the OS and the desktop) but never more than what is left after the reserve.
func (n *NodeRec) usableMemory(vram, ram int64) (uv, ur int64) {
	uv, ur = vram*92/100, ram*75/100
	if vram > 0 {
		uv = min(uv, max(vram-n.keepFreeVRAM(), 0))
	}
	ur = min(ur, max(ram-n.keepFreeRAM(), 0))
	return uv, ur
}

// fitFor classifies a model needing `need` bytes on this node (see fitOnNode) with the reserve applied.
func (n *NodeRec) fitFor(need memNeed, vram, ram int64) string {
	uv, ur := n.usableMemory(vram, ram)
	return fitWith(need.on(n.Hello), vram, uv, ur)
}
