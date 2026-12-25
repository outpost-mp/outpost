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

// changeReportLocked changes a node's last report as the controller does: with a new copy, since the old one is read without c.mu.
func changeReportLocked(c *Controller, id string, change func(*Heartbeat)) {
	hb := *c.peekLiveLocked(id).hb
	change(&hb)
	c.liveLocked(id).hb = &hb
}

func setReadyLocked(c *Controller, id string, ready bool) {
	changeReportLocked(c, id, func(hb *Heartbeat) { hb.InferenceRdy = ready })
}

// poolBack is what the controller notes when a node of the pool is back: the model has to be loaded again.
func poolBack(c *Controller) {
	c.nodes["n00"].PoolDue = true
	c.liveLocked("n00").poolStale = time.Now()
	setReadyLocked(c, "n00", false)
}

// loadPool ends the loading of the pooled model.
func loadPool(c *Controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodes["n00"].PoolDue = false
	c.liveLocked("n00").poolStale = time.Time{}
	setReadyLocked(c, "n00", true)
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
		c.releases["linux-amd64"].Bytes = 1000
		if first == "n01" { // the main node has no room for the update yet
			c.nodes["n00"].Hello.WorkFreeBytes = 1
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
		c.nodes["n00"].Hello.WorkFreeBytes = 0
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

// The first node of another system takes long to load its model. The rest of the pool does not wait for it: the pool would
// load meanwhile, only to be stopped again.
func TestRestOfAPoolDoesNotWaitForOtherSystems(t *testing.T) {
	c := waveRig(t, "big", "")
	addWaveNode(t, c, "w0", "windows", "slow")
	addWaveNode(t, c, "w1", "windows", "")
	poolRig(t, c, "n01")
	answers(t, c)
	rolloutModelWait = 20 * time.Second // restored by waveRig
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	got, r := waves(t, c, func(id string) bool {
		switch id {
		case "w0":
			setReadyLocked(c, id, false)
		case "n00":
			poolBack(c)
		case "n01":
			if c.peekLiveLocked("w0").hb.InferenceRdy {
				t.Error("n01 waited for w0")
			}
			poolBack(c)
			time.AfterFunc(200*time.Millisecond, func() {
				loadPool(c)
				c.mu.Lock()
				setReadyLocked(c, "w0", true)
				c.mu.Unlock()
			})
		}
		return true
	})
	if len(got) != 3 || !slices.Equal(got[0], []string{"n00", "w0"}) || !slices.Equal(got[1], []string{"n01"}) || r.State != "done" || !strings.Contains(r.Text, "2 other nodes updated") {
		t.Errorf("%v, %+v", got, r)
	}
}

// The new version breaks pooled models. With no node outside the pool to go first, the pool is where that shows: the
// update stops there. When a node of the pool stays away, or did not get the version, nothing is known about the build.
func TestABuildThatBreaksPoolsIsStopped(t *testing.T) {
	for _, tc := range []struct{ helper, state string }{{"back", "failed"}, {"away", "done"}, {"old", "done"}} {
		c := waveRig(t, "big", "")
		addWaveNode(t, c, "w0", "windows", "")
		addWaveNode(t, c, "w1", "windows", "")
		poolRig(t, c, "n01")
		if _, err := c.startRollout(nodeIDs(c)); err != nil {
			t.Fatal(err)
		}
		got, r := waves(t, c, func(id string) bool {
			if !strings.HasPrefix(id, "n") {
				return true
			}
			poolBack(c)
			if id == "n01" && tc.helper == "away" {
				time.AfterFunc(100*time.Millisecond, func() { c.mu.Lock(); c.liveLocked("n01").conn = nil; c.mu.Unlock() })
			}
			if id == "n01" && tc.helper == "old" {
				c.liveLocked(id).update = &UpdateStatus{Version: "9.9.9", State: "failed", Error: "download: broke off"}
				return false
			}
			return true
		})
		if held := c.settings.GitHubHoldVersion != ""; r.State != tc.state || held != (tc.state == "failed") {
			t.Errorf("helper %s: %v, held %v, %+v", tc.helper, got, held, r)
		}
		if tc.state == "failed" && !strings.Contains(r.Text, "Updated: 2 nodes. Not updated: the other node") && !strings.Contains(r.Text, "Updated: 2 nodes. Not updated: the other 1 node") {
			t.Errorf("counted wrong: %s", r.Text)
		}
	}
}

// A helper's connection drops for a moment while the pool loads, longer after the start than a helper may stay away.
func TestAShortDropDoesNotEndTheWaitForAPool(t *testing.T) {
	c := waveRig(t, "big", "")
	poolRig(t, c, "n01")
	rolloutModelWait = 20 * time.Second // restored by waveRig
	poolMateWait = 150 * time.Millisecond
	poolBack(c)
	run := &rolloutRun{pools: map[string]bool{"n00": true}, touched: map[string]bool{"n00": true}}
	done := make(chan []string, 1)
	go func() { done <- c.waitPools(run) }()
	time.Sleep(300 * time.Millisecond)
	c.mu.Lock()
	conn := c.peekLiveLocked("n01").conn
	c.liveLocked("n01").conn = nil
	c.mu.Unlock()
	time.Sleep(40 * time.Millisecond)
	c.mu.Lock()
	c.liveLocked("n01").conn = conn
	c.mu.Unlock()
	select {
	case left := <-done:
		t.Fatalf("gave up on %v", left)
	case <-time.After(300 * time.Millisecond):
	}
	loadPool(c)
	if left := <-done; len(left) != 0 {
		t.Errorf("not loaded: %v", left)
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
	if infos, _ := c.startFirstNodes(&rolloutRun{groups: map[string][]string{"linux-amd64": {"n00", "n03"}}, touched: map[string]bool{}, tested: map[string]string{}, version: map[string]string{}}, []string{"linux-amd64"}); len(infos) != 1 || infos[0].id != "n03" {
		t.Errorf("first: %+v", infos)
	}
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

// A pool that had failed to load before the update began is tried again right as it begins, which looks like a pool that
// is being loaded. It goes on failing, and that is not held against the new version.
func TestPoolThatFailedBeforeIsNoVerdict(t *testing.T) {
	for _, tc := range []struct {
		fails   int
		answers bool // it works by now, although a try is still counted as failed
		want    string
	}{{0, false, "failed"}, {2, false, "done"}, {1, true, "failed"}} {
		c := waveRig(t, "big", "")
		poolRig(t, c, "n01")
		c.liveLocked("n00").poolFails = tc.fails
		if !tc.answers {
			setReadyLocked(c, "n00", false)
			c.pipelines = map[string]*pipeline{"n00": {cancel: func() {}, auto: true}}
		}
		if _, err := c.startRollout(nodeIDs(c)); err != nil {
			t.Fatal(err)
		}
		_, r := waves(t, c, func(string) bool { poolBack(c); return true })
		if held := c.settings.GitHubHoldVersion != ""; r.State != tc.want || held != (tc.want == "failed") {
			t.Errorf("%+v: held %v, %+v", tc, held, r)
		}
		if said := strings.Contains(r.Text, "Not checked: the pooled model on n00, which did not load before the update either."); said != (tc.want == "done") {
			t.Errorf("%+v: %s", tc, r.Text)
		}
	}
}

// A pool that is loaded again while the first nodes are updated is judged like any other from then on.
func TestPoolThatWorksAgainIsJudged(t *testing.T) {
	c := waveRig(t, "big", "")
	poolRig(t, c, "n01")
	setReadyLocked(c, "n00", false)
	run := &rolloutRun{failing: map[string]bool{"n00": true}, pools: map[string]bool{}}
	if c.poolsThatWorkAgainLocked(run); !run.failing["n00"] || run.pools["n00"] {
		t.Error("a pool that does not answer is taken for one that works")
	}
	setReadyLocked(c, "n00", true)
	if c.poolsThatWorkAgainLocked(run); run.failing["n00"] || !run.pools["n00"] {
		t.Error("a pool that answers again is still left out")
	}
}

// Another model answers in the place of a pool that had failed: that model is checked, nobody waits for the pool, and the
// result says that the pool was not checked.
func TestModelInPlaceOfAFailedPoolIsChecked(t *testing.T) {
	for _, comesBack := range []bool{true, false} {
		c := waveRig(t, "other", "")
		poolRig(t, c, "n01")
		c.nodes["n00"].PoolGave, c.nodes["n00"].PoolDue = &poolGave{}, true
		calls := 0
		answers(t, c)
		answeringNode(t, c, "n00", func(JobDispatch) JobResult {
			calls++
			return JobResult{Status: "succeeded", Output: []byte(`{"text":"OK"}`)}
		})
		if _, err := c.startRollout(nodeIDs(c)); err != nil {
			t.Fatal(err)
		}
		_, r := waves(t, c, func(string) bool {
			c.liveLocked("n00").poolStale = time.Now()
			setReadyLocked(c, "n00", comesBack)
			return true
		})
		if want := map[bool]string{true: "done", false: "failed"}[comesBack]; r.State != want || (calls > 0) != comesBack {
			t.Errorf("back %v: %d calls, %+v", comesBack, calls, r)
		}
		if comesBack && (!strings.Contains(r.Text, "Not checked: the pooled model on n00") || strings.Contains(r.Text, "Not loaded again")) {
			t.Error(r.Text)
		}
	}
}
