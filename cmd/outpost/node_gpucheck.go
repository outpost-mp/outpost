package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"time"
)

// GPU speed check: before the first load on a new llama.cpp build (or new GPUs), the node
// times the same small model with everything on the GPU and with everything on the CPU,
// using the llama-bench tool that ships with llama.cpp. Old or weak GPUs (a 2013 Mac Pro's
// FirePro D700 under Metal 2 generated about 6x slower than its CPU) are then left alone:
// loads run on the CPU and the controller stops counting that VRAM. The result is kept in
// the llama folder per build, variant and GPU set, so it runs once.

const (
	gpuCheckTimeout = 3 * time.Minute // per run (CPU and GPU)
	gpuSlowerShare  = 0.9             // the GPU counts as slower when it generates under 90% of the CPU's speed
	gpuCheckMinFile = 100 << 20       // ignore tiny files (drafts, embeddings) as test models
)

// gpuCheckWanted says whether this node's build can use a GPU at all, so a check means something.
// Apple Silicon is left out: its GPU shares memory with the CPU and is always the faster one.
func gpuCheckWanted(variant string, gpus []GPUInfo) bool {
	if len(gpus) == 0 {
		return false
	}
	for _, g := range gpus {
		if g.Vendor == "apple" {
			return false
		}
	}
	return strings.HasSuffix(variant, "-vulkan") || strings.HasSuffix(variant, "-cuda") || variant == "macos-x64" || variant == "macos-x64-compat-metal"
}

// gpuCheckKey names what a check result is valid for.
func gpuCheckKey(rt *runtimeRecord, gpus []GPUInfo) string {
	parts := []string{rt.Build, rt.Variant}
	for _, g := range gpus {
		parts = append(parts, fmt.Sprintf("%s/%d", g.Name, g.VRAMBytes>>20))
	}
	return strings.Join(parts, "|")
}

func (n *Node) gpuCheckFile() string { return filepath.Join(n.llamaDir(), "gpucheck.json") }

// savedGPUCheck returns the stored result if it matches key.
func (n *Node) savedGPUCheck(key string) *GPUCheck {
	b, err := os.ReadFile(n.gpuCheckFile())
	if err != nil {
		return nil
	}
	var c GPUCheck
	if json.Unmarshal(b, &c) != nil || c.Key != key {
		return nil
	}
	return &c
}

// currentGPUCheck is the result for the installed build and the GPUs now present, or nil.
func (n *Node) currentGPUCheck(gpus []GPUInfo) *GPUCheck {
	rt := n.currentRuntime()
	if rt == nil || !gpuCheckWanted(rt.Variant, gpus) {
		return nil
	}
	key := gpuCheckKey(rt, gpus)
	if c := n.savedGPUCheck(key); c != nil {
		return c
	}
	return checkFromTrial(trialFor(n.gpuTrials(gpus), rt.Variant), key)
}

// checkFromTrial makes a check result of a timing kept for the choice between Vulkan and CUDA, or nil if it has no figures.
func checkFromTrial(t *GPUTrial, key string) *GPUCheck {
	if t == nil || t.Failed != "" || t.GPUTPS <= 0 || t.CPUTPS <= 0 {
		return nil
	}
	return &GPUCheck{Key: key, At: time.Now(), GPUTPS: t.GPUTPS, CPUTPS: t.CPUTPS, Slower: gpuSlower(t.GPUTPS, t.CPUTPS)}
}

// clearGPUCheck forgets the result, so the next load checks again.
func (n *Node) clearGPUCheck() {
	_ = os.Remove(n.gpuCheckFile())
	if rt := n.currentRuntime(); rt != nil {
		n.dropGPUTrial(rt.Variant) // it would answer in place of a new timing
	}
	n.clearSpecVerdicts()
	n.clearMoeVerdicts()
	go n.resendHello()
}

