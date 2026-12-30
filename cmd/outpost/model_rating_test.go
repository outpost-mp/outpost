package main

import "testing"

func TestSpeedRating(t *testing.T) {
	for tps, want := range map[float64]int{30: 5, 20: 5, 12: 4, 8: 4, 5: 3, 4: 3, 2: 2, 1: 1, 0.2: 1} {
		if got := speedRating(tps); got != want {
			t.Errorf("speedRating(%v) = %d, want %d", tps, got, want)
		}
	}
}

func TestRateFits(t *testing.T) {
	const gb = 1 << 30
	c := &Controller{nodes: map[string]*NodeRec{
		"gpu":    {Hello: &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, RAMBytes: 32 * gb, GPUs: []GPUInfo{{Vendor: "nvidia", VRAMBytes: 24 * gb}}}},
		"cpu":    {Hello: &Hello{OS: "linux", Arch: "amd64", RAMBytes: 64 * gb}},
		"tested": {Hello: &Hello{OS: "linux", Arch: "amd64", RAMBytes: 64 * gb}, Bench: &NodeBench{Model: "m", GenTPS: 25}},
	}}
	fits := c.rateFitsLocked([]NodeFit{{NodeID: "gpu", Fit: fitVRAM}, {NodeID: "cpu", Fit: fitRAM}, {NodeID: "cpu", Fit: fitNo}, {NodeID: "tested", Fit: fitRAM}}, "m", 8*gb, 8192, nil)
	if fits[0].Rating != 5 {
		t.Errorf("in graphics memory: %+v", fits[0])
	}
	if fits[1].Rating < 1 || fits[1].Rating > 4 || fits[1].TPS <= 0 {
		t.Errorf("on the processor: %+v", fits[1])
	}
	if fits[2].Rating != 0 {
		t.Errorf("does not fit: %+v", fits[2])
	}
	if fits[3].Rating != 5 || fits[3].TPS != 25 {
		t.Errorf("measured speed: %+v", fits[3])
	}
}
