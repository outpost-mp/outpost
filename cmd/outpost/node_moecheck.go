package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"outpost/internal/gguf"
)

// Where a big mixture-of-experts model's experts go. A token reads only a few experts, so keeping
// the rest in system RAM and the shared weights on the GPU is far faster than spilling whole
// layers. Outpost works out the split itself (autoMoEFree, from the GGUF's per-layer expert sizes
// and the GPU memory that is free right now). Whether that beats llama.cpp's own placement
// (--fit) or, on builds that have it, an expert cache on the GPU depends on the card, the RAM
// and the build, so the first time a model loads on a node the node times each and keeps the
// fastest. The verdict is kept per node, GPUs, build variant and model in moecheck.json
// (cleared by "Check the GPU again"), so the check runs once. Anything unclear leaves the
// split Outpost chose in place, which is what loads did before this check existed.

const (
	moeOff = "off" // CPUMoe value: the person said no experts in RAM and no automatic choice

	moeSplit = "split" // Outpost's --n-cpu-moe
	moeFit   = "fit"   // no MoE arguments: llama.cpp places the experts itself
	moeCache = "cache" // --cpu-moe plus --moe-cache-mib
	// moeCacheFit: --cpu-moe plus --moe-cache-fit (llama.cpp b13435 and later), which sizes the expert cache, and
	// the threads, batch and load mode it is not given, from the memory free at load.
	moeCacheFit = "cachefit"

	moeMinGain       = 1.05 // the other placement must be 5% faster on average
	moeWorstAllowed  = 0.95 // and neither test prompt may get slower than this
	moeMaxWeightsRAM = 0.7  // the model file may take at most this share of RAM to be checked (reloads must stay in the page cache)
	moeCacheShare    = 0.10 // the expert cache, as a share of the expert bytes
	moeCacheMinMiB   = 256
	moeCacheFlag     = "--moe-cache-mib"
	moeCacheFitFlag  = "--moe-cache-fit"
)

type moeCand struct {
	Kind string
	ML   ModelLoad
}

type moeVerdict struct {
	Model   string    `json:"model"`
	Winner  string    `json:"winner"`
	TPS     float64   `json:"tps,omitempty"`
	BaseTPS float64   `json:"base_tps,omitempty"`
	Build   string    `json:"build,omitempty"`
	Note    string    `json:"note,omitempty"`
	At      time.Time `json:"at"`
	// Confirmed: the split was timed a second time, after the winner, before it was given up.
	Confirmed bool `json:"confirmed,omitempty"`
	// Tried lists the placements that were timed or offered. A verdict that never saw --moe-cache-fit is timed
	// again once the node's build has it (verdicts made before this field existed did not).
	Tried []string `json:"tried,omitempty"`
}

// tried says whether a placement was part of the check that made this verdict.
func (v *moeVerdict) tried(kind string) bool {
	return v.Winner == kind || slices.Contains(v.Tried, kind)
}

func (n *Node) moeFile() string { return filepath.Join(n.llamaDir(), "moecheck.json") }

// moeKey names what a verdict is valid for: the llama.cpp variant, the GPUs and the model.
func moeKey(rt *runtimeRecord, gpus []GPUInfo, model string) string {
	parts := []string{rt.Variant}
	for _, g := range gpus {
		parts = append(parts, fmt.Sprintf("%s/%d", g.Name, g.VRAMBytes>>20))
	}
	return strings.Join(parts, "|") + "#" + model
}

func (n *Node) loadMoeVerdicts() map[string]moeVerdict {
	m := map[string]moeVerdict{}
	if b, err := os.ReadFile(n.moeFile()); err == nil {
		_ = json.Unmarshal(b, &m)
	}
	return m
}

// savedMoeVerdict returns the stored verdict for key, or nil when there is none. A verdict against the
// split that timed the split only once (before Confirmed existed) does not count: the check runs again.
func (n *Node) savedMoeVerdict(key string) *moeVerdict {
	n.moeMu.Lock()
	defer n.moeMu.Unlock()
	v, ok := n.loadMoeVerdicts()[key]
	if !ok || (v.Winner != moeSplit && !v.Confirmed) {
		return nil
	}
	return &v
}

