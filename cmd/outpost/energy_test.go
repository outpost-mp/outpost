package main

import (
	"math"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestParseNvidiaSMIPower(t *testing.T) {
	rows := parseNvidiaSMI("00000000:01:00.0, 8192, 100, 5, 40, 63.25\n00000000:02:00.0, 8192, 100, 5, 40, [N/A]\n00000000:03:00.0, 8192, 100, 5, 40\n")
	if len(rows) != 3 || rows[0].PowerW != 63.25 || rows[1].PowerW != 0 || rows[2].PowerW != 0 || rows[0].Slot != "0000:01:00.0" {
		t.Fatalf("%+v", rows)
	}
}

func TestEnergyLedger(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	c.nodes = map[string]*NodeRec{}
	c.nodes["n1"] = &NodeRec{ID: "n1", Name: "gpu-box"}
	t0 := time.Date(2026, 12, 6, 10, 0, 0, 0, time.Local)
	c.mu.Lock()
	hb := &Heartbeat{PowerW: 360}
	c.recordEnergyLocked("n1", hb, t0)                                              // the first heartbeat only starts the clock
	c.recordEnergyLocked("n1", hb, t0.Add(10*time.Second))                          // 360 W for 10 s = 1 Wh
	c.recordEnergyLocked("n1", hb, t0.Add(10*time.Minute))                          // a long gap is not counted
	c.recordEnergyLocked("n1", &Heartbeat{}, t0.Add(10*time.Minute+10*time.Second)) // no sensor: nothing
	c.settings.PowerPriceKWh = 0.5
	c.mu.Unlock()
	v := c.energyViewFor("2026-12")
	if math.Abs(v.KWh-0.001) > 1e-9 || len(v.Nodes) != 1 || v.Nodes[0].Name != "gpu-box" || math.Abs(v.Cost-0.0005) > 1e-9 || len(v.Days) != 1 {
		t.Fatalf("%+v", v)
	}
	if o := c.energyViewFor("2026-11"); o.KWh != 0 {
		t.Fatalf("other month: %+v", o)
	}
	c.saveEnergy()
	if _, err := os.Stat(filepath.Join(c.dataDir, "energy.json")); err != nil {
		t.Fatal(err)
	}
	c2 := testController(t)
	c2.dataDir = c.dataDir
	c2.loadEnergy()
	if v := c2.energyViewFor("2026-12"); math.Abs(v.KWh-0.001) > 1e-9 {
		t.Fatalf("after reload: %+v", v)
	}
}

func TestRaplAndHwmonPower(t *testing.T) {
	unixOnly(t)
	dir := t.TempDir()
	z := filepath.Join(dir, "intel-rapl:0")
	os.MkdirAll(z, 0o755)
	os.WriteFile(filepath.Join(z, "max_energy_range_uj"), []byte("1000000000\n"), 0o644)
	write := func(v string) { os.WriteFile(filepath.Join(z, "energy_uj"), []byte(v), 0o644) }
	old := raplGlob
	raplGlob = filepath.Join(dir, "*-rapl:[0-9]")
	defer func() { raplGlob = old }()
	var s raplSampler
	t0 := time.Now()
	write("100000000\n")
	if w := s.watts(t0); w != 0 {
		t.Fatalf("first sample has nothing to compare: %v", w)
	}
	write("150000000\n") // 50 J in 5 s = 10 W
	if w := s.watts(t0.Add(5 * time.Second)); math.Abs(w-10) > 1e-6 {
		t.Fatalf("watts = %v", w)
	}
	write("10000000\n") // wrapped: 1000-150+10 = 860 J in 10 s
	if w := s.watts(t0.Add(15 * time.Second)); math.Abs(w-86) > 1e-6 {
		t.Fatalf("wrapped watts = %v", w)
	}
	dev := filepath.Join(dir, "card")
	hm := filepath.Join(dev, "hwmon", "hwmon3")
	os.MkdirAll(hm, 0o755)
	os.WriteFile(filepath.Join(hm, "power1_average"), []byte("45000000\n"), 0o644)
	if w := gpuPowerW(dev); w != 45 {
		t.Fatalf("hwmon = %v", w)
	}
}
