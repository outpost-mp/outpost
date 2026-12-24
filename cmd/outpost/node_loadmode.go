package main

// No memory map for experts kept in RAM. When a mixture-of-experts model keeps some of its experts in system RAM
// (--cpu-moe, --n-cpu-moe) and llama.cpp maps the model file (its default), every long prompt makes llama.cpp copy
// those experts from the mapped file to the GPU, which is slow; llama.cpp warns "tensor overrides to CPU are used
// with mmap enabled - consider using --load-mode none". On the lab's node02 (RTX 2080 Super 8 GB, 131 GB RAM,
// qwen3-coder-30b-a3b with 37 layers' experts in RAM) `-lm none` read a 2,600-token prompt about twice as fast
// (127-147 to 266-270 tokens per second, 18-21 s to about 10 s before the first word), with the same answer speed,
// at the cost of about 13.5 GB of real RAM and 6 to 10 s more load time (2026-12-21). So the node adds it itself
// when the experts it keeps in RAM fit the RAM that is free now with room to spare. It is an automatic setting:
// if llama-server will not start with it, the load is repeated without it.

import (
	"slices"
	"strconv"
	"strings"

	"outpost/internal/gguf"
)

const (
	loadModeFlag   = "--load-mode"
	bigBatch       = 2048    // see hasBatchArg
	loadNoneMargin = 4 << 30 // RAM left over for the context, the system and other programs, besides a fifth more
)

// hasBatchArg is true when the extra arguments already choose a batch size. Otherwise a load that gets -lm none also
// reads prompts in batches of bigBatch tokens (-b and -ub 2048; llama.cpp's own is 512): every batch copies the
// experts it needs from RAM to the GPU, so fewer, bigger batches copy less. On node02 (now 8 CPUs, 64 GB RAM, same
// model and split) a 2,600-token prompt went from about 260 to about 600 tokens per second, 10.5 s to 4.9 s before
// the first word, for 0.2 GB more GPU memory and the same answer speed (2026-12-22). Outpost's split leaves a tenth
// of the card and 600 MB free, which covers that. CPU-only runs gained nothing from it and keep the default.
func hasBatchArg(args []string) bool {
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
		switch name {
		case "-b", "--batch-size", "-ub", "--ubatch-size":
			return true
		}
	}
	return false
}

// hasLoadModeArg is true when the extra arguments already choose how the file is read.
func hasLoadModeArg(args []string) bool {
	for _, a := range args {
		switch {
		case a == "-lm" || a == "--load-mode" || strings.HasPrefix(a, "--load-mode="),
			a == "--mmap" || a == "--no-mmap" || a == "--mlock" || a == "--no-mlock", a == "--direct-io" || a == "-dio":
			return true
		}
	}
	return false
}

// loadNoneWanted says whether a load should read its weights into RAM instead of mapping the file: a GPU run that
// keeps experts in RAM (Outpost's split or one chosen in the Load dialog), not pooled, not sized by llama.cpp's own
// expert cache fitting (which picks the load mode itself), nothing about the load mode in the extra arguments, and
// the experts kept in RAM fit avail (the RAM free now; 0 when unknown, which says no) with a fifth and 4 GB to spare.
func loadNoneWanted(ml ModelLoad, shape *gguf.Shape, avail int64) bool {
	// Only where the experts are all that stays in RAM by Outpost's own arguments: a layer count, the person's own
	// MoE or tensor placement in the extra arguments, or anything else would put more there than is counted here.
	if ml.CPUMoe == "" || ml.CPUMoe == moeOff || ml.MoECacheFit || (ml.GPULayers != "" && ml.GPULayers != "auto" && ml.GPULayers != "all") ||
		ml.pooled() || hasLoadModeArg(ml.ExtraArgs) || hasMoeArg(ml.ExtraArgs) || hasOverrideTensorArg(ml.ExtraArgs) || shape == nil || avail <= 0 {
		return false
	}
	var cpu int64
	if ml.CPUMoe == "all" {
		cpu = shape.ExpertBytes
	} else if n, err := strconv.Atoi(ml.CPUMoe); err == nil && n > 0 {
		cpu = shape.ExpertBytesFirst(n)
	}
	if cpu <= 0 {
		return false
	}
	cpu += shape.EmbedBytes + shape.LookupBytes           // read into RAM too where llama.cpp cannot map a lookup table
	if slices.Contains(ml.ExtraArgs, "--no-kv-offload") { // the context cache stays in RAM too (applyKVFit)
		ctx := ml.Ctx
		if ctx <= 0 {
			ctx = 8192
		}
		cpu += int64(float64(shape.KVBytes(ctx*max(ml.Parallel, 1))) * kvCacheFactor(ml.CacheType))
	}
	return avail >= cpu+cpu/5+loadNoneMargin
}

// f8CacheOK says whether this llama.cpp build can run the 8-bit floating point cache: its help lists the type, and
// it is not a Vulkan build. On Vulkan (RTX 2080 Super, b13548, 2026-12-21) llama-server aborted at load: "a buffer
// (Vulkan0) that cannot run the operation (SET_ROWS)".
func (n *Node) f8CacheOK(rt *runtimeRecord) bool {
	return rt != nil && !strings.Contains(rt.Variant, "vulkan") && n.hasServerFlag(rt.ServerPath, cacheF8)
}