func (n *Node) saveMoeVerdict(key string, v moeVerdict) {
	n.moeMu.Lock()
	m := n.loadMoeVerdicts()
	m[key] = v
	b, err := json.Marshal(m)
	if err == nil {
		err = os.MkdirAll(n.llamaDir(), 0o755)
	}
	if err == nil {
		tmp := n.moeFile() + ".tmp"
		if err = os.WriteFile(tmp, b, 0o644); err == nil {
			err = os.Rename(tmp, n.moeFile())
		}
	}
	n.moeMu.Unlock()
	if err != nil {
		log.Printf("expert placement check: saving the result: %v", explainErr(err))
	}
	go n.resendHello()
}

func (n *Node) clearMoeVerdicts() {
	n.moeMu.Lock()
	_ = os.Remove(n.moeFile())
	n.moeMu.Unlock()
}

// moeChecks lists the verdicts for the node's Hello.
func (n *Node) moeChecks() []MoECheck {
	n.moeMu.Lock()
	m := n.loadMoeVerdicts()
	n.moeMu.Unlock()
	var out []MoECheck
	for _, v := range m {
		if v.Winner != moeSplit && !v.Confirmed {
			continue // not used by loads (savedMoeVerdict): checked again on the next load
		}
		out = append(out, MoECheck{Model: v.Model, Winner: v.Winner, TPS: v.TPS, BaseTPS: v.BaseTPS, Note: v.Note})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Model < out[j].Model })
	return out
}

var gpuFreeRe = regexp.MustCompile(`\(\s*(\d+)\s*MiB,\s*(\d+)\s*MiB free\)`)

// parseFreeVRAM adds up the free memory llama-server --list-devices reports for its GPUs
// ("Vulkan0: NVIDIA GeForce RTX 2080 SUPER (8192 MiB, 7500 MiB free)"). ok is false when no
// device line has a free figure (an older build, or no GPU).
func parseFreeVRAM(out string) (free uint64, ok bool) {
	for _, m := range gpuFreeRe.FindAllStringSubmatch(out, -1) {
		var f uint64
		fmt.Sscan(m[2], &f)
		free += f << 20
		ok = true
	}
	return free, ok
}

// serverText runs llama-server with arguments and returns what it printed.
func serverText(serverPath string, args ...string) string {
	out, _ := serverOutput(serverPath, args...)
	return out
}

// serverTextLimit is how long a program gets to print its help or its devices.
var serverTextLimit = swappableOf(15 * time.Second)

// serverOutput runs a model server's program with arguments. The error says that it was stopped for taking too long, or failed.
func serverOutput(serverPath string, args ...string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), serverTextLimit.get())
	defer cancel()
	cmd := exec.CommandContext(ctx, serverPath, args...)
	cmd.Dir = filepath.Dir(serverPath)
	cmd.Env = llamaEnv(cmd.Dir)
	cmd.WaitDelay = 2 * time.Second
	out, err := cmd.CombinedOutput()
	if ctx.Err() != nil {
		err = ctx.Err()
	}
	return string(out), err
}

// helpAgain is how soon a program that gave no help is asked again. It grows five times with each miss, up to helpAgainMax:
// a cold disk or a virus scanner is slow once, but a program that always hangs must not hold up every load.
const (
	helpAgain    = 2 * time.Minute
	helpAgainMax = 24 * time.Hour
)

// helpMiss is a program that gave no help when it was last asked.
type helpMiss struct {
	next time.Time     // not asked before
	wait time.Duration // the wait that led there
}

var helpMisses = struct {
	mu sync.Mutex
	m  map[string]helpMiss // program and its date: a new build at the same place is asked at once
}{m: map[string]helpMiss{}}

