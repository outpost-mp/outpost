package main

// Memory of the graphics card that other programs hold. On Windows, llama-server lists it as free with an NVIDIA card (llama.cpp
// issue 35752: Windows tells every program that it can have nearly the whole card). A model placed by that figure spills into
// shared memory and writes many times slower, with no error. nvidia-smi knows what is taken, so the lower figure counts.

import (
	"log"
	"regexp"
	"runtime"
	"strconv"
	"time"
)

// listsOthersAsFree: this system has that trouble (a variable for tests).
var listsOthersAsFree = swappableOf(runtime.GOOS == "windows")

// othersLeast is a difference that is worth acting on. Below it are the desktop's ups and downs between two readings.
const othersLeast = 256 << 20

// nvidiaListRe is the line of an NVIDIA card in the output of --list-devices, with its free MiB.
var nvidiaListRe = regexp.MustCompile(`(?m)^\s*(?:CUDA\d+:|\w+: NVIDIA ).*\(\s*\d+\s*MiB,\s*(\d+)\s*MiB free\)`)

// othersMemory is how much of the memory that list (the output of --list-devices) calls free is taken by other programs, over
// all NVIDIA cards, and how many of those there are. It is 0 when nvidia-smi does not say, or sees another number of cards.
func othersMemory(list string) (over uint64, cards int) {
	if !listsOthersAsFree.get() {
		return 0, 0
	}
	var listed, free uint64
	for _, m := range nvidiaListRe.FindAllStringSubmatch(list, -1) {
		v, _ := strconv.ParseUint(m[1], 10, 32)
		listed += v << 20
		cards++
	}
	if cards == 0 {
		return 0, 0
	}
	smi := nvidiaSMI()
	if len(smi) != cards {
		return 0, cards
	}
	for _, r := range smi {
		if r.TotalB == 0 {
			return 0, cards // "[N/A]"
		}
		free += r.TotalB - min(r.UsedB, r.TotalB)
	}
	if listed <= free {
		return 0, cards
	}
	return listed - free, cards
}

// leaveOthersMemory makes llama.cpp's own fitting leave out what other programs hold: it goes by the same figure as
// --list-devices, so the margin that it keeps free grows by the difference. Only with one NVIDIA card: the margin counts for
// each card, and nothing says which of two is the fuller one.
func (n *Node) leaveOthersMemory(ml *ModelLoad, rt *runtimeRecord) {
	if !listsOthersAsFree.get() || rt == nil || !fitsItself(ml) || !n.hasServerFlag(rt.ServerPath, "--fit-target") {
		return
	}
	var over uint64
	cards := 0
	read := func() (uint64, bool) {
		list := serverText(rt.ServerPath, "--list-devices")
		free, ok := parseFreeVRAM(list)
		over, cards = othersMemory(list)
		return free - min(over, free), ok
	}
	if stop := n.gpuStop.Load(); stop == nil || time.Since(*stop) >= freeSettleRecent {
		read()
	} else { // the memory of a model that has just ended is not another program's
		var total uint64
		for _, r := range nvidiaSMI() {
			total += r.TotalB
		}
		settleFree(read, total, *stop, time.Now, time.Sleep)
	}
	if cards != 1 || over < othersLeast {
		return
	}
	log.Printf("load %s: other programs hold %s of the graphics card that llama.cpp takes for free; leaving that out", ml.Name, humanBytes(int64(over)))
	addFitTarget(ml, over)
}

// fitsItself: llama.cpp chooses how much of this load goes on the card.
func fitsItself(ml *ModelLoad) bool {
	return !ml.pooled() && !hasFitArg(ml.ExtraArgs) && (ml.GPULayers == "" || ml.GPULayers == "auto")
}

func addFitTarget(ml *ModelLoad, over uint64) {
	if !fitsItself(ml) {
		return
	}
	if ml.FitTargetMiB == 0 {
		ml.FitTargetMiB = fitDefaultMiB
	}
	ml.FitTargetMiB += int(over >> 20)
}
