package main

import (
	"reflect"
	"strings"
	"testing"

	"outpost/internal/gguf"
)

func TestTuneCandidates(t *testing.T) {
	plain := tuneCandidates(tuneHW{GPU: true}, tunePromptMax)
	if len(plain) != 5 {
		t.Fatalf("dense model: %d candidates", len(plain))
	}
	moe := tuneCandidates(tuneHW{GPU: true, MoeLayers: 20, MoeTotal: 48}, tunePromptMax)
	if len(moe) != 7 || moe[5].CPUMoe != "10" || moe[6].CPUMoe != "30" {
		t.Fatalf("%+v", moe)
	}
	if got := tuneCandidates(tuneHW{GPU: false, MoeLayers: 20, MoeTotal: 48}, tunePromptMax); len(got) != 5 {
		t.Fatal("a CPU run has no expert split to try")
	}
	capped := tuneCandidates(tuneHW{GPU: true, MoeLayers: 40, MoeTotal: 48}, tunePromptMax) // 60 is clamped to 48
	if capped[len(capped)-1].CPUMoe != "48" {
		t.Fatalf("%+v", capped)
	}
}

func TestBenchArgs(t *testing.T) {
	got := benchArgs("/m.gguf", "99", 2048, tuneCand{FlashAttn: "on", UBatch: 1024, CacheType: "q8_0"}, "", 0)
	want := []string{"-m", "/m.gguf", "-ngl", "99", "-p", "2048", "-n", "32", "-r", "1", "-o", "json", "-fa", "on", "-ub", "1024", "-ctk", "q8_0", "-ctv", "q8_0"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%v", got)
	}
	got = benchArgs("/m.gguf", "99", 2048, tuneCand{CPUMoe: "10"}, "20", 48)
	if !strings.HasSuffix(strings.Join(got, " "), "--n-cpu-moe 10") {
		t.Fatalf("a tried expert count replaces the default one: %v", got)
	}
	got = benchArgs("/m.gguf", "99", 2048, tuneCand{}, "20", 48)
	if !strings.HasSuffix(strings.Join(got, " "), "--n-cpu-moe 20") {
		t.Fatalf("the default expert split is kept in every run: %v", got)
	}
	got = benchArgs("/m.gguf", "99", 2048, tuneCand{}, "all", 46) // llama-bench ends with an error at --cpu-moe
	if s := strings.Join(got, " "); !strings.HasSuffix(s, "--n-cpu-moe 46") || strings.Contains(s, "--cpu-moe") {
		t.Fatalf("every expert in RAM: %v", got)
	}
	if got := candArgs(tuneCand{}, "all"); !reflect.DeepEqual(got, []string{"--cpu-moe"}) {
		t.Fatalf("%v", got)
	}
}

func TestParseBenchRows(t *testing.T) {
	out := []byte(`log line
[{"n_prompt":128,"n_gen":0,"avg_ts":480.5},{"n_prompt":0,"n_gen":32,"avg_ts":21.25}]`)
	pp, tg, err := parseBenchRows(out)
	if err != nil || pp != 480.5 || tg != 21.25 {
		t.Fatal(pp, tg, err)
	}
	if _, _, err := parseBenchRows([]byte(`[{"n_prompt":128,"n_gen":0,"avg_ts":1}]`)); err == nil {
		t.Fatal("no generation row is an error")
	}
	if _, _, err := parseBenchRows([]byte("garbage")); err == nil {
		t.Fatal("unreadable output is an error")
	}
}