// programHelp is what a program prints about its options. ok is false when it gave no real answer: it took too long,
// failed or printed nothing. Callers keep only a real answer. One slow run used to be kept as "has none of these
// options" until the node was started again.
func programHelp(path, flag string) (text string, ok bool) {
	k := path
	if st, err := os.Stat(path); err == nil {
		k += "\x00" + st.ModTime().String()
	}
	helpMisses.mu.Lock()
	miss, missed := helpMisses.m[k]
	helpMisses.mu.Unlock()
	if missed && time.Now().Before(miss.next) {
		return "", false
	}
	out, err := serverOutput(path, flag)
	ok = isHelp(out, err)
	helpMisses.mu.Lock()
	defer helpMisses.mu.Unlock()
	if ok {
		delete(helpMisses.m, k)
		return out, true
	}
	miss = nextHelpMiss(miss, time.Now())
	helpMisses.m[k] = miss
	log.Printf("%s did not list its options (%v): options that need a newer build stay off for now; it is asked again after %s", filepath.Base(path), err, miss.wait)
	return "", false
}

func nextHelpMiss(m helpMiss, now time.Time) helpMiss {
	m.wait = min(max(5*m.wait, helpAgain), helpAgainMax)
	m.next = now.Add(m.wait)
	return m
}

// isHelp says whether a program's output is its help. Some print it and end with an error.
func isHelp(out string, err error) bool {
	if errors.Is(err, context.DeadlineExceeded) || strings.TrimSpace(out) == "" {
		return false
	}
	return err == nil || strings.Contains(out, "--")
}

// freeVRAM is the GPU memory free right now, from llama-server --list-devices.
func (n *Node) freeVRAM(rt *runtimeRecord) (uint64, bool) {
	if rt == nil {
		return 0, false
	}
	list := serverText(rt.ServerPath, "--list-devices")
	free, ok := parseFreeVRAM(list)
	if ok {
		over, _ := othersMemory(list)
		free -= min(over, free)
	}
	return free, ok
}

// hasServerFlag reports whether this llama-server build lists a flag in its help (cached).
func (n *Node) hasServerFlag(serverPath, flag string) bool {
	k := serverPath + "\x00" + flag
	n.moeMu.Lock()
	v, ok := n.moeHelp[k]
	n.moeMu.Unlock()
	if ok {
		return v
	}
	help, ok := programHelp(serverPath, "--help") // run outside the lock: the Hello needs it
	if !ok {
		return false // for this load: it is asked again later (programHelp)
	}
	v = strings.Contains(help, flag)
	n.moeMu.Lock()
	if n.moeHelp == nil {
		n.moeHelp = map[string]bool{}
	}
	n.moeHelp[k] = v
	n.moeMu.Unlock()
	return v
}

// moeCacheSize is the GPU expert cache to try, in MiB: a tenth of the expert bytes, kept inside
// what is left of the GPU once the shared weights and the cache for the context are there.
// 0 when there is no room worth using.
func moeCacheSize(shape *gguf.Shape, weights int64, ml ModelLoad, usable float64) int {
	if shape == nil || shape.ExpertBytes <= 0 {
		return 0
	}
	ctx := ml.Ctx
	if ctx <= 0 {
		ctx = 8192
	}
	kv := float64(shape.KVBytes(ctx*max(ml.Parallel, 1))) * kvCacheFactor(ml.CacheType)
	left := (usable - float64(gpuWeights(shape, weights)-shape.ExpertBytes) - kv) * 0.8
	want := float64(shape.ExpertBytes) * moeCacheShare
	m := int(min(left, want)) >> 20
	if m < moeCacheMinMiB {
		return 0
	}
	return m
}

// moeWanted says whether a load is one the placement check applies to: a GPU run of a model with
// experts whose split Outpost chose itself (nobody set CPUMoe or MoE arguments), no pool, no
// tensor split, no vision projector and a file small enough for RAM to hold it between loads.
func moeWanted(ml ModelLoad, shape *gguf.Shape, weights int64, ram uint64, autoChosen bool) bool {
	if !autoChosen || shape == nil || shape.ExpertBytes <= 0 || ml.pooled() || ml.SplitMode != "" || ml.MMProj != "" ||
		ml.GPULayers == "0" || (ml.GPULayers != "" && ml.GPULayers != "auto") || hasMoeArg(ml.ExtraArgs) || hasOverrideTensorArg(ml.ExtraArgs) {
		return false
	}
	return ram > 0 && float64(weights) <= float64(ram)*moeMaxWeightsRAM
}

