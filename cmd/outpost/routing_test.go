package main

import (
	"testing"
	"time"
)

func TestGuessTier(t *testing.T) {
	cases := []struct {
		name  string
		bytes int64
		want  int
	}{
		{"llama-3.2-3b-instruct-q4km", 0, tierSmall},
		{"qwen2.5-coder-14b-q4km", 0, tierMedium},
		{"qwen3-coder-30b-a3b-q4km", 0, tierLarge},
		{"gemma-4-26b-a4b-q4km", 0, tierLarge},
		{"mystery-model", 2_000_000_000, tierSmall},
		{"mystery-model", 9_000_000_000, tierMedium},
		{"mystery-model", 40_000_000_000, tierLarge},
		{"mystery-model", 0, tierMedium},
	}
	for _, tc := range cases {
		if got := guessTier(tc.name, tc.bytes); got != tc.want {
			t.Errorf("guessTier(%q, %d) = %d, want %d", tc.name, tc.bytes, got, tc.want)
		}
	}
}

func TestNormDifficulty(t *testing.T) {
	for in, want := range map[string]string{"Hard": "hard", " easy ": "easy", "": "normal", "weird": "normal"} {
		if got := normDifficulty(in); got != want {
			t.Errorf("normDifficulty(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChooseNodeHard(t *testing.T) {
	big := nodeScore{ID: "big", Tier: tierLarge, Speed: 10}
	small := nodeScore{ID: "small", Tier: tierSmall, Speed: 80}
	all := []nodeScore{big, small}
	if got := chooseNodeSteered("hard", []nodeScore{small}, all, time.Second, true); got != "" {
		t.Errorf("hard should wait for the strong node, got %q", got)
	}
	if got := chooseNodeSteered("hard", []nodeScore{small}, all, weakWait, true); got != "small" {
		t.Errorf("hard should take any free node after the wait, got %q", got)
	}
	medium := nodeScore{ID: "medium", Tier: tierMedium, Speed: 20}
	if got := chooseNodeSteered("hard", []nodeScore{medium}, append(all, medium), 3*time.Minute, true); got != "medium" {
		t.Errorf("a medium model is good enough after the short wait, got %q", got)
	}
	if got := chooseNodeSteered("hard", []nodeScore{big, small}, all, 0, true); got != "big" {
		t.Errorf("hard should take the strongest free node, got %q", got)
	}
}

func TestChooseNodeEasyAndNormal(t *testing.T) {
	big := nodeScore{ID: "big", Tier: tierLarge, Speed: 10}
	small := nodeScore{ID: "small", Tier: tierSmall, Speed: 80}
	all := []nodeScore{big, small}
	if got := chooseNodeSteered("normal", []nodeScore{small}, all, 5*time.Minute, true); got != "" {
		t.Errorf("normal work should not go to a small model while a large one is only busy, got %q", got)
	}
	if got := chooseNodeSteered("normal", []nodeScore{small}, all, weakWait, true); got != "small" {
		t.Errorf("but not wait forever, got %q", got)
	}
	if got := chooseNodeSteered("normal", []nodeScore{small}, []nodeScore{small}, 0, true); got != "small" {
		t.Errorf("only small models: no wait, got %q", got)
	}
	if got := chooseNodeSteered("easy", []nodeScore{small}, all, 0, true); got != "small" {
		t.Errorf("easy work never waits, got %q", got)
	}
	if got := chooseNodeSteered("easy", all, all, 0, true); got != "small" {
		t.Errorf("easy should take the fastest node, got %q", got)
	}
	if got := chooseNodeSteered("normal", all, all, 0, true); got != "big" {
		t.Errorf("normal should favour the stronger tier, got %q", got)
	}
	// A fast medium node beats a very slow large one.
	med := nodeScore{ID: "med", Tier: tierMedium, Speed: 50}
	slowLarge := nodeScore{ID: "slow", Tier: tierLarge, Speed: 2}
	if got := chooseNodeSteered("normal", []nodeScore{med, slowLarge}, nil, 0, true); got != "med" {
		t.Errorf("normal should weigh speed too, got %q", got)
	}
	// No speeds known: the tier decides.
	if got := chooseNodeSteered("normal", []nodeScore{{ID: "a", Tier: tierSmall}, {ID: "b", Tier: tierMedium}}, nil, 0, true); got != "b" {
		t.Errorf("got %q", got)
	}
	if got := chooseNodeSteered("easy", nil, all, 0, true); got != "" {
		t.Errorf("no free node should return empty, got %q", got)
	}
}

func TestPickReviewer(t *testing.T) {
	writer := nodeScore{ID: "w", Tier: tierMedium, Speed: 20}
	weak := nodeScore{ID: "weak", Tier: tierSmall, Speed: 90}
	strong := nodeScore{ID: "strong", Tier: tierLarge, Speed: 10}
	same := nodeScore{ID: "same", Tier: tierMedium, Speed: 30}
	if got := pickReviewer(writer, []nodeScore{weak, strong, same}); got != "same" {
		t.Errorf("want the fastest node at least as strong, got %q", got)
	}
	// Reading decides when it is known for all of them, writing speed until then.
	quick := nodeScore{ID: "quickwrite", Tier: tierMedium, Speed: 12, Read: 30}
	reader := nodeScore{ID: "reader", Tier: tierMedium, Speed: 10, Read: 200}
	if got := pickReviewer(writer, []nodeScore{quick, reader}); got != "reader" {
		t.Errorf("want the faster reader, got %q", got)
	}
	if got := pickReviewer(writer, []nodeScore{quick, reader, same}); got != "same" {
		t.Errorf("one without a reading speed: writing speed decides, got %q", got)
	}
	if got := pickReviewer(writer, []nodeScore{weak}); got != "weak" {
		t.Errorf("want fallback to any free node, got %q", got)
	}
	if got := pickReviewer(strong, []nodeScore{weak}); got != "" {
		t.Errorf("a small model must not review a large one's work, got %q", got)
	}
	if got := pickReviewer(strong, []nodeScore{weak, same}); got != "same" {
		t.Errorf("got %q", got)
	}
	if got := pickReviewer(writer, nil); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestRecordSpeed(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {ID: "n"}}, lives: hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m"}}), dataDir: t.TempDir()}
	c.recordSpeed("n", 20)
	if b := c.nodes["n"].Bench; b == nil || b.TokPerSec != 20 {
		t.Fatalf("first sample should seed the figure: %+v", b)
	}
	c.nodes["n"].Bench = &NodeBench{Model: "m", GenTPS: 10, TokPerSec: 10}
	c.recordSpeed("n", 20)
	if got := c.nodes["n"].Bench.TokPerSec; got < 12.9 || got > 13.1 {
		t.Errorf("rolling average = %v, want 13", got)
	}
	// A different model resets the figure.
	c.peekLiveLocked("n").hb.LoadedModel = "other"
	c.recordSpeed("n", 40)
	if b := c.nodes["n"].Bench; b.Model != "other" || b.TokPerSec != 40 {
		t.Errorf("model change should reset: %+v", b)
	}
}

func TestValidatePlanDifficulty(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py"}, Difficulty: "HARD"}, {ID: "t2", Files: []string{"b.py"}}}}
	if err := validatePlan(p); err != nil {
		t.Fatal(err)
	}
	if p.Subtasks[0].Difficulty != "hard" || p.Subtasks[1].Difficulty != "normal" {
		t.Errorf("difficulties = %q, %q", p.Subtasks[0].Difficulty, p.Subtasks[1].Difficulty)
	}
}

func TestLightBench(t *testing.T) {
	cpu := &NodeRec{Hello: &Hello{CPU: CPUInfo{Threads: 4}}}
	if !lightBench(cpu, "m") {
		t.Error("a 4-thread CPU-only node should use the short benchmark")
	}
	big := &NodeRec{Hello: &Hello{CPU: CPUInfo{Threads: 62}}}
	if lightBench(big, "m") {
		t.Error("a big CPU node should use the full benchmark")
	}
	gpu := &NodeRec{Hello: &Hello{CPU: CPUInfo{Threads: 4}, GPUs: []GPUInfo{{Name: "x"}}}}
	if lightBench(gpu, "m") {
		t.Error("a GPU node should use the full benchmark")
	}
	big.BenchFail = &BenchFail{Model: "m"}
	if !lightBench(big, "m") || lightBench(big, "other") {
		t.Error("a failure should switch to the short benchmark for that model only")
	}
	full, _ := benchPromptFor(false)
	if p, n := benchPromptFor(true); len(p) >= len(full) || n >= 256 {
		t.Error("the short benchmark should be smaller")
	}
}

func TestBenchBlocked(t *testing.T) {
	c := &Controller{
		nodes:     map[string]*NodeRec{"n": {ID: "n"}},
		lives:     withConns(hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}}), map[string]*nodeConn{"n": {}}),
		pipelines: map[string]*pipeline{},
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if why := c.benchBlockedLocked("n"); why != "" {
		t.Fatalf("idle ready node blocked: %s", why)
	}
	c.liveLocked("n").reserved = 1
	if c.benchBlockedLocked("n") == "" {
		t.Error("a reserved node should be busy")
	}
	c.peekLiveLocked("n").reserved = 0
	c.nodes["n"].Benching = true
	if c.benchBlockedLocked("n") == "" {
		t.Error("a running benchmark should block another")
	}
	c.nodes["n"].Benching = false
	c.peekLiveLocked("n").hb.InferenceRdy = false
	if c.benchBlockedLocked("n") == "" {
		t.Error("a node with no ready model should be blocked")
	}
	if c.benchBlockedLocked("missing") == "" {
		t.Error("an unknown node should be blocked")
	}
	// A pooled main node and a lending helper are not benchmarked.
	c.peekLiveLocked("n").hb.InferenceRdy = true
	c.nodes["n"].Pool = []string{"h"}
	if c.benchBlockedLocked("n") == "" {
		t.Error("a pooled main node should not be benchmarked")
	}
	c.nodes["n"].Pool = nil
	c.nodes["m"] = &NodeRec{ID: "m", Pool: []string{"n"}}
	if c.benchBlockedLocked("n") == "" {
		t.Error("a node lending memory to a pool should not be benchmarked")
	}
}

func scored(id string, tier int, speed, clean float64, n int) nodeScore {
	return nodeScore{ID: id, Tier: tier, Speed: speed, Model: id + "-model", Clean: clean, CleanN: n}
}

func TestScorecardSteersNormal(t *testing.T) {
	big := scored("big", tierLarge, 10, 0.2, 30)
	med := scored("med", tierMedium, 10, 0.9, 30)
	all := []nodeScore{big, med}
	got, plain := chooseNodeWhy("normal", all, all, 0)
	if got != "med" || plain != "big" {
		t.Fatalf("got %q plain %q, want med and big", got, plain)
	}
	// Too few samples: no steering at all.
	big.CleanN, med.CleanN = scoreMinSubtasks-1, scoreMinSubtasks-1
	all = []nodeScore{big, med}
	if got, plain := chooseNodeWhy("normal", all, all, 0); got != "big" || plain != "big" {
		t.Fatalf("19 samples must not steer: %q %q", got, plain)
	}
}

func TestScorecardSteersHardAndEasy(t *testing.T) {
	big := scored("big", tierLarge, 10, 0.1, 25)
	med := scored("med", tierMedium, 10, 0.95, 25)
	all := []nodeScore{big, med}
	if got := chooseNodeSteered("hard", all, all, 0, true); got != "med" {
		t.Errorf("hard should skip a model that keeps failing, got %q", got)
	}
	// med is free, big is busy: med is already the strongest, so no waiting.
	if got := chooseNodeSteered("hard", []nodeScore{med}, all, 0, true); got != "med" {
		t.Errorf("hard should not wait for a weaker-scoring node, got %q", got)
	}
	fastBad := scored("fast", tierSmall, 40, 0.1, 25)
	slowGood := scored("slow", tierSmall, 30, 0.9, 25)
	all = []nodeScore{fastBad, slowGood}
	if got := chooseNodeSteered("easy", all, all, 0, true); got != "slow" {
		t.Errorf("easy should weigh the clean rate, got %q", got)
	}
}

func TestScorecardNoDataChangesNothing(t *testing.T) {
	a := nodeScore{ID: "a", Tier: tierLarge, Speed: 10}
	b := nodeScore{ID: "b", Tier: tierSmall, Speed: 80}
	all := []nodeScore{a, b}
	for _, d := range []string{"easy", "normal", "hard"} {
		if got, plain := chooseNodeWhy(d, all, all, 0); got != plain {
			t.Errorf("%s: %q vs %q", d, got, plain)
		}
	}
}
