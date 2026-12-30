package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// On Windows llama-server lists memory that other programs hold as free (llama.cpp issue 35752); nvidia-smi does not.
func TestFreeMemoryIsTheLowerOfTwoReadings(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in llama-server is a shell script")
	}
	const mib = 1 << 20
	dir := t.TempDir()
	server := filepath.Join(dir, "llama-server")
	row := func(slot string, total, used uint64) nvidiaStat {
		return nvidiaStat{Slot: slot, TotalB: total * mib, UsedB: used * mib}
	}
	const one = "  CUDA0: NVIDIA GeForce RTX 5090 (32606 MiB, 30994 MiB free)\n"
	for _, tc := range []struct {
		name    string
		windows bool
		listed  string
		smi     []nvidiaStat
		free    uint64
		target  int // --fit-target; 0: llama.cpp's own
	}{
		{"another program holds memory", true, one, []nvidiaStat{row("a", 32607, 5314)}, 27293, 1024 + 30994 - 27293},
		{"the desktop alone", true, one, []nvidiaStat{row("a", 32607, 927)}, 30994, 0},
		{"a little less", true, one, []nvidiaStat{row("a", 32607, 1700)}, 30907, 0},
		{"Linux counts right", false, one, []nvidiaStat{row("a", 32607, 5314)}, 30994, 0},
		{"no nvidia-smi", true, one, nil, 30994, 0},
		{"no memory in its answer", true, one, []nvidiaStat{{Slot: "a"}}, 30994, 0},
		{"more used than there is", true, one, []nvidiaStat{row("a", 100, 200)}, 0, 1024 + 30994},
		{"another maker's card", true, "  Vulkan0: AMD Radeon RX 7900 (24560 MiB, 24000 MiB free)\n", []nvidiaStat{row("a", 32607, 30000)}, 24000, 0},
		{"graphics in the CPU beside it", true, "  Vulkan0: NVIDIA GeForce RTX 5090 (32606 MiB, 30994 MiB free)\n  Vulkan1: AMD Radeon Graphics (2048 MiB, 2000 MiB free)\n", []nvidiaStat{row("a", 32607, 5314)}, 27293 + 2000, 1024 + 30994 - 27293},
		{"two cards", true, one + strings.Replace(one, "CUDA0", "CUDA1", 1), []nvidiaStat{row("a", 32607, 5314), row("b", 32607, 927)}, 27293 + 31680, 0},
		{"a card that is hidden from llama.cpp", true, one, []nvidiaStat{row("a", 32607, 5314), row("b", 32607, 927)}, 30994, 0},
	} {
		if err := os.WriteFile(server, []byte("#!/bin/sh\ncat <<X\nAvailable devices:\n"+tc.listed+"X\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		smi := map[string]nvidiaStat{}
		for _, r := range tc.smi {
			smi[r.Slot] = r
		}
		swap(t, nvidiaSMIRun, func() map[string]nvidiaStat { return smi })
		swap(t, listsOthersAsFree, tc.windows)
		n := &Node{dataDir: dir, moeHelp: map[string]bool{server + "\x00--fit-target": true}}
		rt := &runtimeRecord{ServerPath: server}
		if free, ok := n.freeVRAM(rt); !ok || free != tc.free*mib {
			t.Errorf("%s: %d MiB free (%v), want %d", tc.name, free/mib, ok, tc.free)
		}
		ml := ModelLoad{Name: "m"}
		n.leaveOthersMemory(&ml, rt)
		if ml.FitTargetMiB != tc.target {
			t.Errorf("%s: fit target %d, want %d", tc.name, ml.FitTargetMiB, tc.target)
		}
	}
}

// What the owner decided about the layers stays, and the reserve the node keeps free is added to.
func TestOthersMemoryAndTheOwnersSettings(t *testing.T) {
	const over = 4096 << 20
	for name, tc := range map[string]struct {
		ml   ModelLoad
		want int
	}{
		"nothing chosen":     {ModelLoad{}, 1024 + 4096},
		"auto":               {ModelLoad{GPULayers: "auto"}, 1024 + 4096},
		"a reserve":          {ModelLoad{FitTargetMiB: 3000}, 3000 + 4096},
		"a number of layers": {ModelLoad{GPULayers: "20"}, 0},
		"on the CPU":         {ModelLoad{GPULayers: "0"}, 0},
		"own fitting":        {ModelLoad{ExtraArgs: []string{"--fit-target", "512"}}, 0},
		"a pool":             {ModelLoad{RPCPeers: []RPCPeer{{}}}, 0},
	} {
		addFitTarget(&tc.ml, over)
		if tc.ml.FitTargetMiB != tc.want {
			t.Errorf("%s: %d, want %d", name, tc.ml.FitTargetMiB, tc.want)
		}
	}
}
