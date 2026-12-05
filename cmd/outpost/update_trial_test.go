package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestTrialRollsBackAfterCrashLoop(t *testing.T) {
	dir := t.TempDir()
	sfx := exeSuffix(runtime.GOOS)
	for _, v := range []string{"0.1.0", Version} {
		os.WriteFile(filepath.Join(dir, "outpost-"+v+sfx), []byte("x"), 0o755)
	}
	// "0.1.0" must be older than Version for the rollback to be valid.
	beginTrial(dir, "0.1.0", Version)
	for i := 1; i <= trialMaxStarts; i++ {
		if _, ok := trialRollbackTarget(dir, Version); ok {
			t.Fatalf("start %d should still be allowed", i)
		}
	}
	tgt, ok := trialRollbackTarget(dir, Version)
	if !ok || tgt.version != "0.1.0" {
		t.Fatalf("expected rollback to 0.1.0, got %v %v", tgt, ok)
	}
	if readPin(dir) != "0.1.0" {
		t.Fatal("rollback should pin the old version")
	}
	if _, ok := readTrial(dir); ok {
		t.Fatal("trial should be over")
	}
}

func TestTrialIgnoredForOtherVersionAndClearedByRollback(t *testing.T) {
	dir := t.TempDir()
	beginTrial(dir, "0.1.0", "9.9.9")
	if _, ok := trialRollbackTarget(dir, Version); ok {
		t.Fatal("the old binary must not count starts of the new one")
	}
	if tr, _ := readTrial(dir); tr.Starts != 0 {
		t.Fatal("old binary changed the count")
	}
	beginTrial(dir, Version, Version) // no trial for a same-version install
	if tr, _ := readTrial(dir); tr.To != "9.9.9" {
		t.Fatal("same-version install must not replace the trial")
	}
}

func trialDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	sfx := exeSuffix(runtime.GOOS)
	for _, v := range []string{"0.1.0", Version} {
		os.WriteFile(filepath.Join(dir, "outpost-"+v+sfx), []byte("x"), 0o755)
	}
	beginTrial(dir, "0.1.0", Version)
	return dir
}

// A node that starts fine on a new version but cannot connect, although the
// controller answers, goes back to the version before and leaves a note.
func TestTrialRollsBackWhenNodeCannotConnect(t *testing.T) {
	dir := trialDir(t)
	if _, ok := trialWatchStep(dir, trialConnectWait-time.Second); ok {
		t.Fatal("must wait the whole time before rolling back")
	}
	if _, ok := readTrial(dir); !ok {
		t.Fatal("the trial must stay open while waiting")
	}
	tgt, ok := trialWatchStep(dir, trialConnectWait)
	if !ok || tgt.version != "0.1.0" {
		t.Fatalf("expected rollback to 0.1.0, got %v %v", tgt, ok)
	}
	if readPin(dir) != "0.1.0" {
		t.Fatal("rollback should pin the old version")
	}
	if _, ok := readTrial(dir); ok {
		t.Fatal("trial should be over")
	}
	note := takeTrialFailed(dir)
	ver, msg, _ := strings.Cut(note, "\n")
	if ver != Version || !strings.Contains(msg, "went back to 0.1.0") {
		t.Fatalf("note = %q", note)
	}
	if takeTrialFailed(dir) != "" {
		t.Fatal("the note is reported once")
	}
	if _, ok := trialWatchStep(dir, time.Hour); ok {
		t.Fatal("no trial, nothing to roll back")
	}
}

// A controller that is away (zero reachable time) never causes a rollback,
// and the first accepted connection ends the trial for good.
func TestTrialWaitsForAnAbsentControllerAndEndsOnConnect(t *testing.T) {
	dir := trialDir(t)
	if _, ok := trialWatchStep(dir, 0); ok {
		t.Fatal("an unreachable controller is not the update's fault")
	}
	trialConnected(dir)
	if _, ok := readTrial(dir); ok {
		t.Fatal("a connection ends the trial")
	}
	if _, ok := trialWatchStep(dir, time.Hour); ok {
		t.Fatal("after a connection there is no rollback")
	}
	// The old binary must not end a trial that belongs to a newer one.
	beginTrial(dir, "0.1.0", "9.9.9")
	trialConnected(dir)
	if _, ok := readTrial(dir); !ok {
		t.Fatal("only the version on trial ends its trial")
	}
}

func TestControllerRecordsANodesOwnRollback(t *testing.T) {
	c := testController(t)
	n := &NodeRec{ID: "n1", Name: "alpha"}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.updates == nil {
		c.updates = map[string]*UpdateStatus{}
	}
	if got := c.trialFailedLocked(n, ""); got != "" || c.updates["n1"] != nil {
		t.Fatal("no report, no change")
	}
	note := c.trialFailedLocked(n, Version+"\nOutpost "+Version+" could not connect")
	u := c.updates["n1"]
	if u == nil || u.State != "failed" || u.Version != Version || !strings.Contains(note, "could not connect") {
		t.Fatalf("status = %+v, note = %q", u, note)
	}
	if c.settings.GitHubHoldVersion != Version {
		t.Fatalf("hold = %q, want %s", c.settings.GitHubHoldVersion, Version)
	}
	// A node cannot hold back a version the controller is not even on.
	c.trialFailedLocked(n, "999.0.0\nmade up")
	if c.settings.GitHubHoldVersion != Version {
		t.Fatalf("hold moved to %q", c.settings.GitHubHoldVersion)
	}
}
