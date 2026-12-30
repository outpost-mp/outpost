package main

// Node benchmarks and smart routing (roadmap row 5).
//
// Each node with a loaded model gets a short benchmark once the model is ready;
// real subtasks then refine its speed figure. Models have a tier (Small, Medium,
// Large) and plan subtasks a difficulty (easy, normal, hard). chooseNodeSteered and
// pickReviewer turn those into placement decisions and are pure so they can be
// tested without a cluster.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Model tiers. Higher is stronger.
const (
	tierSmall  = 1
	tierMedium = 2
	tierLarge  = 3
)

// hardWait is how long a hard subtask waits for the strongest model to be free
// before it takes any free node.
const hardWait = 2 * time.Minute

// weakWait is how long a normal or hard subtask waits for a busy large model when only small ones are free. With three
// tasks at once on the lab, a 0.5b model got main program files because the 35b was planning for another task, and the
// repairs took far longer than the wait would have.
const weakWait = 10 * time.Minute

func tierName(t int) string {
	switch t {
	case tierSmall:
		return "small"
	case tierMedium:
		return "medium"
	case tierLarge:
		return "large"
	}
	return ""
}

// tierFromName parses "small", "medium" or "large" (any case); 0 if unknown.
func tierFromName(s string) int {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "small":
		return tierSmall
	case "medium":
		return tierMedium
	case "large":
		return tierLarge
	}
	return 0
}

var paramsRe = regexp.MustCompile(`(?i)(?:^|[^a-z0-9.])(\d+(?:\.\d+)?)b(?:[^a-z]|$)`)

// guessTier estimates a model's strength from the parameter count in its name
// (30b, 3.2b ...), or from its file size when the name has none (a Q4 file is
// roughly 0.6 GB per billion parameters).
func guessTier(name string, bytes int64) int {
	params := guessParams(name, bytes)
	switch {
	case params == 0:
		return tierMedium
	case params < 9:
		return tierSmall
	case params < 25:
		return tierMedium
	}
	return tierLarge
}

// guessParams is the model's size in billions of parameters, 0 when unknown.
func guessParams(name string, bytes int64) (params float64) {
	if m := paramsRe.FindStringSubmatch(name); m != nil {
		params, _ = strconv.ParseFloat(m[1], 64)
	} else if bytes > 0 {
		params = float64(bytes) / 0.6e9
	}
	return params
}

// normDifficulty maps the planner's tag to easy, normal or hard (default normal).
func normDifficulty(s string) string {
	switch strings.ToLower(strings.TrimSpace(s)) {
	case "easy":
		return "easy"
	case "hard":
		return "hard"
	}
	return "normal"
}

// NodeBench is a node's measured speed with its current model.
type NodeBench struct {
	Model     string    `json:"model"`
	GenTPS    float64   `json:"gen_tps"`              // generation speed from the benchmark
	PromptTPS float64   `json:"prompt_tps,omitempty"` // rough prompt speed from the benchmark
	TokPerSec float64   `json:"tok_per_s"`            // rolling average, seeded by the benchmark and updated by real subtasks
	Samples   int       `json:"samples"`              // real subtasks in the average
	At        time.Time `json:"at"`
	Light     bool      `json:"light,omitempty"` // measured with the small benchmark
}

// nodeScore is what routing knows about a worker.
type nodeScore struct {
	ID    string
	Tier  int
	Speed float64 // tokens per second, 0 if unknown
	Read  float64 // prompt tokens read per second, 0 if not measured
	// From the scorecard (scorecard.go): the loaded model and how often its
	// subtasks in the task's language came out clean. Only counts once CleanN
	// reaches scoreMinSubtasks; the zero value means "no data" and changes nothing.
	Model  string
	Clean  float64
	CleanN int
	Tiny   bool // under tinyParams, and no tier set by hand
	NoGPU  bool // its model runs on the processor because the node's graphics card cannot be found or used
}

// tinyParams (billions) is below what writes or reviews project files usefully. On the lab a 0.5b and a 2b model left out
// options the plan named, failed most answers and approved faulty files, and one subtask of theirs spoils a whole task.
const tinyParams = 3

