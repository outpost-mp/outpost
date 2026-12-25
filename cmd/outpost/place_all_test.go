package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func bestAllCtl() *Controller {
	const gb = uint64(1) << 30
	c := loadOptsCtl(map[string]*Hello{
		"a":    {OS: "linux", Arch: "amd64", MemBWGBs: 60, RAMBytes: 173 * gb, ModelsFreeBytes: 500 * gb},
		"b":    {OS: "linux", Arch: "amd64", MemBWGBs: 60, RAMBytes: 173 * gb, ModelsFreeBytes: 500 * gb},
		"tiny": {OS: "linux", Arch: "amd64", MemBWGBs: 40, RAMBytes: 4 * gb, ModelsFreeBytes: 500 * gb},
		"off":  {OS: "linux", Arch: "amd64", MemBWGBs: 40, RAMBytes: 32 * gb, ModelsFreeBytes: 500 * gb},
		"busy": {OS: "linux", Arch: "amd64", MemBWGBs: 40, RAMBytes: 32 * gb, ModelsFreeBytes: 500 * gb},
		"man":  {OS: "linux", Arch: "amd64", MemBWGBs: 40, RAMBytes: 32 * gb, ModelsFreeBytes: 500 * gb},
	})
	c.catShapes = fakeCatalogShapes()
	setHB(c, map[string]*Heartbeat{})
	for id := range c.nodes {
		c.liveLocked(id).hb = &Heartbeat{InferenceRdy: true}
	}
	c.liveLocked("off").conn = nil
	c.peekLiveLocked("busy").hb.InferenceBusy = 1
	c.nodes["man"].setModelControl("manual")
	c.dataDir = ""
	return c
}

func rowsByNode(rows []BestAllRow) map[string]BestAllRow {
	m := map[string]BestAllRow{}
	for _, r := range rows {
		m[r.Node] = r
	}
	return m
}

func TestBestAllPreviewSkipsAndComplements(t *testing.T) {
	c := bestAllCtl()
	c.mu.Lock()
	rows := rowsByNode(c.bestAllPlanLocked())
	c.mu.Unlock()
	for id, why := range map[string]string{"off": "offline", "busy": "busy", "man": "Manual"} {
		if r := rows[id]; r.State != "skip" || !strings.Contains(r.Why, why) {
			t.Errorf("%s: %+v", id, r)
		}
	}
	if rows["tiny"].State != "change" || rows["tiny"].Model != "qwen2.5-coder-3b-q4km" {
		t.Errorf("tiny: %+v", rows["tiny"])
	}
	c.peekLiveLocked("tiny").hb.GPUYielding = true
	c.mu.Lock()
	if r := rowsByNode(c.bestAllPlanLocked())["tiny"]; r.State != "skip" || !strings.Contains(r.Why, "a game") {
		t.Errorf("a game on tiny: %+v", r)
	}
	c.mu.Unlock()
	c.peekLiveLocked("tiny").hb.GPUYielding = false
	// Two identical big nodes: the first takes the best pick; the second must not get a clearly worse model, and
	// both must have something.
	if rows["a"].Model == "" || rows["b"].Model == "" {
		t.Fatalf("a %+v b %+v", rows["a"], rows["b"])
	}
	c.mu.Lock()
	top := c.bestAllRanked("a")
	c.mu.Unlock()
	if len(top) == 0 || (rows["a"].Model != top[0].Name && rows["b"].Model != top[0].Name) {
		t.Errorf("nobody got the best pick %v: a=%s b=%s", top, rows["a"].Model, rows["b"].Model)
	}
	if rows["a"].Model != rows["b"].Model {
		var second LoadOption
		for _, o := range top {
			if o.Name == rows["a"].Model || o.Name == rows["b"].Model {
				if o.Name != top[0].Name {
					second = o
				}
			}
		}
		if float64(second.Bytes) < bestAllVariety*float64(top[0].Bytes) || second.Fit != top[0].Fit {
			t.Errorf("took a clearly worse model for variety: %+v vs %+v", second, top[0])
		}
	}
	// A node that already has its pick loaded is "same".
	c.peekLiveLocked("tiny").hb.LoadedModel = "qwen2.5-coder-3b-q4km"
	c.mu.Lock()
	rows = rowsByNode(c.bestAllPlanLocked())
	c.mu.Unlock()
	if rows["tiny"].State != "same" {
		t.Errorf("tiny: %+v", rows["tiny"])
	}
}

func TestBestAllApplyLoadsConfirmedOnly(t *testing.T) {
	c := bestAllCtl()
	c.settings.Placement = ""
	var mu sync.Mutex
	got := map[string]string{}
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error {
		mu.Lock()
		defer mu.Unlock()
		got[p.Node] = p.Model
		return nil
	}
	body := `{"picks":[{"node":"tiny","model":"qwen2.5-coder-3b-q4km"},{"node":"busy","model":"qwen2.5-coder-3b-q4km"},{"node":"man","model":"qwen2.5-coder-3b-q4km"},{"node":"tiny2","model":"x"},{"node":"a","model":"not-a-model"}]}`
	w := httptest.NewRecorder()
	c.handleBestAllApply(w, httptest.NewRequest("POST", "/api/placement/best-all", strings.NewReader(body)))
	if w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	var res struct {
		Started int
		Skipped []map[string]string
	}
	_ = json.Unmarshal(w.Body.Bytes(), &res)
	if res.Started != 1 || len(res.Skipped) != 3 {
		t.Errorf("response: %s", w.Body)
	}
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(got)
		mu.Unlock()
		if n > 0 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	// The log entry is written after the load call returns, so wait for it too.
	for end := time.Now().Add(2 * time.Second); time.Now().Before(end) && len(c.placeEvents()) == 0; {
		time.Sleep(10 * time.Millisecond)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(got) != 1 || got["tiny"] != "qwen2.5-coder-3b-q4km" {
		t.Errorf("loads: %v", got)
	}
	if ev := c.placeEvents(); len(ev) != 1 || !strings.Contains(ev[0].Why, "whole cluster") {
		t.Errorf("log: %+v", ev)
	}
}