func TestBetterAndCombine(t *testing.T) {
	if !better(TuneRow{TG: 22}, TuneRow{TG: 20}) || better(TuneRow{TG: 20.3}, TuneRow{TG: 20}) {
		t.Fatal("a win needs more than 3%")
	}
	if !better(TuneRow{TG: 20, PP: 600}, TuneRow{TG: 20.2, PP: 300}) {
		t.Fatal("a tie in reply speed goes to prompt speed")
	}
	base := TuneRow{Label: "Defaults", TG: 20}
	rows := []TuneRow{
		{Label: "Flash attention off", FlashAttn: "off", TG: 18},
		{Label: "Flash attention on", FlashAttn: "on", TG: 22},
		{Label: "Batch 256", UBatch: 256, TG: 20.2},
		{Label: "Batch 1024", UBatch: 1024, TG: 21},
		{Label: "8-bit cache", FlashAttn: "on", CacheType: "q8_0", TG: 21.5},
		{Label: "Experts of 5 layers in RAM", CPUMoe: "5", Failed: "boom"},
	}
	c, ok := combine(base, rows)
	if !ok || c.FlashAttn != "on" || c.UBatch != 1024 || c.CacheType != "q8_0" || c.CPUMoe != "" {
		t.Fatalf("%+v %v", c, ok)
	}
	if _, ok := combine(base, []TuneRow{{Label: "x", UBatch: 256, TG: 20.3}}); ok {
		t.Fatal("under 3% is no win")
	}
}

// A bigger batch mostly speeds up reading the prompt: that counts when the reply speed holds.
func TestPromptSpeedWins(t *testing.T) {
	base := TuneRow{Label: "Defaults", TG: 17.5, PP: 130}
	fast := TuneRow{Label: "Batch 2048", UBatch: 2048, TG: 17.2, PP: 270}
	mid := TuneRow{Label: "Batch 1024", UBatch: 1024, TG: 17.4, PP: 190}
	if !better(fast, base) || !better(fast, mid) || better(base, fast) {
		t.Fatal("twice the prompt speed at the same reply speed is a win")
	}
	if better(TuneRow{TG: 15, PP: 400}, base) {
		t.Fatal("prompt speed must not cost reply speed")
	}
	if better(TuneRow{TG: 30, PP: 2100}, TuneRow{TG: 30, PP: 2000}) {
		t.Fatal("on a fast GPU a little prompt speed changes nothing")
	}
	if better(TuneRow{TG: 40, PP: 400, Failed: "boom"}, base) {
		t.Fatal("a failed run never wins")
	}
	c, ok := combine(base, []TuneRow{mid, fast})
	if !ok || c.UBatch != 2048 || c.Label != "Batch 2048" {
		t.Fatalf("only the fastest batch goes into the combination: %+v", c)
	}
}

// An early small gain in reply speed must not hide a later, much faster turn.
func TestTuneBestIgnoresOrder(t *testing.T) {
	def := TuneRow{Label: "Defaults", PP: 130, TG: 10}
	fa := TuneRow{Label: "Flash attention on", FlashAttn: "on", PP: 130, TG: 10.4}
	batch := TuneRow{Label: "Batch 2048", UBatch: 2048, PP: 600, TG: 10}
	for _, rows := range [][]TuneRow{{def, fa, batch}, {batch, fa, def}} {
		if got := tuneBest(def, rows); got.Label != "Batch 2048" {
			t.Errorf("picked %q", got.Label)
		}
	}
	if got := tuneBest(def, []TuneRow{def, {Label: "Batch 1024", UBatch: 1024, PP: 133, TG: 10.1}}); got.Label != "Defaults" {
		t.Errorf("no clear win, picked %q", got.Label)
	}
}

// The test prompt must be longer than the batches it compares, and short enough for a slow machine.
func TestTunePromptTokens(t *testing.T) {
	for pp, want := range map[float64]int{0: 128, 4: 128, 30: 512, 60: 1024, 130: 2048, 3000: 2048} {
		if got := tunePromptTokens(pp); got != want {
			t.Errorf("%v tok/s: prompt of %d, want %d", pp, got, want)
		}
	}
	for _, c := range tuneCandidates(tuneHW{GPU: true}, 1024) {
		if c.UBatch > 1024 {
			t.Errorf("%s cannot show anything with a 1024-token prompt", c.Label)
		}
	}
}