func hasOverrideTensorArg(args []string) bool {
	for _, a := range args {
		if a == "-ot" || a == "--override-tensor" || strings.HasPrefix(a, "--override-tensor=") {
			return true
		}
	}
	return false
}

// moeCandidates lists the placements to time against the split that is loaded.
func (n *Node) moeCandidates(rt *runtimeRecord, split ModelLoad, shape *gguf.Shape, weights int64, usable float64) []moeCand {
	split.LoadNone, split.BigBatch = false, false // each placement is timed as llama.cpp maps it by default; the next load decides the load mode again
	fit := split
	fit.CPUMoe, fit.MoECacheMiB = "", 0
	out := []moeCand{{moeFit, fit}}
	if n.hasServerFlag(rt.ServerPath, moeCacheFlag) {
		if m := moeCacheSize(shape, weights, split, usable); m > 0 {
			c := split
			c.CPUMoe, c.MoECacheMiB = "all", m
			out = append(out, moeCand{moeCache, c})
		}
	}
	if n.hasServerFlag(rt.ServerPath, moeCacheFitFlag) {
		// llama.cpp sizes the cache itself; it does nothing with a tensor override, which moeWanted already rules out.
		c := split
		c.CPUMoe, c.MoECacheMiB, c.MoECacheFit = "all", 0, true
		out = append(out, moeCand{moeCacheFit, c})
	}
	return out
}

// moePick chooses the winner from the speeds (per test prompt) of the split and the others.
func moePick(base []float64, others map[string][]float64) (string, []float64) {
	best, bestMean := moeSplit, mean(base)
	bestV := base
	for kind, v := range others { // map order is fine: only a clear winner beats the split
		if len(v) != len(base) {
			continue
		}
		ok := true
		for i := range v {
			if v[i] <= 0 || base[i] <= 0 || v[i]/base[i] < moeWorstAllowed {
				ok = false
			}
		}
		if ok && mean(v) >= mean(base)*moeMinGain && mean(v) > bestMean {
			best, bestMean, bestV = kind, mean(v), v
		}
	}
	return best, bestV
}

// fasterOf takes the better of two timings of the same placement, prompt by prompt: other programs can
// only make a timing slower, so the higher figure is the truer one.
func fasterOf(a, b []float64) []float64 {
	if len(a) != len(b) {
		return a
	}
	out := make([]float64, len(a))
	for i := range a {
		out[i] = max(a[i], b[i])
	}
	return out
}

