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

// The failed version's starts are its own: the version the controller goes back to begins without safe mode.
func TestTrialRollbackForgetsTheFailedStarts(t *testing.T) {
	data := t.TempDir()
	agent := filepath.Join(data, "agent")
	if err := os.Rename(trialDir(t), agent); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	for i := 1; i <= trialMaxStarts; i++ {
		if _, back := trialRollbackTarget(agent, Version); back {
			t.Fatalf("start %d went back", i)
		}
		if safe := recordStart(data, now); safe != (i == trialMaxStarts) {
			t.Fatalf("start %d: safe mode %v", i, safe)
		}
	}
	if _, back := trialRollbackTarget(agent, Version); !back {
		t.Fatal("no rollback")
	}
	if recordStart(data, now) {
		t.Error("the older version starts in safe mode")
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
	if got := c.trialFailedLocked(n, ""); got != "" || c.peekLiveLocked("n1").update != nil {
		t.Fatal("no report, no change")
	}
	note := c.trialFailedLocked(n, Version+"\nOutpost "+Version+" could not connect")
	u := c.peekLiveLocked("n1").update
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

// A controller that keeps crashing on a new version goes back by itself, and automatic install must not bring that
// version back at its next check.
func TestControllerHoldsTheVersionItCouldNotStart(t *testing.T) {
	c := holdRig(t) // the nodes run 9.9.9 already and the controller is offered it
	restarts := 0
	c.restartHook = func(*Release) error { restarts++; return nil }

	// The new version's part: it fails at every start. The tests can only run as Version, so that is what fails here.
	dir := trialDir(t)
	for i := 1; i <= trialMaxStarts; i++ {
		trialRollbackTarget(dir, Version)
	}
	if _, err := os.Stat(trialFailedPath(dir)); err == nil {
		t.Fatal("a version still on trial is reported as failed")
	}
	if _, back := trialRollbackTarget(dir, Version); !back {
		t.Fatal("not rolled back")
	}
	note := takeTrialFailed(dir)
	if ver, msg, _ := strings.Cut(note, "\n"); ver != Version || !strings.Contains(msg, "started 3 times") || !strings.Contains(msg, "went back to 0.1.0") {
		t.Fatalf("note %q", note)
	}

	// The older version's part, at its next start.
	if err := os.MkdirAll(c.agentDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	noteTrialFailed(c.agentDir(), strings.ReplaceAll(note, Version, "9.9.9"))
	c.holdOwnTrialFailed()
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Fatalf("hold %q", c.settings.GitHubHoldVersion)
	}
	if n := ownerTold(t, c, "update_failed"); !strings.Contains(n.Message, "Outpost 9.9.9 started 3 times") {
		t.Errorf("told %q", n.Message)
	}
	if c.autoInstall(); restarts != 0 {
		t.Error("automatic install brought the version back")
	}

	// Once only: a person who lifts the hold to try again is not overruled by the next start.
	c.settings.GitHubHoldVersion = ""
	if c.holdOwnTrialFailed(); c.settings.GitHubHoldVersion != "" {
		t.Error("the same failure was held against the version twice")
	}
	if c.autoInstall(); restarts != 1 {
		t.Errorf("%d restarts after the hold was lifted", restarts)
	}
}

// A note that an older controller left unread, or a damaged one, holds nothing back.
func TestControllerIgnoresANoteThatIsNotAboutANewerVersion(t *testing.T) {
	c := testController(t)
	if err := os.MkdirAll(c.agentDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, note := range []string{Version + "\nit runs after all", "0.1.0\nlong passed", "9.9.9", "9.9.9\n", "\nno version", "zzz\nno version", ""} {
		noteTrialFailed(c.agentDir(), note)
		c.holdOwnTrialFailed()
		if c.settings.GitHubHoldVersion != "" {
			t.Errorf("%q: held %q", note, c.settings.GitHubHoldVersion)
		}
		if _, err := os.Stat(trialFailedPath(c.agentDir())); err == nil {
			t.Errorf("%q: the note is still there", note)
		}
	}
}

// Stopping the program soon after its start, several times, is not a version that fails.
func TestStoppedStartsAreNotFailedStarts(t *testing.T) {
	dir := trialDir(t)
	for range trialMaxStarts + 2 {
		if _, back := trialRollbackTarget(dir, Version); back {
			t.Fatal("rolled back although every start was ended by hand")
		}
		trialStopped(dir)
	}
	beginTrial(dir, "0.1.0", "9.9.9")
	writeTrial(dir, updateTrial{From: "0.1.0", To: "9.9.9", Starts: 2})
	if trialStopped(dir); func() int { tr, _ := readTrial(dir); return tr.Starts }() != 2 {
		t.Error("another version's count was changed")
	}
}