// withoutTiny leaves tiny models out when a medium or large one is ready, busy or not. Before that it leaves out a node
// that lost its graphics card when another node is ready whose model is not tiny: on the lab one such node took up to 29
// minutes for an answer.
func withoutTiny(ns []nodeScore) []nodeScore {
	if slices.ContainsFunc(ns, func(n nodeScore) bool { return !n.NoGPU && !n.Tiny }) {
		ns = slices.DeleteFunc(slices.Clone(ns), func(n nodeScore) bool { return n.NoGPU })
	}
	if !slices.ContainsFunc(ns, func(n nodeScore) bool { return n.Tier >= tierMedium }) {
		return ns
	}
	return slices.DeleteFunc(slices.Clone(ns), func(n nodeScore) bool { return n.Tiny })
}

// centered moves the clean rates so that the average of the ready models with enough data counts as 0.5. A subtask counts
// as clean only when the whole task's tests passed at once, which is rare with local models: measured against a fixed half,
// every model with data lost to any model without.
func centered(ns, all []nodeScore) []nodeScore {
	sum, n := 0.0, 0
	for _, s := range all {
		if s.CleanN >= scoreMinSubtasks {
			sum, n = sum+s.Clean, n+1
		}
	}
	if n == 0 {
		return ns
	}
	out := slices.Clone(ns)
	for i := range out {
		out[i].Clean = min(1, max(0, 0.5+out[i].Clean-sum/float64(n)))
	}
	return out
}

// steer is how far the scorecard moves a node's strength: up to one tier either
// way (a model at 0.5, which is the average of the ready ones after centered, gets 0), and 0 without enough data.
func (n nodeScore) steer() float64 {
	if n.CleanN < scoreMinSubtasks {
		return 0
	}
	return 2 * (n.Clean - 0.5)
}

// strength is the tier plus the scorecard's nudge.
func (n nodeScore) strength() float64 { return float64(n.Tier) + n.steer() }

// withoutScores is the node as routing saw it before the scorecard.
func (n nodeScore) withoutScores() nodeScore { n.Clean, n.CleanN = 0, 0; return n }

func betterNode(a, b nodeScore) bool { // stronger tier, then faster, then ID
	if a.Tier != b.Tier {
		return a.Tier > b.Tier
	}
	if a.Speed != b.Speed {
		return a.Speed > b.Speed
	}
	return a.ID < b.ID
}

func stripScores(ns []nodeScore) []nodeScore {
	out := make([]nodeScore, len(ns))
	for i, n := range ns {
		out[i] = n.withoutScores()
	}
	return out
}

func bestOf(ns []nodeScore, better func(a, b nodeScore) bool) string {
	if len(ns) == 0 {
		return ""
	}
	sorted := append([]nodeScore(nil), ns...)
	sort.Slice(sorted, func(i, j int) bool { return better(sorted[i], sorted[j]) })
	return sorted[0].ID
}

// muchWeaker says whether the best free model is two size classes below the best ready one.
func muchWeaker(free, all []nodeScore) bool {
	topFree, topAll := 0, 0
	for _, n := range free {
		topFree = max(topFree, n.Tier)
	}
	for _, n := range all {
		topAll = max(topAll, n.Tier)
	}
	return topAll-topFree >= 2
}

// chooseNodeWhy returns the pick and what it would have been without the
// scorecard, so the task log can say when the scorecard changed the outcome.
func chooseNodeWhy(difficulty string, free, all []nodeScore, waited time.Duration) (node, plain string) {
	node = chooseNodeSteered(difficulty, free, all, waited, true)
	plain = chooseNodeSteered(difficulty, free, all, waited, false)
	return
}

// chooseNodeSteered picks the node for a subtask from the free workers, or "" to wait.
// all is every ready worker, busy or not; waited is how long the subtask has
// been ready. steered false ignores the scorecard.
func chooseNodeSteered(difficulty string, free, all []nodeScore, waited time.Duration, steered bool) string {
	if len(free) == 0 {
		return ""
	}
	if !steered {
		free = stripScores(free)
		all = stripScores(all)
	} else {
		free, all = centered(free, all), centered(all, all)
	}
	if difficulty != "easy" && waited < weakWait && muchWeaker(free, all) {
		return ""
	}
	switch difficulty {
	case "hard":
		bestFree, bestAll := -1e9, -1e9
		for _, n := range free {
			bestFree = max(bestFree, n.strength())
		}
		for _, n := range all {
			bestAll = max(bestAll, n.strength())
		}
		if bestFree < bestAll && waited < hardWait {
			return ""
		}
		return bestOf(free, func(a, b nodeScore) bool {
			if a.strength() != b.strength() {
				return a.strength() > b.strength()
			}
			return betterNode(a, b)
		})
	case "easy":
		// Fastest free node; on equal speed the weaker one, so strong nodes stay free.
		// A model with a poor clean rate counts as slower, a good one as faster.
		eff := func(n nodeScore) float64 {
			if n.CleanN < scoreMinSubtasks {
				return n.Speed
			}
			return n.Speed * (0.5 + n.Clean)
		}
		return bestOf(free, func(a, b nodeScore) bool {
			if eff(a) != eff(b) {
				return eff(a) > eff(b)
			}
			if a.Tier != b.Tier {
				return a.Tier < b.Tier
			}
			return a.ID < b.ID
		})
	}
	// Normal: tier counts most and speed breaks ties. Speed is worth up to 1.5 tiers, on purpose more than one and less
	// than two: the fastest free node beats one a tier up that has less than a third of its speed, and none beats one
	// two tiers up.
	maxSpeed := 0.0
	for _, n := range free {
		if n.Speed > maxSpeed {
			maxSpeed = n.Speed
		}
	}
	score := func(n nodeScore) float64 {
		s := n.strength()
		if maxSpeed > 0 {
			s += 1.5 * n.Speed / maxSpeed
		}
		return s
	}
	best := free[0]
	for _, n := range free[1:] {
		if score(n) > score(best) || score(n) == score(best) && n.ID < best.ID {
			best = n
		}
	}
	return best.ID
}