// moeTrial runs after the split load is ready and no verdict exists yet: it times the split, then
// each other placement, keeps the fastest running and records the verdict. It returns the load now
// running and its epoch; the error is errSuperseded when the load was replaced. Anything unclear (a
// request arrived, a timing is missing) leaves a working load running and records nothing.
func (l *llamaMgr) moeTrial(rt *runtimeRecord, split ModelLoad, modelPath, op string, epoch int, key string, cands []moeCand) (ModelLoad, int, error) {
	n := l.n
	n.opStatus(op, split.Name, "checking where the experts go", 0, 0, "")
	baseTPS, err := l.specBench(epoch)
	if err != nil {
		if errors.Is(err, errSuperseded) {
			return split, epoch, err
		}
		log.Printf("load %s: expert placement check skipped: %v", split.Name, explainErr(err))
		return split, epoch, nil
	}
	running := moeSplit
	restore := func(ep int) (ModelLoad, int, error) {
		ep, ok := l.stopOwn(ep)
		if !ok {
			return split, ep, errSuperseded
		}
		running = moeSplit
		return split, ep, l.startAndWait(rt, split, modelPath, op, ep)
	}
	results := map[string][]float64{}
	loads := map[string]ModelLoad{moeSplit: split}
	for _, c := range cands {
		var ok bool
		if epoch, ok = l.stopOwn(epoch); !ok {
			return split, epoch, errSuperseded
		}
		running = ""
		if err := l.startAndWait(rt, c.ML, modelPath, op, epoch); err != nil {
			if errors.Is(err, errSuperseded) {
				return split, epoch, err
			}
			log.Printf("load %s: placement %q did not start (%v); skipping it", split.Name, c.Kind, explainErr(err))
			continue
		}
		running = c.Kind
		loads[c.Kind] = c.ML
		tps, err := l.specBench(epoch)
		if err != nil {
			if errors.Is(err, errSuperseded) {
				return split, epoch, err
			}
			log.Printf("load %s: expert placement check stopped: %v", split.Name, explainErr(err))
			return restore(epoch) // records nothing: tried again on a later load
		}
		results[c.Kind] = tps
	}
	winner, wv := moePick(baseTPS, results)
	confirmed := false
	if winner != moeSplit {
		// The split computes on every CPU thread, so one busy program beside it can cut its speed to a
		// fifth, while an expert cache on the GPU hardly notices. Time it again before giving it up: the
		// verdict is kept for good.
		log.Printf("load %s: %s looks faster than Outpost's split (%.1f against %.1f tok/s); timing the split again", split.Name, winner, mean(wv), mean(baseTPS))
		var err error
		if _, epoch, err = restore(epoch); err != nil {
			if errors.Is(err, errSuperseded) {
				return split, epoch, err
			}
			// the split ran a moment ago but does not start now: keep the placement that worked, record nothing
			log.Printf("load %s: Outpost's split did not start again (%v); using %s", split.Name, explainErr(err), winner)
			var ok bool
			if epoch, ok = l.stopOwn(epoch); !ok {
				return split, epoch, errSuperseded
			}
			if err := l.startAndWait(rt, loads[winner], modelPath, op, epoch); err != nil {
				return split, epoch, err
			}
			return loads[winner], epoch, nil
		}
		again, err := l.specBench(epoch)
		if err != nil {
			if errors.Is(err, errSuperseded) {
				return split, epoch, err
			}
			log.Printf("load %s: expert placement check stopped: %v", split.Name, explainErr(err))
			return split, epoch, nil // the split is running; records nothing
		}
		baseTPS, confirmed = fasterOf(baseTPS, again), true
		winner, wv = moePick(baseTPS, results)
	}
	v := moeVerdict{Model: split.Name, Winner: winner, TPS: mean(wv), BaseTPS: mean(baseTPS), Build: rt.Build, At: time.Now(), Confirmed: confirmed}
	for _, c := range cands {
		v.Tried = append(v.Tried, c.Kind) // offered, even when it did not start: not offered again for this build variant
	}
	if len(results) == 0 {
		v.Note = "no other placement started"
	}
	n.saveMoeVerdict(key, v)
	log.Printf("load %s: experts placed by %s here (%.1f tok/s against %.1f for Outpost's split)", split.Name, winner, v.TPS, v.BaseTPS)
	if winner == running {
		return loads[winner], epoch, nil
	}
	if winner == moeSplit {
		return restore(epoch)
	}
	var ok bool
	if epoch, ok = l.stopOwn(epoch); !ok {
		return split, epoch, errSuperseded
	}
	if err := l.startAndWait(rt, loads[winner], modelPath, op, epoch); err != nil {
		if errors.Is(err, errSuperseded) {
			return split, epoch, err
		}
		log.Printf("load %s: the winning placement did not start again (%v); using Outpost's split", split.Name, explainErr(err))
		return restore(epoch)
	}
	return loads[winner], epoch, nil
}

// applyMoeVerdict puts a saved winner into a load whose split Outpost chose itself. cacheFlag says
// whether the llama.cpp build installed now has the winner's flag (--moe-cache-mib, or --moe-cache-fit): a verdict is kept per variant, not per
// build, and the node may since have moved to a build without it (the settled build, a rollback). Then
// the split Outpost chose stays.
func applyMoeVerdict(ml *ModelLoad, v *moeVerdict, shape *gguf.Shape, weights int64, usable float64, cacheFlag bool) {
	switch v.Winner {
	case moeFit:
		ml.CPUMoe, ml.MoECacheMiB = "", 0
	case moeCache:
		if !cacheFlag {
			return
		}
		if m := moeCacheSize(shape, weights, *ml, usable); m > 0 {
			ml.CPUMoe, ml.MoECacheMiB = "all", m
		}
	case moeCacheFit:
		if cacheFlag {
			ml.CPUMoe, ml.MoECacheMiB, ml.MoECacheFit = "all", 0, true
		}
	}
}
