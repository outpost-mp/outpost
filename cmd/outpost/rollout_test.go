package main

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func rolloutRig(t *testing.T) *Controller {
	t.Helper()
	p, b, w := rolloutPoll, rolloutBackWait, rolloutCallWait
	rolloutPoll, rolloutBackWait, rolloutCallWait = 10*time.Millisecond, 2*time.Second, 300*time.Millisecond
	idle, answer, pause := rollbackIdleWait, rollbackAnswerWait, rollbackPause
	rollbackIdleWait, rollbackAnswerWait, rollbackPause = 200*time.Millisecond, 100*time.Millisecond, 10*time.Millisecond
	t.Cleanup(func() { rollbackIdleWait, rollbackAnswerWait, rollbackPause = idle, answer, pause })
	t.Cleanup(func() { rolloutPoll, rolloutBackWait, rolloutCallWait = p, b, w })
	bw := rolloutBusyWait
	rolloutBusyWait = 200 * time.Millisecond
	t.Cleanup(func() { rolloutBusyWait = bw })
	c := &Controller{dataDir: t.TempDir(), jobs: map[string]*JobRec{},
		releases: map[string]*Release{"linux-amd64": {Platform: "linux-amd64", Version: "9.9.9"}},
		nodes:    map[string]*NodeRec{}}
	for _, id := range []string{"a", "b", "c"} {
		c.nodes[id] = &NodeRec{ID: id, Name: "node-" + id, Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: "0.8.0", RollbackTo: "0.7.3"}}
		c.liveLocked(id).conn = fakeNodeServer(t, c, nil, false)
	}
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: ""}
	// The controller updates itself from the release for the platform it runs on, which is not linux-amd64
	// when the tests run on Windows or a Mac.
	if p := thisPlatform(); c.releases[p] == nil {
		c.releases[p] = &Release{Platform: p, Version: "9.9.9"}
	}
	return c
}

