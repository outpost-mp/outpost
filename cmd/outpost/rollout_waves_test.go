package main

import (
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// waveRig has these linux nodes, each serving the model it is given ("" for none), with fast waits.
func waveRig(t *testing.T, models ...string) *Controller {
	t.Helper()
	c := rolloutRig(t)
	w := rolloutModelWait
	rolloutModelWait = 300 * time.Millisecond
	t.Cleanup(func() { rolloutModelWait = w })
	c.mu.Lock()
	for _, id := range []string{"a", "b", "c"} {
		delete(c.nodes, id)
		delete(c.lives, id)
	}
	c.mu.Unlock()
	for i, m := range models {
		addWaveNode(t, c, fmt.Sprintf("n%02d", i), "linux", m)
	}
	return c
}

func addWaveNode(t *testing.T, c *Controller, id, system, model string) {
	conn := fakeNodeServer(t, c, nil, false)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodes[id] = &NodeRec{ID: id, Name: id, Hello: &Hello{OS: system, Arch: "amd64", AgentVersion: "0.8.0", RollbackTo: "0.7.3"}}
	lv := c.liveLocked(id)
	lv.conn = conn
	lv.hb = &Heartbeat{LoadedModel: model, InferenceRdy: model != "", recv: time.Now()}
	if c.releases[system+"-amd64"] == nil {
		c.releases[system+"-amd64"] = &Release{Platform: system + "-amd64", Version: "9.9.9"}
	}
}

func nodeIDs(c *Controller) (ids []string) {
	for id := range c.nodes {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	return ids
}

// waves plays nodes that take their update and are back at once, until the rollout ends, and returns which nodes were
// away together. back changes a node when it is back; false leaves it where it is.
func waves(t *testing.T, c *Controller, back func(id string) bool) (got [][]string, r *rolloutState) {
	t.Helper()
	seen := map[string]bool{}
	for end := time.Now().Add(30 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		c.mu.Lock()
		if c.rollout.Ended != nil {
			r := *c.rollout
			c.mu.Unlock()
			return got, &r
		}
		var now []string
		for id, u := range updatesView(c) {
			if u.State == "sent" && !seen[id] {
				now = append(now, id)
			}
		}
		c.mu.Unlock()
		if len(now) == 0 {
			continue
		}
		// The updates of one wave are sent one after the other, which takes a while on a slow machine. The rollout names
		// the wave once all of them are sent.
		c.mu.Lock()
		for stop := time.Now().Add(10 * time.Second); !slices.Contains(c.rollout.Wave, now[0]) && time.Now().Before(stop); {
			c.mu.Unlock()
			time.Sleep(5 * time.Millisecond)
			c.mu.Lock()
		}
		now = now[:0]
		for id, u := range updatesView(c) {
			if u.State == "sent" && !seen[id] {
				seen[id] = true
				now = append(now, id)
			}
		}
		slices.Sort(now)
		got = append(got, now)
		for _, id := range now {
			if back(id) {
				c.nodes[id].Hello.AgentVersion = "9.9.9"
				u := *c.peekLiveLocked(id).update
				u.State = "done"
				c.liveLocked(id).update = &u
				hb := *c.peekLiveLocked(id).hb
				hb.recv = time.Now().Add(time.Hour) // counts as a report from after its return
				c.liveLocked(id).hb = &hb
			}
		}
		c.mu.Unlock()
	}
	t.Fatal("the rollout did not end")
	return nil, nil
}

func isBack(string) bool { return true }

// answers makes every node answer the test call and command.
func answers(t *testing.T, c *Controller) {
	t.Helper()
	rolloutCallWait = 20 * time.Second // restored by rolloutRig
	for _, id := range nodeIDs(c) {
		answeringNode(t, c, id, func(JobDispatch) JobResult { return JobResult{Status: "succeeded", Output: []byte(`{"text":"OK"}`)} })
	}
}

func sizes(waves [][]string) (n []int) {
	for _, w := range waves {
		n = append(n, len(w))
	}
	return n
}

func TestWaveSizes(t *testing.T) {
	for _, tc := range []struct {
		first, total int
		want         []int
	}{
		{1, 2, []int{1, 1}},
		{1, 3, []int{1, 2}},
		{1, 4, []int{1, 2, 1}},
		{3, 5, []int{3, 2}}, // three systems
		{1, 10, []int{1, 2, 4, 3}},
		{2, 12, []int{2, 4, 4, 2}},
		{1, 500, []int{1, 2, 4, 8, 16, 32, 64, 128, 167, 78}},
	} {
		got, size := []int{tc.first}, tc.first
		for left := tc.total - tc.first; left > 0; {
			size = waveSize(size, tc.total)
			got = append(got, min(size, left))
			left -= size
		}
		if !slices.Equal(got, tc.want) {
			t.Errorf("%d nodes: %v, want %v", tc.total, got, tc.want)
		}
	}
}

func TestRolloutGoesInWaves(t *testing.T) {
	c := waveRig(t, make([]string, 10)...)
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	got, r := waves(t, c, isBack)
	if !slices.Equal(sizes(got), []int{1, 2, 4, 3}) || r.State != "done" || r.Rest != 0 || !strings.Contains(r.Text, "9 other nodes updated") {
		t.Errorf("%v, %+v", got, r)
	}
}

// Two copies of a model are never away together, not even as first nodes of two systems.
func TestRolloutKeepsACopyOfEachModel(t *testing.T) {
	c := waveRig(t, "m", "m", "m", "solo", "")
	addWaveNode(t, c, "w0", "windows", "w")
	addWaveNode(t, c, "w1", "windows", "w")
	answers(t, c)
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	got, r := waves(t, c, isBack)
	if r.State != "done" || r.Rest != 0 || strings.Contains(r.Text, "Not updated") {
		t.Fatalf("%+v", r)
	}
	n := 0
	for _, w := range got {
		n += len(w)
		if slices.Contains(w, "w0") && slices.Contains(w, "w1") || slices.Contains(w, "n00") && slices.Contains(w, "n01") && slices.Contains(w, "n02") {
			t.Errorf("a model was away: %v", got)
		}
	}
	if n != 7 {
		t.Errorf("updated: %v", got)
	}

	// One node of each system, both with the same model: the second system's first node waits for the first one.
	c = waveRig(t, "m")
	addWaveNode(t, c, "w0", "windows", "m")
	answers(t, c)
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	rest := c.rollout.Rest
	c.mu.Unlock()
	got, r = waves(t, c, isBack)
	if !slices.Equal(sizes(got), []int{1, 1}) || rest != 1 || r.State != "done" || len(r.Canaries) != 2 || r.skippedLocked("windows-amd64") {
		t.Errorf("%v, rest %d, %+v", got, rest, r)
	}
}

// The other copy never loads its model again: the last one is left alone, and the update still ends well.
func TestRolloutLeavesTheLastCopy(t *testing.T) {
	c := waveRig(t, "m", "m", "", "")
	c.nodes["n02"].ExecEnabled = false
	c.nodes["n00"].Name = "z" // so that a node without the model goes first
	setReadyLocked(c, "n01", true)
	// n02 is idle without a model; n00 and n01 rank higher, so make them busy at the start.
	c.jobs["j0"] = &JobRec{ID: "j0", NodeID: "n00", Status: "running"}
	c.jobs["j1"] = &JobRec{ID: "j1", NodeID: "n01", Status: "running"}
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	clear(c.jobs)
	c.mu.Unlock()
	got, r := waves(t, c, func(id string) bool {
		if id == "n00" {
			setReadyLocked(c, id, false) // back, and loading for good
		}
		return true
	})
	if len(got) == 0 || got[0][0] != "n02" && got[0][0] != "n03" || r.State != "done" {
		t.Fatalf("%v, %+v", got, r)
	}
	for _, w := range got {
		if slices.Contains(w, "n01") {
			t.Errorf("the last copy restarted: %v", got)
		}
	}
	if !strings.Contains(r.Text, "n01 (the only node serving m until another copy is loaded again)") {
		t.Errorf("not said: %s", r.Text)
	}
	if c.settings.GitHubHoldVersion != "" {
		t.Error("a model that is still loading held the version")
	}
}

// A node that restarts into the version in a later wave and does not come back stops the waves after it.
func TestRolloutStopsAtABadWave(t *testing.T) {
	c := waveRig(t, make([]string, 10)...)
	rolloutBackWait = 300 * time.Millisecond // restored by rolloutRig
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	n := 0
	got, r := waves(t, c, func(id string) bool {
		if n++; n == 3 {
			c.liveLocked(id).update = &UpdateStatus{Version: "9.9.9", State: "restarting", Updated: time.Now()}
			return false
		}
		return true
	})
	if !slices.Equal(sizes(got), []int{1, 2}) || r.State != "failed" || !strings.Contains(r.Text, "did not come back on v9.9.9") ||
		!strings.Contains(r.Text, "Updated: 2 nodes. Not updated: the other 7 nodes.") {
		t.Errorf("%v, %+v", got, r)
	}
	if c.settings.GitHubHoldVersion != "9.9.9" {
		t.Error("automatic install would go on with the version")
	}
	ownerTold(t, c, "update_failed")
}

// A failed check in a later wave rolls that node back.
func TestRolloutRollsBackInALaterWave(t *testing.T) {
	c := waveRig(t, "", "", "", "", "")
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	first := c.rollout.Canary
	bad := ""
	for _, id := range nodeIDs(c) {
		if id != first && bad == "" {
			bad = id
		}
	}
	c.mu.Lock()
	c.nodes[bad].ExecEnabled = true // its node never answers the command
	c.mu.Unlock()
	_, r := waves(t, c, isBack)
	if r.State != "failed" || !strings.Contains(r.Text, bad+" (linux-amd64) failed its check") || !strings.Contains(r.Text, "rolled back to v0.7.3") || !strings.Contains(r.Text, "the other 2 nodes") {
		t.Errorf("%+v", r)
	}
}

// What says nothing about the build does not stop the others: a download that broke off, a busy node (tried once more
// at the end), a node that was removed.
func TestRolloutGoesOnPastANodeThatDidNotTry(t *testing.T) {
	c := waveRig(t, make([]string, 6)...)
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	first := c.rollout.Canary
	others := slices.DeleteFunc(nodeIDs(c), func(id string) bool { return id == first })
	broke, gone, busy, stays := others[0], others[1], others[2], others[3]
	c.jobs["j"] = &JobRec{ID: "j", NodeID: busy, Status: "running"}
	c.jobs["k"] = &JobRec{ID: "k", NodeID: stays, Status: "running"}
	c.mu.Unlock()
	got, r := waves(t, c, func(id string) bool {
		switch id {
		case broke:
			c.liveLocked(id).update = &UpdateStatus{Version: "9.9.9", State: "failed", Error: "download: broke off"}
			return false
		case gone:
			delete(c.nodes, id)
			delete(c.lives, id)
			return false
		case others[4]:
			delete(c.jobs, "j")
		}
		return true
	})
	if r.State != "done" || !strings.Contains(r.Text, "download: broke off") || !strings.Contains(r.Text, "removed") || !strings.Contains(r.Text, stays+" (the node has running jobs") {
		t.Errorf("%v, %+v", got, r)
	}
	if last := got[len(got)-1]; !slices.Equal(last, []string{busy}) {
		t.Errorf("the busy node did not get its second chance: %v", got)
	}
	if c.settings.GitHubHoldVersion != "" {
		t.Error("the version is held")
	}
}

// Someone rolls a node back from the version while the others are updated: no further wave starts.
func TestRolloutStopsWhenTheVersionIsHeld(t *testing.T) {
	c := waveRig(t, make([]string, 6)...)
	c.settings.GitHubHoldVersion = "9.9.9" // an earlier try failed, and somebody pressed Try again
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	n := 0
	got, r := waves(t, c, func(string) bool {
		if n++; n == 2 {
			c.holdAfterRollbackLocked("9.9.9")
		}
		return true
	})
	if len(got) != 2 || r.State != "failed" || !strings.Contains(r.Text, "went back from v9.9.9") {
		t.Errorf("%v, %+v", got, r)
	}
}

// The nodes of a pool restart together, and a second pool with the same model waits for the first.
func TestRolloutTakesAPoolTogether(t *testing.T) {
	c := waveRig(t, "big", "", "", "big", "", "")
	on := true
	c.settings.PoolingEnabled = &on
	c.nodes["n00"].Pool, c.nodes["n03"].Pool = []string{"n01", "n02"}, []string{"n04"}
	run := &rolloutRun{serves: map[string]string{"n00": "big", "n03": "big"}, touched: map[string]bool{}}
	queue := nodeIDs(c)
	wave, rest, why := c.nextWaveLocked(run, queue, 2)
	if !slices.Equal(wave, []string{"n00", "n01", "n02"}) || !slices.Equal(rest, []string{"n03", "n04", "n05"}) {
		t.Errorf("wave %v, rest %v, why %v", wave, rest, why)
	}
	// The first pool is away: the second one's helper waits as its main node does, the node without a model goes.
	run.touched["n00"] = true
	setReadyLocked(c, "n00", false)
	wave, _, why = c.nextWaveLocked(run, rest, 2)
	if !slices.Equal(wave, []string{"n05"}) || why["n03"] != "big" || why["n04"] != "big" {
		t.Errorf("wave %v, why %v", wave, why)
	}
	// Back, but its pool is about to be set up again.
	setReadyLocked(c, "n00", true)
	c.liveLocked("n00").poolStale = time.Now()
	if m := c.servesNowLocked("n00"); m != "" {
		t.Errorf("a pool that is being set up again counts as serving %s", m)
	}
}

// A node that is back gets work at once, and a game may start on it: neither fails its check.
func TestBusyNodeCheckTimeoutIsNoVerdict(t *testing.T) {
	c := waveRig(t, "m")
	since := time.Now().Add(-time.Second)
	if err := c.checkCanary("n00", true, true, since); err == nil {
		t.Fatal("no answer and no other work: must fail")
	}
	clear(c.jobs)
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n00", Command: "Chat", Status: "running"}
	if err := c.checkCanary("n00", true, true, since); err != nil {
		t.Errorf("busy with a chat: %v", err)
	}
	clear(c.jobs)
	c.liveLocked("n00").hb = &Heartbeat{GPUYielding: true, LoadedModel: "m", recv: time.Now()}
	if err := c.checkCanary("n00", true, false, since); err != nil {
		t.Errorf("a game has the GPU: %v", err)
	}
}

// A pool restarted together: its main node may report an error while its helpers are away. That is not the build's fault.
func TestPooledMainNodeIsOnlyStillLoading(t *testing.T) {
	c := waveRig(t, "big", "")
	on := true
	c.settings.PoolingEnabled = &on
	setReadyLocked(c, "n00", false)
	c.peekLiveLocked("n00").hb.LlamaError = "a helper is away"
	if err := c.checkCanaryModel("n00", time.Now()); err == nil || errors.Is(err, errStillLoading) {
		t.Errorf("alone: %v", err)
	}
	c.nodes["n00"].Pool = []string{"n01"}
	if err := c.checkCanaryModel("n00", time.Now()); !errors.Is(err, errStillLoading) {
		t.Errorf("pooled: %v", err)
	}
}

// Update everything names the nodes it left, and keeps the controller on its version when no node of its own system
// could try the build.
func TestUpdateEverythingSaysWhatWasLeft(t *testing.T) {
	c, restarts := everythingRig(t)
	now := time.Now()
	p := thisPlatform()
	for _, n := range c.nodes {
		n.Hello.OS, n.Hello.Arch, _ = strings.Cut(p, "-")
	}
	c.rollout = &rolloutState{State: "done", Started: now, Ended: &now, tested: map[string]string{"other-system": "x"}, Left: []string{p + " (busy)"}}
	c.everything = &everythingState{State: "nodes", Started: now}
	c.runEverything(c.rollout, []string{"a", "b"}, true)
	if e := waitEverything(t, c); e.State != "failed" || !strings.Contains(e.Text, "could try v9.9.9 first") || *restarts != 0 {
		t.Errorf("untried build: %+v, %d restarts", e, *restarts)
	}
	c.everything = &everythingState{State: "nodes", Started: now}
	c.runEverything(c.rollout, []string{"a", "b"}, false)
	if e := waitEverything(t, c); e.State != "done" || !strings.Contains(e.Text, "1 node could not be updated: "+p+" (busy)") {
		t.Errorf("left: %+v", e)
	}
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // from an earlier update
	c.everything = &everythingState{State: "nodes", Started: now}
	c.runEverything(c.rollout, []string{"b"}, true)
	if e := waitEverything(t, c); e.State != "done" || *restarts != 1 {
		t.Errorf("tried earlier: %+v, %d restarts", e, *restarts)
	}
}

// In a small cluster the others are done almost at once, and the busy node's second chance came before its job could end.
func TestBusyNodeIsWaitedFor(t *testing.T) {
	for _, ends := range []bool{true, false} {
		c := waveRig(t, "", "", "")
		rolloutBusyWait = 2 * time.Second // restored by rolloutRig
		if !ends {
			rolloutBusyWait = 300 * time.Millisecond
		}
		if _, err := c.startRollout(nodeIDs(c)); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		others := slices.DeleteFunc(nodeIDs(c), func(id string) bool { return id == c.rollout.Canary })
		busy, idle := others[0], others[1]
		c.jobs["j"] = &JobRec{ID: "j", NodeID: busy, Status: "running"}
		c.mu.Unlock()
		got, r := waves(t, c, func(id string) bool {
			if id == idle && ends {
				time.AfterFunc(200*time.Millisecond, func() {
					c.mu.Lock()
					delete(c.jobs, "j")
					c.mu.Unlock()
				})
			}
			return true
		})
		if last := got[len(got)-1]; ends && (!slices.Equal(last, []string{busy}) || len(r.Left) > 0) {
			t.Errorf("the job ended while the update waited, and the node was still left out: %v %+v", got, r)
		}
		if !ends && (len(r.Left) != 1 || !strings.Contains(r.Left[0], busy+" (the node has running jobs")) {
			t.Errorf("a job that does not end must not hold the update for ever: %+v", r)
		}
	}
}