// pickReviewer chooses a reviewer among the free nodes other than the writer:
// one at least as strong as the writer when there is one (the fastest of them),
// otherwise the best free node that may review it.
func pickReviewer(writer nodeScore, free []nodeScore) string {
	var strong, may []nodeScore
	for _, n := range free {
		if mayReview(writer, n) {
			may = append(may, n)
		}
		if n.Tier >= writer.Tier {
			strong = append(strong, n)
		}
	}
	if len(strong) > 0 {
		// A review or a judgement is mostly reading: the whole prompt for a short answer. A node can write faster
		// and read far slower than another (on the lab the faster writer took 6 to 11 minutes for a review, the
		// other 1 to 2). By reading speed only when all of them have one, so the order stays consistent.
		byRead := !slices.ContainsFunc(strong, func(n nodeScore) bool { return n.Read <= 0 })
		return bestOf(strong, func(a, b nodeScore) bool {
			if byRead && a.Read != b.Read {
				return a.Read > b.Read
			}
			if a.Speed != b.Speed {
				return a.Speed > b.Speed
			}
			return a.ID < b.ID
		})
	}
	return bestOf(may, betterNode)
}

// mayReview keeps a small model from reviewing a large one's work. On the lab a 0.5b model "reviewed" what a 35b had
// written: in 8 of 9 tasks it gave an unusable answer, and one it does give replaces the better version.
func mayReview(writer, reviewer nodeScore) bool { return reviewer.Tier >= writer.Tier-1 }

// scoreNodes describes the given workers for routing.
func (c *Controller) scoreNodes(ids []string) []nodeScore {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]nodeScore, 0, len(ids))
	for _, id := range ids {
		out = append(out, c.scoreLocked(id))
	}
	return out
}

// scoreNodesLang is scoreNodes plus the scorecard's clean rate for each node's
// loaded model in the task's language (lang as in Plan.Language).
func (c *Controller) scoreNodesLang(ids []string, lang string) []nodeScore {
	out := c.scoreNodes(ids) // takes and releases c.mu; the scorecard has its own lock and the two are never held together
	models := make([]string, 0, len(out))
	for _, n := range out {
		if n.Model != "" {
			models = append(models, n.Model)
		}
	}
	rates := c.cleanRates(models, lang)
	for i := range out {
		if r, ok := rates[out[i].Model]; ok && r.Subtasks > 0 {
			out[i].Clean, out[i].CleanN = float64(r.Clean)/float64(r.Subtasks), r.Subtasks
		}
	}
	return out
}

func (c *Controller) scoreLocked(id string) nodeScore {
	s := nodeScore{ID: id, Tier: tierMedium}
	hb := c.peekLiveLocked(id).hb
	if hb == nil || hb.LoadedModel == "" {
		return s
	}
	s.Model = hb.LoadedModel
	s.Tier = c.modelTierLocked(hb.LoadedModel, c.loadedModelBytesLocked(id))
	if m := c.models[hb.LoadedModel]; m == nil || tierFromName(m.Tier) == 0 {
		p := guessParams(hb.LoadedModel, c.loadedModelBytesLocked(id))
		s.Tiny = p > 0 && p < tinyParams
	}
	_, s.Speed = c.speedLocked(id)
	if n := c.nodes[id]; n != nil {
		s.Read = n.ReadTPS[hb.LoadedModel]
	}
	if c.lostGPULocked(id) {
		s.NoGPU, s.Speed, s.Read = true, 0, 0 // the measured speeds were the card's
	}
	return s
}

