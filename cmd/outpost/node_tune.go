package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/gguf"
)

// "Tune this model": the node times a short grid of llama.cpp settings for one stored model
// with llama-bench (flash attention, batch size, 8-bit cache, how many expert layers stay in
// RAM), then how many calls at once it serves well with llama-batched-bench, and answers with
// the winning settings. The controller saves them as a load profile. The grid changes one thing
// at a time from the defaults (about a dozen runs, not a full product), and the winner has to
// beat the defaults by a clear margin or nothing is changed.

const (
	tuneMinGain      = 1.03             // a setting must beat the defaults by 3% to count
	tuneTurnPrompt   = 1000             // the turn settings are compared by: this many new prompt tokens to read...
	tuneTurnReply    = 300              // ...and this many reply tokens to write
	tuneProbePrompt  = 128              // the first run, which only finds out how long the test prompt may be
	tunePromptMax    = 2048             // the longest test prompt; also the biggest batch tried (llama.cpp's default -b)
	tunePromptTime   = 18               // seconds one read of the test prompt may take; a run reads it twice (llama-bench warms up first)
	tuneTotalCap     = 15 * time.Minute // the whole run
	tuneRunTimeout   = 3 * time.Minute  // one llama-bench run (the first one may load the model from a cold disk)
	tuneFirstTimeout = 6 * time.Minute
	tuneSlotMax      = 8
	tuneSlotGain     = 1.30 // more calls at once must raise the total speed by 30%
	tuneStreamFloor  = 5.0  // tok/s each call must keep, at least
)

// TuneArgs is the controller's request.
type TuneArgs struct {
	Model string `json:"model"`
	Ctx   int    `json:"ctx,omitempty"`
}

// TuneRow is one timed setting.
type TuneRow struct {
	Label     string  `json:"label"`
	FlashAttn string  `json:"flash_attn,omitempty"`
	UBatch    int     `json:"ubatch,omitempty"`
	CacheType string  `json:"cache_type,omitempty"`
	CPUMoe    string  `json:"cpu_moe,omitempty"`
	SplitMode string  `json:"split_mode,omitempty"`
	TG        float64 `json:"tg"` // reply speed, tokens per second
	PP        float64 `json:"pp"` // prompt speed, tokens per second
	Failed    string  `json:"failed,omitempty"`
}

// TuneResult is the node's answer.
type TuneResult struct {
	Model     string    `json:"model"`
	Rows      []TuneRow `json:"rows"`                 // the kept settings first, then best first; the defaults are marked by Label "Defaults"
	Improved  bool      `json:"improved"`             // the first row beats the defaults (better)
	Slots     int       `json:"slots"`                // calls at once the node serves well (1 when unknown)
	SlotsNote string    `json:"slots_note,omitempty"` // why, in a few words
	Load      ModelLoad `json:"load"`                 // the settings to save as a profile
	Note      string    `json:"note,omitempty"`
}

// ---- pure helpers (unit tested) ----

type tuneHW struct {
	GPU       bool // a GPU runs the model
	MoeLayers int  // layers whose experts the load keeps in RAM now (0 = none); only for a mixture-of-experts model
	MoeTotal  int  // the model's block count when it is a mixture of experts, else 0
	GPUs      int  // discrete GPUs in this machine: a tensor split is tried from two
	F8        bool // the llama.cpp build has the 8-bit floating point cache (f8_e4m3)
}

// cacheF8 is llama.cpp's 8-bit floating point cache type (new in llama.cpp 1.0). Its --help lists it among the
// cache types, which is how a node tells whether its build has it.
const cacheF8 = "f8_e4m3"

// tuneCand is one thing to time: the settings that differ from the defaults.
type tuneCand struct {
	Label     string
	FlashAttn string
	UBatch    int
	CacheType string
	CPUMoe    string
	SplitMode string
}

