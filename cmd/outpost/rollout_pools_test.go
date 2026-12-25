package main

import (
	"slices"
	"strings"
	"testing"
	"time"
)

// poolRig makes n00 the main node of a pool with the given helpers. Its model is loaded by loadPool.
func poolRig(t *testing.T, c *Controller, helpers ...string) {
	t.Helper()
	on := true
	c.settings.PoolingEnabled = &on
	c.nodes["n00"].Pool = helpers
	c.nodes["n00"].LoadPrefs = &ModelLoad{Name: "big"}
	w := poolMateWait
	poolMateWait = 200 * time.Millisecond
	t.Cleanup(func() { poolMateWait = w })
}

// poolBack is what the controller notes when a node of the pool is back: the model has to be loaded again.
func poolBack(c *Controller) {
	c.nodes["n00"].PoolDue = true
	c.liveLocked("n00").poolStale = time.Now()
	c.peekLiveLocked("n00").hb.InferenceRdy = false
}

// loadPool ends the loading of the pooled model.
func loadPool(c *Controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodes["n00"].PoolDue = false
	c.liveLocked("n00").poolStale = time.Time{}
	c.peekLiveLocked("n00").hb.InferenceRdy = true
}

func TestFirstNodeIsNotOfAPoolWhenItCan(t *testing.T) {
	c := waveRig(t, "big", "", "", "")
	poolRig(t, c, "n01")
	c.nodes["n01"].ExecEnabled = true
	if got := c.rankCanariesLocked(nodeIDs(c)); !slices.Equal(got[:2], []string{"n02", "n03"}) {
		t.Errorf("order %v", got)
	}
}

// Every node of a system is in the pool: its other nodes follow the first one at once, before a wave of others and before
// anybody waits for the pooled model, and that model gets its test call after that.
func TestRestOfAPoolFollowsItsFirstNode(t *testing.T) {
	for _, first := range []string{"n00", "n01"} {
		c := waveRig(t, "big", "")
		addWaveNode(t, c, "w0", "windows", "")
		addWaveNode(t, c, "w1", "windows", "")
		poolRig(t, c, "n01")
		if first == "n01" { // the main node works on something
			c.jobs["j"] = &JobRec{ID: "j", NodeID: "n00", Status: "running"}
		}
		calls := 0
		answers(t, c)
		answeringNode(t, c, "n00", func(JobDispatch) JobResult {
			calls++
			return JobResult{Status: "succeeded", Output: []byte(`{"text":"OK"}`)}
		})
		rolloutModelWait = 20 * time.Second // restored by waveRig
		if _, err := c.startRollout(nodeIDs(c)); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		clear(c.jobs)
		if w := c.rollout.Wave; !slices.Equal(w, []string{first, "w0"}) {
			t.Errorf("the first step names %v", w)
		}
		c.mu.Unlock()
		pooled := 0
		got, r := waves(t, c, func(id string) bool {
			if strings.HasPrefix(id, "n") {
				poolBack(c)
				if pooled++; pooled == 2 {
					time.AfterFunc(300*time.Millisecond, func() { loadPool(c) })
				}
			}
			return true
		})
		other := map[string]string{"n00": "n01", "n01": "n00"}[first]
		if len(got) != 3 || !slices.Equal(got[0], []string{first, "w0"}) || !slices.Equal(got[1], []string{other}) || r.State != "done" || r.Text == "" || calls != 1 {
			t.Errorf("first %s: %v, %d calls, %+v", first, got, calls, r)
		}
		if !strings.Contains(r.Text, "2 other nodes updated") || len(r.Left) > 0 {
			t.Errorf("counted wrong: %s", r.Text)
		}
	}
}

