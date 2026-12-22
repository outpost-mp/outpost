package main

import "testing"

// TS-3: a decision model that is too slow several times in a row is skipped for a while; one late pick, or
// late picks with a timely one between them, change nothing.
func TestDecideBacksOffAfterSlowPicksInARow(t *testing.T) {
	reset := func() { decideCoolUntil.Store(0); decideSlowRuns.Store(0) }
	reset()
	defer reset()
	for i := 0; i < decideSlowLimit-1; i++ {
		decideTooSlow()
	}
	if decideCooling() {
		t.Fatalf("paused after %d slow picks, want %d", decideSlowLimit-1, decideSlowLimit)
	}
	decideInTime()
	for i := 0; i < decideSlowLimit-1; i++ {
		decideTooSlow()
	}
	if decideCooling() {
		t.Fatal("a pick in time did not reset the count")
	}
	decideTooSlow()
	if !decideCooling() {
		t.Fatalf("not paused after %d slow picks in a row", decideSlowLimit)
	}
	if decideSlowRuns.Load() != 0 {
		t.Fatal("the count was not reset by the pause")
	}
}
