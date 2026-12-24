package main

// Node history for the charts on the Nodes page: each node's CPU, RAM, GPU,
// VRAM, GPU temperature and measured speed, plus the wait for the first token
// and the prompt reading speed of real model calls (recordCallSpeed). Heartbeats
// arrive every 10 s; they are averaged into 30 s points, 120 per node (the last
// hour, memory only: the sparklines in the list), into 5-minute points, 2,016
// per node (seven days, about 50 KB a node), and into one point a day (UTC
// days), 90 per node (about 10 KB a node). The 5-minute and daily points are
// saved to nodehist.json every ten minutes and when the controller stops, so a
// restart keeps them.

import (
	"encoding/json"
	"log"
	"math"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"time"
)

const (
	histStep   = 30 * time.Second
	histPoints = 120 // one hour

	histCoarseStep   = 5 * time.Minute
	histCoarsePoints = 2016 // seven days
	histDayStep      = 24 * time.Hour
	histDayPoints    = 90 // about three months
	histSaveEvery    = 10 * time.Minute
)

// histPoint is one 30 s average. A value of -1 means "not reported" (no GPU, no
// temperature sensor, no model loaded), so the chart leaves a gap.
type histPoint struct {
	T    int64           `json:"t"` // unix seconds at the start of the 30 s step
	CPU  float32         `json:"cpu"`
	RAM  float32         `json:"ram"`
	GPU  float32         `json:"gpu"`
	VRAM float32         `json:"vram"`
	Temp float32         `json:"temp"` // hottest GPU, °C
	TPS  float32         `json:"tps"`  // measured speed of the loaded model
	FT   float32         `json:"ft"`   // wait for the first token of a real call, seconds
	PP   float32         `json:"pp"`   // prompt reading speed of a real call, tokens/s
	n    [histFields]int // samples averaged into each field (fields reported by fewer samples keep their own count)
}

// histFields is the number of averaged fields, in the order of histPoint.vals.
const histFields = 7

// vals points at the averaged fields (Temp is the hottest, not an average).
func (p *histPoint) vals() [histFields]*float32 {
	return [histFields]*float32{&p.CPU, &p.RAM, &p.GPU, &p.VRAM, &p.TPS, &p.FT, &p.PP}
}

type nodeHist struct {
	pts    []histPoint // 30 s steps, the last hour
	coarse []histPoint // 5 minute steps, the last seven days
	daily  []histPoint // one point a day, the last 90 days
	hold   bool        // the clock may be wrong: drop nothing for its age (clockwatch.go)
}