// Only the helper is updated: the update ends when the pool's model is loaded again, not when the helper is back. The
// controller restarts next, and that would make a pool that is loading start over.
func TestRolloutEndsWhenThePoolIsBack(t *testing.T) {
	c := waveRig(t, "big", "", "")
	poolRig(t, c, "n01")
	rolloutModelWait = 20 * time.Second // restored by waveRig
	if _, err := c.startRollout([]string{"n01"}); err != nil {
		t.Fatal(err)
	}
	var loaded time.Time
	_, r := waves(t, c, func(string) bool {
		poolBack(c)
		time.AfterFunc(500*time.Millisecond, func() {
			c.mu.Lock()
			if x := c.rollout; x.Ended != nil || !strings.Contains(x.Text, "waiting for the pooled model on n00") {
				t.Errorf("not waiting: %+v", x)
			}
			loaded = time.Now()
			c.mu.Unlock()
			loadPool(c)
		})
		return true
	})
	if r.State != "done" || loaded.IsZero() || r.Ended.Before(loaded) || strings.Contains(r.Text, "Not loaded") {
		t.Errorf("%+v", r)
	}

	// It never comes back, for one reason and then for another: the update ends and says so.
	for name, away := range map[string]func(){
		"does not load":    func() { rolloutModelWait = 300 * time.Millisecond },
		"a helper is gone": func() { rolloutModelWait = time.Minute; c.liveLocked("n01").conn = nil },
	} {
		c = waveRig(t, "big", "", "")
		poolRig(t, c, "n01")
		if _, err := c.startRollout([]string{"n01"}); err != nil {
			t.Fatal(err)
		}
		_, r = waves(t, c, func(string) bool {
			poolBack(c)
			if name == "does not load" {
				away()
			} else {
				time.AfterFunc(200*time.Millisecond, func() { c.mu.Lock(); away(); c.mu.Unlock() })
			}
			return true
		})
		if r.State != "done" || !strings.Contains(r.Text, "Not loaded again yet: the pooled model on n00.") {
			t.Errorf("%s: %+v", name, r)
		}
	}
}

func TestPoolIsSettled(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(c *Controller)
		want   bool
	}{
		"ready":              {func(c *Controller) {}, true},
		"to be set up again": {func(c *Controller) { c.liveLocked("n00").poolStale = time.Now() }, false},
		"not set up since":   {func(c *Controller) { c.nodes["n00"].PoolDue = true }, false},
		"being set up":       {func(c *Controller) { c.pipelines = map[string]*pipeline{"n00": {}} }, false},
		"a copy to it":       {func(c *Controller) { c.pipelines = map[string]*pipeline{"n00": {release: true}} }, true},
		"helper offline":     {func(c *Controller) { c.liveLocked("n01").conn = nil }, false},
		"helper updates": {func(c *Controller) {
			c.liveLocked("n01").update = &UpdateStatus{State: "downloading", Updated: time.Now()}
		}, false},
		"pooling off": {func(c *Controller) { c.settings.PoolingEnabled = nil; c.nodes["n00"].PoolDue = true }, true},
	} {
		c := waveRig(t, "big", "")
		poolRig(t, c, "n01")
		tc.change(c)
		if got := c.poolSettledLocked("n00"); got != tc.want {
			t.Errorf("%s: %v", name, got)
		}
	}
}

// A pool with a busy node waits for the second try as a whole.
func TestBusyPoolIsHeldAsAWhole(t *testing.T) {
	c := waveRig(t, "big", "", "", "")
	poolRig(t, c, "n01")
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n01", Status: "running"}
	c.jobs["k"] = &JobRec{ID: "k", NodeID: "n02", Status: "running"} // in no pool: its update is refused as before
	ready, held := c.holdBusyPools(nodeIDs(c))
	if !slices.Equal(ready, []string{"n02", "n03"}) || !slices.Equal(held, []string{"n00", "n01"}) {
		t.Errorf("ready %v, held %v", ready, held)
	}
}

// The first step names every node that is being updated, and every one that is being checked.
func TestFirstStepNamesItsNodes(t *testing.T) {
	c := waveRig(t, "")
	addWaveNode(t, c, "w0", "windows", "")
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	if r := c.rollout; !slices.Equal(r.Wave, []string{"n00", "w0"}) || r.Text != "Updating n00, w0 first" {
		t.Errorf("%+v", r)
	}
	c.mu.Unlock()
	c.setRolloutChecking(canaryInfo{name: "n00", version: "9.9.9"})
	if r := c.rollout; r.Text != "n00 is on v9.9.9; checking it" {
		t.Error(r.Text)
	}
	c.setRolloutChecking(canaryInfo{name: "w0", version: "9.9.9"})
	if r := c.rollout; r.Text != "n00, w0 are updated; checking them" {
		t.Error(r.Text)
	}
	waves(t, c, isBack)
}