// lostGPULocked says whether the node's model runs on the processor because a card in it cannot be used. A card that is
// merely gone does not count: it may have been taken out on purpose. c.mu must be held.
func (c *Controller) lostGPULocked(id string) bool {
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	return n != nil && n.Hello != nil && n.Hello.GPUTrouble != "" && hb != nil && hb.RunsWithoutGPU &&
		(n.LoadPrefs == nil || n.LoadPrefs.GPULayers != "0") // the processor was asked for: nothing is lost
}

// speedLocked is the node's loaded model and its measured tokens per second with it, 0 when unknown.
func (c *Controller) speedLocked(id string) (model string, speed float64) {
	hb := c.peekLiveLocked(id).hb
	if hb == nil || hb.LoadedModel == "" {
		return "", 0
	}
	if n := c.nodes[id]; n != nil && n.Bench != nil && n.Bench.Model == hb.LoadedModel {
		speed = n.Bench.TokPerSec
	}
	return hb.LoadedModel, speed
}

// modelTierLocked is the tier set on the Models tab, or the guess.
func (c *Controller) modelTierLocked(name string, bytes int64) int {
	if m := c.models[name]; m != nil {
		if t := tierFromName(m.Tier); t != 0 {
			return t
		}
	}
	return guessTier(name, bytes)
}

func (c *Controller) isReserved(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.peekLiveLocked(id).reserved >= c.slotsLocked(id)
}

func (c *Controller) freeScores(scores []nodeScore, skip string) []nodeScore {
	var free []nodeScore
	for _, s := range scores {
		if s.ID != skip && !c.isReserved(s.ID) {
			free = append(free, s)
		}
	}
	return free
}

// recordSpeed folds a real subtask's tokens per second into the node's figure.
func (c *Controller) recordSpeed(id string, tps float64) {
	if tps <= 0 {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	if n == nil || hb == nil || hb.LoadedModel == "" {
		return
	}
	if n.Bench == nil || n.Bench.Model != hb.LoadedModel {
		n.Bench = &NodeBench{Model: hb.LoadedModel, TokPerSec: tps, At: time.Now()}
	} else if n.Bench.Samples == 0 && n.Bench.GenTPS == 0 {
		n.Bench.TokPerSec = tps
	} else {
		n.Bench.TokPerSec = 0.7*n.Bench.TokPerSec + 0.3*tps
	}
	n.Bench.Samples++
	c.saveNodesSoonLocked() // this runs after every model call, and saving at once would hold c.mu for the whole node list
}

// ---------- benchmark ----------

const (
	benchRetry    = 10 * time.Minute // from the first automatic attempt for one node and model to the next; see benchTry
	benchRetryMax = 24 * time.Hour
	benchTimeout  = 10 * time.Minute
)

// BenchFail records why the last benchmark of a model did not finish.
type BenchFail struct {
	Model string    `json:"model"`
	Error string    `json:"error"`
	At    time.Time `json:"at"`
}

// benchTry is when a node and model were last tried and how long to leave them alone after it: twice as long after each
// attempt. A benchmark that never works would otherwise keep an unused node busy for as long as the model is loaded.
type benchTry struct {
	at   time.Time
	wait time.Duration
}

func (t benchTry) due(now time.Time) bool { return isDue(t.at, now, t.wait) }

func (t benchTry) next(now time.Time) benchTry {
	return benchTry{now, min(max(2*t.wait, benchRetry), benchRetryMax)}
}

// benchLoop benchmarks nodes whose model has not been measured yet.
func (c *Controller) benchLoop() {
	c.mu.Lock()
	for _, n := range c.nodes {
		n.Benching = false // a flag saved by an earlier run of the controller
	}
	c.mu.Unlock()
	tried := map[string]benchTry{} // by node|model
	for range time.Tick(20 * time.Second) {
		var todo []string
		c.mu.Lock()
		for id, lv := range c.lives {
			if lv.conn == nil {
				continue
			}
			hb := c.peekLiveLocked(id).hb
			if hb == nil || hb.LoadedModel == "" {
				continue
			}
			if n := c.nodes[id]; n != nil && n.Bench != nil && n.Bench.Model == hb.LoadedModel {
				continue
			}
			key := id + "|" + hb.LoadedModel
			if !tried[key].due(time.Now()) {
				continue
			}
			if c.benchBlockedLocked(id) != "" {
				continue
			}
			tried[key] = tried[key].next(time.Now())
			todo = append(todo, id)
		}
		c.mu.Unlock()
		for _, id := range todo {
			_ = c.startBenchmark(id)
		}
	}
}

// benchBlockedLocked says why a node cannot be benchmarked now ("" if it can).
func (c *Controller) benchBlockedLocked(id string) string {
	hb := c.peekLiveLocked(id).hb
	switch {
	case c.peekLiveLocked(id).conn == nil || hb == nil:
		return "the node is offline"
	case hb.Paused:
		return pausedText(hb)
	case hb.LoadedModel == "" || !hb.InferenceRdy:
		return "no model is ready on the node"
	case hb.InferenceBusy != 0 || c.peekLiveLocked(id).reserved > 0 || c.setupOnLocked(id):
		return "the node is busy"
	}
	if n := c.nodes[id]; n != nil && n.Benching {
		return "a benchmark is already running"
	}
	// A pooled model reads its prompt across the network: a benchmark there takes
	// minutes, measures the pool rather than the node, and would keep chat out.
	if n := c.nodes[id]; n != nil && len(n.Pool) > 0 {
		return "the node serves a pooled model"
	}
	if c.lendingToLocked(id) != "" {
		return "the node is lending its memory to a pool"
	}
	return ""
}

// startBenchmark runs a benchmark on the node in the background.
func (c *Controller) startBenchmark(id string) error {
	c.mu.Lock()
	if why := c.benchBlockedLocked(id); why != "" {
		c.mu.Unlock()
		return errors.New(why)
	}
	n := c.nodes[id]
	if n == nil {
		c.mu.Unlock()
		return errors.New(gone("node"))
	}
	c.liveLocked(id).reserved = exclusive
	n.Benching = true
	c.mu.Unlock()
	go func() {
		defer c.benchDone(id)
		c.benchmarkNode(context.Background(), id)
	}()
	return nil
}

// benchDone frees the node after a benchmark, however it ended. benchmarkNode
// returns early when the model was unloaded meanwhile; without this the node
// stayed "a benchmark is already running" until the controller restarted.
func (c *Controller) benchDone(id string) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("benchDone", p)()
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	c.peekLiveLocked(id).reserved = 0
	if n := c.nodes[id]; n != nil {
		n.Benching = false
	}
}

