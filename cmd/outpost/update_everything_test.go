package main

import (
	"strings"
	"testing"
	"time"
)

func everythingRig(t *testing.T) (*Controller, *int) {
	t.Helper()
	c := rolloutRig(t)
	c.tasks = map[string]*Task{}
	c.settings.GitHubAutoInstall = true // autoInstall only runs with it on, and looks again after its wait
	p, w := everythingPoll, everythingTaskWait
	everythingPoll, everythingTaskWait = 10*time.Millisecond, 300*time.Millisecond
	t.Cleanup(func() { everythingPoll, everythingTaskWait = p, w })
	nw := nodeUpdateWait
	nodeUpdateWait = 100 * time.Millisecond // the fake nodes never finish their downloads
	t.Cleanup(func() { nodeUpdateWait = nw })
	hp := holdPoll
	holdPoll = 10 * time.Millisecond
	t.Cleanup(func() { holdPoll = hp })
	restarts := new(int)
	c.restartHook = func(*Release) error { *restarts++; return nil }
	return c, restarts
}

// finishNodeUpdates is the nodes reporting their update done, once the controller restart waits for them.
func finishNodeUpdates(t *testing.T, c *Controller, restarts *int) {
	t.Helper()
	for i := 0; i < 500; i++ {
		c.mu.Lock()
		st := ""
		if c.everything != nil {
			st = c.everything.State
		}
		if st == "waiting_transfers" {
			if *restarts != 0 {
				t.Error("the controller restarted while node updates were downloading")
			}
			for _, u := range updatesView(c) {
				u.State = "done"
			}
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the controller restart never waited for the node downloads")
}

func waitEverything(t *testing.T, c *Controller) everythingState {
	t.Helper()
	for i := 0; i < 500; i++ {
		c.mu.Lock()
		var e everythingState
		if c.everything != nil {
			e = *c.everything
		}
		c.mu.Unlock()
		if e.Ended != nil {
			return e
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("update everything did not end")
	return everythingState{}
}

func TestUpdateEverythingNodesThenController(t *testing.T) {
	c, restarts := everythingRig(t)
	n, ctl, canary, err := c.startEverything()
	if err != nil || n != 3 || !ctl || canary != "a" {
		t.Fatalf("n %d ctl %v canary %q err %v", n, ctl, canary, err)
	}
	if _, _, _, err := c.startEverything(); err == nil {
		t.Fatal("a second run started while one runs")
	}
	if *restarts != 0 {
		t.Fatal("the controller restarted before the canary passed")
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // the canary is back on the new version
	c.mu.Unlock()
	finishNodeUpdates(t, c, restarts)
	e := waitEverything(t, c)
	if e.State != "done" || *restarts != 1 {
		t.Fatalf("state %+v restarts %d", e, *restarts)
	}
}

func TestUpdateEverythingStopsWhenCanaryFails(t *testing.T) {
	c, restarts := everythingRig(t)
	if _, _, _, err := c.startEverything(); err != nil {
		t.Fatal(err)
	}
	// the canary never comes back on the new version
	e := waitEverything(t, c)
	if e.State != "failed" || !strings.Contains(e.Text, "controller was not updated") || *restarts != 0 {
		t.Fatalf("state %+v restarts %d", e, *restarts)
	}
}

func TestUpdateEverythingControllerOnlyWaitsForTasks(t *testing.T) {
	c, restarts := everythingRig(t)
	for id := range c.nodes {
		c.nodes[id].Hello.AgentVersion = "9.9.9" // nodes are current
	}
	c.tasks["t1"] = &Task{ID: "t1", Status: "running"}
	n, ctl, _, err := c.startEverything()
	if err != nil || n != 0 || !ctl {
		t.Fatalf("n %d ctl %v err %v", n, ctl, err)
	}
	e := waitEverything(t, c)
	if e.State != "failed" || !strings.Contains(e.Text, "tasks are still running") || *restarts != 0 {
		t.Fatalf("busy: %+v restarts %d", e, *restarts)
	}
	c.mu.Lock()
	c.tasks["t1"].Status = "done"
	c.mu.Unlock()
	if _, _, _, err := c.startEverything(); err != nil {
		t.Fatal(err)
	}
	if e := waitEverything(t, c); e.State != "done" || *restarts != 1 {
		t.Fatalf("idle: %+v restarts %d", e, *restarts)
	}
}

func TestUpdateEverythingNothingToDo(t *testing.T) {
	c, _ := everythingRig(t)
	for id := range c.nodes {
		c.nodes[id].Hello.AgentVersion = "9.9.9"
	}
	c.releases[thisPlatform()].Version = Version
	if _, _, _, err := c.startEverything(); err == nil || !strings.Contains(err.Error(), "up to date") {
		t.Fatalf("err %v", err)
	}
}

// UP-4: automatic install updates the controller in the same run that updated the nodes. It used to
// look at the rollout it had just started, see it running and leave the controller for the next
// check, hours later.
func TestAutoInstallUpdatesControllerAfterItsNodes(t *testing.T) {
	c, restarts := everythingRig(t)
	nodeUpdateWait = 5 * time.Second // restored by everythingRig
	done := make(chan struct{})
	go func() { c.autoInstall(); close(done) }()
	for i := 0; ; i++ {
		c.mu.Lock()
		started := c.peekLiveLocked("a").update != nil
		c.mu.Unlock()
		if started {
			break
		}
		if i > 500 {
			t.Fatal("the first node's update never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if *restarts != 0 {
		t.Fatal("the controller restarted before the first node was back")
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // the first node is back on the new version
	c.mu.Unlock()
	if r := waitRollout(t, c); r.State != "done" {
		t.Fatalf("rollout %+v", r)
	}
	select {
	case <-done:
		t.Fatal("automatic install returned while the other nodes were still downloading")
	case <-time.After(50 * time.Millisecond):
	}
	c.mu.Lock()
	c.peekLiveLocked("a").update.State = "done"
	for _, id := range []string{"b", "c"} {
		if c.peekLiveLocked(id).update == nil {
			c.mu.Unlock()
			t.Fatalf("node %s was not updated after the first node passed", id)
		}
		c.peekLiveLocked(id).update.State = "restarting" // binary installed: nothing more is needed from this controller
	}
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic install did not return")
	}
	if *restarts != 1 {
		t.Fatalf("controller restarts %d, want 1 in the run that updated the nodes", *restarts)
	}
}

// A hold set during the long wait for the nodes (a rollback, a failed trial) stops the controller update.
func TestAutoInstallHonoursAHoldSetWhileNodesUpdated(t *testing.T) {
	c, restarts := everythingRig(t)
	nodeUpdateWait = 5 * time.Second // restored by everythingRig
	done := make(chan struct{})
	go func() { c.autoInstall(); close(done) }()
	for i := 0; ; i++ {
		c.mu.Lock()
		started := c.peekLiveLocked("a").update != nil
		c.mu.Unlock()
		if started {
			break
		}
		if i > 500 {
			t.Fatal("the first node's update never started")
		}
		time.Sleep(5 * time.Millisecond)
	}
	if *restarts != 0 {
		t.Fatal("the controller restarted before the first node was back")
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // the first node is back on the new version
	c.mu.Unlock()
	if r := waitRollout(t, c); r.State != "done" {
		t.Fatalf("rollout %+v", r)
	}
	select {
	case <-done:
		t.Fatal("automatic install returned while the other nodes were still downloading")
	case <-time.After(50 * time.Millisecond):
	}
	c.mu.Lock()
	c.settings.GitHubHoldVersion = "9.9.9" // someone rolled a node back while the others updated
	c.peekLiveLocked("a").update.State = "done"
	for _, id := range []string{"b", "c"} {
		if c.peekLiveLocked(id).update == nil {
			c.mu.Unlock()
			t.Fatalf("node %s was not updated after the first node passed", id)
		}
		c.peekLiveLocked(id).update.State = "restarting" // binary installed: nothing more is needed from this controller
	}
	c.mu.Unlock()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("automatic install did not return")
	}
	if *restarts != 0 {
		t.Fatalf("controller restarts %d: it installed a version that was put on hold during the wait", *restarts)
	}
}

// When the first node does not come back, automatic install leaves the controller alone.
func TestAutoInstallLeavesControllerWhenFirstNodeFails(t *testing.T) {
	c, restarts := everythingRig(t)
	c.autoInstall() // the first node never reports the new version; the rollout gives up after rolloutBackWait
	if r := waitRollout(t, c); r.State != "failed" {
		t.Fatalf("rollout %+v", r)
	}
	if *restarts != 0 {
		t.Fatalf("the controller was updated (%d) although the first node failed", *restarts)
	}
}

// A build that arrives while the nodes update was tested on none of them, so the controller must not take it either.
func TestUpdateEverythingKeepsToTheTestedBuild(t *testing.T) {
	c, restarts := everythingRig(t)
	p := thisPlatform()
	c.releases[p].SHA256 = "tested"
	if _, _, _, err := c.startEverything(); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.rollout.tested[p] = "tested" // also where the nodes' system is not the controller's
	c.releases[p] = &Release{Platform: p, Version: "9.9.10", SHA256: "newer"}
	for _, n := range c.nodes {
		n.Hello.AgentVersion = "9.9.9"
	}
	c.mu.Unlock()
	if e := waitEverything(t, c); e.State != "failed" || !strings.Contains(e.Text, "replaced the tested one") {
		t.Errorf("%s: %s", e.State, e.Text)
	}
	if *restarts != 0 {
		t.Error("the controller restarted into a build that no node tested")
	}
}
