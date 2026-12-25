package main

// Power draw as far as the machine reports it, for the energy estimate on the Spending page.
// Only parts that have a sensor count: NVIDIA cards (nvidia-smi), AMD and Intel cards that expose
// hwmon power, and the CPU package through the kernel's RAPL counters (Linux; some kernels allow
// only root to read them, and a node installed as a service is root). The total leaves out the
// board, memory, disks, fans and the power supply's losses, so it is an under-estimate.

import (
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// gpuPowerW reads a Linux GPU's draw in watts from its hwmon sensor (microwatts in power1_average,
// or power1_input on some drivers), or 0.
func gpuPowerW(dev string) float64 {
	for _, name := range []string{"power1_average", "power1_input"} {
		ins, _ := filepath.Glob(filepath.Join(dev, "hwmon", "hwmon*", name))
		for _, p := range ins {
			if uw := readUint(p); uw > 0 && uw < 5000e6 {
				return float64(uw) / 1e6
			}
		}
	}
	return 0
}

// nvidiaPower is the draw of a Windows machine's NVIDIA cards, as nvidia-smi gives it. Unlike on Linux nothing else in the
// heartbeat needs that program there, so the heartbeat never waits for it: it takes the last answer, and a new one is
// fetched beside it.
type nvidiaPower struct {
	mu     sync.Mutex
	watts  float64
	at     time.Time // of watts
	asked  time.Time
	asking bool
}

const (
	nvidiaPowerEvery = 30 * time.Second // the page sums it over hours: that is often enough
	nvidiaPowerOld   = 2 * time.Minute  // an answer from before this is no longer the draw
)

// now is the last known draw in watts, or 0. ask is nvidiaSMI.
func (p *nvidiaPower) now(at time.Time, ask func() map[string]nvidiaStat) float64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	if !p.asking && (p.asked.IsZero() || at.Sub(p.asked) >= nvidiaPowerEvery) {
		p.asking, p.asked = true, at
		go func() {
			w := nvidiaWatts(ask())
			p.mu.Lock()
			defer p.mu.Unlock()
			p.asking, p.watts, p.at = false, w, at
		}()
	}
	if at.Sub(p.at) > nvidiaPowerOld {
		return 0
	}
	return p.watts
}

// nvidiaWatts adds up the cards' draw.
func nvidiaWatts(rows map[string]nvidiaStat) float64 {
	var w float64
	for _, r := range rows {
		w += r.PowerW
	}
	return float64(int(w*10)) / 10
}

// raplSampler turns the CPU package energy counters (microjoules) into watts between two samples.
type raplSampler struct {
	prev   map[string]uint64
	prevAt time.Time
}

// raplPackages lists the energy counters of the CPU packages (not their cores or DRAM sub-zones).
var raplGlob = "/sys/class/powercap/*-rapl:[0-9]"

func raplPackages() []string {
	all, _ := filepath.Glob(raplGlob)
	var zones []string
	for _, z := range all { // only CPU packages: "psys" is the whole platform and already includes them
		if b, err := os.ReadFile(filepath.Join(z, "name")); err == nil && !strings.HasPrefix(strings.TrimSpace(string(b)), "package-") {
			continue
		}
		zones = append(zones, z)
	}
	return zones
}

func (r *raplSampler) watts(now time.Time) float64 {
	zones := raplPackages()
	if len(zones) == 0 {
		return 0
	}
	cur := map[string]uint64{}
	var uj uint64
	prev, prevAt := r.prev, r.prevAt
	for _, z := range zones {
		b, err := os.ReadFile(filepath.Join(z, "energy_uj"))
		if err != nil {
			continue
		}
		v, err := strconv.ParseUint(strings.TrimSpace(string(b)), 10, 64)
		if err != nil {
			continue
		}
		cur[z] = v
		if p, ok := prev[z]; ok {
			if v >= p {
				uj += v - p
			} else if m := readUint(filepath.Join(z, "max_energy_range_uj")); m > p { // the counter wrapped
				uj += m - p + v
			}
		}
	}
	r.prev, r.prevAt = cur, now
	dt := now.Sub(prevAt).Seconds()
	if prev == nil || dt < 1 || dt > 120 {
		return 0
	}
	w := float64(uj) / 1e6 / dt
	if w <= 0 || w > 5000 {
		return 0
	}
	return w
}