// gpuBench is the llama-bench that a check runs. stopServers ends it with the model servers: one that outlived the node
// kept the graphics card full while the next node loaded its model.
type gpuBench struct {
	turn sync.Mutex // one check at a time: two would slow each other down, and the result is kept
	mu   sync.Mutex
	srv  *child
	cut  bool // stop ended srv
}

// benchStop: a program that is stuck in a broken driver must not hold up the node's restart, or every later load.
var benchStop = childStop{giveUp: 10 * time.Second}

// errBenchOver says that a run was ended because its load was replaced or the node leaves. It says nothing about the card.
var errBenchOver = errors.New("the speed check was ended")

// stop ends the run and returns when it has ended.
func (b *gpuBench) stop() {
	b.mu.Lock()
	c := b.srv
	b.cut = c != nil
	b.mu.Unlock()
	c.stop()
}

// ensureGPUCheck runs the check if this build and GPU set have none yet, and returns the
// result (nil when no check applies, or when it was ended early). It is called with no llama-server running, so the
// GPU is free. over says that the load which asks was replaced: the check then makes room for the newer one.
func (n *Node) ensureGPUCheck(rt *runtimeRecord, model string, waiting bool, over func() bool) *GPUCheck {
	hw := detectHardware()
	gpus := hw.checkGPUs()
	if !gpuCheckWanted(rt.Variant, gpus) {
		return nil
	}
	key := gpuCheckKey(rt, gpus)
	if !waiting { // a request that waits for its model never times anything
		n.bench.turn.Lock()
		defer n.bench.turn.Unlock()
		if over() {
			return nil
		}
	}
	last := n.savedGPUCheck(key)
	if last != nil && (waiting || !gpuCheckAgain(last, benchPath(rt), n.gpuCheckModel(gpuCheckLimit(gpus, hw.RAMBytes)), time.Now())) {
		return last
	}
	// A build that was timed before (the node switches between Vulkan and CUDA while it
	// compares them) reuses its timing instead of running again. The figures of an older build only fill in until this
	// one is timed, or when it cannot be.
	trials := n.gpuTrials(gpus)
	before := checkFromTrial(trialFor(trials, rt.Variant), key)
	if c := checkFromTrial(trialOfBuild(trials, rt.Variant, rt.Build), key); c != nil {
		if b, err := json.Marshal(c); err == nil {
			_ = os.WriteFile(n.gpuCheckFile(), b, 0o644)
		}
		go n.resendHello()
		return c
	}
	if waiting && before != nil {
		return before
	}
	if waiting {
		return &GPUCheck{Skipped: "a request waits for this load"} // the next ordinary load times the card
	}
	n.opStatus("model.load", model, "checking GPU speed", 0, 0, "")
	c := n.runGPUCheck(rt, gpus, hw.RAMBytes, over)
	if c == nil {
		log.Printf("GPU speed check: ended early; the next load does it")
		return nil
	}
	c.Key, c.At = key, time.Now()
	why := c.Skipped
	if why == "" && c.GPUTPS == 0 && (last == nil || last.Older == "") { // something else can have used the card: believed the second time
		why = c.Note
	}
	if why != "" && before != nil {
		log.Printf("GPU speed check: this llama.cpp build could not be timed (%s); using the speeds of an earlier build", why)
		before.Older, before.Model, before.At = why, c.Model, c.At
		c = before
	} else if c.Skipped == "" {
		t := GPUTrial{Variant: rt.Variant, Build: rt.Build, GPUTPS: c.GPUTPS, CPUTPS: c.CPUTPS}
		if c.GPUTPS == 0 {
			t.Failed = c.Note
		}
		n.recordGPUTrial(gpus, t)
	}
	if b, err := json.Marshal(c); err == nil {
		_ = os.WriteFile(n.gpuCheckFile(), b, 0o644)
	}
	switch {
	case c.Skipped != "":
		log.Printf("GPU speed check skipped: %s", c.Skipped)
	case c.Slower:
		log.Printf("GPU speed check: GPU %.1f tok/s, CPU %.1f tok/s; the GPU is slower here, so models run on the CPU (%s)", c.GPUTPS, c.CPUTPS, c.Note)
	default:
		log.Printf("GPU speed check: GPU %.1f tok/s, CPU %.1f tok/s", c.GPUTPS, c.CPUTPS)
	}
	go n.resendHello() // the controller sizes models from the result
	return c
}

