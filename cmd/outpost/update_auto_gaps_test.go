package main

import (
	"strconv"
	"testing"
	"time"
)

// When the controller updates itself in the automatic install, with every node on the new version already.
func TestWhenTheControllerUpdatesItself(t *testing.T) {
	if thisPlatform() != "linux-amd64" {
		t.Skip("the rig's nodes are linux-amd64")
	}
	working := func(state string, ago time.Duration) func(*Controller) {
		return func(c *Controller) {
			c.liveLocked("a").update = &UpdateStatus{Version: "9.9.9", State: state, Updated: time.Now().Add(-ago)}
		}
	}
	for name, tc := range map[string]struct {
		change func(*Controller)
		want   int
	}{
		"nothing in the way":              {func(*Controller) {}, 1},
		"the version is on hold":          {func(c *Controller) { c.settings.GitHubHoldVersion = "9.9.9" }, 0},
		"a newer one is on hold":          {func(c *Controller) { c.settings.GitHubHoldVersion = "9.10.0" }, 0},
		"an older one is on hold":         {func(c *Controller) { c.settings.GitHubHoldVersion = "9.9.8" }, 1},
		"a node is being sent it":         {working("sent", time.Minute), 0},
		"a node downloads":                {working("downloading", time.Minute), 0},
		"a node installs":                 {working("installing", time.Minute), 0},
		"a node restarts":                 {working("restarting", time.Minute), 0},
		"a node has done it":              {working("done", time.Minute), 1},
		"a node failed":                   {working("failed", time.Minute), 1},
		"a node has been silent for long": {working("downloading", 11*time.Minute), 1},
		"update everything is running":    {func(c *Controller) { c.everything = &everythingState{State: "nodes"} }, 0},
		"a restart waits for transfers":   {func(c *Controller) { c.restartHold = &restartHold{State: "waiting"} }, 0},
		"a task works":                    {func(c *Controller) { c.tasks["t"] = &Task{ID: "t", Status: "running"} }, 0},
		"a task waits for its owner":      {func(c *Controller) { c.tasks["t"] = &Task{ID: "t", Status: "plan_review"} }, 1},
		"no release for this system":      {func(c *Controller) { delete(c.releases, thisPlatform()) }, 0},
		"the release is the one it is":    {func(c *Controller) { c.releases[thisPlatform()].Version = Version }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, restarts := everythingRig(t)
			c.mu.Lock()
			for _, n := range c.nodes {
				n.Hello.AgentVersion = "9.9.9"
			}
			tc.change(c)
			c.mu.Unlock()
			c.autoInstall()
			if *restarts != tc.want {
				t.Errorf("the controller restarted %d times, want %d", *restarts, tc.want)
			}
		})
	}
}

// What shows that a build runs: a connected node of the controller's own system on exactly that version, and not the
// built-in node, which runs the controller's binary.
func TestWhatProvesABuild(t *testing.T) {
	if thisPlatform() != "linux-amd64" {
		t.Skip("the rig's nodes are linux-amd64")
	}
	for name, tc := range map[string]struct {
		change func(*Controller)
		want   int
	}{
		"a node runs it":               {func(*Controller) {}, 1},
		"that node is away":            {func(c *Controller) { c.liveLocked("a").conn = nil }, 0},
		"it is the built-in node":      {func(c *Controller) { c.nodes["a"].Local = true }, 0},
		"it is another system":         {func(c *Controller) { c.nodes["a"].Hello.OS = "windows" }, 0},
		"it runs a version in between": {func(c *Controller) { c.nodes["a"].Hello.AgentVersion = "9.9.7" }, 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, restarts := everythingRig(t)
			c.mu.Lock()
			c.nodes["a"].Hello.AgentVersion = "9.9.9"
			for i, id := range []string{"a", "b", "c"} { // nobody can start an update
				c.jobs["j"+strconv.Itoa(i)] = &JobRec{ID: "j" + strconv.Itoa(i), NodeID: id, Status: "running"}
			}
			tc.change(c)
			c.mu.Unlock()
			c.autoInstall()
			if *restarts != tc.want {
				t.Errorf("the controller restarted %d times, want %d", *restarts, tc.want)
			}
		})
	}
}

// A rollback during a rollout stops it, whatever is on hold already; the hold itself only ever goes up.
func TestHoldAfterARollback(t *testing.T) {
	c, _ := everythingRig(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.settings.GitHubHoldVersion = "9.9.9"
	c.holdAfterRollbackLocked("9.9.9") // no rollout: nothing to stop
	c.rollout = &rolloutState{State: "rolling"}
	c.holdAfterRollbackLocked("")
	if c.rollout.wentBack != "" {
		t.Errorf("stopped for no version: %q", c.rollout.wentBack)
	}
	c.holdAfterRollbackLocked("9.9.9")
	if c.rollout.wentBack != "9.9.9" {
		t.Error("the rollout goes on with a version somebody just left")
	}
	c.holdAfterRollbackLocked("9.9.8")
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Errorf("the hold went down to %s", c.settings.GitHubHoldVersion)
	}
	c.holdAfterRollbackLocked("9.10.0")
	again := &Controller{dataDir: c.dataDir}
	again.loadSettings()
	if c.settings.GitHubHoldVersion != "9.10.0" || again.settings.GitHubHoldVersion != "9.10.0" {
		t.Errorf("hold %s, after a restart %s", c.settings.GitHubHoldVersion, again.settings.GitHubHoldVersion)
	}
}
