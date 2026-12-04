package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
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
	c := &Controller{nodes: map[string]*NodeRec{"a": {ID: "a"}}, lastHB: map[string]*Heartbeat{}}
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
	c := &Controller{nodes: map[string]*NodeRec{"a": {ID: "a"}}, lastHB: map[string]*Heartbeat{}}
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
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"a": {ID: "a"}}, lastHB: map[string]*Heartbeat{}}
	now := time.Now()
	c.mu.Lock()
	c.recordHistLocked("a", &Heartbeat{CPUPct: 33}, now)
	c.recordHistLocked("gone", &Heartbeat{CPUPct: 1}, now)
	c.mu.Unlock()
	c.saveHist()
	c2 := &Controller{dataDir: dir, nodes: c.nodes}
	c2.loadHist()
	if h := c2.hist["a"]; h == nil || len(h.coarse) != 1 || h.coarse[0].CPU != 33 || len(h.pts) != 0 {
		t.Fatalf("loaded %+v", c2.hist["a"])
	}
	if c2.hist["gone"] != nil {
		t.Fatal("a node that no longer exists was saved")
	}
	// A corrupt file starts the charts empty instead of failing.
	os.WriteFile(filepath.Join(dir, "nodehist.json"), []byte("{broken"), 0o600)
	c3 := &Controller{dataDir: dir, nodes: c.nodes}
	c3.loadHist()
	if len(c3.hist) != 0 {
		t.Fatalf("corrupt file loaded %v", c3.hist)
	}
}
