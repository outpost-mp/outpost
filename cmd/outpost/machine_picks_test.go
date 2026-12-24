package main

import (
	"encoding/json"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// These tests hold what Outpost suggests and estimates against real models. testdata/model_shapes.json is what
// the headers of the catalog's files say (read from Hugging Face on 2026-12-24), testdata/model_memory.json what
// llama.cpp b13636 itself allocates for the same files, in MiB, for the weights and for the context cache at
// each context size. When the catalog changes, a pick below may change with it: check that the new one is
// sensible and update the table. A catalog model missing from model_shapes.json has to be added there.

// pickMachine is a made-up but realistic machine and the model Pick best should put first on it.
type pickMachine struct {
	name string
	h    *Hello
	want string
	fit  string
}

func pickMachines() []pickMachine {
	mk := func(os, arch string, ram uint64, bw float64, vendor string, vram ...uint64) *Hello {
		h := &Hello{OS: os, Arch: arch, RAMBytes: ram * tgb * 97 / 100, MemBWGBs: bw, ModelsFreeBytes: 2000 * tgb, VulkanAvailable: vendor != ""}
		for _, v := range vram {
			h.GPUs = append(h.GPUs, GPUInfo{Vendor: vendor, VRAMBytes: v * tgb})
		}
		return h
	}
	check := func(h *Hello, gpu, cpu float64) *Hello {
		h.GPUCheck = &GPUCheck{GPUTPS: gpu, CPUTPS: cpu, Slower: gpu < cpu}
		return h
	}
	igpu := func(h *Hello, gpu, cpu float64) *Hello {
		h.IntegratedGPUs = []GPUInfo{{Vendor: "intel", Integrated: true}}
		return check(h, gpu, cpu)
	}
	return []pickMachine{
		{"2 GB board", mk("linux", "arm64", 2, 4, ""), "qwen2.5-coder-0.5b-q4km", fitRAM},
		{"Raspberry Pi 4 4 GB", mk("linux", "arm64", 4, 4, ""), "qwen2.5-coder-0.5b-q4km", fitRAM},
		{"Raspberry Pi 5 8 GB", mk("linux", "arm64", 8, 13, ""), "qwen3.5-2b-q4km", fitRAM},
		{"Raspberry Pi 5 16 GB", mk("linux", "arm64", 16, 13, ""), "qwen3.5-2b-q4km", fitRAM},
		{"Jetson-class 8 GB, CPU build", mk("linux", "arm64", 8, 35, ""), "qwen3.5-4b-q4km", fitRAM},
		{"old dual-core 4 GB", mk("linux", "amd64", 4, 10, ""), "qwen3.5-2b-q4km", fitRAM},
		{"old desktop DDR3 8 GB", mk("windows", "amd64", 8, 18, ""), "qwen3.5-2b-q4km", fitRAM},
		{"old desktop DDR3 16 GB", mk("linux", "amd64", 16, 20, ""), "qwen3.5-4b-q4km", fitRAM},
		{"mini PC N100 16 GB", mk("linux", "amd64", 16, 22, ""), "qwen3.5-4b-q4km", fitRAM},
		{"laptop DDR4 16 GB, iGPU 1.5x", igpu(mk("windows", "amd64", 16, 35, ""), 15, 10), "qwen3.5-4b-q4km", fitRAM},
		{"laptop LPDDR5 32 GB, iGPU 2x", igpu(mk("windows", "amd64", 32, 70, ""), 20, 10), "qwen3.6-35b-a3b-q4km", fitRAM},
		{"desktop DDR5 32 GB", mk("linux", "amd64", 32, 60, ""), "qwen3.6-35b-a3b-q4km", fitRAM},
		{"desktop DDR5 64 GB", mk("linux", "amd64", 64, 60, ""), "qwen3-coder-next-q4km", fitRAM},
		{"Mac 8 GB", mk("darwin", "arm64", 8, 60, ""), "qwen3.5-4b-q4km", fitRAM},
		{"Mac 16 GB", mk("darwin", "arm64", 16, 60, ""), "qwen3.5-9b-q4km", fitRAM},
		{"Mac 24 GB", mk("darwin", "arm64", 24, 100, ""), "qwen4-35b-a3b-iq2m", fitRAM},
		{"Mac Pro chip 48 GB", mk("darwin", "arm64", 48, 220, ""), "nemotron-cascade-3-30b-a3b-q4km", fitRAM},
		{"Mac Max chip 128 GB", mk("darwin", "arm64", 128, 400, ""), "qwen3.5-122b-a10b-q4km", fitRAM},
		{"Mac Ultra chip 256 GB", mk("darwin", "arm64", 256, 600, ""), "glm-5.3-flash-iq4xs", fitRAM},
		{"Intel Mac 16 GB", mk("darwin", "amd64", 16, 30, ""), "qwen3.5-4b-q4km", fitRAM},
		{"GTX 1050 2 GB, 8 GB", mk("linux", "amd64", 8, 20, "nvidia", 2), "qwen3.5-4b-q4km", fitSplit},
		{"GTX 1650 4 GB, 16 GB", mk("windows", "amd64", 16, 30, "nvidia", 4), "gpt-oss-20b-mxfp4", fitSplit},
		{"RTX 2060 6 GB, 16 GB", mk("windows", "amd64", 16, 35, "nvidia", 6), "qwen4-35b-a3b-iq2m", fitSplit},
		{"RTX 2080 8 GB, 16 GB", mk("windows", "amd64", 16, 35, "nvidia", 8), "qwen4-35b-a3b-iq2m", fitSplit},
		{"RTX 2080 8 GB, 64 GB", mk("linux", "amd64", 64, 40, "nvidia", 8), "qwen3-coder-next-q4km", fitSplit},
		{"RTX 3060 12 GB, 32 GB", mk("windows", "amd64", 32, 40, "nvidia", 12), "nemotron-cascade-3-30b-a3b-q4km", fitSplit},
		{"RX 9070 16 GB, 32 GB", mk("windows", "amd64", 32, 60, "amd", 16), "nemotron-cascade-3-30b-a3b-q4km", fitSplit},
		{"RX 9070 16 GB, 64 GB", mk("windows", "amd64", 64, 60, "amd", 16), "gpt-oss-120b-mxfp4", fitSplit},
		{"RTX 3090 24 GB, 16 GB", mk("linux", "amd64", 16, 40, "nvidia", 24), "qwen3.6-35b-a3b-q4km", fitVRAM},
		{"RTX 3090 24 GB, 32 GB", mk("linux", "amd64", 32, 40, "nvidia", 24), "qwen3.6-35b-a3b-q4km", fitVRAM},
		{"RTX 4090 24 GB, 64 GB", mk("windows", "amd64", 64, 65, "nvidia", 24), "gpt-oss-120b-mxfp4", fitSplit},
		{"RTX 5090 32 GB, 64 GB", mk("windows", "amd64", 64, 75, "nvidia", 32), "qwen3.5-122b-a10b-q4km", fitSplit},
		{"RTX 5090 32 GB, 128 GB", mk("linux", "amd64", 128, 60, "nvidia", 32), "qwen3.5-122b-a10b-q4km", fitSplit},
		{"2 x 12 GB, 64 GB", mk("linux", "amd64", 64, 45, "nvidia", 12, 12), "gpt-oss-120b-mxfp4", fitSplit},
		{"2 x 24 GB, 64 GB", mk("linux", "amd64", 64, 45, "nvidia", 24, 24), "qwen3.5-122b-a10b-q4km", fitSplit},
		{"4 x 24 GB, 128 GB", mk("linux", "amd64", 128, 100, "nvidia", 24, 24, 24, 24), "glm-5.3-flash-iq4xs", fitSplit},
		{"8 x 24 GB, 512 GB", mk("linux", "amd64", 512, 200, "nvidia", 24, 24, 24, 24, 24, 24, 24, 24), "glm-5.3-flash-iq4xs", fitVRAM},
		{"24 + 8 GB, 64 GB", mk("linux", "amd64", 64, 45, "nvidia", 24, 8), "qwen3.5-122b-a10b-q4km", fitSplit},
		{"weak card slower than CPU, 32 GB", check(mk("linux", "amd64", 32, 40, "amd", 6), 4, 22), "qwen3.6-35b-a3b-q4km", fitRAM},
		{"card without a driver, 32 GB", func() *Hello { h := mk("linux", "amd64", 32, 40, "amd", 16); h.VulkanAvailable = false; return h }(), "qwen3.6-35b-a3b-q4km", fitRAM},
		{"old server DDR3 128 GB", mk("linux", "amd64", 128, 40, ""), "qwen3-coder-next-q4km", fitRAM},
		{"server DDR4 256 GB", mk("linux", "amd64", 256, 120, ""), "qwen3.5-122b-a10b-q4km", fitRAM},
		{"server DDR5 768 GB", mk("linux", "amd64", 768, 350, ""), "glm-5.3-flash-iq4xs", fitRAM},
		{"small VM 30 GB", mk("linux", "amd64", 30, 25, ""), "qwen3-coder-30b-a3b-q4km", fitRAM},
	}
}

func realShapes(t *testing.T) map[string]*ModelShape {
	t.Helper()
	shapes := map[string]*ModelShape{}
	readTestJSON(t, "model_shapes.json", &shapes)
	return shapes
}

func readTestJSON(t *testing.T, name string, v any) {
	t.Helper()
	b, err := os.ReadFile("testdata/" + name)
	if err == nil {
		err = json.Unmarshal(b, v)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// useShippedCatalog undoes what TestMain changes in the catalog: which models are suggested is the point here.
func useShippedCatalog(t *testing.T) {
	t.Helper()
	cat := slices.Clone(modelCatalog)
	for i := range cat {
		cat[i].Hidden = catalogHidden[cat[i].ID]
		cat[i].Coding = cat[i].Coding || cat[i].ID == "qwen2.5-coder-0.5b-q4km"
	}
	old := activeCatalog.Load()
	activeCatalog.Store(&cat)
	t.Cleanup(func() { activeCatalog.Store(old) })
}

func picksOn(h *Hello, shapes map[string]*ModelShape) []LoadOption {
	c := loadOptsCtl(map[string]*Hello{"n": h})
	c.lastHB, c.catShapes = map[string]*Heartbeat{}, shapes
	opts, _ := c.loadOptionsFor("n", 3)
	var out []LoadOption
	for _, o := range opts {
		if o.Rank > 0 {
			out = append(out, o)
		}
	}
	return out
}

func TestPicksOnManyMachines(t *testing.T) {
	useShippedCatalog(t)
	shapes := realShapes(t)
	for _, e := range modelCatalog {
		if e.Coding && shapes[e.ID] == nil {
			t.Errorf("%s is not in model_shapes.json", e.ID)
		}
	}
	for _, m := range pickMachines() {
		picks := picksOn(m.h, shapes)
		if len(picks) == 0 {
			t.Errorf("%s: no pick, want %s", m.name, m.want)
			continue
		}
		if p := picks[0]; p.Name != m.want || p.Fit != m.fit {
			t.Errorf("%s: picked %s (%s, %.1f tok/s), want %s (%s)", m.name, p.Name, p.Fit, p.EstTPS, m.want, m.fit)
		}
		vram, ram, _ := loadableMemory(m.h)
		for _, p := range picks {
			if gpu := p.Need - p.ramOnly; p.Fit == fitVRAM && gpu > vram || p.Need > vram+ram*3/4 {
				t.Errorf("%s: %s needs %d bytes and is suggested on %d of VRAM and %d of RAM", m.name, p.Name, p.Need, vram, ram)
			}
			if p.Fit != fitVRAM && p.EstTPS < minRecommendTPS {
				t.Errorf("%s: %s is suggested at %.1f tok/s", m.name, p.Name, p.EstTPS)
			}
		}
	}
}

// More memory of the same speed never makes the pick worse.
func TestPicksGrowWithMemory(t *testing.T) {
	useShippedCatalog(t)
	shapes := realShapes(t)
	grow := func(what string, sizes []uint64, machine func(gb uint64) *Hello) {
		last, lastName := 0.0, "nothing"
		for _, gb := range sizes {
			picks := picksOn(machine(gb), shapes)
			if len(picks) == 0 {
				t.Errorf("%s, %d GB: no pick", what, gb)
				continue
			}
			w := picks[0].worth()
			if w < last {
				t.Errorf("%s: %s at %d GB, but %s with less", what, picks[0].Name, gb, lastName)
			}
			last, lastName = w, picks[0].Name
		}
	}
	grow("RAM of a CPU machine", []uint64{2, 4, 8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 512}, func(gb uint64) *Hello {
		return &Hello{OS: "linux", Arch: "amd64", RAMBytes: gb * tgb, MemBWGBs: 60, ModelsFreeBytes: 2000 * tgb}
	})
	grow("RAM of a Mac", []uint64{8, 16, 24, 32, 48, 64, 96, 128, 192, 256, 512}, func(gb uint64) *Hello {
		return &Hello{OS: "darwin", Arch: "arm64", RAMBytes: gb * tgb, MemBWGBs: 200, ModelsFreeBytes: 2000 * tgb}
	})
	grow("GPU memory", []uint64{4, 6, 8, 12, 16, 20, 24, 32, 48, 80, 96}, func(gb uint64) *Hello {
		return &Hello{OS: "linux", Arch: "amd64", RAMBytes: 32 * tgb, MemBWGBs: 40, ModelsFreeBytes: 2000 * tgb, VulkanAvailable: true,
			GPUs: []GPUInfo{{Vendor: "nvidia", VRAMBytes: gb * tgb}}}
	})
}

func TestMemoryEstimatesMatchLlamaCpp(t *testing.T) {
	shapes := realShapes(t)
	var real map[string]struct {
		Weights int64
		Cache   map[string]int64
	}
	readTestJSON(t, "model_memory.json", &real)
	for name, r := range real {
		s := shapes[name]
		if s == nil {
			t.Errorf("%s is not in model_shapes.json", name)
			continue
		}
		// llama.cpp leaves out the extra layer that some files carry for guessing ahead, up to 5% of the file.
		if got := s.WeightBytes >> 20; got < r.Weights-2 || got > r.Weights*106/100 {
			t.Errorf("%s: weights %d MiB, llama.cpp says %d", name, got, r.Weights)
		}
		// These two compress their cache in a way the header does not spell out: the estimate is high.
		latent := strings.HasPrefix(name, "glm-5.3") || strings.HasPrefix(name, "deepseek")
		for ctx, want := range r.Cache {
			n, _ := strconv.Atoi(ctx)
			// What is missing is the small state of layers that keep no cache, the same at every context size.
			if got := s.KVBytes(n) >> 20; got < want-170 || got > want+2 && !latent {
				t.Errorf("%s at %s tokens: cache %d MiB, llama.cpp says %d", name, ctx, got, want)
			}
		}
	}
}

// Whole llama-server processes (b13636, on a CPU, one call answered) against the estimate, in MiB.
func TestMemoryEstimatesMatchRealServers(t *testing.T) {
	shapes := realShapes(t)
	for _, r := range []struct {
		name string
		ctx  int
		rss  int64
	}{
		{"qwen2.5-coder-0.5b-q4km", 4096, 670}, {"qwen3.5-0.8b-q4km", 4096, 818}, {"qwen3.5-2b-q4km", 8192, 2280},
		{"qwen2.5-coder-3b-q4km", 8192, 2595}, {"gemma-4-e2b-q4km", 8192, 3348}, {"qwen3.5-4b-q4km", 8192, 4006},
	} {
		// Those with a vision projector loaded count it; the header is only of the model itself.
		size := catalogEntry(r.name).Bytes
		if r.name == "qwen3.5-0.8b-q4km" || r.name == "gemma-4-e2b-q4km" {
			size = shapes[r.name].WeightBytes
		}
		if need := needOf(r.name, size, r.ctx, shapes[r.name]).Total >> 20; need < r.rss || need > r.rss*13/10 {
			t.Errorf("%s: estimated %d MiB, the server took %d", r.name, need, r.rss)
		}
	}
}

// Real answers timed on a 4-core virtual machine whose read test gives 27.3 GB/s (llama.cpp from the
// llama-cpp-python 0.3.38 source, 40 tokens). The estimate must stay on the careful side, but not by half.
func TestSpeedEstimatesMatchRealRuns(t *testing.T) {
	shapes := realShapes(t)
	h := &Hello{OS: "linux", Arch: "amd64", MemBWGBs: 27.3}
	for name, tps := range map[string]float64{
		"qwen3.5-2b-q4km": 16.4, "qwen3.5-4b-q4km": 7.8, "qwen3.5-9b-q4km": 4.5,
		"gemma-4-e2b-q4km": 15.3, "gemma-4-e4b-q4km": 7.9, "gpt-oss-20b-mxfp4": 11.0,
	} {
		if got := estimateCPUTokPerSec(h, costOf(catalogEntry(name).Bytes, shapes[name])); got > tps || got < tps*0.55 {
			t.Errorf("%s: estimated %.1f tok/s, measured %.1f", name, got, tps)
		}
	}
}
