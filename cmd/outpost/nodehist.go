package main

// Node history for the charts on the Nodes page: each node's CPU, RAM, GPU,
// VRAM, GPU temperature and measured speed. Heartbeats arrive every 10 s; they
// are averaged into 30 s points, 120 per node (the last hour, memory only: the
// sparklines in the list), and into 5-minute points, 2,016 per node (seven
// days, about 40 KB a node), which are saved to nodehist.json every ten
// minutes and when the controller stops, so a restart keeps them.

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

const (
	histStep   = 30 * time.Second
	histPoints = 120 // one hour

	histCoarseStep   = 5 * time.Minute
	histCoarsePoints = 2016 // seven days
	histSaveEvery    = 10 * time.Minute
)

// histPoint is one 30 s average. A value of -1 means "not reported" (no GPU, no
// temperature sensor, no model loaded), so the chart leaves a gap.
type histPoint struct {
	T    int64   `json:"t"` // unix seconds at the start of the 30 s step
	CPU  float32 `json:"cpu"`
	RAM  float32 `json:"ram"`
	GPU  float32 `json:"gpu"`
	VRAM float32 `json:"vram"`
	Temp float32 `json:"temp"` // hottest GPU, °C
	TPS  float32 `json:"tps"`  // measured speed of the loaded model
	n    int
}

type nodeHist struct {
	pts    []histPoint // 30 s steps, the last hour
	coarse []histPoint // 5 minute steps, the last seven days
}

// histSample turns one heartbeat into the values of a point.
func histSample(h *Hello, hb *Heartbeat, bench *NodeBench) histPoint {
	p := histPoint{CPU: float32(hb.CPUPct), GPU: -1, VRAM: -1, Temp: -1, TPS: -1}
	if hb.RAMTotalBytes > 0 {
		p.RAM = float32(100 * float64(hb.RAMUsedBytes) / float64(hb.RAMTotalBytes))
	}
	if len(hb.GPUUtilPct) > 0 {
		for _, g := range hb.GPUUtilPct {
			p.GPU = max(p.GPU, float32(g))
		}
	}
	if h != nil && len(h.GPUs) > 0 && len(hb.VRAMUsedBytes) > 0 {
		var used, total uint64
		for i, g := range h.GPUs {
			if i < len(hb.VRAMUsedBytes) && g.VRAMBytes > 0 {
				used += hb.VRAMUsedBytes[i]
				total += g.VRAMBytes
			}
		}
		if total > 0 {
			p.VRAM = float32(min(100, 100*float64(used)/float64(total)))
		}
	}
	for _, t := range hb.GPUTempC {
		if t > 0 {
			p.Temp = max(p.Temp, float32(t))
		}
	}
	if hb.LoadedModel != "" && bench != nil && bench.Model == hb.LoadedModel && bench.TokPerSec > 0 {
		p.TPS = float32(bench.TokPerSec)
	}
	return p
}

// add merges a sample into the current 30 s point and the current 5 minute point.
func (h *nodeHist) add(now time.Time, s histPoint) {
	mergeHist(&h.pts, histStep, histPoints, now, s)
	mergeHist(&h.coarse, histCoarseStep, histCoarsePoints, now, s)
}

// mergeHist merges a sample into the point for its step (a running average; a
// "not reported" value stays -1 only if every sample in the step lacked it),
// starts a new point when the step changed and drops points older than keep steps.
func mergeHist(pts *[]histPoint, step time.Duration, keep int, now time.Time, s histPoint) {
	t := now.Truncate(step).Unix()
	if n := len(*pts); n > 0 && (*pts)[n-1].T == t {
		p := &(*pts)[n-1]
		avg := func(old, v float32) float32 {
			switch {
			case v < 0:
				return old
			case old < 0:
				return v
			}
			return (old*float32(p.n) + v) / float32(p.n+1)
		}
		p.CPU, p.RAM = avg(p.CPU, s.CPU), avg(p.RAM, s.RAM)
		p.GPU, p.VRAM, p.Temp, p.TPS = avg(p.GPU, s.GPU), avg(p.VRAM, s.VRAM), max(p.Temp, s.Temp), avg(p.TPS, s.TPS)
		p.n++
		return
	}
	s.T, s.n = t, 1
	*pts = append(*pts, s)
	cut := now.Add(-time.Duration(keep) * step).Unix()
	i := 0
	for i < len(*pts) && (*pts)[i].T <= cut {
		i++
	}
	if i > 0 {
		*pts = append((*pts)[:0], (*pts)[i:]...)
	}
}