// tunePromptTokens picks the test prompt's length from the prompt speed of the first short run: as long as a run can
// read in tunePromptTime, because a batch bigger than the prompt changes nothing (a 128-token prompt could never
// show one). A slow machine gets a shorter prompt, so the whole run still fits its time.
func tunePromptTokens(pp float64) int {
	for n := tunePromptMax; n > tuneProbePrompt; n /= 2 {
		if pp*tunePromptTime >= float64(n) {
			return n
		}
	}
	return tuneProbePrompt
}

// tuneCandidates lists the single-factor variants worth timing on this machine with a test prompt of prompt tokens.
func tuneCandidates(hw tuneHW, prompt int) []tuneCand {
	return slices.DeleteFunc(allTuneCandidates(hw), func(c tuneCand) bool { return c.UBatch > prompt })
}

func allTuneCandidates(hw tuneHW) []tuneCand {
	c := []tuneCand{
		{Label: "Flash attention off", FlashAttn: "off"},
		{Label: "Flash attention on", FlashAttn: "on"},
		{Label: "Batch 1024", UBatch: 1024},
		{Label: "Batch 2048", UBatch: 2048},
		{Label: "8-bit cache", FlashAttn: "on", CacheType: "q8_0"},
	}
	if hw.F8 {
		c = append(c, tuneCand{Label: "8-bit float cache", FlashAttn: "on", CacheType: cacheF8})
	}
	if hw.GPU && hw.GPUs >= 2 {
		c = append(c, tuneCand{Label: "Split each layer across the GPUs", FlashAttn: "on", SplitMode: "tensor"})
	}
	if hw.GPU && hw.MoeTotal > 0 && hw.MoeLayers > 0 {
		seen := map[int]bool{hw.MoeLayers: true}
		for _, v := range []int{hw.MoeLayers / 2, hw.MoeLayers * 3 / 2} {
			v = min(max(v, 0), hw.MoeTotal)
			if seen[v] || v == 0 {
				continue
			}
			seen[v] = true
			c = append(c, tuneCand{Label: fmt.Sprintf("Experts of %d layers in RAM", v), CPUMoe: strconv.Itoa(v)})
		}
	}
	return c
}

// benchArgs builds the llama-bench arguments for the defaults plus cand. llama-bench has no --cpu-moe, so "all" is
// written as the number of the model's layers.
func benchArgs(model, ngl string, prompt int, cand tuneCand, moeBase string, layers int) []string {
	if moeBase == "all" {
		moeBase = strconv.Itoa(layers)
	}
	a := []string{"-m", model, "-ngl", ngl, "-p", strconv.Itoa(prompt), "-n", "32", "-r", "1", "-o", "json"}
	return append(a, candArgs(cand, moeBase)...)
}

// candArgs are the llama.cpp options a candidate sets (the same names llama-bench, llama-batched-bench and llama-server take).
func candArgs(c tuneCand, moeBase string) []string {
	var a []string
	if c.FlashAttn != "" {
		a = append(a, "-fa", c.FlashAttn)
	}
	if c.UBatch > 0 {
		a = append(a, "-ub", strconv.Itoa(c.UBatch))
	}
	if c.CacheType != "" {
		a = append(a, "-ctk", c.CacheType, "-ctv", c.CacheType)
	}
	if c.SplitMode == "tensor" {
		a = append(a, "-sm", "tensor")
	}
	moe := c.CPUMoe
	if moe == "" {
		moe = moeBase
	}
	switch moe {
	case "":
	case "all":
		a = append(a, "--cpu-moe")
	default:
		a = append(a, "--n-cpu-moe", moe)
	}
	return a
}

