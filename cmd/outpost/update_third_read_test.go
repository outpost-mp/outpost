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
		started := c.peekLiveLocked("c").update != nil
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
	c.peekLiveLocked("c").update.State = "done"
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

// A node that cannot update (busy) does not keep the controller back when another node of the controller's system
// already runs the new version: an earlier check updated it and put the controller off.
func TestAutoInstallGoesOnWhenAPeerAlreadyRunsTheVersion(t *testing.T) {
	if thisPlatform() != "linux-amd64" {
		t.Skip("the rig's nodes are linux-amd64")
	}
	c, restarts := everythingRig(t)
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion, c.nodes["b"].Hello.AgentVersion = "9.9.9", "9.9.9"
	c.jobs["jc"] = &JobRec{ID: "jc", NodeID: "c", Status: "running"}
	c.mu.Unlock()
	c.autoInstall()
	if *restarts != 1 {
		t.Fatalf("controller restarts %d, want 1: two nodes run the version already", *restarts)
	}
}

// A first node that was sent the version, tried it and went back puts it on hold, though it is newer than the
// controller's own; a version this controller did not send to that node holds nothing, whatever the node says.
func TestFailedTrialOfTheSentVersionIsHeld(t *testing.T) {
	c := rolloutRig(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes["a"]
	c.trialFailedLocked(n, "999.0.0\nmade up")
	c.trialFailedLocked(n, "9.9.9\nnever sent to this node")
	if c.settings.GitHubHoldVersion != "" {
		t.Fatalf("a version nobody sent this node is held: %q", c.settings.GitHubHoldVersion)
	}
	c.liveLocked("a").update = &UpdateStatus{Version: "9.9.9", State: "restarting", Updated: time.Now()}
	c.trialFailedLocked(n, "9.9.9\nOutpost 9.9.9 could not connect")
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Fatalf("hold = %q, want 9.9.9: the next automatic check would send it again", c.settings.GitHubHoldVersion)
	}
}

// A first node that restarted into the new version and never came back holds it as well; one that refused the update
// before that (a job came in, the download broke off) says nothing about the build and holds nothing.
func TestFirstNodeThatDoesNotComeBackHoldsTheVersion(t *testing.T) {
	for _, state := range []string{"failed", "restarting"} {
		c := rolloutRig(t)
		rolloutBackWait = 300 * time.Millisecond // restored by rolloutRig
		if _, err := c.startRollout([]string{"a", "b", "c"}); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		c.peekLiveLocked("a").update.State, c.peekLiveLocked("a").update.Error = state, "1 job still running; try again when the node is idle"
		c.mu.Unlock()
		if r := waitRollout(t, c); r.State != "failed" {
			t.Fatalf("rollout %+v", r)
		}
		c.mu.Lock()
		hold := c.settings.GitHubHoldVersion
		c.mu.Unlock()
		if want := map[string]string{"failed": "", "restarting": "9.9.9"}[state]; hold != want {
			t.Errorf("first node %s: hold = %q, want %q", state, hold, want)
		}
	}
}
