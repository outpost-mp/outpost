package main

import "strings"

// Node side of "keep memory free" (keepfree.go): when a model loads, leave the owner's reserve of GPU
// memory for other programs. llama.cpp's own fitting (--fit-target, a margin per device on top of its
// 1 GiB default) does the spilling to RAM; a reserve as big as the cards means no GPU layers at all.

const fitDefaultMiB = 1024 // llama.cpp's default --fit-target

// hasFitArg is true when the extra arguments already choose llama.cpp's fitting.
func hasFitArg(args []string) bool {
	for _, a := range args {
		if a == "-fit" || a == "--fit" || a == "-fitt" || a == "--fit-target" || a == "-fitc" || a == "--fit-ctx" ||
			strings.HasPrefix(a, "--fit=") || strings.HasPrefix(a, "--fit-target=") {
			return true
		}
	}
	return false
}

// applyKeepFree changes a load so it leaves keep bytes of GPU memory free, spread over the nGPU cards
// of total bytes. hasFlag says whether this llama-server build lists --fit-target. Loads that choose
// their own layers or fitting, and pooled loads, are left alone (the owner asked for exactly that).
func applyKeepFree(ml *ModelLoad, keep int64, total uint64, nGPU int, hasFlag bool) {
	ml.FitTargetMiB = 0 // never taken from the controller
	if keep <= 0 || total == 0 || nGPU <= 0 || ml.pooled() || hasFitArg(ml.ExtraArgs) {
		return
	}
	if ml.GPULayers != "" && ml.GPULayers != "auto" {
		return
	}
	if uint64(keep) >= total {
		ml.GPULayers = "0" // nothing left for a model: run on the CPU
		return
	}
	if hasFlag {
		ml.FitTargetMiB = fitDefaultMiB + int(keep/int64(nGPU)>>20)
	}
}

// applyKeepFreeTo is applyKeepFree for this node's own cards.
func (n *Node) applyKeepFreeTo(ml *ModelLoad, rt *runtimeRecord) {
	keep := n.keepVRAM.Load()
	if keep <= 0 {
		ml.FitTargetMiB = 0
		return
	}
	var total uint64
	cards := 0
	for _, g := range n.hello().GPUs {
		if g.Vendor != "apple" && g.Backend != "" {
			total += g.VRAMBytes
			cards++
		}
	}
	applyKeepFree(ml, keep, total, cards, cards > 0 && n.hasServerFlag(rt.ServerPath, "--fit-target"))
}
