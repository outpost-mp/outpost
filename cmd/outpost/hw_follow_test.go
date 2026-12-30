//go:build linux

package main

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// fakeDRM builds a /sys/class/drm with the given cards and points the detection at it. files are the files of each
// card's device folder; the PCI slot is the folder's name, as in sysfs.
func fakeDRM(t *testing.T, cards []map[string]string) {
	t.Helper()
	noDriver(t)
	fakeCards(t, cards)
}

// fakeCards is fakeDRM for a test that has said what the driver answers, and then changes the cards.
func fakeCards(t *testing.T, cards []map[string]string) {
	t.Helper()
	root := t.TempDir()
	for i, files := range cards {
		dev := filepath.Join(root, "devices", fmt.Sprintf("0000:%02d:00.0", i+1))
		if err := os.MkdirAll(dev, 0o755); err != nil {
			t.Fatal(err)
		}
		for name, v := range files {
			if err := os.WriteFile(filepath.Join(dev, name), []byte(v+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}
		card := filepath.Join(root, "class", fmt.Sprintf("card%d", i))
		if err := os.MkdirAll(card, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(dev, filepath.Join(card, "device")); err != nil {
			t.Fatal(err)
		}
	}
	swap(t, drmCards, filepath.Join(root, "class", "card[0-9]*"))
}

// noDriver hides what the driver of the machine that runs the tests says: its nvidia-smi (which inside a job may only
// print an error), its Vulkan drivers, and what an earlier test or detection learned from them. A test that needs one
// of these sets its own afterwards.
func noDriver(t *testing.T) {
	t.Helper()
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat { return nil })
	swap(t, vulkanICDDirs, []string{t.TempDir()})
	problem := smiLast()
	smiProblem.Store(smiTrouble{})
	totals := map[any]any{}
	smiTotals.Range(func(k, v any) bool { totals[k] = v; return true })
	smiTotals.Clear()
	t.Cleanup(func() {
		smiProblem.Store(problem)
		smiTotals.Clear()
		for k, v := range totals {
			smiTotals.Store(k, v)
		}
	})
}

// A desktop with AMD graphics in its CPU (2 GB set aside for them) and an NVIDIA card, where the node starts before
// nvidia-smi answers: the readings of a heartbeat must still be those of the GPUs the hello lists, in that order.
func TestGPUReadingsFollowTheDetection(t *testing.T) {
	fakeDRM(t, []map[string]string{
		{"vendor": "0x1002", "mem_info_vram_total": "2147483648", "gpu_busy_percent": "77", "mem_info_vram_used": "1000000"},
		{"vendor": "0x10de"},
	})
	answers := false
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat {
		if !answers {
			return nil
		}
		return map[string]nvidiaStat{"0000:02:00.0": {Slot: "0000:02:00.0", TotalB: 8 << 30, UsedB: 3 << 30, UtilPct: 5, TempC: 40}}
	})

	n := &Node{stats: newStatSampler()} // the node starts: the driver is not ready
	answers = true
	hw := detectHardware() // what the hello says from now on
	n.stats.follow(hw.gpuDirs)
	if len(hw.GPUs) != 1 || hw.GPUs[0].Vendor != "nvidia" || hw.GPUs[0].VRAMBytes != 8<<30 {
		t.Fatalf("the hello should list the NVIDIA card alone, got %+v", hw.GPUs)
	}
	hb := n.stats.sample()
	if !slices.Equal(hb.GPUUtilPct, []int{5}) || !slices.Equal(hb.VRAMUsedBytes, []uint64{3 << 30}) {
		t.Fatalf("the heartbeat must carry the NVIDIA card's readings alone (5%%, 3 GB), got load %v and memory %v", hb.GPUUtilPct, hb.VRAMUsedBytes)
	}
}

// Two cards whose sizes are known only later must not swap their readings.
func TestGPUReadingsKeepTheHelloOrder(t *testing.T) {
	fakeDRM(t, []map[string]string{{"vendor": "0x10de"}, {"vendor": "0x10de"}})
	answers := false
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat {
		if !answers {
			return nil
		}
		return map[string]nvidiaStat{
			"0000:01:00.0": {TotalB: 8 << 30, UtilPct: 11},
			"0000:02:00.0": {TotalB: 24 << 30, UtilPct: 22},
		}
	})
	n := &Node{stats: newStatSampler()}
	answers = true
	hw := detectHardware()
	n.stats.follow(hw.gpuDirs)
	if len(hw.GPUs) != 2 || hw.GPUs[0].VRAMBytes != 24<<30 {
		t.Fatalf("the bigger card comes first in the hello, got %+v", hw.GPUs)
	}
	if hb := n.stats.sample(); !slices.Equal(hb.GPUUtilPct, []int{22, 11}) {
		t.Fatalf("readings in the hello's order are [22 11], got %v", hb.GPUUtilPct)
	}
}

func TestCPUBusyPctWhenIdleStepsBack(t *testing.T) {
	if got := cpuBusyPct(100, 500, 525); got != 75 {
		t.Fatalf("25 idle of 100 is 75%% busy, got %v", got)
	}
	if got := cpuBusyPct(100, 500, 498); got < 0 || got > 100 { // the disk-wait count went back by 2
		t.Fatalf("a step back of the idle count gave %v%%", got)
	}
	if got := cpuBusyPct(100, 500, 700); got != 0 {
		t.Fatalf("more idle than time gave %v%%", got)
	}
}

// A hello that is only built to read the hardware (a load does that) is not what the controller has: the
// heartbeats change their GPUs only when a hello is sent.
func TestGPUReadingsFollowOnlySentHellos(t *testing.T) {
	t.Setenv("PATH", t.TempDir()) // no vulkaninfo, which gives the size of the card in the machine the test runs on
	fakeDRM(t, []map[string]string{
		{"vendor": "0x1002", "mem_info_vram_total": "2147483648", "gpu_busy_percent": "77"},
		{"vendor": "0x10de"},
	})
	answers := false
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat {
		if !answers {
			return nil
		}
		return map[string]nvidiaStat{"0000:02:00.0": {TotalB: 8 << 30, UtilPct: 5}}
	})
	n := testNode(t)
	n.stats = newStatSampler()
	n.stats.follow(detectHardware().gpuDirs) // the hello the controller has: both, the driver was not ready
	answers = true
	if h := n.hello(); len(h.GPUs) != 1 || len(h.gpuDirs) != 1 {
		t.Fatalf("a hello built now lists the NVIDIA card alone, got %+v", h.GPUs)
	}
	if hb := n.stats.sample(); !slices.Equal(hb.GPUUtilPct, []int{77, 5}) {
		t.Fatalf("no hello was sent, so the readings stay those of the two GPUs the controller knows, got %v", hb.GPUUtilPct)
	}
	n.conn = nil
	n.resendHello() // not connected: nothing is sent, nothing changes
	if hb := n.stats.sample(); len(hb.GPUUtilPct) != 2 {
		t.Fatalf("a hello that could not be sent changed the readings: %v", hb.GPUUtilPct)
	}
}
