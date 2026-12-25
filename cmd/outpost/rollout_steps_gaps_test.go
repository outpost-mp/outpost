package main

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"
)

// Which node tries a new version first: the one that tells most and stands in nobody's way.
func TestOrderOfFirstNodes(t *testing.T) {
	c, _ := midUpdate(t)
	order := func() string {
		return strings.Join(c.rankCanariesLocked([]string{"q", "p", "gone", "c", "b", "a"}), " ")
	}
	if got := order(); got != "a b c p q" {
		t.Errorf("by name, the pool last: %s", got)
	}
	c.nodes["c"].ExecEnabled = true
	if got := order(); got != "c a b p q" {
		t.Errorf("one that can run a command goes first: %s", got)
	}
	c.liveLocked("c").hb.GPUYielding = true
	if got := order(); got != "a b c p q" {
		t.Errorf("a game has the card of c: %s", got)
	}
	c.settings.PoolingEnabled = nil // an old pool that is not used
	c.nodes["p"].Name = "a-first"
	if got := order(); got != "p a b c q" {
		t.Errorf("with pooling off: %s", got)
	}
	keys, groups := c.platformGroupsLocked([]string{"q", "p", "gone", "c", "b", "a"})
	if !slices.Equal(keys, []string{"linux-amd64"}) || strings.Join(groups["linux-amd64"], " ") != "p a b c q" {
		t.Errorf("%v %v", keys, groups)
	}
}

// An update of nothing is refused, each time anew, and leaves the last one's record.
func TestUpdateOfNoNode(t *testing.T) {
	c := rolloutRig(t)
	last := &rolloutState{State: "done", Ended: &time.Time{}}
	c.rollout = last
	c.nodes["a"].Hello = nil
	for _, ids := range [][]string{nil, {"gone"}, {"a"}} {
		if id, err := c.startRollout(ids); id != "" || err == nil || err.Error() != "no node needs an update" {
			t.Errorf("%v: %q %v", ids, id, err)
		}
	}
	c.releases = map[string]*Release{}
	if _, err := c.startRollout([]string{"b"}); err == nil || !strings.Contains(err.Error(), "no newer release for this node's system") || c.rollout != last {
		t.Errorf("no release: %v, %+v", err, c.rollout)
	}
}

// How each end of a node's update counts, also for a node that was counted once already.
func TestHowAnEndIsCounted(t *testing.T) {
	removed, off, bad := errNodeRemoved, errNodeOff, errors.New("a model call failed: no")
	for name, tc := range map[string]struct {
		in     canaryInfo
		r      followed
		first  bool
		says   string
		left   string
		passed int // of 3 before
		hold   bool
	}{
		"its pool is checked after it left":   {in: canaryInfo{passed: true}, r: followed{failed: "check", err: removed}, first: true, passed: 3},
		"its pool is checked after it is off": {in: canaryInfo{passed: true}, r: followed{failed: "check", err: off}, passed: 3},
		"a first node is off":                 {r: followed{failed: "check", err: off}, first: true, says: "went offline while v2.0.0 was being checked", passed: 3, hold: true},
		"a later node is off":                 {r: followed{failed: "check", err: off}, says: "went offline while v2.0.0 was being checked", passed: 3, hold: true},
		"a first node was removed":            {r: followed{failed: "check", err: removed}, first: true, says: "did not finish its check on v2.0.0: it was removed", passed: 3},
		"a later node was removed":            {r: followed{failed: "check", err: removed}, left: "node-a (it was removed during its check)", passed: 3},
		"the pooled model fails":              {in: canaryInfo{passed: true}, r: followed{failed: "check", err: bad}, says: "failed its check on v2.0.0: a model call failed: no", passed: 2, hold: true},
		"a download broke off":                {r: followed{failed: "back", err: bad}, left: "node-a (a model call failed: no)", passed: 3},
	} {
		c, run := midUpdate(t)
		c.rollout, run.passed = &rolloutState{State: "rolling"}, 3
		in := tc.in
		in.id, in.name, in.platform, in.version = "a", "node-a", "linux-amd64", "2.0.0"
		got := c.judge(run, []canaryInfo{in}, []followed{tc.r}, tc.first)
		if !strings.Contains(got, tc.says) || (got == "") != (tc.says == "") || run.passed != tc.passed || strings.Join(run.left, ";") != tc.left {
			t.Errorf("%s: %q, passed %d, left %q", name, got, run.passed, run.left)
		}
		if (c.settings.GitHubHoldVersion == "2.0.0") != tc.hold {
			t.Errorf("%s: on hold %q", name, c.settings.GitHubHoldVersion)
		}
	}
}

