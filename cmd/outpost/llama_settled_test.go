package main

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestSettledDecide(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	st := &settledState{}
	// First use adopts the newest build any node runs, so nothing is reinstalled on upgrade.
	if got, _ := st.decide(t0, "a", "b300", []string{"b100", "b200"}); got != "b200" {
		t.Fatalf("adopt: %s", got)
	}
	// Younger than a week: no trial.
	if got, _ := st.decide(t0.Add(6*24*time.Hour), "a", "b300", nil); got != "b200" || st.Trial != "" {
		t.Fatalf("early: %s %s", got, st.Trial)
	}
	// A week: the first node to ask takes the trial, the others stay.
	now := t0.Add(7 * 24 * time.Hour)
	if got, _ := st.decide(now, "a", "b300", nil); got != "b300" || st.Trial != "b300" {
		t.Fatalf("trial: %s", got)
	}
	if got, _ := st.decide(now, "b", "b300", nil); got != "b200" {
		t.Fatalf("other node: %s", got)
	}
	// Not proven: nobody follows, and the trial expires.
	if got, _ := st.decide(now.Add(40*time.Hour), "b", "b300", nil); got != "b200" || st.Trial != "b300" {
		t.Fatalf("unproven: %s", got)
	}
	if got, _ := st.decide(now.Add(49*time.Hour), "b", "b300", nil); got != "b200" || st.Failed["b300"] == "" || st.Trial != "" {
		t.Fatalf("expired: %s %v", got, st.Failed)
	}
	// A failed build is not tried again; a newer one is.
	if got, _ := st.decide(now.Add(50*time.Hour), "b", "b300", nil); got != "b200" || st.Trial != "" {
		t.Fatalf("failed retried: %s", got)
	}
	if got, _ := st.decide(now.Add(50*time.Hour), "b", "b310", nil); got != "b310" || st.TrialNode != "b" {
		t.Fatalf("next trial: %s", got)
	}
	// Proven: the rest follow after the soak, not before.
	st.Proven = now.Add(51 * time.Hour)
	if got, _ := st.decide(now.Add(60*time.Hour), "a", "b310", nil); got != "b200" {
		t.Fatalf("soaking: %s", got)
	}
	at := now.Add(76 * time.Hour)
	if got, _ := st.decide(at, "a", "b310", nil); got != "b310" || st.Build != "b310" || st.Trial != "" || !st.Since.Equal(at) {
		t.Fatalf("settled: %s %+v", got, st)
	}
}

func TestSettledForceAndPromote(t *testing.T) {
	t0 := time.Now()
	st := &settledState{Build: "b200", Since: t0}
	st.Force = true
	if got, _ := st.decide(t0, "a", "b250", nil); got != "b250" || st.Force {
		t.Fatalf("force: %s", got)
	}
	st.Proven = t0
	st.settle(t0)
	if st.Build != "b250" || st.Trial != "" {
		t.Fatalf("promote: %+v", st)
	}
}

func TestSettledTargetAndPin(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), rtCache: &runtimeCache{}, nodes: map[string]*NodeRec{}}
	ctx := context.Background()
	// Offline (no release list): adopts what the nodes run.
	c.nodes["a"] = &NodeRec{ID: "a", Hello: &Hello{Runtime: &RuntimeInfo{Build: "b100", Variant: "linux-x64-cpu"}}}
	if got := c.settledTarget(ctx, "a", "linux-x64-cpu", "b100"); got != "b100" {
		t.Fatalf("adopt: %s", got)
	}
	// The state is saved.
	if _, err := os.Stat(filepath.Join(c.dataDir, "runtime", "settled.json")); err != nil {
		t.Fatal(err)
	}
	// A node already on a newer build is not moved back.
	if got := c.settledTarget(ctx, "a", "linux-x64-cpu", "b150"); got != "b150" {
		t.Fatalf("stays ahead: %s", got)
	}
	// A special-build model takes the newest release (empty = no settled target).
	if got := c.settledTarget(wantNewestBuild(ctx), "a", "linux-x64-cpu", "b100"); got != "" {
		t.Fatalf("special: %s", got)
	}
	// A failed build does not count as "ahead".
	c.rtCache.st.Failed = map[string]string{"b150": "x"}
	if got := c.settledTarget(ctx, "a", "linux-x64-cpu", "b150"); got != "b100" {
		t.Fatalf("failed ahead: %s", got)
	}
}

func TestKeptBuildsPrune(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), rtCache: &runtimeCache{}}
	dir := filepath.Join(c.runtimeDir(), "linux-x64-cpu")
	os.MkdirAll(dir, 0o755)
	now := time.Now()
	for i, b := range []string{"b1", "b2", "b3", "b4", "b5"} {
		name := "llama-" + b + ".tar.gz"
		os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644)
		c.saveKeptRec(&RuntimeRec{Variant: "linux-x64-cpu", Build: b, Archive: name, Downloaded: now.Add(time.Duration(i) * time.Minute)})
	}
	for _, b := range []string{"b3", "b4", "b5"} {
		if c.keptRec("linux-x64-cpu", b, llamaDefaultRepo) == nil {
			t.Errorf("%s should be kept", b)
		}
	}
	for _, b := range []string{"b1", "b2"} {
		if c.keptRec("linux-x64-cpu", b, llamaDefaultRepo) != nil {
			t.Errorf("%s should be gone", b)
		}
	}
	// The settled build is kept even when it is old.
	c.rtCache.st = settledState{Build: "b3"}
	c.rtCache.stLoaded = true
	os.WriteFile(filepath.Join(dir, "llama-b6.tar.gz"), []byte("x"), 0o644)
	c.saveKeptRec(&RuntimeRec{Variant: "linux-x64-cpu", Build: "b6", Archive: "llama-b6.tar.gz", Downloaded: now.Add(time.Hour)})
	os.WriteFile(filepath.Join(dir, "llama-b7.tar.gz"), []byte("x"), 0o644)
	c.saveKeptRec(&RuntimeRec{Variant: "linux-x64-cpu", Build: "b7", Archive: "llama-b7.tar.gz", Downloaded: now.Add(2 * time.Hour)})
	if c.keptRec("linux-x64-cpu", "b3", llamaDefaultRepo) == nil || c.keptRec("linux-x64-cpu", "b4", llamaDefaultRepo) != nil {
		t.Error("the settled build must survive pruning, the oldest unprotected one must not")
	}
}
