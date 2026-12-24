package main

import (
	"testing"
	"time"
)

// When no node could try the new version (every one is busy), an automatic install leaves the controller alone too:
// it used to log the refusal and then update the controller to a build nothing had run.
func TestAutoInstallLeavesControllerWhenNoNodeCouldStart(t *testing.T) {
	c, restarts := everythingRig(t)
	c.mu.Lock()
	for _, id := range []string{"a", "b", "c"} {
		c.jobs["j"+id] = &JobRec{ID: "j" + id, NodeID: id, Status: "running"}
	}
	c.mu.Unlock()
	c.autoInstall()
	if *restarts != 0 {
		t.Fatalf("the controller updated itself %d time(s) though no node had tried the version", *restarts)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rollout != nil {
		t.Errorf("a rollout is on record: %+v", c.rollout)
	}
}

// Nodes of another system passed, but every node with the controller's own system was busy: the controller's build
// is still untried, so the controller waits for the next check.
func TestAutoInstallWaitsForANodeOfItsOwnSystem(t *testing.T) {
	if thisPlatform() != "linux-amd64" {
		t.Skip("the rig's nodes are linux-amd64")
	}
	c, restarts := everythingRig(t)
	c.mu.Lock()
	c.releases["windows-amd64"] = &Release{Platform: "windows-amd64", Version: "9.9.9"}
	c.nodes["c"].Hello.OS = "windows"
	for _, id := range []string{"a", "b"} {
		c.jobs["j"+id] = &JobRec{ID: "j" + id, NodeID: id, Status: "running"}
	}
	c.mu.Unlock()
	done := make(chan struct{})
	go func() { c.autoInstall(); close(done) }()
	for i := 0; ; i++ {
		c.mu.Lock()
		started := c.updates["c"] != nil
		c.mu.Unlock()
		if started {
			break
		}
		if i > 500 {
			t.Fatal("the Windows node's update never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	c.nodes["c"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	if r := waitRollout(t, c); r.State != "done" {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	c.updates["c"].State = "done"
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("automatic install did not return")
	}
	if *restarts != 0 {
		t.Fatal("the controller took a build that no node of its own system had tried, though two could have")
	}
}

// A first node that tried the version the controller offers and went back puts that version on hold, though it is
// newer than the controller's own; a number the controller never offered still holds nothing.
func TestFailedTrialOfTheOfferedVersionIsHeld(t *testing.T) {
	c := rolloutRig(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes["a"]
	c.trialFailedLocked(n, "999.0.0\nmade up")
	if c.settings.GitHubHoldVersion != "" {
		t.Fatalf("a version nobody sent is held: %q", c.settings.GitHubHoldVersion)
	}
	c.trialFailedLocked(n, "9.9.9\nOutpost 9.9.9 could not connect")
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Fatalf("hold = %q, want 9.9.9: the next automatic check would send it again", c.settings.GitHubHoldVersion)
	}
}

// A first node that never comes back on the new version holds it as well.
func TestFirstNodeThatDoesNotComeBackHoldsTheVersion(t *testing.T) {
	c := rolloutRig(t)
	rolloutBackWait = 200 * time.Millisecond // restored by rolloutRig
	if _, err := c.startRollout([]string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	if r := waitRollout(t, c); r.State != "failed" {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Fatalf("hold = %q, want 9.9.9", c.settings.GitHubHoldVersion)
	}
}
