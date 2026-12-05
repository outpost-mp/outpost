package main

import (
	"runtime"
	"testing"
	"time"
)

// A fresh controller holds only its own platform's program. Asking for an Add node code must make the
// update check want all five (the one-paste command downloads the node's program from the controller),
// unless update checks are off, everything is already here, or a check is running.
func TestFetchForAddNode(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses the test binary as an ELF")
	}
	srv, _ := ghStub(t, false)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	newC := func() *Controller {
		return &Controller{dataDir: t.TempDir(), releases: map[string]*Release{}, nodes: map[string]*NodeRec{}, ghRunning: true}
	}

	c := newC()
	if got := len(c.neededPlatformsLocked()); got != 1 {
		t.Fatalf("before Add node a fresh controller wants %d platforms, want 1", got)
	}
	c.fetchForAddNode()
	c.mu.Lock()
	wantAll := c.ghWantAll
	n := len(c.neededPlatformsLocked())
	c.mu.Unlock()
	if !wantAll || n != len(allPlatforms) {
		t.Fatalf("after Add node: wantAll=%v platforms=%d, want all %d", wantAll, n, len(allPlatforms))
	}
	if first := c.neededPlatformsLocked()[0]; first != thisPlatform() {
		t.Fatalf("this platform should come first, got %s", first)
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		done := c.releases[thisPlatform()] != nil && c.ghState.Busy == ""
		c.mu.Unlock()
		if done {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if c.releases[thisPlatform()] == nil {
		t.Fatalf("the update check did not store this platform's release (error %q)", c.ghState.Error)
	}

	idle := newC() // a controller whose update loop never started (every unit test) must not reach out
	idle.ghRunning = false
	idle.fetchForAddNode()
	if idle.ghWantAll {
		t.Fatal("started an update check without the update loop")
	}

	off := newC()
	off.settings.GitHubUpdatesOff = true
	off.fetchForAddNode()
	if off.ghWantAll {
		t.Fatal("fetched although update checks are off")
	}

	busy := newC() // a check is running: remember to fetch everything, and do it once that check ends
	busy.ghState.Busy = "checking"
	busy.fetchForAddNode()
	if !busy.ghWantAll {
		t.Fatal("did not ask for every platform while a check was running")
	}

	failed := newC() // a check that failed a moment ago is not repeated by every click
	failed.ghState.Error, failed.ghState.Checked = "boom", time.Now()
	failed.fetchForAddNode()
	if failed.ghWantAll {
		t.Fatal("retried straight after a failed check")
	}

	full := newC()
	for _, p := range allPlatforms {
		full.releases[p] = &Release{Version: "1.0.0"}
	}
	full.fetchForAddNode()
	if full.ghWantAll {
		t.Fatal("fetched although every platform is already here")
	}
}

// Several clicks while a check is running queue one wait, not one each; the flag clears when it is done.
func TestFetchForAddNodeQueuesOnce(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("uses the test binary as an ELF")
	}
	srv, _ := ghStub(t, false)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c := &Controller{dataDir: t.TempDir(), releases: map[string]*Release{}, nodes: map[string]*NodeRec{}, ghRunning: true}
	c.ghState.Busy = "checking"
	for i := 0; i < 5; i++ {
		c.fetchForAddNode()
	}
	c.mu.Lock()
	queued := c.ghAllQueued
	c.ghState.Busy = ""
	c.mu.Unlock()
	if !queued {
		t.Fatal("the first click did not queue a check")
	}
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		q := c.ghAllQueued
		c.mu.Unlock()
		if !q {
			return
		}
		time.Sleep(50 * time.Millisecond)
	}
	t.Fatal("ghAllQueued was not cleared after the queued check ran")
}
