package main

import (
	"bytes"
	"net/http/httptest"
	"testing"
)

func gamingHello() *Hello {
	return &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, RAMBytes: 64 << 30,
		GPUs: []GPUInfo{{Name: "card", Vendor: "amd", VRAMBytes: 16 << 30, Backend: "vulkan"}}}
}

func TestKeepFreeShrinksUsableMemory(t *testing.T) {
	n := &NodeRec{Hello: gamingHello()}
	vram, ram, ok := n.loadableMemory()
	if !ok || vram != 16<<30 {
		t.Fatalf("no reserve: %d %d %v", vram, ram, ok)
	}
	// 12 GB model: fits the card without a reserve (92% of 16 = 14.7), not with 6 GB kept free.
	need := int64(12 << 30)
	if f := n.fitFor(memNeed{Total: need}, vram, ram); f != fitVRAM {
		t.Fatalf("no reserve: %s", f)
	}
	n.KeepFreeVRAMGB = 6
	if f := n.fitFor(memNeed{Total: need}, vram, ram); f != fitSplit {
		t.Errorf("6 GB kept: %s, want split", f)
	}
	n.KeepFreeVRAMGB = 4 // 16-4 = 12 < need 12? equal fits
	if f := n.fitFor(memNeed{Total: need}, vram, ram); f != fitVRAM {
		t.Errorf("4 GB kept: %s, want vram", f)
	}
	// A small reserve never raises the usual limit.
	n.KeepFreeVRAMGB = 0.1
	if uv, _ := n.usableMemory(vram, ram); uv != vram*92/100 {
		t.Errorf("small reserve changed the usual share: %d", uv)
	}
	// A reserve as big as the card: a CPU machine.
	n.KeepFreeVRAMGB = 16
	vram, ram, _ = n.loadableMemory()
	if vram != 0 {
		t.Errorf("full reserve left %d of GPU memory", vram)
	}
	if f := n.fitFor(memNeed{Total: need}, vram, ram); f != fitRAM {
		t.Errorf("full reserve: %s, want ram", f)
	}
	// RAM reserve.
	n.KeepFreeRAMGB = 60
	if f := n.fitFor(memNeed{Total: need}, vram, ram); f != fitNo {
		t.Errorf("RAM reserve: %s, want no", f)
	}
}

func TestKeepFreeCoversWhatOtherProgramsUse(t *testing.T) {
	c := poolTestController(t)
	n := &NodeRec{ID: "a", Hello: gamingHello(), KeepFreeVRAMGB: 4}
	c.nodes["a"] = n
	vram, ram, _ := n.loadableMemory()
	// A game holds 3 GB: the 4 GB reserve already covers it, so it is not taken off a second time.
	setHB(c, map[string]*Heartbeat{})
	c.conns = map[string]*nodeConn{}
	c.liveLocked("a").hb = &Heartbeat{VRAMUsedBytes: []uint64{3 << 30}}
	c.conns["a"] = &nodeConn{}
	uv, _, _, _ := c.usableNow("a", n, nil, vram, ram)
	if uv != 12<<30 {
		t.Errorf("usable with game below the reserve: %d, want %d", uv, int64(12<<30))
	}
	// A game holding 8 GB wins over the reserve.
	c.liveLocked("a").hb = &Heartbeat{VRAMUsedBytes: []uint64{8 << 30}}
	uv, _, _, _ = c.usableNow("a", n, nil, vram, ram)
	if uv >= 8<<30 {
		t.Errorf("usable with a big game: %d", uv)
	}
}

func TestKeepFreeSettingsAPI(t *testing.T) {
	c := poolTestController(t)
	c.settings = defaultSettings()
	c.nodes["a"] = &NodeRec{ID: "a", Hello: gamingHello()}
	post := func(body string) int {
		req := httptest.NewRequest("POST", "/api/nodes/a/settings", bytes.NewBufferString(body))
		req.SetPathValue("id", "a")
		w := httptest.NewRecorder()
		c.handleNodeSettings(w, req)
		return w.Code
	}
	for _, bad := range []string{`{"keep_free_vram_gb":-1}`, `{"keep_free_ram_gb":5000}`} {
		if code := post(bad); code != 400 {
			t.Errorf("%s: %d", bad, code)
		}
	}
	if post(`{"keep_free_vram_gb":4,"keep_free_ram_gb":8}`) != 200 {
		t.Fatal("save")
	}
	c.mu.Lock()
	s := c.nodeSettingsLocked(c.nodes["a"])
	c.mu.Unlock()
	if s.KeepFreeVRAM != 4<<30 || s.KeepFreeRAM != 8<<30 {
		t.Errorf("sent to node: %+v", s)
	}
	if post(`{"keep_free_vram_gb":0}`) != 200 || c.nodes["a"].KeepFreeVRAMGB != 0 || c.nodes["a"].KeepFreeRAMGB != 8 {
		t.Errorf("clearing one leaves the other: %+v", c.nodes["a"])
	}
}

func TestApplyKeepFree(t *testing.T) {
	const gb = int64(1 << 30)
	ml := ModelLoad{Name: "m", FitTargetMiB: 99}
	applyKeepFree(&ml, 0, 16<<30, 1, true)
	if ml.FitTargetMiB != 0 {
		t.Error("a value from the controller is dropped")
	}
	ml = ModelLoad{}
	applyKeepFree(&ml, 4*gb, 16<<30, 1, true)
	if ml.FitTargetMiB != 1024+4096 {
		t.Errorf("fit target %d", ml.FitTargetMiB)
	}
	ml = ModelLoad{}
	applyKeepFree(&ml, 4*gb, 16<<30, 2, true)
	if ml.FitTargetMiB != 1024+2048 {
		t.Errorf("two cards share it: %d", ml.FitTargetMiB)
	}
	ml = ModelLoad{}
	applyKeepFree(&ml, 4*gb, 16<<30, 1, false)
	if ml.FitTargetMiB != 0 {
		t.Error("a build without the flag gets none")
	}
	for name, m := range map[string]ModelLoad{
		"own layers":  {GPULayers: "20"},
		"pooled":      {RPC: []string{"h:1"}},
		"own fitting": {ExtraArgs: []string{"-fitt", "512"}},
	} {
		applyKeepFree(&m, 4*gb, 16<<30, 1, true)
		if m.FitTargetMiB != 0 {
			t.Errorf("%s: touched", name)
		}
	}
	ml = ModelLoad{}
	applyKeepFree(&ml, 16*gb, 16<<30, 1, true)
	if ml.GPULayers != "0" || ml.FitTargetMiB != 0 {
		t.Errorf("a reserve as big as the card runs on the CPU: %+v", ml)
	}
	ml = ModelLoad{GPULayers: "20"}
	applyKeepFree(&ml, 16*gb, 16<<30, 1, true)
	if ml.GPULayers != "20" {
		t.Error("explicit layers kept")
	}
}
