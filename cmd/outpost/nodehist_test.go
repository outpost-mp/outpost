package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestNodeHistAveragesAndKeepsAnHour(t *testing.T) {
	var h nodeHist
	t0 := time.Unix(1_800_000_000, 0).Truncate(histStep)
	h.add(t0, histPoint{CPU: 10, RAM: 50, GPU: -1, VRAM: -1, Temp: -1, TPS: -1})
	h.add(t0.Add(10*time.Second), histPoint{CPU: 30, RAM: 50, GPU: 80, VRAM: 40, Temp: 61, TPS: 12})
	if len(h.pts) != 1 {
		t.Fatalf("one 30 s step, got %d points", len(h.pts))
	}
	p := h.pts[0]
	if p.CPU != 20 || p.GPU != 80 || p.Temp != 61 || p.TPS != 12 {
		t.Fatalf("merged %+v", p)
	}
	for i := 1; i <= 150; i++ {
		h.add(t0.Add(time.Duration(i)*histStep), histPoint{CPU: float32(i), GPU: -1, VRAM: -1, Temp: -1, TPS: -1})
	}
	if len(h.pts) != histPoints || h.pts[0].T != t0.Add(31*histStep).Unix() {
		t.Fatalf("kept %d points from %d", len(h.pts), h.pts[0].T-t0.Unix())
	}
}

func TestHistSample(t *testing.T) {
	hello := &Hello{GPUs: []GPUInfo{{VRAMBytes: 8 << 30}, {VRAMBytes: 8 << 30}}}
	hb := &Heartbeat{CPUPct: 42, RAMUsedBytes: 4, RAMTotalBytes: 16, GPUUtilPct: []int{10, 90}, VRAMUsedBytes: []uint64{4 << 30, 4 << 30}, GPUTempC: []int{0, 70}, LoadedModel: "m"}
	p := histSample(hello, hb, &NodeBench{Model: "m", TokPerSec: 9.5})
	if p.CPU != 42 || p.RAM != 25 || p.GPU != 90 || p.VRAM != 50 || p.Temp != 70 || p.TPS != 9.5 {
		t.Fatalf("got %+v", p)
	}
	p = histSample(&Hello{}, &Heartbeat{CPUPct: 5}, &NodeBench{Model: "other", TokPerSec: 3})
	if p.GPU != -1 || p.VRAM != -1 || p.Temp != -1 || p.TPS != -1 {
		t.Fatalf("no GPU, no model: %+v", p)
	}
}