// parseBenchRows reads llama-bench JSON output: prompt speed and generation speed.
func parseBenchRows(out []byte) (pp, tg float64, err error) {
	if i := bytes.IndexByte(out, '['); i > 0 {
		out = out[i:]
	}
	var rows []struct {
		NPrompt int     `json:"n_prompt"`
		NGen    int     `json:"n_gen"`
		AvgTS   float64 `json:"avg_ts"`
	}
	if err := json.Unmarshal(out, &rows); err != nil {
		return 0, 0, fmt.Errorf("unreadable llama-bench output: %v", err)
	}
	for _, r := range rows {
		switch {
		case r.NGen > 0 && r.NPrompt == 0 && r.AvgTS > 0 && tg == 0:
			tg = r.AvgTS
		case r.NPrompt > 0 && r.NGen == 0 && r.AvgTS > 0 && pp == 0:
			pp = r.AvgTS
		}
	}
	if tg == 0 {
		return 0, 0, errors.New("llama-bench reported no generation speed: load the model once to check that it works here")
	}
	return pp, tg, nil
}

// turnTime is how long a typical turn takes with these speeds: a message to read and a reply to write. Without a
// prompt speed only the reply counts.
func (r TuneRow) turnTime(withPrompt bool) float64 {
	if r.TG <= 0 {
		return math.Inf(1)
	}
	t := tuneTurnReply / r.TG
	if withPrompt {
		t += tuneTurnPrompt / r.PP
	}
	return t
}

// better says whether a beats b clearly: a typical turn is at least 3% faster. So a big gain in prompt speed (the
// wait for the first word) counts too, not only reply speed, but never one that costs over 3% of the reply speed.
func better(a, b TuneRow) bool {
	if a.Failed != "" || a.TG <= 0 {
		return false
	}
	if a.TG < b.TG/tuneMinGain {
		return false
	}
	withPrompt := a.PP > 0 && b.PP > 0
	return b.turnTime(withPrompt) >= a.turnTime(withPrompt)*tuneMinGain
}

// tuneBest is the row with the fastest typical turn among those that clearly beat the defaults, or the defaults.
// Every row is held against the defaults, not against the best so far, so the order they were timed in changes nothing.
func tuneBest(def TuneRow, rows []TuneRow) TuneRow {
	best := def
	for _, r := range rows {
		withPrompt := r.PP > 0 && best.PP > 0
		if better(r, def) && (best.Label == def.Label || r.turnTime(withPrompt) < best.turnTime(withPrompt)) {
			best = r
		}
	}
	return best
}

// combine merges the winning single-factor candidates into one (later factors win ties
// of the same kind); it reports false when nothing beat the defaults.
func combine(base TuneRow, rows []TuneRow) (tuneCand, bool) {
	var out tuneCand
	var labels []string
	// Of the cache types that won (8-bit, 8-bit float), only the fastest goes into the combination.
	bestCache := -1
	for i, r := range rows {
		if better(r, base) && r.CacheType != "" && r.SplitMode == "" && (bestCache < 0 || r.TG > rows[bestCache].TG) {
			bestCache = i
		}
	}
	// Of the batch sizes that won, only the fastest.
	bestBatch := -1
	for i, r := range rows {
		if better(r, base) && r.UBatch > 0 && (bestBatch < 0 || r.turnTime(base.PP > 0 && r.PP > 0) < rows[bestBatch].turnTime(base.PP > 0 && rows[bestBatch].PP > 0)) {
			bestBatch = i
		}
	}
	for i, r := range rows {
		if !better(r, base) || (r.UBatch > 0 && i != bestBatch) || (r.CacheType != "" && r.SplitMode == "" && i != bestCache) {
			continue
		}
		set := false
		if r.FlashAttn != "" && out.FlashAttn == "" {
			out.FlashAttn, set = r.FlashAttn, true
		}
		if r.UBatch > 0 && out.UBatch == 0 {
			out.UBatch, set = r.UBatch, true
		}
		if r.CacheType != "" && out.CacheType == "" {
			out.CacheType, set = r.CacheType, true
			out.FlashAttn = "on" // a compressed cache needs it
		}
		if r.CPUMoe != "" && out.CPUMoe == "" {
			out.CPUMoe, set = r.CPUMoe, true
		}
		if r.SplitMode != "" && out.SplitMode == "" {
			out.SplitMode, set = r.SplitMode, true
			out.FlashAttn = "on"
			out.CacheType = "" // a tensor split cannot use a compressed cache
		}
		if set {
			labels = append(labels, r.Label)
		}
	}
	out.Label = strings.Join(labels, " + ")
	return out, len(labels) > 0
}