// Starting a wave: what is up to date already is counted, what nothing tried is left, a refusal does not stop the others.
func TestStartOfAWave(t *testing.T) {
	c := waveRig(t, "m", "big", "", "m", "", "")
	on := true
	c.settings.PoolingEnabled = &on
	c.nodes["n01"].Pool = []string{"n02"}
	c.nodes["n00"].Hello.AgentVersion = "9.9.9" // by hand meanwhile
	c.nodes["n04"].Hello.OS = "windows"         // came back as another system
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n05", Status: "running"}
	c.peekLiveLocked("n03").conn = nil
	run := &rolloutRun{version: map[string]string{"linux-amd64": "9.9.9"}, tested: map[string]string{}, touched: map[string]bool{},
		failing: map[string]bool{"n01": true}, pools: map[string]bool{}, gaveUp: map[string]bool{"n01": true, "n05": true}}
	c.peekLiveLocked("n01").hb.InferenceRdy = false // the failing pool loads once more, and shows its model's name
	infos, busy, replaced := c.startWave(run, []string{"n00", "n01", "n03", "n04", "n05"})
	if len(infos) != 1 || infos[0].id != "n01" || infos[0].hadModel || infos[0].version != "9.9.9" || !slices.Equal(busy, []string{"n05"}) || replaced {
		t.Errorf("%+v, busy %v, replaced %v", infos, busy, replaced)
	}
	if run.passed != 1 || len(run.left) != 2 || !strings.HasPrefix(run.left[0], "n03 (") || run.left[1] != "n04 (no node of its system tried the version)" {
		t.Errorf("passed %d, left %q", run.passed, run.left)
	}
	if !run.touched["n01"] || run.gaveUp["n01"] || !run.gaveUp["n05"] || len(run.touched) != 1 {
		t.Errorf("touched %v, gave up %v", run.touched, run.gaveUp)
	}
	// A helper stops the model of its main node; a pool that answers by now is judged from here on.
	clear(run.touched)
	c.peekLiveLocked("n01").hb.InferenceRdy = true
	c.liveLocked("n01").update = nil
	if infos, _, _ = c.startWave(run, []string{"n02"}); len(infos) != 1 || !run.touched["n01"] || run.touched["n02"] || !run.pools["n01"] || run.failing["n01"] {
		t.Errorf("%+v, touched %v, pools %v, failing %v", infos, run.touched, run.pools, run.failing)
	}
	// With pooling off the node itself is meant.
	clear(run.touched)
	c.settings.PoolingEnabled = nil
	c.liveLocked("n02").update = nil
	if c.startWave(run, []string{"n02"}); !run.touched["n02"] || run.touched["n01"] {
		t.Errorf("touched %v", run.touched)
	}
	// Another build than the tested one stops the wave, whatever the nodes after it say.
	run.tested["linux-amd64"] = "tested"
	c.liveLocked("n02").update = nil
	c.nodes["n02"].Hello.AgentVersion = "0.8.0"
	if _, _, replaced = c.startWave(run, []string{"n02", "n03"}); !replaced {
		t.Error("a build nothing tested would go on")
	}
}

// The wave shown on the page: a node that is back does not change the line of a wave, and first nodes are named.
func TestRolloutLine(t *testing.T) {
	c := &Controller{}
	a, b := canaryInfo{id: "a", name: "A", version: "2.0.0"}, canaryInfo{id: "b", name: "B", version: "2.0.0"}
	c.setRolloutChecking(a) // no rollout: nothing to show
	c.setRollout("canary", "x")
	c.setWave("canary", nil, 0, "x")
	c.endRollout("done", "x")
	c.rollout = &rolloutState{State: "canary"}
	line := func() string { return c.rollout.State + ": " + c.rollout.Text }
	if c.setRolloutChecking(a); line() != "checking: A is on v2.0.0; checking it" {
		t.Error(line())
	}
	if c.setRolloutChecking(b); line() != "checking: A, B are updated; checking them" {
		t.Error(line())
	}
	c.setWave("rolling", []canaryInfo{a, b}, 7, "Updating two")
	if c.setRolloutChecking(a); line() != "rolling: Updating two" || c.rollout.Rest != 7 || !slices.Equal(c.rollout.Wave, []string{"a", "b"}) {
		t.Errorf("%s, %+v", line(), c.rollout)
	}
	c.setWave("canary", []canaryInfo{a}, 0, "Updating A first")
	if c.setRolloutChecking(a); line() != "checking: A is on v2.0.0; checking it" {
		t.Errorf("nodes of an earlier step are still named: %s", line())
	}
	if c.setRollout("rolling", "waiting"); line() != "rolling: waiting" {
		t.Error(line())
	}
	if c.rollout.untestedLocked(&Release{Platform: "linux-amd64", SHA256: "x"}) {
		t.Error("a system without a first node was tested with another build")
	}
}

