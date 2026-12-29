package main

import (
	"testing"
)

// Calls made side by side saw the same room under a cap and passed it together.
func TestCallsUnderWayHoldTheirEstimateUnderTheCap(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), tasks: map[string]*Task{}}
	tk := &Task{ID: "t"}
	est := func(maxOut int) float64 { return float64(maxOut) / 1000 } // $1 per 1000 tokens

	maxOut, release, wait, _, _ := c.capFit(tk, 1.5, est, 1000, 1000)
	if release == nil || maxOut != 1000 || wait != nil {
		t.Fatalf("first call: %d %v", maxOut, wait)
	}
	_, r2, wait, _, _ := c.capFit(tk, 1.5, est, 1000, 1000)
	if r2 != nil || wait == nil {
		t.Fatal("the second call saw the room the first one holds")
	}
	tk.CostUSD = 0.2 // the first one is counted and cost less than it held
	release()
	release()
	select {
	case <-wait:
	default:
		t.Fatal("whoever waited was not told")
	}
	if _, r, _, _, _ := c.capFit(tk, 1.5, est, 1000, 1000); r == nil {
		t.Fatal("no room after the first call ended")
	} else {
		r()
	}
	// Room for the second call only if cut short: it waits for the first instead.
	_, r1, _, _, _ := c.capFit(tk, 2, est, 1000, 100)
	if _, r, wait, _, _ := c.capFit(tk, 2, est, 1000, 100); r != nil || wait == nil {
		t.Error("the second call was cut short for money that was only held")
	}
	r1()
	tk.CostUSD = 1
	if _, r, wait, got, kind := c.capFit(tk, 1.5, est, 1000, 1000); r != nil || wait != nil || got != 1 || kind != "" {
		t.Errorf("a cap that is too small pauses: %v %v %v %q", r != nil, wait != nil, got, kind)
	}
	c.settings.MonthlyCapUSD = 0.5
	tk.CostUSD = 0
	if _, r, wait, _, kind := c.capFit(tk, 100, est, 1000, 1000); r != nil || wait != nil || kind != "monthly" {
		t.Errorf("monthly: %v %v %q", r != nil, wait != nil, kind)
	}
}