type batchPoint struct {
	Calls int
	Total float64 // all calls together, tokens per second
}

// parseBatchedJSONL reads llama-batched-bench's --output-format jsonl lines.
func parseBatchedJSONL(out []byte) []batchPoint {
	var pts []batchPoint
	sc := bufio.NewScanner(bytes.NewReader(out))
	sc.Buffer(make([]byte, 0, 64<<10), 1<<20)
	for sc.Scan() {
		line := strings.TrimSpace(sc.Text())
		if !strings.HasPrefix(line, "{") {
			continue
		}
		var r struct {
			PL      int     `json:"pl"`
			SpeedTG float64 `json:"speed_tg"`
		}
		if json.Unmarshal([]byte(line), &r) == nil && r.PL > 0 && r.SpeedTG > 0 {
			pts = append(pts, batchPoint{r.PL, r.SpeedTG})
		}
	}
	sort.Slice(pts, func(i, j int) bool { return pts[i].Calls < pts[j].Calls })
	return pts
}

// pickSlots chooses how many calls at once to serve: the largest count where the total speed
// still rose by at least 30% over the previous count and every call keeps at least
// max(5 tok/s, half of what one call gets alone). limit caps it (memory).
func pickSlots(pts []batchPoint, limit int) int {
	if len(pts) == 0 || pts[0].Calls != 1 {
		return 1
	}
	single := pts[0].Total
	best := 1
	for i := 1; i < len(pts); i++ {
		p := pts[i]
		if p.Calls > limit {
			break
		}
		per := p.Total / float64(p.Calls)
		if p.Total < pts[i-1].Total*tuneSlotGain || per < max(tuneStreamFloor, single/2) {
			break
		}
		best = p.Calls
	}
	return best
}

// slotLimit is how many calls at once the memory allows: each call's KV cache at ctx tokens
// must fit a third of the memory the cache lives in.
func slotLimit(shape *gguf.Shape, ctx int, cacheType string, mem uint64) int {
	if shape == nil || mem == 0 {
		return tuneSlotMax
	}
	if ctx <= 0 {
		ctx = 8192
	}
	per := float64(shape.KVBytes(ctx)) * kvCacheFactor(cacheType)
	if per <= 0 {
		return tuneSlotMax
	}
	return min(max(int(float64(mem)/3/per), 1), tuneSlotMax)
}

// tuneLayers is how many layers the timing runs put on the graphics card: all of them ("99") when the model fits it. For
// a load llama-server works this out itself, but llama-bench takes the number as it is and ends when the card is full, so
// a model without experts that is bigger than the card could not be timed at all. Experts go to RAM instead (autoMoE).
func tuneLayers(shape *gguf.Shape, weights int64, vram uint64) string {
	if shape == nil || shape.Layers <= 0 || shape.ExpertBytes > 0 || vram == 0 {
		return "99"
	}
	need := float64(gpuWeights(shape, weights) + shape.KVBytes(tunePromptMax+256)) // with the cache of the test prompt
	free := max(float64(vram)*0.9-float64(600<<20), 0)
	if need <= free {
		return "99"
	}
	return strconv.Itoa(int(float64(shape.Layers) * free / need))
}

// ---- node side ----

type tuneState struct {
	mu     sync.Mutex
	cancel context.CancelFunc
}

// tuning says whether a tuning run holds the node.
func (n *Node) tuning() bool {
	n.tune.mu.Lock()
	defer n.tune.mu.Unlock()
	return n.tune.cancel != nil
}

func (n *Node) cancelTune() {
	n.tune.mu.Lock()
	defer n.tune.mu.Unlock()
	if n.tune.cancel != nil {
		n.tune.cancel()
	}
}

func llamaTool(rt *runtimeRecord, name string) string {
	p := filepath.Join(filepath.Dir(rt.ServerPath), name)
	if runtime.GOOS == "windows" {
		p += ".exe"
	}
	return p
}

