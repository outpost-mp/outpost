package main

import (
	"strings"
	"testing"

	"outpost/internal/gguf"
)

func TestParseFreeVRAM(t *testing.T) {
	out := "Available devices:\n  Vulkan0: NVIDIA GeForce RTX 2080 SUPER (8192 MiB, 7500 MiB free)\n  Vulkan1: AMD Radeon (16384 MiB, 15000 MiB free)\n  CPU: x\n"
	free, ok := parseFreeVRAM(out)
	if !ok || free != uint64(22500)<<20 {
		t.Errorf("got %d %v", free, ok)
	}
	if _, ok := parseFreeVRAM("Available devices:\n  Vulkan0: GPU (8192 MiB)\n"); ok {
		t.Error("an older build prints no free figure")
	}
}

func TestAutoMoEPerLayerAndRAM(t *testing.T) {
	const gib = 1 << 30
	// 4 layers; the first is dense (no experts), the others 20 GiB of experts each.
	shape := &gguf.Shape{Layers: 4, ExpertBytes: 60 * gib, FullBytesPerToken: 1 << 10, ExpertLayerBytes: []int64{0, 20 * gib, 20 * gib, 20 * gib}}
	ml := ModelLoad{Ctx: 4096}
	// weights 70 GiB, the card has 40 GiB usable: 30 GiB must move; the first layer holds no experts,
	// so two layers' experts (the first two blocks = 20 GiB) are not enough, three blocks (40) are.
	if got := autoMoEFree(shape, 70*gib, ml, 40*gib, 20*gib, 0); got != "3" {
		t.Errorf("per-layer count: got %q, want 3", got)
	}
	if got := autoMoEFree(shape, 70*gib, ml, 40*gib, 20*gib, 32*gib); got != "" {
		t.Errorf("40 GiB of experts cannot stay in 32 GiB of RAM: got %q", got)
	}
	if got := autoMoEFree(shape, 70*gib, ModelLoad{Ctx: 4096, CPUMoe: moeOff}, 40*gib, 20*gib, 0); got != "" {
		t.Errorf("off: got %q", got)
	}
}

func TestMoeArgsOffAndCache(t *testing.T) {
	join := func(ml ModelLoad) string { return strings.Join(servingArgs(ml), " ") }
	if got := join(ModelLoad{CPUMoe: moeOff}); got != "" {
		t.Errorf("off adds nothing: %q", got)
	}
	if got := join(ModelLoad{CPUMoe: "all", MoECacheMiB: 2048}); got != "--cpu-moe --moe-cache-mib 2048" {
		t.Errorf("cache: %q", got)
	}
	if got := join(ModelLoad{CPUMoe: "20", MoECacheMiB: 2048}); got != "--n-cpu-moe 20" {
		t.Errorf("the cache only goes with all experts in RAM: %q", got)
	}
	if !validCPUMoe("off") {
		t.Error("off is valid")
	}
}

func TestMoePick(t *testing.T) {
	base := []float64{10, 10}
	cases := []struct {
		name   string
		others map[string][]float64
		want   string
	}{
		{"nothing else", nil, moeSplit},
		{"clearly faster", map[string][]float64{moeFit: {12, 12}}, moeFit},
		{"only 2% faster", map[string][]float64{moeFit: {10.2, 10.2}}, moeSplit},
		{"one prompt slower", map[string][]float64{moeFit: {20, 9}}, moeSplit},
		{"missing timing", map[string][]float64{moeFit: {20, 0}}, moeSplit},
		{"best of two", map[string][]float64{moeFit: {11, 11}, moeCache: {15, 15}}, moeCache},
	}
	for _, c := range cases {
		if got, _ := moePick(base, c.others); got != c.want {
			t.Errorf("%s: got %q, want %q", c.name, got, c.want)
		}
	}
}

func TestMoeWanted(t *testing.T) {
	const gib = 1 << 30
	shape := &gguf.Shape{Layers: 4, ExpertBytes: 10 * gib}
	if !moeWanted(ModelLoad{}, shape, 20*gib, 64*gib, true) {
		t.Error("a plain automatic load is checked")
	}
	for name, c := range map[string]struct {
		ml   ModelLoad
		auto bool
		w    int64
		ram  uint64
	}{
		"split not chosen by Outpost": {ModelLoad{CPUMoe: "5"}, false, 20 * gib, 64 * gib},
		"pooled":                      {ModelLoad{RPC: []string{"h:1"}}, true, 20 * gib, 64 * gib},
		"tensor split":                {ModelLoad{SplitMode: "tensor"}, true, 20 * gib, 64 * gib},
		"cpu run":                     {ModelLoad{GPULayers: "0"}, true, 20 * gib, 64 * gib},
		"explicit layers":             {ModelLoad{GPULayers: "30"}, true, 20 * gib, 64 * gib},
		"override tensor":             {ModelLoad{ExtraArgs: []string{"-ot", "x"}}, true, 20 * gib, 64 * gib},
		"too big to reload":           {ModelLoad{}, true, 60 * gib, 64 * gib},
	} {
		if moeWanted(c.ml, shape, c.w, c.ram, c.auto) {
			t.Errorf("%s: must not be checked", name)
		}
	}
}

