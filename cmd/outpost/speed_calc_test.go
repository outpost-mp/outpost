package main

import (
	"strings"
	"testing"
)

// The example that started this: a 36 GB machine with 461 GB/s, a dense 27B (17.7 GB) and a 35B-A3B
// (23 GB, about 9% active). The mixture of experts must come out faster, and the dense one near the
// measured ~22 tok/s.
func TestCalcSpeedMoEBeatsDense(t *testing.T) {
	dense := calcSpeed(speedInput{FileBytes: 17_700_000_000, BandwidthGB: 461, MemoryBytes: 36e9})
	moe := calcSpeed(speedInput{FileBytes: 23_000_000_000, ActiveBytes: 2_070_000_000, Sparse: true, BandwidthGB: 461, MemoryBytes: 36e9})
	if !dense.OK || !moe.OK {
		t.Fatal("no result")
	}
	if dense.Low > 22 || dense.High < 22 {
		t.Errorf("dense range %.1f-%.1f should hold the measured 22", dense.Low, dense.High)
	}
	if moe.Low < dense.High*2 {
		t.Errorf("moe %.1f-%.1f should be well above dense %.1f-%.1f", moe.Low, moe.High, dense.Low, dense.High)
	}
	if !strings.HasPrefix(dense.Fit, "Fits") {
		t.Errorf("fit = %q", dense.Fit)
	}
	big := calcSpeed(speedInput{FileBytes: 48_500_000_000, BandwidthGB: 461, MemoryBytes: 36e9})
	if !strings.HasPrefix(big.Fit, "Does not fit") {
		t.Errorf("48.5 GB in 36 GB: %q", big.Fit)
	}
}

func TestCalcSpeedMeasuredScales(t *testing.T) {
	// 20 tok/s measured on a 10 GB dense model: a 20 GB dense one is half as fast.
	r := calcSpeed(speedInput{FileBytes: 20e9, BenchTPS: 20, BenchActive: 10e9, BenchModel: "x"})
	mid := (r.Low + r.High) / 2
	if mid < 9.9 || mid > 10.1 {
		t.Errorf("mid = %.2f, want 10", mid)
	}
	if !strings.Contains(r.Basis, "measured") {
		t.Errorf("basis = %q", r.Basis)
	}
}

func TestCalcSpeedNeedsBandwidth(t *testing.T) {
	r := calcSpeed(speedInput{FileBytes: 10e9})
	if r.OK || !strings.Contains(r.text("m", speedInput{}), "bandwidth") {
		t.Errorf("should ask for bandwidth: %+v", r)
	}
}

func TestActiveFromName(t *testing.T) {
	if f, ok := activeFromName("Qwen3.6 35B-A3B (Q4_K_M)"); !ok || f < 0.08 || f > 0.09 {
		t.Errorf("got %v %v", f, ok)
	}
	if _, ok := activeFromName("Qwen3.6 27B"); ok {
		t.Error("dense name matched")
	}
}

func TestEstimateSpeedToolCustom(t *testing.T) {
	c := &Controller{models: map[string]*ModelRec{}, catShapes: map[string]*ModelShape{}}
	out, ok := c.estimateSpeedTool(map[string]any{"model": "35B-A3B", "size_gb": 23.0, "active_params_b": 3.0, "total_params_b": 35.0, "bandwidth_gbs": 461.0, "memory_gb": 36.0})
	if !ok || !strings.Contains(out, "mixture-of-experts") || !strings.Contains(out, "461 GB/s") {
		t.Errorf("out = %s", out)
	}
	if out, ok := c.estimateSpeedTool(map[string]any{"size_gb": 10.0}); ok || !strings.Contains(out, "bandwidth") {
		t.Errorf("no bandwidth: %s", out)
	}
}

func TestEstimateSpeedToolCatalog(t *testing.T) {
	c := &Controller{models: map[string]*ModelRec{}, catShapes: map[string]*ModelShape{}}
	out, ok := c.estimateSpeedTool(map[string]any{"model": "Qwen3.6 35B-A3B", "bandwidth_gbs": 461.0, "memory_gb": 36.0})
	if !ok || !strings.Contains(out, "mixture-of-experts") {
		t.Fatalf("out = %s", out)
	}
	t.Log(out)
}

// The chat's speed tool counts a node's usable memory like the Models page and the loader do.
func TestEstimateSpeedFitAgreesWithTheModelsPage(t *testing.T) {
	h := &Hello{OS: "linux", Arch: "amd64", RAMBytes: 64 * tgb, ModelsFreeBytes: 500 * tgb, VulkanAvailable: true, GPUs: []GPUInfo{{Name: "GPU", VRAMBytes: 24 * tgb}}}
	for _, reserve := range []float64{0, 12} {
		c := switchCtl(h, "")
		c.nodes["n"].KeepFreeVRAMGB = reserve
		c.models["m18"] = &ModelRec{Name: "m18", Label: "m18", Status: "ready", BytesTotal: 18_600_000_000, Ctx: 8192}
		c.mu.Lock()
		opts, _ := c.loadOptionsFor("n", 3)
		c.mu.Unlock()
		page := false
		for _, o := range opts {
			page = page || o.Name == "m18" && o.Fit == fitVRAM
		}
		out, _ := c.estimateSpeedTool(map[string]any{"model": "m18", "node": "n", "bandwidth_gbs": 900.0})
		if page != (reserve == 0) || page != strings.Contains(out, "Fits: ") {
			t.Errorf("%.0f GB kept free: fits in GPU memory on the page: %v; in chat: %s", reserve, page, out)
		}
	}
}