// histSample turns one heartbeat into the values of a point.
func histSample(h *Hello, hb *Heartbeat, bench *NodeBench) histPoint {
	p := histPoint{CPU: float32(hb.CPUPct), GPU: -1, VRAM: -1, Temp: -1, TPS: -1, FT: -1, PP: -1}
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

// add merges a sample into the current 30 s, 5 minute and daily points.
func (h *nodeHist) add(now time.Time, s histPoint) {
	mergeHist(&h.pts, histStep, histPoints, now, s, h.hold)
	mergeHist(&h.coarse, histCoarseStep, histCoarsePoints, now, s, h.hold)
	mergeHist(&h.daily, histDayStep, histDayPoints, now, s, h.hold)
}

// callSample is a point carrying only what one model call measured; every other field is "not reported".
func callSample(out *InferenceOutput) (histPoint, bool) {
	p := histPoint{CPU: -1, RAM: -1, GPU: -1, VRAM: -1, Temp: -1, TPS: -1, FT: -1, PP: -1}
	if out == nil {
		return p, false
	}
	if out.FirstTokenMS > 0 {
		p.FT = float32(out.FirstTokenMS) / 1000
	}
	if out.PromptTPS > 0 {
		p.PP = float32(out.PromptTPS)
	}
	return p, p.FT >= 0 || p.PP >= 0
}

// recordCallSpeed adds the first-token wait and prompt speed of a finished call on a node.
// Nodes older than these fields report neither, and nothing is added. A zero now means the time
// read under the lock, as heartbeats do, so points stay in order.
func (c *Controller) recordCallSpeed(id string, out *InferenceOutput, now time.Time) {
	s, ok := callSample(out)
	if !ok || id == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.IsZero() {
		now = time.Now()
	}
	n, known := c.nodes[id]
	if !known {
		return
	}
	c.noteReadSpeedLocked(n, out)
	h := c.peekLiveLocked(id).hist
	if h == nil {
		h = &nodeHist{}
		c.liveLocked(id).hist = h
	}
	h.hold = !c.clk.settled(now)
	h.add(now, s)
	if s.FT >= 0 {
		w := c.whyLocked(id)
		w.calls++
		w.firstToken += float64(out.FirstTokenMS) / 1000
	}
}

// mergeHist merges a sample into the point for its step (a running average per
// field, each with its own count; a "not reported" value stays -1 only if every
// sample in the step lacked it), starts a new point when the step changed and
// drops points older than keep steps (with hold, only when there are twice as many). Points stay in the order of
// their times also when the clock was set back.
func mergeHist(pts *[]histPoint, step time.Duration, keep int, now time.Time, s histPoint, hold bool) {
	t := now.Truncate(step).Unix()
	n := len(*pts)
	for n > 0 && (*pts)[n-1].T > t {
		n--
	}
	if n > 0 && (*pts)[n-1].T == t {
		p := &(*pts)[n-1]
		pv, sv := p.vals(), s.vals()
		for i := range pv {
			old, v := *pv[i], *sv[i]
			switch {
			case v < 0:
				continue
			case old < 0:
				*pv[i], p.n[i] = v, 1
				continue
			case p.n[i] == 0: // read back from a file written before the counts were saved
				p.n[i] = 1
			}
			*pv[i] = (old*float32(p.n[i]) + v) / float32(p.n[i]+1)
			p.n[i]++
		}
		p.Temp = max(p.Temp, s.Temp)
		return
	}
	s.T = t
	for i, v := range s.vals() {
		s.n[i] = 0
		if *v >= 0 {
			s.n[i] = 1
		}
	}
	*pts = slices.Insert(*pts, n, s)
	if hold {
		if over := len(*pts) - 2*keep; over > 0 {
			*pts = append((*pts)[:0], (*pts)[over:]...)
		}
		return
	}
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
	h := c.peekLiveLocked(id).hist
	if h == nil {
		h = &nodeHist{}
		c.liveLocked(id).hist = h
	}
	var hello *Hello
	var bench *NodeBench
	if n := c.nodes[id]; n != nil {
		hello, bench = n.Hello, n.Bench
	}
	h.hold = !c.clk.settled(now)
	h.add(now, histSample(hello, hb, bench))
	c.recordEnergyLocked(id, hb, now)
}

// handleNodeHistory returns every node's history, oldest point first: ?range=1h (the default,
// 30 s points), 24h or 7d (5 minute points), or 90d (one point a day).
func (c *Controller) handleNodeHistory(w http.ResponseWriter, r *http.Request) {
	rng := r.URL.Query().Get("range")
	step, keep := histStep, 0
	switch rng {
	case "24h":
		step, keep = histCoarseStep, int(24*time.Hour/histCoarseStep)
	case "7d":
		step, keep = histCoarseStep, histCoarsePoints
	case "90d":
		step, keep = histDayStep, histDayPoints
	default:
		rng = "1h"
	}
	c.mu.Lock()
	out := map[string][]histPoint{}
	now := time.Now()
	r1 := func(v float32) float32 { return float32(math.Round(float64(v)*10) / 10) } // one decimal is plenty for a chart
	for id, lv := range c.lives {
		h := lv.hist
		if h == nil {
			continue
		}
		if _, known := c.nodes[id]; known {
			src := h.pts
			switch {
			case step == histDayStep:
				src = h.daily
			case keep > 0:
				src = h.coarse[max(0, len(h.coarse)-keep):]
			}
			for len(src) > 0 && src[len(src)-1].T > now.Unix() { // written while the clock was ahead
				src = src[:len(src)-1]
			}
			pts := make([]histPoint, len(src))
			for i, p := range src {
				pts[i] = histPoint{T: p.T, CPU: r1(p.CPU), RAM: r1(p.RAM), GPU: r1(p.GPU), VRAM: r1(p.VRAM), Temp: r1(p.Temp), TPS: r1(p.TPS), FT: float32(math.Round(float64(p.FT)*100) / 100), PP: r1(p.PP)}
			}
			out[id] = pts
		}
	}
	c.mu.Unlock()
	writeJSON(w, 200, map[string]any{"step": int(step / time.Second), "range": rng, "nodes": out})
}

func (c *Controller) histPath() string { return filepath.Join(c.dataDir, "nodehist.json") }

// savedPoint is a point as nodehist.json keeps it: with its sample counts, so a restart in the
// middle of a day keeps averaging that day's point instead of starting it over.
type savedPoint struct {
	histPoint
	N []int `json:"n,omitempty"`
}

func toSaved(pts []histPoint) []savedPoint {
	out := make([]savedPoint, len(pts))
	for i, p := range pts {
		out[i] = savedPoint{histPoint: p, N: append([]int(nil), p.n[:]...)}
	}
	return out
}

// fromSaved keeps the points newer than cut, at most keep of them.
func fromSaved(pts []savedPoint, cut int64, keep int) []histPoint {
	var out []histPoint
	for _, sp := range pts {
		if sp.T <= cut {
			continue
		}
		p := sp.histPoint
		if sp.N == nil { // written before the first-token and prompt speed fields: they were not measured
			p.FT, p.PP = -1, -1
		}
		copy(p.n[:], sp.N)
		out = append(out, p)
	}
	if len(out) > keep {
		out = out[len(out)-keep:]
	}
	return out
}

// loadHist reads the saved 5 minute and daily points (the hour of 30 s points starts again).
func (c *Controller) loadHist() {
	if c.dataDir == "" {
		return
	}
	b, err := os.ReadFile(c.histPath())
	if err != nil {
		return
	}
	var saved struct {
		Nodes map[string][]savedPoint `json:"nodes"`
		Daily map[string][]savedPoint `json:"daily"`
	}
	if json.Unmarshal(b, &saved) != nil {
		log.Printf("nodehist.json is not readable; the node charts start empty")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	from := func(keep int, step time.Duration) (int64, int) {
		if !c.clk.settled(now) {
			return 0, 2 * keep
		}
		return now.Add(-time.Duration(keep) * step).Unix(), keep
	}
	coarseCut, coarseMax := from(histCoarsePoints, histCoarseStep)
	dailyCut, dailyMax := from(histDayPoints, histDayStep)
	get := func(id string) *nodeHist {
		if c.peekLiveLocked(id).hist == nil {
			c.liveLocked(id).hist = &nodeHist{}
		}
		return c.peekLiveLocked(id).hist
	}
	for id, pts := range saved.Nodes {
		if keep := fromSaved(pts, coarseCut, coarseMax); len(keep) > 0 {
			get(id).coarse = keep
		}
	}
	for id, pts := range saved.Daily {
		if keep := fromSaved(pts, dailyCut, dailyMax); len(keep) > 0 {
			get(id).daily = keep
		}
	}
}

// saveHist writes the 5 minute and daily points of every node that still exists.
func (c *Controller) saveHist() {
	c.saveEnergy()
	if c.dataDir == "" {
		return
	}
	c.mu.Lock()
	out, daily := map[string][]savedPoint{}, map[string][]savedPoint{}
	for id, lv := range c.lives {
		h := lv.hist
		if h == nil {
			continue
		}
		if _, known := c.nodes[id]; !known {
			continue
		}
		if len(h.coarse) > 0 {
			out[id] = toSaved(h.coarse)
		}
		if len(h.daily) > 0 {
			daily[id] = toSaved(h.daily)
		}
	}
	c.mu.Unlock()
	b, err := json.Marshal(map[string]any{"nodes": out, "daily": daily})
	if err == nil {
		err = writeFileAtomic(c.histPath(), b, 0o600)
	}
	if err != nil {
		log.Printf("could not save the node history; the charts lose this part at a restart: %v", explainErr(err))
	}
}

func (c *Controller) histSaveLoop() {
	for range time.Tick(histSaveEvery) {
		c.saveHist()
	}
}