func TestPickSlots(t *testing.T) {
	jsonl := []byte(`{"pl":1,"speed_tg":20}
not json
{"pl":2,"speed_tg":34}
{"pl":4,"speed_tg":52}
{"pl":8,"speed_tg":60}`)
	pts := parseBatchedJSONL(jsonl)
	if len(pts) != 4 || pts[3].Calls != 8 {
		t.Fatalf("%+v", pts)
	}
	// 2 calls: +70%, 17/s each; 4 calls: +53%, 13/s each; 8 calls: +15% -> stop at 4
	if got := pickSlots(pts, 8); got != 4 {
		t.Fatalf("slots %d", got)
	}
	if got := pickSlots(pts, 2); got != 2 {
		t.Fatalf("memory limit: %d", got)
	}
	slow := []batchPoint{{1, 8}, {2, 14}, {4, 20}} // 2 calls: 7/s each, above the floor and half of 8; 4 calls: gain 43% but 5/s each is the floor edge
	if got := pickSlots(slow, 8); got != 4 && got != 2 {
		t.Fatalf("%d", got)
	}
	if got := pickSlots([]batchPoint{{1, 9}, {2, 11}}, 8); got != 1 {
		t.Fatalf("a gain under 30%% keeps one call: %d", got)
	}
	if got := pickSlots(nil, 8); got != 1 {
		t.Fatal("no timing, one call")
	}
	if got := pickSlots([]batchPoint{{2, 30}}, 8); got != 1 {
		t.Fatal("no single-call point, one call")
	}
}

func TestSlotLimit(t *testing.T) {
	s := &gguf.Shape{FullBytesPerToken: 100 << 10} // 100 KiB per token: 8192 tokens = 800 MiB
	if got := slotLimit(s, 8192, "", 24<<30); got != tuneSlotMax {
		t.Fatalf("%d", got)
	}
	if got := slotLimit(s, 8192, "", 3<<30); got != 1 {
		t.Fatalf("%d", got)
	}
	if got := slotLimit(s, 8192, "", 8<<30); got != 3 {
		t.Fatalf("%d", got)
	}
	if got := slotLimit(nil, 0, "", 0); got != tuneSlotMax {
		t.Fatal("unknown memory does not cap")
	}
}

func TestTuneBlocked(t *testing.T) {
	free := func() *Controller {
		return &Controller{
			pipelines: map[string]*pipeline{},
			nodes:     map[string]*NodeRec{"n": {ID: "n", Hello: &Hello{Features: []string{"model.tune"}, Models: []ModelInfo{{Name: "m"}}}}},
			lives:     withConns(hbLives(map[string]*Heartbeat{"n": {}}), map[string]*nodeConn{"n": {}}),
		}
	}
	cases := map[string]func(c *Controller){
		"offline":                 func(c *Controller) { c.peekLiveLocked("n").conn = nil },
		"paused":                  func(c *Controller) { c.peekLiveLocked("n").hb.Paused = true },
		"older Outpost":           func(c *Controller) { c.nodes["n"].Hello.Features = nil },
		"already going":           func(c *Controller) { c.nodes["n"].Benching = true },
		"busy":                    func(c *Controller) { c.peekLiveLocked("n").hb.InferenceBusy = 1 },
		"busy (reserved)":         func(c *Controller) { c.liveLocked("n").reserved = 1 },
		"pooled model":            func(c *Controller) { c.nodes["n"].Pool = []string{"x"} },
		"not stored on this node": func(c *Controller) { c.nodes["n"].Hello.Models = nil },
	}
	c := free()
	if why := c.tuneBlockedLocked("n", "m"); why != "" {
		t.Fatalf("a free node: %s", why)
	}
	for name, mod := range cases {
		c := free()
		mod(c)
		if c.tuneBlockedLocked("n", "m") == "" {
			t.Errorf("%s: should be refused", name)
		}
	}
	if c.tuneBlockedLocked("nope", "m") == "" {
		t.Error("unknown node should be refused")
	}
}

func TestUpsertProfile(t *testing.T) {
	n := &NodeRec{}
	if !upsertProfile(n, LoadProfile{Name: "b"}) || !upsertProfile(n, LoadProfile{Name: "A"}) || !upsertProfile(n, LoadProfile{Name: "a", Load: ModelLoad{Ctx: 5}}) {
		t.Fatal("saving")
	}
	if len(n.Profiles) != 2 || n.Profiles[0].Name != "a" || n.Profiles[0].Load.Ctx != 5 {
		t.Fatalf("%+v", n.Profiles)
	}
	for i := 0; len(n.Profiles) < maxLoadProfiles; i++ {
		upsertProfile(n, LoadProfile{Name: string(rune('c' + i))})
	}
	if upsertProfile(n, LoadProfile{Name: "one too many"}) {
		t.Fatal("the cap holds")
	}
}