const (
	// gpuCheckNoModel is why a check was skipped on a node without a model for it (also in the results that older versions saved).
	gpuCheckNoModel  = "no model on this node is small enough for the speed check; it is checked after a smaller model is stored here"
	gpuCheckRetryDay = 24 * time.Hour // a run that failed is tried again after this, with the same model
)

// gpuCheckAgain says whether a check that was skipped, or uses the speeds of an older build, is worth another try: its reason has passed (there is a model for it
// now, or a llama-bench), or the run failed and there is another model or a day has gone by. A failing try can take
// minutes, so never at every load.
func gpuCheckAgain(c *GPUCheck, bench, model string, now time.Time) bool {
	if c.Skipped == "" && c.Older == "" || model == "" {
		return false
	}
	if _, err := os.Stat(bench); err != nil {
		return false
	}
	return c.Model != modelOfFile(model) || now.Sub(c.At) >= gpuCheckRetryDay || now.Before(c.At)
}

// modelOfFile is the stored model that a file in the models folder belongs to.
func modelOfFile(p string) string { return filepath.Base(filepath.Dir(p)) }

// benchPath is the llama-bench of a llama.cpp build.
func benchPath(rt *runtimeRecord) string {
	return filepath.Join(filepath.Dir(rt.ServerPath), "llama-bench"+exeSuffix(runtime.GOOS))
}

// runGPUCheck times the card and the processor. It returns nil when that was ended early (errBenchOver).
func (n *Node) runGPUCheck(rt *runtimeRecord, gpus []GPUInfo, ramBytes uint64, over func() bool) *GPUCheck {
	bench := benchPath(rt)
	if _, err := os.Stat(bench); err != nil {
		return &GPUCheck{Skipped: "this llama.cpp build has no llama-bench, so speed cannot be measured: loading a model again installs the newest build, unless one is held under Settings → Updates"}
	}
	model := n.gpuCheckModel(gpuCheckLimit(gpus, ramBytes))
	if model == "" {
		return &GPUCheck{Skipped: gpuCheckNoModel}
	}
	c := &GPUCheck{Model: modelOfFile(model)}
	cpu, err := n.bench.run(n, bench, model, "0", over)
	if errors.Is(err, errBenchOver) {
		return nil
	}
	if err != nil {
		c.Skipped = "the CPU run failed: " + err.Error()
		return c
	}
	c.CPUTPS = cpu
	gpu, err := n.bench.run(n, bench, model, "99", over)
	if errors.Is(err, errBenchOver) {
		return nil
	}
	if err != nil {
		c.Slower, c.Note = true, "the GPU run failed: "+err.Error()
		return c
	}
	c.GPUTPS = gpu
	c.Slower = gpuSlower(gpu, cpu)
	return c
}

// gpuCheckLimit is the biggest test model, in bytes: 60% of the biggest GPU's memory, or for
// integrated graphics (which use system RAM) a quarter of the RAM, so the check never squeezes the machine.
func gpuCheckLimit(gpus []GPUInfo, ramBytes uint64) int64 {
	var maxVRAM uint64
	integrated := len(gpus) > 0
	for _, g := range gpus {
		maxVRAM = max(maxVRAM, g.VRAMBytes)
		integrated = integrated && g.Integrated
	}
	if integrated {
		return int64(ramBytes / 4)
	}
	return int64(maxVRAM) * 6 / 10
}

// integratedOnly says whether every GPU in the list is integrated graphics.
func integratedOnly(gpus []GPUInfo) bool {
	for _, g := range gpus {
		if !g.Integrated {
			return false
		}
	}
	return len(gpus) > 0
}