// recordHistLocked is called with c.mu held for every heartbeat.
func (c *Controller) recordHistLocked(id string, hb *Heartbeat, now time.Time) {
	if c.hist == nil {
		c.hist = map[string]*nodeHist{}
	}
	h := c.hist[id]
	if h == nil {
		h = &nodeHist{}
		c.hist[id] = h
	}
	var hello *Hello
	var bench *NodeBench
	if n := c.nodes[id]; n != nil {
		hello, bench = n.Hello, n.Bench
	}
	h.add(now, histSample(hello, hb, bench))
	c.recordEnergyLocked(id, hb, now)
}

// handleNodeHistory returns every node's history, oldest point first: ?range=1h (the default,
// 30 s points), 24h or 7d (5 minute points).
func (c *Controller) handleNodeHistory(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	step, keep := histStep, 0
	switch rng {
	case "24h":
		step, keep = histCoarseStep, int(24*time.Hour/histCoarseStep)
	case "7d":
		step, keep = histCoarseStep, histCoarsePoints
	default:
		rng = "1h"
	}
	c.mu.Lock()
	out := map[string][]histPoint{}
	r1 := func(v float32) float32 { return float32(math.Round(float64(v)*10) / 10) } // one decimal is plenty for a chart
	for id, h := range c.hist {
		if _, known := c.nodes[id]; known {
			src := h.pts
			if keep > 0 {
				src = h.coarse[max(0, len(h.coarse)-keep):]
			}
			pts := make([]histPoint, len(src))
			for i, p := range src {
				pts[i] = histPoint{T: p.T, CPU: r1(p.CPU), RAM: r1(p.RAM), GPU: r1(p.GPU), VRAM: r1(p.VRAM), Temp: r1(p.Temp), TPS: r1(p.TPS)}
			}
			out[id] = pts
		}
	}
	c.mu.Unlock()
	writeJSON(w, 200, map[string]any{"step": int(step / time.Second), "range": rng, "nodes": out})
}

func (c *Controller) histPath() string { return filepath.Join(c.dataDir, "nodehist.json") }

// loadHist reads the saved 5 minute points (the hour of 30 s points starts again).
func (c *Controller) loadHist() {
	if c.dataDir == "" {
		return
	}
	b, err := os.ReadFile(c.histPath())
	if err != nil {
		return
	}
	var saved struct {
		Nodes map[string][]histPoint `json:"nodes"`
	}
	if json.Unmarshal(b, &saved) != nil {
		log.Printf("nodehist.json is not readable; the node charts start empty")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.hist == nil {
		c.hist = map[string]*nodeHist{}
	}
	cut := time.Now().Add(-histCoarsePoints * histCoarseStep).Unix()
	for id, pts := range saved.Nodes {
		var keep []histPoint
		for _, p := range pts {
			if p.T > cut {
				keep = append(keep, p)
			}
		}
		if len(keep) > histCoarsePoints {
			keep = keep[len(keep)-histCoarsePoints:]
		}
		if len(keep) > 0 {
			c.hist[id] = &nodeHist{coarse: keep}
		}
	}
}

// saveHist writes the 5 minute points of every node that still exists.
func (c *Controller) saveHist() {
	c.saveEnergy()
	if c.dataDir == "" {
		return
	}
	c.mu.Lock()
	out := map[string][]histPoint{}
	for id, h := range c.hist {
		if _, known := c.nodes[id]; known && len(h.coarse) > 0 {
			out[id] = append([]histPoint(nil), h.coarse...)
		}
	}
	c.mu.Unlock()
	b, err := json.Marshal(map[string]any{"nodes": out})
	if err == nil {
		err = writeFileAtomic(c.histPath(), b, 0o600)
	}
	if err != nil {
		log.Printf("saving node history: %v", err)
	}
}

func (c *Controller) histSaveLoop() {
	for range time.Tick(histSaveEvery) {
		c.saveHist()
	}
}