// A node that reports progress has all the time it needs; what it says when it fails is passed on.
func TestSlowDownloadIsNotGivenUp(t *testing.T) {
	c := rolloutRig(t)
	rolloutBackWait = time.Millisecond // put back by rolloutRig
	c.liveLocked("a").update = &UpdateStatus{State: "restarting", Updated: time.Now().Add(time.Hour)}
	type end struct {
		tried bool
		err   error
	}
	done := make(chan end, 1)
	go func() { tried, err := c.waitCanaryBack("a", "9.9.9"); done <- end{tried, err} }()
	select {
	case e := <-done:
		t.Fatalf("given up while the node still reports: %+v", e)
	case <-time.After(200 * time.Millisecond):
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	if e := waitChan(t, done, "the node is back"); e.err != nil || !e.tried {
		t.Errorf("%+v", e)
	}
	rolloutBackWait = testPatience
	c.liveLocked("b").update = &UpdateStatus{State: "failed", Updated: time.Now()}
	if tried, err := c.waitCanaryBack("b", "9.9.9"); tried || err == nil || !strings.HasPrefix(err.Error(), "the update failed") {
		t.Errorf("%v %v", tried, err)
	}
}

// Of two failed checks the one that says something about the build counts.
func TestWhichFailedCheckCounts(t *testing.T) {
	c := waveRig(t, "m")
	poll := rolloutModelWait
	t.Cleanup(func() { rolloutModelWait = poll })
	rolloutModelWait = 20 * time.Millisecond
	code := 1
	rolloutCallWait = testPatience // put back by rolloutRig
	answeringNode(t, c, "n00", func(d JobDispatch) JobResult {
		if d.Kind == "inference" {
			return JobResult{Status: "failed", Error: errf("model", false, "no words")}
		}
		return JobResult{Status: "succeeded", Output: []byte(`{"exit_code":` + string(rune('0'+code)) + `}`)}
	})
	check := func(ready bool) error {
		c.mu.Lock()
		c.liveLocked("n00").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: ready, recv: time.Now()}
		c.mu.Unlock()
		return c.checkCanary("n00", true, true, time.Now().Add(-time.Minute))
	}
	if err := check(false); err == nil || !strings.Contains(err.Error(), "running a command failed") {
		t.Errorf("a slow model and a command that fails: %v", err)
	}
	if err := check(true); err == nil || !strings.Contains(err.Error(), "no words") {
		t.Errorf("a model that fails and a command that fails: %v", err)
	}
	code = 0
	if err := check(false); !errors.Is(err, errStillLoading) {
		t.Errorf("a slow model alone: %v", err)
	}
	for _, e := range []error{errNodeRemoved, errNodeOff} {
		if !leftCheck(e) || !noVerdict(e) {
			t.Errorf("%v counts against the build", e)
		}
	}
	if leftCheck(errPoolAway) || leftCheck(errStillLoading) {
		t.Error("a node that is there counts as gone")
	}
}

// While a helper still takes the update, the time for loading the pooled model has not begun.
func TestPooledModelHasItsTimeAfterTheLastHelper(t *testing.T) {
	c := waveRig(t, "big", "")
	poolRig(t, c, "n01")
	answers(t, c)
	c.nodes["n00"].LoadPrefs = nil
	rolloutModelWait = time.Second // put back by waveRig
	c.peekLiveLocked("n00").hb.InferenceRdy = false
	c.liveLocked("n01").update = &UpdateStatus{State: "downloading", Updated: time.Now()}
	done := make(chan error, 1)
	go func() { done <- c.checkCanaryModel("n00", time.Now().Add(-time.Minute)) }()
	select {
	case err := <-done:
		t.Fatalf("given up while a helper is being updated: %v", err)
	case <-time.After(1500 * time.Millisecond):
	}
	c.mu.Lock()
	c.liveLocked("n01").update.State = "done"
	c.peekLiveLocked("n00").hb.InferenceRdy = true
	c.mu.Unlock()
	if err := waitChan(t, done, "the check"); err != nil {
		t.Error(err)
	}
}

