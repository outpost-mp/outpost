package main

import (
	"strings"
	"testing"

	"outpost/internal/gguf"
)

// -lm none goes with experts kept in RAM on a GPU run, only when they fit the free RAM with room to spare, and
// never over the person's own load-mode arguments, a pool or llama.cpp's own expert cache fitting.
func TestLoadNoneWanted(t *testing.T) {
	const gib = int64(1) << 30
	shape := &gguf.Shape{Layers: 48, ExpertBytes: 16 * gib, FullBytesPerToken: 96 << 10}
	for i := 0; i < 48; i++ {
		shape.ExpertLayerBytes = append(shape.ExpertLayerBytes, shape.ExpertBytes/48)
	}
	split := ModelLoad{CPUMoe: "37", Ctx: 16384}
	cases := []struct {
		name  string
		ml    ModelLoad
		avail int64
		want  bool
	}{
		{"split, plenty of RAM", split, 100 * gib, true},
		{"split, RAM too tight", split, 14 * gib, false},
		{"RAM unknown", split, 0, false},
		{"all experts, plenty", ModelLoad{CPUMoe: "all"}, 40 * gib, true},
		{"all experts, tight", ModelLoad{CPUMoe: "all"}, 20 * gib, false},
		{"no experts in RAM", ModelLoad{}, 100 * gib, false},
		{"experts off", ModelLoad{CPUMoe: moeOff}, 100 * gib, false},
		{"CPU run", ModelLoad{CPUMoe: "37", GPULayers: "0"}, 100 * gib, false},
		{"cache fit picks its own", ModelLoad{CPUMoe: "all", MoECacheFit: true}, 100 * gib, false},
		{"pooled", ModelLoad{CPUMoe: "37", RPC: []string{"192.0.2.2:50052"}}, 100 * gib, false},
		{"person chose mmap", ModelLoad{CPUMoe: "37", ExtraArgs: []string{"-lm", "mmap"}}, 100 * gib, false},
		{"person chose no-mmap", ModelLoad{CPUMoe: "37", ExtraArgs: []string{"--no-mmap"}}, 100 * gib, false},
		{"explicit GPU layers", ModelLoad{CPUMoe: "1", GPULayers: "5"}, 100 * gib, false},
		{"auto GPU layers", ModelLoad{CPUMoe: "37", GPULayers: "auto"}, 100 * gib, true},
		{"person placed experts", ModelLoad{CPUMoe: "37", ExtraArgs: []string{"--n-cpu-moe", "40"}}, 100 * gib, false},
		{"tensor override", ModelLoad{CPUMoe: "37", ExtraArgs: []string{"-ot", "exps=CPU"}}, 100 * gib, false},
		{"context cache in RAM counted", ModelLoad{CPUMoe: "37", Ctx: 262144, ExtraArgs: []string{"--no-kv-offload"}}, 20 * gib, false},
	}
	for _, c := range cases {
		if got := loadNoneWanted(c.ml, shape, c.avail); got != c.want {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
	if loadNoneWanted(split, nil, 100*gib) {
		t.Error("no shape: no -lm none")
	}
	if got := strings.Join(servingArgs(ModelLoad{CPUMoe: "37", LoadNone: true}), " "); got != "--n-cpu-moe 37 -lm none" {
		t.Errorf("args %q", got)
	}
}

// The bigger prompt batch is one argument pair, and never over a batch size the person chose.
func TestBigBatch(t *testing.T) {
	if got := strings.Join(servingArgs(ModelLoad{CPUMoe: "37", LoadNone: true, BigBatch: true}), " "); got != "--n-cpu-moe 37 -lm none -b 2048 -ub 2048" {
		t.Errorf("args %q", got)
	}
	for _, args := range [][]string{{"-ub", "512"}, {"-b", "1024"}, {"--ubatch-size=256"}, {"--batch-size", "512"}} {
		if !hasBatchArg(args) {
			t.Errorf("%v chooses a batch size", args)
		}
	}
	if hasBatchArg([]string{"-t", "7", "--no-kv-offload"}) || hasBatchArg(nil) {
		t.Error("no batch size chosen")
	}
}

// The 8-bit floating point cache aborts llama-server on Vulkan, so a Vulkan build never gets it.
func TestF8CacheNotOnVulkan(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	vk := &runtimeRecord{RuntimeInfo: RuntimeInfo{Variant: "linux-x64-vulkan"}, ServerPath: "/v/llama-server"}
	cpu := &runtimeRecord{RuntimeInfo: RuntimeInfo{Variant: "linux-x64-cpu"}, ServerPath: "/c/llama-server"}
	n.moeHelp = map[string]bool{vk.ServerPath + "\x00" + cacheF8: true, cpu.ServerPath + "\x00" + cacheF8: true}
	if n.f8CacheOK(vk) {
		t.Error("f8 cache allowed on Vulkan")
	}
	if !n.f8CacheOK(cpu) {
		t.Error("f8 cache refused on a build that lists it")
	}
	if n.f8CacheOK(nil) {
		t.Error("no runtime: no f8")
	}
}