// runTool runs a llama.cpp tool with a time limit and returns its output.
func runTool(ctx context.Context, tool string, timeout time.Duration, args []string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, tool, args...)
	cmd.Dir = filepath.Dir(tool)
	cmd.Env = llamaEnv(cmd.Dir)
	cmd.WaitDelay = 5 * time.Second
	var errBuf strings.Builder
	cmd.Stderr = &errBuf
	out, err := cmd.Output()
	if ctx.Err() != nil {
		return nil, errors.New("timed out or stopped")
	}
	if err != nil {
		return nil, fmt.Errorf("%v: %s", err, lastLines(errBuf.String(), 2))
	}
	return out, nil
}

// tuneModel runs the grid for one stored model. The node's own model is unloaded for the
// time and loaded again afterwards. It refuses when inference is running.
func (n *Node) tuneModel(args TuneArgs) (*TuneResult, error) {
	if n.ext.attached() {
		return nil, errors.New(engineAttachedMsg)
	}
	errVLLM := errors.New("this node is serving a vLLM model; tuning is for llama.cpp models, so unload it first")
	if n.vllm.holdsCard() {
		return nil, errVLLM
	}
	rt := n.currentRuntime()
	if rt == nil {
		return nil, errors.New("llama.cpp is not installed on this node yet: loading a model from the Models page installs it")
	}
	bench := llamaTool(rt, "llama-bench")
	if _, err := os.Stat(bench); err != nil {
		return nil, errors.New("this llama.cpp build has no llama-bench, so speed cannot be measured: loading a model again installs the newest build, unless one is held under Settings → Updates")
	}
	modelPath, err := n.mainModelPath(args.Model)
	if err != nil {
		return nil, fmt.Errorf("model %s is not on this node: load it from the Models page, which copies it there", args.Model)
	}
	m, err := n.modelManifest(args.Model)
	if err != nil {
		return nil, fmt.Errorf("model %s is not on this node: load it from the Models page, which copies it there", args.Model)
	}
	var weights int64
	for _, f := range m.Files {
		weights += f.Bytes
	}
	l := n.llama
	l.mu.Lock()
	if l.busy > 0 {
		l.mu.Unlock()
		return nil, errAnswering
	}
	var prev *ModelLoad
	if l.srv != nil {
		if l.opts.pooled() {
			l.mu.Unlock()
			return nil, errors.New("this node serves a pooled model: unload it first")
		}
		p := l.askedLocked()
		p.SpecType = ""
		prev = &p
	}
	l.mu.Unlock()
	if prev != nil {
		// what the person asked for, not what the node added on its own (an 8-bit cache, expert layers in RAM)
		if a := n.savedAutoload(); a != nil && a.Name == prev.Name {
			p := *a
			prev = &p
		}
	}
	n.tune.mu.Lock()
	if n.tune.cancel != nil {
		n.tune.mu.Unlock()
		return nil, errors.New("a tuning run is already going")
	}
	ctx, cancel := context.WithTimeout(context.Background(), tuneTotalCap)
	n.tune.cancel = cancel
	n.tune.mu.Unlock()
	defer func() {
		cancel()
		n.tune.mu.Lock()
		n.tune.cancel = nil
		n.tune.mu.Unlock()
		if prev != nil && !n.ext.attached() && !n.vllm.active() { // put the model that was loaded back, with the settings it had (not when a server was attached meanwhile)
			want := l.beginLoad(prev.Name)
			go l.loadAt(*prev, want)
		}
	}()
	if prev != nil {
		want := l.begin()
		if _, err := n.takeGPU(gpuTune, want); err != nil {
			// A request began since the look above, and the model stays. Or a newer load came in, which decides what
			// runs: putting the old model back would replace it.
			prev = nil
			if errors.Is(err, errLoadReplaced) {
				err = errors.New("another load came in")
			}
			return nil, err
		}
	} else {
		n.sd.stopIdle() // it would take memory from what is measured, as would a model that is just being unloaded
		n.waitStopped()
		if n.vllm.holdsCard() { // a load that waited for the same model
			return nil, errVLLM
		}
	}

	hw := detectHardware()
	gpus := hw.checkGPUs()
	ngl := "99"
	if len(gpus) == 0 {
		ngl = "0"
	} else if c := n.currentGPUCheck(gpus); c != nil && c.Slower {
		ngl = "0"
	}
	shape, _ := gguf.ReadShapeFile(modelPath)
	// where the experts go by default, as a normal load would decide
	base := ModelLoad{Name: args.Model, Ctx: args.Ctx, GPULayers: ""}
	var vram uint64
	for _, g := range gpus {
		if g.Vendor != "apple" && g.Backend != "" {
			vram += g.VRAMBytes
		}
	}
	moeBase, layers := "", 0
	tw := tuneHW{GPU: ngl != "0", GPUs: len(discreteGPUs(gpus)), F8: n.f8CacheOK(rt)}
	if ngl != "0" && !integratedOnly(gpus) {
		ngl = tuneLayers(shape, weights, vram)
		tw.GPU = ngl != "0"
	}
	if shape != nil && shape.ExpertBytes > 0 && vram > 0 && ngl != "0" {
		moeBase, layers = autoMoE(shape, weights, base, vram), shape.Layers
		if moeBase != "" && moeBase != "all" {
			tw.MoeLayers, _ = strconv.Atoi(moeBase)
			tw.MoeTotal = shape.Layers
		}
	}
	prompt := tuneProbePrompt
	cands := tuneCandidates(tw, tunePromptMax)
	total := len(cands) + 4 // the first short run, defaults, the combination, the slot test
	step := 0
	say := func(s string) {
		step++
		n.opStatus("model.tune", args.Model, fmt.Sprintf("%s (%d of %d)", s, min(step, total), total), 0, 0, "")
	}
	run := func(c tuneCand, timeout time.Duration) TuneRow {
		row := TuneRow{Label: c.Label, FlashAttn: c.FlashAttn, UBatch: c.UBatch, CacheType: c.CacheType, CPUMoe: c.CPUMoe, SplitMode: c.SplitMode}
		out, err := runTool(ctx, bench, timeout, benchArgs(modelPath, ngl, prompt, c, moeBase, layers))
		if err == nil {
			row.PP, row.TG, err = parseBenchRows(out)
		}
		if err != nil {
			row.Failed = err.Error()
		}
		return row
	}

	say("Finding a test prompt length")
	defRow := run(tuneCand{Label: "Defaults"}, tuneFirstTimeout)
	if prompt = tunePromptTokens(defRow.PP); defRow.Failed == "" && prompt > tuneProbePrompt {
		say("Timing the defaults")
		defRow = run(tuneCand{Label: "Defaults"}, tuneRunTimeout)
	}
	cands = tuneCandidates(tw, prompt)
	total = step + len(cands) + 2
	if defRow.Failed != "" {
		return nil, fmt.Errorf("the first timing run failed: %s", defRow.Failed)
	}
	rows := []TuneRow{defRow}
	var singles []TuneRow
	for _, c := range cands {
		if ctx.Err() != nil {
			break
		}
		say("Timing " + strings.ToLower(c.Label[:1]) + c.Label[1:])
		r := run(c, tuneRunTimeout)
		singles = append(singles, r)
		rows = append(rows, r)
	}
	if ctx.Err() != nil && ctx.Err() != context.DeadlineExceeded {
		return nil, errors.New("stopped")
	}
	if comb, ok := combine(defRow, singles); ok && ctx.Err() == nil {
		say("Timing the best settings together")
		rows = append(rows, run(comb, tuneRunTimeout))
	}
	// the winner: the best timed row that beats the defaults clearly
	best := tuneBest(defRow, rows)
	improved := best.Label != "Defaults"
	win := tuneCand{}
	if improved {
		win = tuneCand{Label: best.Label, FlashAttn: best.FlashAttn, UBatch: best.UBatch, CacheType: best.CacheType, CPUMoe: best.CPUMoe, SplitMode: best.SplitMode}
	}
	res := &TuneResult{Model: args.Model, Improved: improved, Slots: 1}
	sort.SliceStable(rows, func(i, j int) bool {
		if (rows[i].Failed == "") != (rows[j].Failed == "") {
			return rows[i].Failed == ""
		}
		if w := best.Label; (rows[i].Label == w) != (rows[j].Label == w) { // the settings kept come first
			return rows[i].Label == w
		}
		return rows[i].turnTime(rows[i].PP > 0) < rows[j].turnTime(rows[j].PP > 0)
	})
	res.Rows = rows
	res.Load = ModelLoad{Name: args.Model, Ctx: args.Ctx, FlashAttn: win.FlashAttn, CacheType: win.CacheType, CPUMoe: win.CPUMoe, SplitMode: win.SplitMode}
	if win.UBatch > 0 && win.UBatch != 512 {
		res.Load.ExtraArgs = []string{"-ub", strconv.Itoa(win.UBatch)}
	}
	if win.CPUMoe == "" && moeBase != "" {
		res.Load.CPUMoe = moeBase
	}

	// how many calls at once
	if ctx.Err() == nil {
		say("Timing several calls at once")
		res.Slots, res.SlotsNote = n.tuneSlots(ctx, rt, modelPath, ngl, win, moeBase, shape, args.Ctx, hw.RAMBytes, vram)
	} else {
		res.SlotsNote = "not tested: out of time"
	}
	if ctx.Err() == context.Canceled {
		return nil, errors.New("stopped")
	}
	res.Load.Parallel = res.Slots
	if ctx.Err() == context.DeadlineExceeded {
		res.Note = "Stopped early after 15 minutes; the best result so far is shown."
	}
	return res, nil
}