func gpuSlower(gpu, cpu float64) bool { return cpu > 0 && gpu < cpu*gpuSlowerShare }

// gpuCheckModel picks the smallest stored model of at least 100 MB that llama-bench can time and that fits under
// limit bytes, or "". It reads GGUF files of models that write text: not picture, embedding, reranking and speech models,
// nor the folder models of vLLM.
func (n *Node) gpuCheckModel(limit int64) string {
	type cand struct {
		path string
		size int64
	}
	var all []cand
	for _, m := range n.listModels() {
		if strings.HasPrefix(m.Name, "img-") || isEmbeddingName(m.Name) || isRerankName(m.Name) || isSpeechName(m.Name) {
			continue
		}
		man, err := n.modelManifest(m.Name)
		if err != nil {
			continue
		}
		var files []string
		var total int64
		for _, f := range man.Files {
			if l := strings.ToLower(f.Path); !strings.HasSuffix(l, ".gguf") || strings.Contains(l, "mmproj") {
				continue
			}
			files = append(files, f.Path)
			total += f.Bytes
		}
		if len(files) == 0 || total < gpuCheckMinFile || total > limit {
			continue
		}
		sort.Strings(files)
		all = append(all, cand{filepath.Join(n.modelsDir(), m.Name, files[0]), total})
	}
	if len(all) == 0 {
		return ""
	}
	sort.Slice(all, func(i, j int) bool { return all[i].size < all[j].size })
	return all[0].path
}

// run times generation for one -ngl setting and returns tokens per second.
func (b *gpuBench) run(n *Node, bench, model, ngl string, over func() bool) (float64, error) {
	cmd := exec.Command(bench, "-m", model, "-ngl", ngl, "-p", "0", "-n", "32", "-r", "2", "-o", "json")
	cmd.Dir = filepath.Dir(bench)
	cmd.Env = llamaEnv(cmd.Dir)
	var out bytes.Buffer
	var errBuf strings.Builder
	cmd.Stdout, cmd.Stderr = &out, &errBuf
	c, err := n.startChild(cmd, benchStop)
	if errors.Is(err, errLeaving) {
		return 0, errBenchOver
	}
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	leaving := c.keep()
	if leaving == nil {
		b.srv, b.cut = c, false
	}
	b.mu.Unlock()
	if leaving != nil {
		c.kill()
		return 0, errBenchOver
	}
	defer func() { b.mu.Lock(); b.srv = nil; b.mu.Unlock() }()
	end := time.NewTimer(gpuCheckTimeout)
	defer end.Stop()
	look := time.NewTicker(100 * time.Millisecond)
	defer look.Stop()
	for {
		select {
		case <-c.exited:
			b.mu.Lock()
			cut := b.cut
			b.mu.Unlock()
			if cut {
				return 0, errBenchOver
			}
			if c.err != nil {
				return 0, fmt.Errorf("%v: %s", c.err, lastLines(errBuf.String(), 2))
			}
			return parseLlamaBenchTG(out.Bytes())
		case <-end.C:
			c.kill()
			return 0, errors.New("timed out")
		case <-look.C:
			if over() {
				c.kill()
				return 0, errBenchOver
			}
		}
	}
}

// parseLlamaBenchTG reads llama-bench's JSON output and returns the generation speed.
func parseLlamaBenchTG(out []byte) (float64, error) {
	// Some builds print log lines before the JSON array.
	if i := strings.IndexByte(string(out), '['); i > 0 {
		out = out[i:]
	}
	var rows []struct {
		NGen  int     `json:"n_gen"`
		AvgTS float64 `json:"avg_ts"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return 0, fmt.Errorf("unreadable llama-bench output: %v", err)
	}
	for _, r := range rows {
		if r.NGen > 0 && r.AvgTS > 0 {
			return r.AvgTS, nil
		}
	}
	return 0, errors.New("llama-bench reported no generation speed: load the model once to check that it works here")
}
