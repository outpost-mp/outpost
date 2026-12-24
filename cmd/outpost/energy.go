package main

// Energy estimate (Spending page): each node reports the draw of the parts that have a power sensor
// (hw_power.go) in its heartbeat; the controller adds watts times the time since the last heartbeat
// into one number per node per day, and the Spending page shows kWh and, with a price per kWh, the
// cost. It counts only what the sensors see (graphics cards, CPU package on Linux), never the wall
// power, so it is an under-estimate, and nodes that report nothing (Windows without an NVIDIA card,
// Macs, a CPU without readable RAPL counters) are left out and named as such. Kept per day for 400
// days in energy.json; no per-task or per-answer figure.

import (
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

const (
	energyKeepDays = 400
	energyMaxGap   = 30 * time.Second // a longer gap between heartbeats is not counted (the node was away)
)

type energyLedger struct {
	Days  map[string]map[string]float64 `json:"days"` // "2026-12-06" -> node id -> watt-hours
	last  map[string]time.Time
	dirty bool
}

func (c *Controller) energyPath() string { return filepath.Join(c.dataDir, "energy.json") }

// recordEnergyLocked is called with c.mu held for every heartbeat.
func (c *Controller) recordEnergyLocked(id string, hb *Heartbeat, now time.Time) {
	e := c.energyLocked()
	prev, had := e.last[id]
	e.last[id] = now
	if !had || hb.PowerW <= 0 {
		return
	}
	dt := now.Sub(prev)
	if dt <= 0 || dt > energyMaxGap {
		return
	}
	day := now.Format("2006-01-02")
	if e.Days[day] == nil {
		e.Days[day] = map[string]float64{}
	}
	e.Days[day][id] += hb.PowerW * dt.Seconds() / 3600
	e.dirty = true
}

func (c *Controller) energyLocked() *energyLedger {
	if c.energy == nil {
		c.energy = &energyLedger{Days: map[string]map[string]float64{}, last: map[string]time.Time{}}
	}
	return c.energy
}

func (c *Controller) loadEnergy() {
	if c.dataDir == "" {
		return
	}
	b, err := os.ReadFile(c.energyPath())
	if err != nil {
		return
	}
	var saved energyLedger
	if json.Unmarshal(b, &saved) != nil {
		log.Printf("energy.json is not readable; the energy estimate starts again")
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.energyLocked()
	for d, m := range saved.Days {
		e.Days[d] = m
	}
}

func (c *Controller) saveEnergy() {
	if c.dataDir == "" {
		return
	}
	c.mu.Lock()
	e := c.energyLocked()
	if !e.dirty {
		c.mu.Unlock()
		return
	}
	cut, settled := time.Now().AddDate(0, 0, -energyKeepDays).Format("2006-01-02"), c.clk.settled(time.Now())
	for d := range e.Days {
		if settled && d < cut {
			delete(e.Days, d)
		}
	}
	b, err := json.Marshal(map[string]any{"days": e.Days})
	e.dirty = false
	c.mu.Unlock()
	if err == nil {
		err = writeFileAtomic(c.energyPath(), b, 0o600)
	}
	if err != nil {
		log.Printf("could not save energy.json; the electricity totals since the last save are lost at a restart: %v", explainErr(err))
	}
}

type energyNode struct {
	Name string  `json:"name"`
	KWh  float64 `json:"kwh"`
}

type energyDay struct {
	Day string  `json:"day"`
	KWh float64 `json:"kwh"`
}

type energyView struct {
	KWh      float64      `json:"kwh"`
	Price    float64      `json:"price_per_kwh"` // 0 = not set
	Cost     float64      `json:"cost"`
	Nodes    []energyNode `json:"nodes"`
	Days     []energyDay  `json:"days"`
	NoSensor []string     `json:"no_sensor,omitempty"` // online nodes that report no power at all
}

// energyViewFor sums one month ("2026-12"). Admin-only: it is the whole cluster's, not a person's.
func (c *Controller) energyViewFor(month string) *energyView {
	c.mu.Lock()
	defer c.mu.Unlock()
	e := c.energyLocked()
	v := &energyView{Price: c.settings.PowerPriceKWh, Nodes: []energyNode{}, Days: []energyDay{}}
	per := map[string]float64{}
	var days []string
	for d := range e.Days {
		if strings.HasPrefix(d, month) {
			days = append(days, d)
		}
	}
	sort.Strings(days)
	for _, d := range days {
		var day float64
		for id, wh := range e.Days[d] {
			per[id] += wh
			day += wh
		}
		v.Days = append(v.Days, energyDay{d, day / 1000})
		v.KWh += day / 1000
	}
	for id, wh := range per {
		name := "removed node"
		if n := c.nodes[id]; n != nil {
			name = displayName(n)
		}
		v.Nodes = append(v.Nodes, energyNode{name, wh / 1000})
	}
	sort.Slice(v.Nodes, func(i, j int) bool { return v.Nodes[i].KWh > v.Nodes[j].KWh })
	v.Cost = v.KWh * v.Price
	for id, n := range c.nodes {
		if c.peekLiveLocked(id).conn != nil && (c.peekLiveLocked(id).hb == nil || c.peekLiveLocked(id).hb.PowerW <= 0) {
			v.NoSensor = append(v.NoSensor, displayName(n))
		}
	}
	sort.Strings(v.NoSensor)
	return v
}

// handlePowerPrice sets the price of a kilowatt-hour (any currency; 0 turns the cost off).
func (c *Controller) handlePowerPrice(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Price *float64 `json:"price_per_kwh"`
	}
	if err := readJSONBody(w, r, &req); err != nil || req.Price == nil || *req.Price < 0 || *req.Price > 1000 {
		writeJSON(w, 400, map[string]string{"error": "give the price of one kWh as a number, or 0 to show kWh only"})
		return
	}
	c.mu.Lock()
	c.settings.PowerPriceKWh = *req.Price
	err := c.saveSettingsLocked()
	c.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]float64{"price_per_kwh": *req.Price})
}