func TestNodeHistoryHandler(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	c.mu.Lock()
	c.recordHistLocked("a", &Heartbeat{CPUPct: 12}, time.Now())
	c.recordHistLocked("gone", &Heartbeat{CPUPct: 1}, time.Now())
	c.mu.Unlock()
	rr := httptest.NewRecorder()
	c.handleNodeHistory(rr, httptest.NewRequest("GET", "/api/node-history", nil))
	var v struct {
		Step  int                    `json:"step"`
		Nodes map[string][]histPoint `json:"nodes"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if v.Step != 30 || len(v.Nodes["a"]) != 1 || v.Nodes["a"][0].CPU != 12 || v.Nodes["gone"] != nil {
		t.Fatalf("got %+v", v)
	}
}

func TestGPUTempFromHwmon(t *testing.T) {
	dev := t.TempDir()
	if gpuTempC(dev) != 0 {
		t.Fatal("no sensor should read 0")
	}
	p := filepath.Join(dev, "hwmon", "hwmon3")
	os.MkdirAll(p, 0o755)
	os.WriteFile(filepath.Join(p, "temp1_input"), []byte("64000\n"), 0o644)
	if got := gpuTempC(dev); got != 64 {
		t.Fatalf("got %d", got)
	}
}

func TestNodeHistCoarseRingAveragesAndKeepsSevenDays(t *testing.T) {
	var h nodeHist
	t0 := time.Unix(1_800_000_000, 0).Truncate(histCoarseStep)
	// 30 samples 10 s apart fall into one 5 minute point.
	for i := 0; i < 30; i++ {
		h.add(t0.Add(time.Duration(i)*10*time.Second), histPoint{CPU: float32(i), GPU: -1, VRAM: -1, Temp: -1, TPS: -1})
	}
	if len(h.coarse) != 1 || h.coarse[0].CPU != 14.5 {
		t.Fatalf("coarse %+v", h.coarse)
	}
	for i := 1; i <= histCoarsePoints+50; i++ {
		h.add(t0.Add(time.Duration(i)*histCoarseStep), histPoint{CPU: 1, GPU: -1, VRAM: -1, Temp: -1, TPS: -1})
	}
	if len(h.coarse) != histCoarsePoints || h.coarse[0].T != t0.Add(51*histCoarseStep).Unix() {
		t.Fatalf("kept %d coarse points", len(h.coarse))
	}
	if len(h.pts) != 12 { // one point every 5 minutes fits 12 times into the hour the 30 s ring keeps
		t.Fatalf("hour ring has %d points", len(h.pts))
	}
}

func TestNodeHistoryRanges(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	now := time.Now()
	c.mu.Lock()
	for i := 0; i < 600; i++ { // 50 hours of 5 minute points
		c.recordHistLocked("a", &Heartbeat{CPUPct: float64(i % 100)}, now.Add(-time.Duration(600-i)*histCoarseStep))
	}
	c.mu.Unlock()
	get := func(q string) (int, int, string) {
		rr := httptest.NewRecorder()
		c.handleNodeHistory(rr, httptest.NewRequest("GET", "/api/node-history"+q, nil))
		var v struct {
			Step  int                    `json:"step"`
			Range string                 `json:"range"`
			Nodes map[string][]histPoint `json:"nodes"`
		}
		if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
			t.Fatal(err)
		}
		return v.Step, len(v.Nodes["a"]), v.Range
	}
	if step, n, r := get(""); step != 30 || n == 0 || n > histPoints || r != "1h" {
		t.Fatalf("default: step %d points %d range %s", step, n, r)
	}
	if step, n, r := get("?range=24h"); step != 300 || n != 288 || r != "24h" {
		t.Fatalf("24h: step %d points %d range %s", step, n, r)
	}
	if step, n, _ := get("?range=7d"); step != 300 || n != 600 {
		t.Fatalf("7d: step %d points %d", step, n)
	}
	if _, _, r := get("?range=nonsense"); r != "1h" {
		t.Fatalf("unknown range gave %s", r)
	}
}

func TestNodeHistSaveAndLoad(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	now := time.Now()
	c.mu.Lock()
	c.recordHistLocked("a", &Heartbeat{CPUPct: 33}, now)
	c.recordHistLocked("gone", &Heartbeat{CPUPct: 1}, now)
	c.mu.Unlock()
	c.saveHist()
	c2 := &Controller{dataDir: dir, nodes: c.nodes}
	c2.loadHist()
	if h := c2.peekLiveLocked("a").hist; h == nil || len(h.coarse) != 1 || h.coarse[0].CPU != 33 || len(h.pts) != 0 {
		t.Fatalf("loaded %+v", c2.peekLiveLocked("a").hist)
	}
	if c2.peekLiveLocked("gone").hist != nil {
		t.Fatal("a node that no longer exists was saved")
	}
	// A corrupt file starts the charts empty instead of failing.
	os.WriteFile(filepath.Join(dir, "nodehist.json"), []byte("{broken"), 0o600)
	c3 := &Controller{dataDir: dir, nodes: c.nodes}
	c3.loadHist()
	if histCount(c3) != 0 {
		t.Fatalf("corrupt file loaded %d charts", histCount(c3))
	}
}

func TestReadChatStreamMeasuresFirstTokenAndPromptSpeed(t *testing.T) {
	body := strings.Join([]string{
		`data: {"choices":[{"delta":{"reasoning_content":"hm"}}]}`,
		`data: {"choices":[{"delta":{"content":"Hi"}}]}`,
		`data: {"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":500,"completion_tokens":2},"timings":{"cache_n":0,"prompt_n":500,"prompt_per_second":812.345}}`,
		`data: [DONE]`, ``}, "\n")
	ctx := context.Background()
	out, e := readChatStream(ctx, ctx, func() {}, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now().Add(-1500 * time.Millisecond)}, func(bool, string) {}, nil, nil)
	if e != nil || out == nil {
		t.Fatalf("err %v", e)
	}
	if out.FirstTokenMS < 1500 || out.FirstTokenMS > 5000 || out.PromptTPS != 812.3 {
		t.Fatalf("first token %d ms, prompt %v tok/s", out.FirstTokenMS, out.PromptTPS)
	}
	// A turn that reads only a few new tokens (the rest came from the cache) gives no prompt speed.
	short := strings.Replace(body, `"prompt_n":500`, `"prompt_n":12`, 1)
	out, _ = readChatStream(ctx, ctx, func() {}, strings.NewReader(short), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if out.PromptTPS != 0 {
		t.Fatalf("12 new tokens gave a prompt speed of %v", out.PromptTPS)
	}
}

func TestCallSpeedKeepsItsOwnAverage(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	now := time.Unix(1_800_000_000, 0).Truncate(histDayStep).Add(time.Hour)
	c.mu.Lock()
	for i := 0; i < 20; i++ { // many heartbeats first: they must not dilute the call averages
		c.recordHistLocked("a", &Heartbeat{CPUPct: 50}, now.Add(time.Duration(i)*time.Second))
	}
	c.mu.Unlock()
	c.recordCallSpeed("a", &InferenceOutput{FirstTokenMS: 1000, PromptTPS: 100}, now.Add(25*time.Second))
	c.recordCallSpeed("a", &InferenceOutput{FirstTokenMS: 3000}, now.Add(26*time.Second))
	c.recordCallSpeed("a", &InferenceOutput{}, now.Add(27*time.Second)) // an older node: nothing measured
	c.recordCallSpeed("gone", &InferenceOutput{FirstTokenMS: 5}, now)   // not a node
	h := c.peekLiveLocked("a").hist
	for _, ring := range [][]histPoint{h.pts, h.coarse, h.daily} {
		p := ring[len(ring)-1]
		if p.FT != 2 || p.PP != 100 || p.CPU != 50 {
			t.Fatalf("point %+v", p)
		}
	}
	if c.peekLiveLocked("gone").hist != nil {
		t.Fatal("recorded a call for an unknown node")
	}
}

func TestNodeHistDailyRingKeeps90DaysAndSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	now := time.Now()
	c.mu.Lock()
	for d := 120; d >= 0; d-- {
		c.recordHistLocked("a", &Heartbeat{CPUPct: 10}, now.Add(-time.Duration(d)*histDayStep))
	}
	c.recordHistLocked("a", &Heartbeat{CPUPct: 30}, now)
	c.mu.Unlock()
	if n := len(c.peekLiveLocked("a").hist.daily); n != histDayPoints {
		t.Fatalf("daily ring has %d points", n)
	}
	c.saveHist()
	c2 := &Controller{dataDir: dir, nodes: c.nodes}
	c2.loadHist()
	d := c2.peekLiveLocked("a").hist.daily
	if len(d) == 0 || d[len(d)-1].CPU != 20 || d[len(d)-1].FT != -1 {
		t.Fatalf("loaded daily %+v", d[len(d)-1])
	}
	// The day's point keeps averaging after the restart: its count was saved.
	c2.mu.Lock()
	c2.recordHistLocked("a", &Heartbeat{CPUPct: 50}, now)
	c2.mu.Unlock()
	if got := c2.peekLiveLocked("a").hist.daily[len(d)-1].CPU; got != 30 {
		t.Fatalf("after restart the day averages to %v, want 30", got)
	}
	rr := httptest.NewRecorder()
	c2.handleNodeHistory(rr, httptest.NewRequest("GET", "/api/node-history?range=90d", nil))
	var v struct {
		Step  int                    `json:"step"`
		Range string                 `json:"range"`
		Nodes map[string][]histPoint `json:"nodes"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil || v.Step != 86400 || v.Range != "90d" || len(v.Nodes["a"]) != len(d) {
		t.Fatalf("90d: %v step %d range %s points %d", err, v.Step, v.Range, len(v.Nodes["a"]))
	}
}