// lightBench says whether to use the small benchmark: after a failure on this
// model, and on CPU-only nodes with few threads, where the full one can take minutes.
func lightBench(n *NodeRec, model string) bool {
	if n.BenchFail != nil && n.BenchFail.Model == model {
		return true
	}
	return n.Hello != nil && len(n.Hello.GPUs) == 0 && n.Hello.CPU.Threads > 0 && n.Hello.CPU.Threads <= 8
}

func benchPromptFor(light bool) (string, int) {
	if light {
		return strings.Repeat("The quick brown fox jumps over the lazy dog while the cluster hums quietly. ", 18) +
			"\n\nIn about 50 words, describe how a hash map works.", 64
	}
	return strings.Repeat("The quick brown fox jumps over the lazy dog while the cluster hums quietly. ", 75) +
		"\n\nIn about 200 words, describe how a hash map works.", 256
}

func (c *Controller) benchmarkNode(ctx context.Context, id string) {
	c.mu.Lock()
	hb, n := c.peekLiveLocked(id).hb, c.nodes[id]
	model, light := "", false
	if hb != nil && n != nil {
		model, light = hb.LoadedModel, lightBench(n, hb.LoadedModel)
	}
	c.mu.Unlock()
	if model == "" {
		return
	}
	fail := func(msg string) {
		c.mu.Lock()
		if n := c.nodes[id]; n != nil {
			n.Benching = false
			n.BenchFail = &BenchFail{Model: model, Error: msg, At: time.Now()}
			c.saveNodesSoonLocked()
		}
		c.mu.Unlock()
	}
	prompt, maxTok := benchPromptFor(light)
	temp := 0.0
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: prompt}},
		Params: InferenceParams{Temperature: &temp, MaxTokens: maxTok}}
	start := time.Now()
	out, err := c.runInferenceJob(ctx, id, spec, "Benchmark", benchTimeout)
	if err != nil {
		fail(err.Error())
		return
	}
	if out.TokensPerSec <= 0 {
		fail("the model answered too little to measure a speed")
		return
	}
	b := &NodeBench{Model: model, GenTPS: out.TokensPerSec, TokPerSec: out.TokensPerSec, At: time.Now(), Light: light}
	// Whatever time was not spent generating went to reading the prompt.
	if gen := float64(out.OutputTokens) / out.TokensPerSec; out.PromptTokens > 0 {
		if p := time.Since(start).Seconds() - gen; p > 0.05 {
			b.PromptTPS = float64(out.PromptTokens) / p
		}
	}
	c.mu.Lock()
	if n := c.nodes[id]; n != nil {
		n.Bench, n.BenchFail, n.Benching = b, nil, false
		c.saveNodesSoonLocked() // every node may be measured at the same time
	}
	c.mu.Unlock()
}

