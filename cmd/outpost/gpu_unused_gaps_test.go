package main

import (
	"slices"
	"testing"
	"time"
)

// More of what keeps a model where it is although the graphics card is back.
func TestModelIsNotMovedWhileSomethingElseIsDone(t *testing.T) {
	right := func(c *Controller, hb *Heartbeat) { // the build is the one for the card
		c.nodes["a"].Hello.Runtime = &RuntimeInfo{Build: "b200", Variant: "linux-x64-vulkan"}
		hb.LoadedWithoutGPU = true
	}
	for name, tc := range map[string]struct {
		set  func(*Controller, *Heartbeat)
		want []string
	}{
		"a benchmark":                {func(c *Controller, _ *Heartbeat) { c.nodes["a"].Benching = true }, nil},
		"a model is being chosen":    {func(c *Controller, _ *Heartbeat) { c.liveLocked("a").placing = &placing{model: "x"} }, nil},
		"settings are being tried":   {func(c *Controller, _ *Heartbeat) { c.liveLocked("a").tune = &tuneRun{State: "running"} }, nil},
		"settings were tried before": {func(c *Controller, _ *Heartbeat) { c.liveLocked("a").tune = &tuneRun{State: "done"} }, []string{"runtime.install b200", "model.load m"}},
		"it lends its memory":        {func(_ *Controller, hb *Heartbeat) { hb.RPCEndpoint = "192.0.2.5:50052" }, nil},
		"it makes a picture":         {func(_ *Controller, hb *Heartbeat) { hb.ImageServer = true }, nil},
		"the model was deleted":      {func(c *Controller, _ *Heartbeat) { delete(c.models, "m") }, nil},
		"an old job": {func(c *Controller, _ *Heartbeat) {
			at := time.Now()
			c.jobs["j"] = &JobRec{ID: "j", NodeID: "a", Status: "succeeded", Ended: &at}
		}, []string{"runtime.install b200", "model.load m"}},
		"a job on another node":  {func(c *Controller, _ *Heartbeat) { c.jobs["j"] = &JobRec{ID: "j", NodeID: "b", Status: "running"} }, []string{"runtime.install b200", "model.load m"}},
		"idle, the wrong build":  {func(_ *Controller, hb *Heartbeat) { hb.IdleUnloaded = true }, []string{"runtime.install b200", "model.load m"}},
		"idle, the right build":  {func(c *Controller, hb *Heartbeat) { right(c, hb); hb.IdleUnloaded = true }, nil},
		"on the card already":    {func(c *Controller, hb *Heartbeat) { right(c, hb); hb.LoadedWithoutGPU = false }, nil},
		"an update that is over": {func(c *Controller, _ *Heartbeat) { c.rollout = &rolloutState{State: "failed"} }, []string{"runtime.install b200", "model.load m"}},
	} {
		t.Run(name, func(t *testing.T) {
			c, g := slowNode(t)
			hb := Heartbeat{LoadedModel: "m", InferenceRdy: true}
			c.mu.Lock()
			tc.set(c, &hb)
			c.mu.Unlock()
			beat(t, c, hb)
			settled(t, c)
			if got := g.loads(); !slices.Equal(got, tc.want) {
				t.Errorf("the node was told %q, want %q", got, tc.want)
			}
		})
	}
}

// A card that does not take the model is tried less and less often, and from the start again after two days.
func TestTheCardIsTriedLessAndLessOften(t *testing.T) {
	for _, tc := range []struct {
		tries int
		ago   time.Duration
		again bool
		left  int
	}{
		{1, gpuTryWait - time.Minute, false, 1},
		{1, gpuTryWait + time.Minute, true, 2},
		{3, 4*gpuTryWait - time.Minute, false, 3},
		{3, 4*gpuTryWait + time.Minute, true, 4},
		{9, 24*time.Hour - time.Minute, false, 9},
		{9, 24*time.Hour + time.Minute, true, 10}, // a day is the longest
		{9, 47 * time.Hour, true, 10},
		{9, 49 * time.Hour, true, 1},
	} {
		c, g := slowNode(t)
		c.mu.Lock()
		c.liveLocked("a").gpuTry, c.liveLocked("a").gpuTries = time.Now().Add(-tc.ago), tc.tries
		c.mu.Unlock()
		beat(t, c, Heartbeat{LoadedModel: "m", InferenceRdy: true})
		settled(t, c)
		c.mu.Lock()
		left := c.liveLocked("a").gpuTries
		c.mu.Unlock()
		if again := len(g.loads()) > 0; again != tc.again || left != tc.left {
			t.Errorf("%d tries, the last %v ago: again %v, %d counted; want %v, %d", tc.tries, tc.ago, again, left, tc.again, tc.left)
		}
	}
}
