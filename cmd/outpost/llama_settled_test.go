package main

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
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
	// Expired without proof: nothing is known against the build (its node was off, asleep or pooled), so it
	// is not marked failed. The trial moves to the node that is loading now.
	if got, _ := st.decide(now.Add(49*time.Hour), "b", "b300", nil); got != "b300" || len(st.Failed) != 0 || st.TrialNode != "b" || !st.Proven.IsZero() {
		t.Fatalf("expired: %s failed=%v node=%s", got, st.Failed, st.TrialNode)
	}
	if got, _ := st.decide(now.Add(49*time.Hour), "a", "b300", nil); got != "b200" {
		t.Fatalf("the node that lost the trial: %s", got)
	}
	// A failed build is not tried again; a newer one is.
	st.fail("b300", "it did not load a model")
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

// Only a build the node had and could not run ends its trial. A controller that cannot fetch the archive
// says nothing about the build: the node keeps what it has and the trial stays open.
func TestSettledTrialSurvivesFetchFailure(t *testing.T) {
	hello := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39"}
	variant, _ := nodeVariant(hello)
	if variant == "" {
		t.Fatal("no llama.cpp variant for a plain Linux node")
	}
	hello.Runtime = &RuntimeInfo{Build: "b200", Variant: variant}
	gone := httptest.NewServer(http.NotFoundHandler()) // GitHub, answering "not found" for every release
	defer gone.Close()
	t.Setenv("OUTPOST_GITHUB_API", gone.URL)
	newC := func() *Controller {
		c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"a": {ID: "a", Hello: hello}}, conns: map[string]*nodeConn{"a": {}},
			runtimes: map[string]*RuntimeRec{}, nodeOps: map[string]*nodeOpView{},
			rtCache: &runtimeCache{releases: []ghRelease{}, checked: time.Now(), repo: llamaDefaultRepo, stLoaded: true,
				locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}}
		c.rtCache.st = settledState{Build: "b200", Since: time.Now().Add(-8 * 24 * time.Hour), Trial: "b300", TrialNode: "a", TrialStart: time.Now()}
		return c
	}
	// The release list has no b300 archive (the fetch from GitHub failed): not the build's fault.
	c := newC()
	if err := c.installRuntimeOn(context.Background(), "a", ""); err != nil {
		t.Fatalf("the node has a working build and should carry on with it: %v", err)
	}
	if st := c.rtCache.st; st.Trial != "b300" || len(st.Failed) != 0 {
		t.Fatalf("a failed fetch ended the trial: %+v", st)
	}
	// What counts as the node's verdict on a build, and what is only the wait or the transfer going wrong.
	for msg, want := range map[string]bool{
		"llama-server self-check failed: exit status 127": true,
		glibcTooOldMarker + " GLIBC_2.38 not found":       true,
		"timed out waiting for runtime":                   false,
		"download: unexpected EOF":                        false,
		"extract: write /x/llama-server: no space left":   false,
		context.Canceled.Error():                          true, // only the text; the real error value is checked below
	} {
		if got := nodeRefusedBuild(errors.New(msg)); got != want {
			t.Errorf("nodeRefusedBuild(%q) = %v, want %v", msg, got, want)
		}
	}
	if nodeRefusedBuild(errNodeAway) { // every reason it is given with: TestNodeAwayIsNotARefusedBuild
		t.Error("a node that went away counted as the node's verdict")
	}
	if nodeRefusedBuild(context.Canceled) || nodeRefusedBuild(context.DeadlineExceeded) || nodeRefusedBuild(nil) {
		t.Error("a cancelled wait counted as the node's verdict")
	}
	// A refusal ends the trial through installRuntimeOn's check.
	c = newC()
	var refused *buildRefused
	if err := error(&buildRefused{errors.New("x"), variant, "b300"}); !errors.As(err, &refused) {
		t.Fatal("buildRefused is not found by errors.As")
	}
	c.settledFailNode("a", variant, "b300", "it did not run")
	if st := c.rtCache.st; st.Trial != "" || st.Failed["b300"] == "" {
		t.Fatalf("a refused build stayed on trial: %+v", st)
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