func TestTuneCandidatesTensorSplit(t *testing.T) {
	if got := tuneCandidates(tuneHW{GPU: true, GPUs: 1}, tunePromptMax); len(got) != 5 {
		t.Fatalf("one GPU has no split to try: %d", len(got))
	}
	got := tuneCandidates(tuneHW{GPU: true, GPUs: 2}, tunePromptMax)
	last := got[len(got)-1]
	if len(got) != 6 || last.SplitMode != "tensor" || last.FlashAttn != "on" {
		t.Fatalf("%+v", got)
	}
	if a := candArgs(last, ""); !strings.Contains(strings.Join(a, " "), "-sm tensor") {
		t.Fatalf("%v", a)
	}
	c, ok := combine(TuneRow{TG: 10}, []TuneRow{{Label: "8-bit cache", FlashAttn: "on", CacheType: "q8_0", TG: 11}, {Label: "split", SplitMode: "tensor", FlashAttn: "on", TG: 15}})
	if !ok || c.SplitMode != "tensor" || c.CacheType != "" {
		t.Fatalf("a tensor split cannot be combined with a compressed cache: %+v", c)
	}
}

func TestTuneHoldsTheNode(t *testing.T) {
	n := testNode(t)
	if n.tuning() {
		t.Fatal("not tuning")
	}
	ctxCancelled := false
	n.tune.mu.Lock()
	n.tune.cancel = func() { ctxCancelled = true }
	n.tune.mu.Unlock()
	if !n.tuning() {
		t.Fatal("tuning")
	}
	n.cancelTune()
	if !ctxCancelled {
		t.Fatal("Stop reaches the run")
	}
}

func TestSavedAutoload(t *testing.T) {
	n := testNode(t)
	if n.savedAutoload() != nil {
		t.Fatal("nothing saved")
	}
	n.saveAutoload(&ModelLoad{Name: "m", Ctx: 4096, CacheType: ""})
	if a := n.savedAutoload(); a == nil || a.Name != "m" || a.Ctx != 4096 {
		t.Fatalf("%+v", a)
	}
}

// The 8-bit floating point cache is timed only where the node's llama.cpp build has it, and the Load dialog's
// choice of it passes the controller's check.
func TestF8Cache(t *testing.T) {
	has := func(cs []tuneCand) bool {
		for _, c := range cs {
			if c.CacheType == cacheF8 {
				return c.FlashAttn == "on"
			}
		}
		return false
	}
	if has(tuneCandidates(tuneHW{GPU: true}, tunePromptMax)) {
		t.Error("f8 cache offered on a build without it")
	}
	if !has(tuneCandidates(tuneHW{GPU: true, F8: true}, tunePromptMax)) {
		t.Error("f8 cache not offered (with flash attention on) on a build that has it")
	}
	c := &Controller{}
	ct, fa, par := cacheF8, "", 0
	if err := c.checkServing(&ct, &fa, "", "m", &par); err != nil || ct != cacheF8 {
		t.Errorf("f8 cache refused: %v %q", err, ct)
	}
	if kvCacheFactor(cacheF8) != 0.5 {
		t.Errorf("f8 cache factor %v", kvCacheFactor(cacheF8))
	}
}

// When both 8-bit caches beat the defaults, the faster one goes into the combination.
func TestCombinePicksFasterCache(t *testing.T) {
	base := TuneRow{TG: 10}
	rows := []TuneRow{{Label: "8-bit cache", TG: 11, CacheType: "q8_0"}, {Label: "8-bit float cache", TG: 12, CacheType: cacheF8}}
	got, ok := combine(base, rows)
	if !ok || got.CacheType != cacheF8 || got.Label != "8-bit float cache" {
		t.Fatalf("combined %+v", got)
	}
}