// A node that could not go back takes work again.
func TestNodeThatCannotGoBackWorksOn(t *testing.T) {
	for how, change := range map[string]func(c *Controller){
		"refused": func(c *Controller) {
			c.liveLocked("a").update = &UpdateStatus{Version: "0.7.3", State: "failed", Error: "no room", Updated: time.Now()}
		},
		"gone": func(c *Controller) { c.liveLocked("a").conn = nil },
	} {
		c := rolloutRig(t)
		rollbackIdleWait, rollbackAnswerWait = testPatience, testPatience // put back by rolloutRig
		c.jobs["j"] = &JobRec{ID: "j", NodeID: "a", Status: "running"}
		said := make(chan string, 1)
		go func() { said <- c.rollBackCanary("a", "9.9.9") }()
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.restartingLocked("a", time.Now()) })
		tries := 0
		c.mu.Lock()
		if how == "gone" {
			change(c)
		}
		clear(c.jobs)
		c.mu.Unlock()
		for s := ""; s == ""; {
			select {
			case s = <-said:
				if how == "refused" && (tries != 2 || !strings.Contains(s, "could not be rolled back to v0.7.3 (no room)")) || how == "gone" && !strings.Contains(s, "use Roll back") {
					t.Errorf("%s: %q after %d tries", how, s, tries)
				}
			case <-time.After(time.Millisecond):
				c.mu.Lock()
				if u := c.peekLiveLocked("a").update; how == "refused" && u != nil && u.State == "sent" {
					tries++
					change(c)
				}
				c.mu.Unlock()
			}
		}
		c.mu.Lock()
		if c.restartingLocked("a", time.Now()) {
			t.Errorf("%s: the node gets no work any more", how)
		}
		c.mu.Unlock()
	}
}

// Counting copies: a model whose other copy is only away for its restart is not taken away as well.
func TestCopiesOfAModel(t *testing.T) {
	c, run := midUpdate(t)
	c.liveLocked("b").conn, c.liveLocked("c").conn = nil, nil
	last := func(id string) string { return c.modelCopiesLocked(run).lastCopy(id) }
	if got := last("a"); got != "" {
		t.Errorf("copies that went away by themselves hold up the update of a: %q", got)
	}
	run.touched["b"] = true
	if got := last("a"); got != "m" {
		t.Errorf("the last copy: %q", got)
	}
	if got := last("p"); got != "" {
		t.Errorf("a model that has no other copy: %q", got)
	}
	run.touched["b"], run.serves["d"] = false, "m"
	mc := c.modelCopiesLocked(run)
	mc.take("q") // a helper stops the pool's model, once
	mc.take("p")
	mc.take("q")
	if mc.ready["big"] != 0 || mc.away["big"] != 1 || mc.ready["m"] != 1 || mc.model["p"] != "" {
		t.Errorf("ready %v, away %v", mc.ready, mc.away)
	}
	wave, rest, _ := c.nextWaveLocked(run, []string{"a", "p", "q"}, 1)
	if !slices.Equal(wave, []string{"a"}) || !slices.Equal(rest, []string{"p", "q"}) {
		t.Errorf("a wave of one: %v, rest %v", wave, rest)
	}
}

// When a system gets no first node, its nodes are left alone and named, and the update of the others is still done.
func TestSystemThatCannotBegin(t *testing.T) {
	c := waveRig(t, "m", "")
	addWaveNode(t, c, "w0", "windows", "m")
	addWaveNode(t, c, "w1", "windows", "")
	addWaveNode(t, c, "z0", "darwin", "")
	c.nodes["w1"].Hello.Container = true // its version comes with its image
	c.nodes["n01"].Hello.Container = true
	answers(t, c)
	c.peekLiveLocked("z0").conn = nil
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	text, rest := c.rollout.Text, c.rollout.Rest
	c.mu.Unlock()
	if !strings.HasPrefix(text, "Updating n00 first. Not started: darwin-amd64 (") {
		t.Errorf("%q", text)
	}
	if rest != 3 {
		t.Errorf("%d wait", rest)
	}
	got, r := waves(t, c, func(id string) bool {
		c.peekLiveLocked(id).hb.Paused = true // so nothing is checked, and its copy stays away
		return true
	})
	if len(got) != 1 || r.State != "done" || len(r.Canaries) != 1 || !r.skippedLocked("windows-amd64") {
		t.Fatalf("%v, %+v", got, r)
	}
	if !slices.ContainsFunc(r.Left, func(s string) bool { return strings.HasPrefix(s, "windows-amd64 (its nodes are the only ones serving") }) ||
		!strings.Contains(r.Text, "windows-amd64 (its nodes") {
		t.Errorf("left %q; %s", r.Left, r.Text)
	}
}

