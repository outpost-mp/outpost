//go:build linux

package main

import (
	"encoding/json"
	"testing"
	"time"
)

const llvmpipeInfo = `GPU0:
VkPhysicalDeviceProperties:
	vendorID          = 0x10005
	deviceType        = PHYSICAL_DEVICE_TYPE_CPU
	deviceName        = llvmpipe (LLVM 17.0.6, 256 bits)
VkPhysicalDeviceMemoryProperties:
memoryHeaps: count = 1
	memoryHeaps[0]:
		size   = 70368744177 (0x1000000000) (65.54 GiB)
		flags: count = 1
			MEMORY_HEAP_DEVICE_LOCAL_BIT
`

const nvidiaInfo = `GPU0:
	vendorID          = 0x10de
	deviceType        = PHYSICAL_DEVICE_TYPE_DISCRETE_GPU
	memoryHeaps[0]:
		size   = 8589934592 (0x200000000) (8.00 GiB)
		flags: count = 1
			MEMORY_HEAP_DEVICE_LOCAL_BIT
`

// A node showed its 8 GB card with 65 GB of video memory: the software renderer's, which is the RAM.
func TestSoftwareRendererIsNoGraphicsCard(t *testing.T) {
	for out, want := range map[string]uint64{llvmpipeInfo: 0, nvidiaInfo: 8589934592, nvidiaInfo + llvmpipeInfo: 8589934592, llvmpipeInfo + nvidiaInfo: 8589934592} {
		if got := parseVulkanHeap(out); got != want {
			t.Errorf("heap = %d, want %d for:\n%s", got, want, out)
		}
	}
	for out, want := range map[string]bool{llvmpipeInfo: true, nvidiaInfo: false, llvmpipeInfo + nvidiaInfo: false, "": false} {
		if vulkanMissesNvidia(out) != want {
			t.Errorf("misses the NVIDIA card = %v, want %v for:\n%s", !want, want, out)
		}
	}
}

// brokenDriver is a machine with one NVIDIA card whose nvidia-smi says what a driver updated under it makes it say,
// until fix is called.
func brokenDriver(t *testing.T) (fix func()) {
	t.Helper()
	fakeDRM(t, []map[string]string{{"vendor": "0x10de"}})
	tool, _, dir := scriptTool(t, 5*time.Second, time.Hour,
		`[ -e "$d/well" ] && { `+oneCard+`; exit 0; }; echo "Failed to initialize NVML: Driver/library version mismatch"; exit 18`)
	swap(t, nvidiaSMIRun, func() map[string]nvidiaStat { return querySMI(tool) })
	smiProblem.Store("")
	smiTotals.Delete("0000:01:00.0")
	t.Cleanup(func() { smiProblem.Store(""); smiTotals.Delete("0000:01:00.0") })
	was := gpuLookWaits
	gpuLookWaits = []time.Duration{5 * time.Millisecond, 10 * time.Millisecond}
	t.Cleanup(func() { gpuLookWaits = was })
	return func() { writeBytes(t, dir+"/well", 1) }
}

func TestUpdatedDriverIsSaidAndTheCardNotCounted(t *testing.T) {
	fix := brokenDriver(t)
	hw := detectHardware()
	if len(hw.GPUs) != 0 || len(hw.Integrated) != 0 || len(hw.Unusable) != 1 || hw.GPUTrouble != troubleUpdated {
		t.Fatalf("GPUs %v, integrated %v, unusable %v, %q", hw.GPUs, hw.Integrated, hw.Unusable, hw.GPUTrouble)
	}
	s, sent, _ := loadedStartNode(t)
	n := s.Node
	n.gpus.start(n)
	h := n.hello()
	if h.GPUTrouble != troubleUpdated || len(h.GPUs) != 0 || len(h.MissingGPUs) != 1 {
		t.Fatalf("hello: %q, GPUs %v, missing %v", h.GPUTrouble, h.GPUs, h.MissingGPUs)
	}
	s.llama.load(ModelLoad{Name: "m", Ctx: 2048})
	if hb := n.buildHeartbeat(); !hb.RunsWithoutGPU || hb.LoadedWithoutGPU {
		t.Errorf("runs without the card %v, to be loaded again %v", hb.RunsWithoutGPU, hb.LoadedWithoutGPU)
	}
	time.Sleep(100 * time.Millisecond) // longer than all waits: the node goes on looking
	if n.gpus.idle() {
		t.Fatal("the node stopped looking")
	}
	fix()
	waitUntil(t, "the card to work again", func() bool { return n.gpus.idle() && n.gpus.have() })
	told := false
	for _, e := range sent() {
		var h Hello
		if e.Type == "node.hello_update" && json.Unmarshal(e.Body, &h) == nil && len(h.GPUs) == 1 && h.GPUTrouble == "" {
			told = true
		}
	}
	if !told {
		t.Error("the controller was not told that the card works")
	}
	if hb := n.buildHeartbeat(); !hb.LoadedWithoutGPU || hb.RunsWithoutGPU {
		t.Errorf("once it works: to be loaded again %v, runs without the card %v", hb.LoadedWithoutGPU, hb.RunsWithoutGPU)
	}
}

func TestNvidiaSMIWords(t *testing.T) {
	for out, want := range map[string]string{
		"Failed to initialize NVML: Driver/library version mismatch\nNVML library version: 580.1": troubleUpdated,
		"NVIDIA-SMI has failed because it couldn't communicate with the NVIDIA driver. Make sure": troubleNoTalk,
		"No devices were found": troubleNoCard,
		"Unable to determine the device handle for GPU0000:01:00.0: Unknown Error": troubleLost,
		"Failed to initialize NVML: Unknown Error":                                 troubleBroken,
		`Field "power.draw" is not a valid field to query.`:                        "",
		"": "",
	} {
		if got := smiProblemIn(out, false); got != want {
			t.Errorf("%q: %q, want %q", out, got, want)
		}
	}
}

func TestNodeThatLostItsCardGetsWorkLast(t *testing.T) {
	lost := nodeScore{ID: "a", Tier: tierLarge, NoGPU: true}
	sound := nodeScore{ID: "b", Tier: tierMedium}
	tiny := nodeScore{ID: "c", Tier: tierSmall, Tiny: true}
	for _, c := range []struct {
		in   []nodeScore
		want string
	}{
		{[]nodeScore{lost, sound}, "b"},
		{[]nodeScore{lost, tiny}, "a"}, // a tiny model is worse than a slow one
		{[]nodeScore{lost}, "a"},
	} {
		if got := withoutTiny(c.in); len(got) != 1 || got[0].ID != c.want {
			t.Errorf("%v: %v, want %s", c.in, got, c.want)
		}
	}
}