// tuneSlots times 1, 2, 4 and 8 calls at once with the winning settings.
func (n *Node) tuneSlots(ctx context.Context, rt *runtimeRecord, modelPath, ngl string, win tuneCand, moeBase string, shape *gguf.Shape, ctxLen int, ram, vram uint64) (int, string) {
	tool := llamaTool(rt, "llama-batched-bench")
	if _, err := os.Stat(tool); err != nil {
		return 1, "this llama.cpp build has no llama-batched-bench"
	}
	a := []string{"-m", modelPath, "-ngl", ngl, "-c", "2048", "-npp", "128", "-ntg", "32", "-npl", "1,2,4,8", "--output-format", "jsonl"}
	a = append(a, candArgs(win, moeBase)...)
	out, err := runTool(ctx, tool, tuneRunTimeout, a)
	if err != nil {
		return 1, "the timing failed: " + shortErr(err)
	}
	pts := parseBatchedJSONL(out)
	mem := ram
	if ngl != "0" && vram > 0 {
		mem = vram
	}
	limit := slotLimit(shape, ctxLen, win.CacheType, mem)
	slots := pickSlots(pts, limit)
	note := fmt.Sprintf("memory allows %d", limit)
	if len(pts) > 0 {
		note = fmt.Sprintf("one call alone %.0f tok/s", pts[0].Total)
		for _, p := range pts {
			if p.Calls == slots {
				note += fmt.Sprintf("; %d at once %.0f tok/s each", slots, p.Total/float64(slots))
			}
		}
	}
	return slots, note
}

func (n *Node) answerTune(raw json.RawMessage) (any, error) {
	var a TuneArgs
	if json.Unmarshal(raw, &a) != nil || a.Model == "" || !validName(a.Model) {
		return nil, errors.New("no model named")
	}
	res, err := n.tuneModel(a)
	if err != nil {
		log.Printf("tuning %s did not finish; its settings are unchanged: %v", a.Model, explainErr(err))
		n.opStatus("model.tune", a.Model, "failed", 0, 0, err.Error())
		return nil, err
	}
	n.opStatus("model.tune", a.Model, "done", 0, 0, "")
	return res, nil
}