// How an update that stops says what was done: the nodes that have the version, those that do not, and who has to act.
func TestWordsOfAStoppedUpdate(t *testing.T) {
	c := waveRig(t, make([]string, 6)...)
	c.releases["linux-amd64"].SHA256 = "tested"
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n05", Status: "running"}
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	n := 0
	_, r := waves(t, c, func(string) bool {
		if n++; n == 3 { // the first node and a wave of two have it
			c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "9.9.10", SHA256: "newer"}
		}
		return true
	})
	if r.State != "failed" || !strings.HasPrefix(r.Text, "A newer release replaced the tested one. Updated: 3 nodes.") || !strings.HasSuffix(r.Text, "Start the update again to test the newer release on one node first.") ||
		!strings.Contains(r.Text, " Left out: ") || !strings.Contains(r.Text, " Not updated: the other ") {
		t.Errorf("%s", r.Text)
	}
	// Nobody is told: no node is in trouble, and the next try is a click away.
	c.nt.mu.Lock()
	told := len(c.nt.recent)
	c.nt.mu.Unlock()
	if told != 0 {
		t.Errorf("%d messages", told)
	}
	// Only the last node did not take it.
	c = waveRig(t, "", "")
	if _, err := c.startRollout(nodeIDs(c)); err != nil {
		t.Fatal(err)
	}
	n = 0
	_, r = waves(t, c, func(id string) bool {
		if n++; n == 2 {
			c.liveLocked(id).update = &UpdateStatus{Version: "9.9.9", State: "failed", Error: "no room"}
			return false
		}
		return true
	})
	if r.State != "done" || !strings.Contains(r.Text, "0 other nodes updated after that. Not updated: ") || !strings.Contains(r.Text, "(no room).") || len(r.Left) != 1 {
		t.Errorf("%s: %s, left %q", r.State, r.Text, r.Left)
	}
}

// After the last wave the update waits for the pools it stopped, not for others, and names those that stay away.
func TestWaitForThePoolsAtTheEnd(t *testing.T) {
	poll, wait, mate := rolloutPoll, rolloutModelWait, poolMateWait
	rolloutPoll = time.Millisecond
	t.Cleanup(func() { rolloutPoll, rolloutModelWait, poolMateWait = poll, wait, mate })
	rig := func() (*Controller, *rolloutRun) {
		c, run := midUpdate(t)
		c.rollout = &rolloutState{}
		c.liveLocked("p").hb.InferenceRdy = false
		c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = []string{"b"}, &ModelLoad{Name: "m"}
		c.liveLocked("a").hb.InferenceRdy = false
		run.pools["a"] = true
		return c, run
	}
	names := func(c *Controller, run *rolloutRun) string { return strings.Join(c.waitPools(run), " ") }
	rolloutModelWait, poolMateWait = time.Hour, time.Hour
	c, run := rig()
	if got := names(c, run); got != "" {
		t.Errorf("pools this update did not stop: %s", got)
	}
	run.touched["p"], run.touched["a"] = true, true
	run.gaveUp["p"], run.gaveUp["a"] = true, true
	if got := names(c, run); got != "node-a node-p" {
		t.Errorf("their check waited already: %q", got)
	}
	// A pool with a node that stays offline is given up early.
	run.gaveUp = map[string]bool{"a": true}
	c.liveLocked("q").conn = nil
	poolMateWait = 20 * time.Millisecond
	if got := names(c, run); got != "node-a node-p" {
		t.Errorf("%q", got)
	}
	// One that is loading is waited for, by name, until it is there.
	poolMateWait = time.Hour
	c.liveLocked("q").conn = &nodeConn{}
	done := make(chan string, 1)
	go func() { done <- names(c, run) }()
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.rollout.Text == "Updated 0 of 5; waiting for the pooled model on node-p to be loaded again" && c.rollout.State == "rolling"
	})
	c.mu.Lock()
	c.liveLocked("p").hb.InferenceRdy = true
	c.mu.Unlock()
	if got := waitChan(t, done, "the pool"); got != "node-a" {
		t.Errorf("%q", got)
	}
}