// handleBenchmarkNode re-runs a node's benchmark now.
func (c *Controller) handleBenchmarkNode(w http.ResponseWriter, r *http.Request) {
	if err := c.startBenchmark(r.PathValue("id")); err != nil {
		writeJSON(w, 409, map[string]string{"error": "Cannot benchmark now: " + err.Error() + "."})
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// handleGPURecheck makes a node forget its GPU speed check; it runs again on the next load.
func (c *Controller) handleGPURecheck(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	nc := c.peekLiveLocked(r.PathValue("id")).conn
	c.mu.Unlock()
	if nc == nil {
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	if c.tooOld(r.PathValue("id"), sinceRecheck) {
		writeJSON(w, 409, map[string]string{"error": "this node runs an older Outpost that does not measure its GPU: update it on the Nodes page first"})
		return
	}
	if err := nc.send("gpu.recheck", struct{}{}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// ---------- API ----------

// handleSetModelTier sets a model's tier ("small", "medium", "large") or clears it ("").
func (c *Controller) handleSetModelTier(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	var req struct {
		Tier string `json:"tier"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if req.Tier != "" && tierFromName(req.Tier) == 0 {
		writeJSON(w, 400, map[string]string{"error": "tier must be small, medium or large"})
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	m.Tier = strings.ToLower(req.Tier)
	c.saveModelLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleSetModelKind sets the type of a model that is not in the catalog ("chat", "embedding", "rerank", "speech",
// "decision") or clears it (""), which goes by the name again.
func (c *Controller) handleSetModelKind(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	var req struct {
		Kind string `json:"kind"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if !validKind(req.Kind) {
		writeJSON(w, 400, map[string]string{"error": msgBadKind})
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	switch {
	case !ok:
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	case catalogEntry(m.Name) != nil || m.Format != "":
		writeJSON(w, 409, map[string]string{"error": "the type of this model is fixed: only a GGUF model that is not in the catalog can be given one"})
		return
	}
	m.Kind = req.Kind
	c.saveModelLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// handleSetDifficulty changes a subtask's difficulty while the plan awaits approval.
func (c *Controller) handleSetDifficulty(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	var req struct {
		Subtask    string `json:"subtask"`
		Difficulty string `json:"difficulty"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Status != "awaiting_approval" || t.Plan == nil {
		writeJSON(w, 409, map[string]string{"error": "the plan can only be changed before you approve it"})
		return
	}
	d := normDifficulty(req.Difficulty)
	found := false
	set := func(p *Plan) {
		for i := range p.Subtasks {
			if p.Subtasks[i].ID == req.Subtask {
				p.Subtasks[i].Difficulty = d
				found = true
			}
		}
	}
	set(t.Plan)
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if t.Messages[i].Kind == "plan" && t.Messages[i].Plan != nil {
			set(t.Messages[i].Plan)
			break
		}
	}
	if !found {
		writeJSON(w, 404, map[string]string{"error": gone("subtask")})
		return
	}
	t.saveLocked()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func scoreOf(ns []nodeScore, id string) nodeScore {
	for _, n := range ns {
		if n.ID == id {
			return n
		}
	}
	return nodeScore{ID: id}
}

// scorecardNote is the task log line for a pick the scorecard changed.
func scorecardNote(subtask string, got, plain nodeScore, lang string, label func(id string) string) string {
	desc := func(n nodeScore) string {
		if n.CleanN < scoreMinSubtasks {
			return fmt.Sprintf("%s (%s, no scorecard data yet)", label(n.ID), n.Model)
		}
		return fmt.Sprintf("%s (%s, clean on %d%% of %d %s subtasks)", label(n.ID), n.Model, int(n.Clean*100+0.5), n.CleanN, lang)
	}
	return fmt.Sprintf("Scorecard: %s went to %s instead of %s.", subtask, desc(got), desc(plain))
}