func TestMoeCacheSizeAndVerdict(t *testing.T) {
	const gib = 1 << 30
	shape := &gguf.Shape{Layers: 40, ExpertBytes: 60 * gib, FullBytesPerToken: 1 << 10}
	// 70 GiB of weights, 10 GiB shared; 24 GiB usable: room 24-10-kv, cache capped at a tenth of the experts (6 GiB)
	if m := moeCacheSize(shape, 70*gib, ModelLoad{Ctx: 4096}, 24*gib); m < 5000 || m > 6200 {
		t.Errorf("cache size %d MiB", m)
	}
	if m := moeCacheSize(shape, 70*gib, ModelLoad{Ctx: 4096}, 10*gib); m != 0 {
		t.Errorf("no room: %d", m)
	}
	ml := ModelLoad{CPUMoe: "12"}
	applyMoeVerdict(&ml, &moeVerdict{Winner: moeFit}, shape, 70*gib, 24*gib, false)
	if ml.CPUMoe != "" {
		t.Errorf("fit clears the split: %q", ml.CPUMoe)
	}
	applyMoeVerdict(&ml, &moeVerdict{Winner: moeCache}, shape, 70*gib, 24*gib, true)
	if ml.CPUMoe != "all" || ml.MoECacheMiB == 0 {
		t.Errorf("cache: %+v", ml)
	}
}

// A "cache" verdict was timed on a build that has the expert cache. On a build without the flag (the
// node moved to the settled build, or went back) the split Outpost chose stays, so llama-server is not
// started with an argument it does not know.
func TestMoeCacheVerdictNeedsFlag(t *testing.T) {
	const gib = 1 << 30
	shape := &gguf.Shape{Layers: 40, ExpertBytes: 60 * gib, FullBytesPerToken: 1 << 10}
	ml := ModelLoad{CPUMoe: "12"}
	applyMoeVerdict(&ml, &moeVerdict{Winner: moeCache}, shape, 70*gib, 24*gib, false)
	if ml.CPUMoe != "12" || ml.MoECacheMiB != 0 {
		t.Errorf("cache applied without the flag: %+v", ml)
	}
}

func TestExpertLayerBytes(t *testing.T) {
	// covered through ExpertBytesFirst with and without per-block sizes
	s := &gguf.Shape{Layers: 4, ExpertBytes: 40, ExpertLayerBytes: []int64{0, 20, 10, 10}}
	if s.ExpertBytesFirst(2) != 20 || s.ExpertBytesFirst(9) != 40 {
		t.Errorf("per block: %d %d", s.ExpertBytesFirst(2), s.ExpertBytesFirst(9))
	}
	e := &gguf.Shape{Layers: 4, ExpertBytes: 40}
	if e.ExpertBytesFirst(2) != 20 {
		t.Errorf("even split: %d", e.ExpertBytesFirst(2))
	}
}

// --moe-cache-fit (llama.cpp sizes the expert cache itself) goes with all experts in RAM, and only where the build
// has it; a verdict from before the build had it is timed again, one that already offered it is not.
func TestMoeCacheFit(t *testing.T) {
	const gib = 1 << 30
	join := func(ml ModelLoad) string { return strings.Join(servingArgs(ml), " ") }
	if got := join(ModelLoad{CPUMoe: "all", MoECacheFit: true}); got != "--cpu-moe --moe-cache-fit" {
		t.Errorf("cache fit: %q", got)
	}
	if got := join(ModelLoad{CPUMoe: "all", MoECacheMiB: 1024, MoECacheFit: true}); got != "--cpu-moe --moe-cache-mib 1024" {
		t.Errorf("a given size wins over fitting: %q", got)
	}
	if got := join(ModelLoad{CPUMoe: "20", MoECacheFit: true}); got != "--n-cpu-moe 20" {
		t.Errorf("fitting only goes with all experts in RAM: %q", got)
	}
	shape := &gguf.Shape{Layers: 40, ExpertBytes: 60 * gib, FullBytesPerToken: 1 << 10}
	ml := ModelLoad{CPUMoe: "12"}
	applyMoeVerdict(&ml, &moeVerdict{Winner: moeCacheFit}, shape, 70*gib, 24*gib, false)
	if ml.CPUMoe != "12" || ml.MoECacheFit {
		t.Errorf("cache fit applied without the flag: %+v", ml)
	}
	applyMoeVerdict(&ml, &moeVerdict{Winner: moeCacheFit}, shape, 70*gib, 24*gib, true)
	if ml.CPUMoe != "all" || !ml.MoECacheFit || ml.MoECacheMiB != 0 {
		t.Errorf("cache fit: %+v", ml)
	}
	old := &moeVerdict{Winner: moeSplit}
	if old.tried(moeCacheFit) {
		t.Error("a verdict from before the flag has not tried it")
	}
	if !(&moeVerdict{Winner: moeSplit, Tried: []string{moeFit, moeCacheFit}}).tried(moeCacheFit) || !(&moeVerdict{Winner: moeCacheFit}).tried(moeCacheFit) {
		t.Error("a verdict that offered it has tried it")
	}

	n := &Node{dataDir: t.TempDir()}
	rt := &runtimeRecord{ServerPath: "/x/llama-server"}
	n.moeHelp = map[string]bool{rt.ServerPath + "\x00" + moeCacheFlag: false, rt.ServerPath + "\x00" + moeCacheFitFlag: true}
	var kinds []string
	for _, c := range n.moeCandidates(rt, ModelLoad{CPUMoe: "12", Ctx: 4096}, shape, 70*gib, 24*gib) {
		kinds = append(kinds, c.Kind)
		if c.Kind == moeCacheFit && (c.ML.CPUMoe != "all" || !c.ML.MoECacheFit) {
			t.Errorf("cache fit candidate: %+v", c.ML)
		}
	}
	if strings.Join(kinds, ",") != "fit,cachefit" {
		t.Errorf("candidates %v", kinds)
	}
	n.moeHelp[rt.ServerPath+"\x00"+moeCacheFitFlag] = false
	if c := n.moeCandidates(rt, ModelLoad{CPUMoe: "12"}, shape, 70*gib, 24*gib); len(c) != 1 {
		t.Errorf("no flag, no cache fit candidate: %v", c)
	}
}