func TestNodeHistLoadsAFileFromBeforeTheSpeedFields(t *testing.T) {
	dir := t.TempDir()
	t0 := time.Now().Add(-time.Hour).Truncate(histCoarseStep).Unix()
	os.WriteFile(filepath.Join(dir, "nodehist.json"), []byte(fmt.Sprintf(`{"nodes":{"a":[{"t":%d,"cpu":5,"ram":1,"gpu":-1,"vram":-1,"temp":-1,"tps":-1}]}}`, t0)), 0o600)
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"a": {ID: "a"}}}
	c.loadHist()
	p := c.peekLiveLocked("a").hist.coarse[0]
	if p.CPU != 5 || p.FT != -1 || p.PP != -1 {
		t.Fatalf("old point read as %+v", p)
	}
}

// An update replaces the process without a stop signal.
func TestAnUpdateSavesChartsAndElectricity(t *testing.T) {
	c := testController(t)
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1"}}
	c.liveLocked("n1").hist = &nodeHist{coarse: []histPoint{{T: 1}}}
	c.energyLocked().Days["2026-12-25"] = map[string]float64{"n1": 5}
	c.energyLocked().dirty = true
	defer controllerClosing.Store(false)
	c.prepareSwitch("update installed")
	for _, p := range []string{c.histPath(), c.energyPath()} {
		if _, err := os.Stat(p); err != nil {
			t.Error(err)
		}
	}
}