func waitRollout(t *testing.T, c *Controller) *rolloutState {
	for i := 0; i < 1000; i++ {
		c.mu.Lock()
		r := *c.rollout
		c.mu.Unlock()
		if r.Ended != nil {
			return &r
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("rollout did not end")
	return nil
}

func TestRolloutWaitsForCanaryThenUpdatesRest(t *testing.T) {
	c := rolloutRig(t)
	c.nodes["c"].ExecEnabled = false
	canary, err := c.startRollout([]string{"a", "b", "c"})
	if err != nil || canary != "a" {
		t.Fatalf("canary %q err %v", canary, err)
	}
	if _, err := c.startRollout([]string{"b"}); err == nil {
		t.Fatal("a second rollout started while one runs")
	}
	c.mu.Lock()
	if c.peekLiveLocked("b").update != nil || c.peekLiveLocked("c").update != nil {
		c.mu.Unlock()
		t.Fatal("other nodes updated before the canary came back")
	}
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // back on the new version; no model, commands off: nothing to check
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "done" {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").update == nil || c.peekLiveLocked("c").update == nil || c.peekLiveLocked("b").update.Version != "9.9.9" {
		t.Fatalf("rest not updated: %+v", updatesView(c))
	}
}

func TestRolloutStopsWhenCanaryFails(t *testing.T) {
	c := rolloutRig(t)
	if _, err := c.startRollout([]string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.liveLocked("a").update = &UpdateStatus{Version: "9.9.9", State: "failed", Error: "Defender blocked it"}
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "failed" || !strings.Contains(r.Text, "Defender") {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").update != nil {
		t.Fatal("the rest were updated after the canary failed")
	}
}

func TestRolloutRollsBackFailedCheck(t *testing.T) {
	c := rolloutRig(t)
	c.nodes["a"].ExecEnabled = true
	if _, err := c.startRollout([]string{"a", "b"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // back, but the fake node never answers the command check
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "failed" || !strings.Contains(r.Text, "rolled back to v0.7.3") {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.GitHubHoldVersion != "9.9.9" || c.peekLiveLocked("b").update != nil {
		t.Fatalf("hold %q, b %+v", c.settings.GitHubHoldVersion, c.peekLiveLocked("b").update)
	}
}

// rolloutMixedRig has two Linux nodes (a, b), two Windows nodes (w1, w2) and one Mac (m).
func rolloutMixedRig(t *testing.T) *Controller {
	t.Helper()
	c := rolloutRig(t)
	delete(c.nodes, "c")
	c.peekLiveLocked("c").conn = nil
	for _, p := range []string{"windows-amd64", "darwin-arm64"} {
		c.releases[p] = &Release{Platform: p, Version: "9.9.9"}
	}
	add := func(id, os_, arch string) {
		c.nodes[id] = &NodeRec{ID: id, Name: "node-" + id, Hello: &Hello{OS: os_, Arch: arch, AgentVersion: "0.8.0", RollbackTo: "0.7.3"}}
		c.liveLocked(id).conn = fakeNodeServer(t, c, nil, false)
	}
	add("w1", "windows", "amd64")
	add("w2", "windows", "amd64")
	add("m", "darwin", "arm64")
	return c
}

func TestRolloutOneFirstNodePerSystem(t *testing.T) {
	c := rolloutMixedRig(t)
	first, err := c.startRollout([]string{"a", "b", "w1", "w2", "m"})
	if err != nil || first == "" {
		t.Fatalf("first %q err %v", first, err)
	}
	c.mu.Lock()
	var got []string
	for _, k := range c.rollout.Canaries {
		got = append(got, k.ID)
	}
	rest := c.rollout.Rest
	if c.peekLiveLocked("b").update != nil || c.peekLiveLocked("w2").update != nil {
		c.mu.Unlock()
		t.Fatal("a second node of a system updated before its first node was checked")
	}
	c.mu.Unlock()
	if strings.Join(got, ",") != "m,a,w1" || rest != 2 { // sorted by platform key: darwin, linux, windows
		t.Fatalf("first nodes %v, rest %d", got, rest)
	}
	// Only two of three are back: the rest must keep waiting.
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.nodes["m"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	time.Sleep(300 * time.Millisecond)
	c.mu.Lock()
	if c.peekLiveLocked("b").update != nil || c.peekLiveLocked("w2").update != nil {
		c.mu.Unlock()
		t.Fatal("the rest started before every system's first node was back")
	}
	c.nodes["w1"].Hello.AgentVersion = "9.9.9"
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "done" {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").update == nil || c.peekLiveLocked("w2").update == nil {
		t.Fatalf("rest not updated: %+v", updatesView(c))
	}
}

func TestRolloutOneSystemFailingStopsEverything(t *testing.T) {
	c := rolloutMixedRig(t)
	if _, err := c.startRollout([]string{"a", "b", "w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes["a"].Hello.AgentVersion = "9.9.9"
	c.liveLocked("w1").update = &UpdateStatus{Version: "9.9.9", State: "failed", Error: "Defender blocked it"}
	c.mu.Unlock()
	r := waitRollout(t, c)
	if r.State != "failed" || !strings.Contains(r.Text, "windows-amd64") || !strings.Contains(r.Text, "Defender") {
		t.Fatalf("rollout %+v", r)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("b").update != nil || c.peekLiveLocked("w2").update != nil {
		t.Fatal("the rest were updated although a system's first node failed")
	}
}

// A node that cannot start (offline, busy, refused by the preflight) is not a verdict on the build: the next node of its system goes first.
func TestRolloutFirstNodeFallsBackToNext(t *testing.T) {
	c := rolloutMixedRig(t)
	c.mu.Lock()
	c.peekLiveLocked("w1").conn = nil // ranked first by name, but it is offline: the update cannot start
	c.mu.Unlock()
	if _, err := c.startRollout([]string{"w1", "w2"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	ok := len(c.rollout.Canaries) == 1 && c.rollout.Canaries[0].ID == "w2"
	got := fmt.Sprintf("%+v", c.rollout.Canaries)
	c.nodes["w2"].Hello.AgentVersion = "9.9.9" // let the rollout finish so no goroutine outlives the test
	c.mu.Unlock()
	waitRollout(t, c)
	if !ok {
		t.Fatalf("first nodes %s", got)
	}
}

// The model check must not trust a status report kept from before the node restarted: it still says
// "ready" while the node reloads, and a call sent on it fails with inference_unavailable.
func TestCheckCanaryModelNeedsFreshReport(t *testing.T) {
	c := rolloutRig(t)
	w := rolloutModelWait
	rolloutModelWait = 300 * time.Millisecond
	t.Cleanup(func() { rolloutModelWait = w })
	back := time.Now()
	set := func(hb *Heartbeat) {
		c.mu.Lock()
		c.liveLocked("a").hb = hb
		c.mu.Unlock()
	}
	// Ready, but received before the node came back: waits, then reports the model did not load.
	set(&Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: back.Add(-time.Minute)})
	if err := c.checkCanaryModel("a", back); err == nil || !strings.Contains(err.Error(), "did not load again") {
		t.Fatalf("stale report: %v", err)
	}
	// Fresh but still loading: same.
	set(&Heartbeat{LoadedModel: "m", InferenceRdy: false, recv: time.Now()})
	if err := c.checkCanaryModel("a", back); err == nil || !strings.Contains(err.Error(), "did not load again") {
		t.Fatalf("loading report: %v", err)
	}
	// Fresh and ready: goes on to the call (the fake node never answers, so the call itself fails).
	set(&Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: time.Now()})
	if err := c.checkCanaryModel("a", back); err == nil || !strings.Contains(err.Error(), "a model call failed") {
		t.Fatalf("fresh report: %v", err)
	}
	// A report that turns fresh and ready while waiting is accepted.
	set(&Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: back.Add(-time.Minute)})
	go func() {
		time.Sleep(80 * time.Millisecond)
		set(&Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: time.Now()})
	}()
	if err := c.checkCanaryModel("a", back); err == nil || !strings.Contains(err.Error(), "a model call failed") {
		t.Fatalf("late fresh report: %v", err)
	}
}

// A paused node refuses every job, so the checks cannot run on it. That must not fail the update and
// hold the version: a paused first node passes by coming back, and is picked first only as a last resort.
func TestRolloutPausedFirstNode(t *testing.T) {
	c := rolloutRig(t)
	w := rolloutModelWait
	rolloutModelWait = 300 * time.Millisecond
	t.Cleanup(func() { rolloutModelWait = w })
	c.mu.Lock()
	c.nodes["a"].ExecEnabled = true
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true, Paused: true, recv: time.Now()}
	if got := c.rankCanariesLocked([]string{"a", "b", "c"}); got[len(got)-1] != "a" {
		c.mu.Unlock()
		t.Fatalf("paused node is not last: %v", got)
	}
	c.mu.Unlock()
	// The fake node never answers a job: without the skip both checks would fail.
	if err := c.checkCanary("a", true, true, time.Now()); err != nil {
		t.Fatalf("paused first node failed its check: %v", err)
	}
	c.mu.Lock()
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true, recv: time.Now()}
	c.mu.Unlock()
	if err := c.checkCanary("a", true, true, time.Now().Add(-time.Minute)); err == nil {
		t.Fatal("a node that is not paused must still be checked")
	}
}

// A build that arrives while the first node tests another one has been tested nowhere: the others wait.
func TestRolloutKeepsToTheTestedBuild(t *testing.T) {
	c := rolloutRig(t)
	c.releases["linux-amd64"].SHA256 = "tested"
	if _, err := c.startRollout([]string{"a", "b", "c"}); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.releases["linux-amd64"] = &Release{Platform: "linux-amd64", Version: "9.9.10", SHA256: "newer"}
	c.nodes[c.rollout.Canary].Hello.AgentVersion = "9.9.9"
	first := c.rollout.Canary
	c.mu.Unlock()
	r := waitRollout(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, u := range updatesView(c) {
		if id != first {
			t.Errorf("%s was sent v%s, which no first node tested", id, u.Version)
		}
	}
	if !strings.Contains(r.Text, "a newer release replaced the tested one: v9.9.10") || r.State != "failed" {
		t.Errorf("the page does not say why: %s", r.Text)
	}
}
