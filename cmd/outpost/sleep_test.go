package main

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestParseSleepAfter(t *testing.T) {
	for in, want := range map[string]time.Duration{"": 0, " ": 0, "0": 0, "never": 0, "5m": 5 * time.Minute, "2hr": 2 * time.Hour} {
		if d, err := parseSleepAfter(in); err != nil || d != want {
			t.Errorf("%q: %v %v, want %v", in, d, err, want)
		}
	}
	for _, in := range []string{"30s", "4m", "soon", "30"} {
		if _, err := parseSleepAfter(in); err == nil {
			t.Errorf("%q accepted", in)
		}
	}
	if sleepAfterOf(&NodeRec{SleepAfter: "30m", Local: true}) != 0 {
		t.Error("the built-in node must never sleep")
	}
	if sleepAfterOf(&NodeRec{SleepAfter: "30m"}) != 30*time.Minute || sleepAfterOf(&NodeRec{}) != 0 {
		t.Error("sleepAfterOf")
	}
}

func sleepController(t *testing.T) *Controller {
	t.Helper()
	old := sleepCloseAfter
	sleepCloseAfter = time.Millisecond
	t.Cleanup(func() { sleepCloseAfter = old })
	seen := time.Now()
	return &Controller{dataDir: t.TempDir(),

		nodes: map[string]*NodeRec{
			"a": {ID: "a", SleepAfter: "30m", LastAddr: "192.0.2.17:5000", Hello: &Hello{MACs: []string{"aa:bb:cc:dd:ee:ff"}}},
			"b": {ID: "b", Hello: &Hello{MACs: []string{"aa:bb:cc:dd:ee:00"}}}},
		lives: withConns(map[string]*nodeLive{"a": {lastSeen: seen, hb: &Heartbeat{LoadedModel: "m1", InferenceRdy: true, IdleUnloaded: true}},
			"b": {lastSeen: seen, hb: &Heartbeat{}}}, map[string]*nodeConn{"a": {}, "b": {}}),
		jobs:      map[string]*JobRec{},
		pipelines: map[string]*pipeline{}}
}

// The controller says no while it has anything for the node, and each reason
// is checked under the same lock that grants.
func TestSleepRefusals(t *testing.T) {
	now := time.Now()
	cases := map[string]func(c *Controller){
		"built-in":     func(c *Controller) { c.nodes["a"].Local = true },
		"is off":       func(c *Controller) { c.nodes["a"].SleepAfter = "" },
		"network card": func(c *Controller) { c.nodes["a"].Hello.MACs = nil },
		"job":          func(c *Controller) { c.jobs["j"] = &JobRec{ID: "j", NodeID: "a", Status: "running"} },
		"holding":      func(c *Controller) { c.liveLocked("a").reserved = 1 },
		"speed test":   func(c *Controller) { c.nodes["a"].Benching = true },
		"memory pool":  func(c *Controller) { c.nodes["b"].Pool = []string{"a"} },
		"pool":         func(c *Controller) { c.peekLiveLocked("a").hb.RPCEndpoint = "192.0.2.17:50052" },
		"set up":       func(c *Controller) { c.pipelines["a"] = &pipeline{} },
		"restart":      func(c *Controller) { c.liveLocked("a").restarts = now },
		"update is":    func(c *Controller) { c.liveLocked("a").update = &UpdateStatus{State: "downloading", Updated: now} },
		"update run":   func(c *Controller) { c.everything = &everythingState{State: "nodes"} },
		"operation": func(c *Controller) {
			c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "model.load", State: "loading"}, Updated: now}
		},
		"copying a model from this node": func(c *Controller) { setPeerCopies(c, map[string][]string{"b": {"a"}}) },
		"\x00copy between other nodes":   func(c *Controller) { setPeerCopies(c, map[string][]string{"b": {"c"}}) },
		"\x00download from Hugging Face on another node": func(c *Controller) { // NC-5: not a copy from this node
			c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.fetch", State: "downloading"}, Updated: now}
		},
		"\x00copy from the controller to another node": func(c *Controller) {
			c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", State: "downloading"}, Updated: now}
		},
		"tuning":                       func(c *Controller) { c.liveLocked("a").tune = &tuneRun{State: "running"} },
		"only node that runs commands": func(c *Controller) { c.nodes["a"].ExecEnabled = true },
		"\x00second exec node":         func(c *Controller) { c.nodes["a"].ExecEnabled, c.nodes["b"].ExecEnabled = true, true },
		"\x00exec elsewhere":           func(c *Controller) { c.nodes["b"].ExecEnabled = true },
		"":                             func(c *Controller) {},
		"\x00stale op": func(c *Controller) {
			c.liveLocked("a").op = &nodeOpView{OpStatus: OpStatus{Op: "model.load", State: "loading"}, Updated: now.Add(-time.Hour)}
		},
		"\x00done op": func(c *Controller) {
			c.liveLocked("b").op = &nodeOpView{OpStatus: OpStatus{Op: "model.fetch", State: "done"}, Updated: now}
		},
		"\x00other job": func(c *Controller) { c.jobs["j"] = &JobRec{ID: "j", NodeID: "b", Status: "running"} },
	}
	for want, set := range cases {
		c := sleepController(t)
		c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
		set(c)
		c.mu.Lock()
		got := c.sleepRefusalLocked(c.nodes["a"], now)
		c.mu.Unlock()
		if strings.HasPrefix(want, "\x00") || want == "" {
			if got != "" {
				t.Errorf("%q: refused with %q", strings.TrimPrefix(want, "\x00"), got)
			}
		} else if !strings.Contains(got, want) {
			t.Errorf("want a refusal about %q, got %q", want, got)
		}
	}
}

// Two nodes with commands on both ask: the first may sleep, the second is then
// the last one that runs commands and stays awake (nothing wakes a node for a
// command).
func TestSleepKeepsOneExecNode(t *testing.T) {
	c := sleepController(t)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
	c.nodes["a"].ExecEnabled, c.nodes["b"].ExecEnabled = true, true
	c.nodes["b"].SleepAfter = "30m"
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, now)
	if c.peekLiveLocked("a").conn != nil || c.nodes["a"].AsleepSince == nil {
		t.Fatal("the first of two exec nodes was not allowed to sleep")
	}
	c.sleepRequestLocked("b", c.peekLiveLocked("b").conn, now)
	if c.peekLiveLocked("b").conn == nil || c.nodes["b"].AsleepSince != nil {
		t.Fatal("the last node that runs commands went to sleep")
	}
}

// A paused node takes no commands, so it does not count as "another node that runs commands": the
// other one stays awake.
func TestSleepPausedExecNodeDoesNotCount(t *testing.T) {
	c := sleepController(t)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
	c.nodes["a"].ExecEnabled, c.nodes["b"].ExecEnabled = true, true
	c.mu.Lock()
	defer c.mu.Unlock()
	hb := c.peekLiveLocked("b").hb
	if hb == nil {
		hb = &Heartbeat{}
		c.liveLocked("b").hb = hb
	}
	hb.Paused = true
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, time.Now())
	if c.peekLiveLocked("a").conn == nil || c.nodes["a"].AsleepSince != nil {
		t.Fatal("the only node that can run commands now went to sleep (the other one is paused)")
	}
	hb.Paused = false
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, time.Now())
	if c.peekLiveLocked("a").conn != nil || c.nodes["a"].AsleepSince == nil {
		t.Fatal("with the other exec node resumed, this one may sleep")
	}
}

// A node whose model is the only one filling an Always ready role stays awake;
// with a second connected node filling it, it may sleep.
func TestSleepAlwaysReadyRole(t *testing.T) {
	c := sleepController(t)
	c.settings.Roles = []RoleCfg{{Role: roleGeneral, Keep: "always"}, {Role: roleCoding, Keep: "demand"}}
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.modelSuitsLocked(roleNeed(roleGeneral), "m1") {
		t.Skip("an unknown model name does not fill the General role in this build")
	}
	if got := c.sleepRefusalLocked(c.nodes["a"], time.Now()); !strings.Contains(got, "Always ready") {
		t.Fatalf("the only node for an Always ready role may sleep: %q", got)
	}
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: "m1", InferenceRdy: true}
	if got := c.sleepRefusalLocked(c.nodes["a"], time.Now()); got != "" {
		t.Fatalf("refused although another node fills the role: %q", got)
	}
}

// Granting marks the node asleep and takes it out of c.conns in one step; a
// refusal changes nothing. A sleeping node raises no offline notification and
// connecting clears the marks.
func TestSleepRequestGrant(t *testing.T) {
	c := sleepController(t)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
	now := time.Now()
	c.mu.Lock()
	c.liveLocked("a").reserved = 1
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, now)
	if c.peekLiveLocked("a").conn == nil || c.nodes["a"].AsleepSince != nil {
		t.Fatal("a held node was put to sleep")
	}
	c.liveLocked("a").reserved = 0
	c.sleepRequestLocked("a", &nodeConn{}, now) // a request left on a replaced connection
	if c.peekLiveLocked("a").conn == nil {
		t.Fatal("a stale connection put the node to sleep")
	}
	c.sleepRequestLocked("b", c.peekLiveLocked("b").conn, now) // setting off
	if c.peekLiveLocked("b").conn == nil {
		t.Fatal("a node with the setting off was put to sleep")
	}
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, now)
	if c.peekLiveLocked("a").conn != nil || c.nodes["a"].AsleepSince == nil || !c.asleepLocked("a") {
		t.Fatal("not marked asleep and offline")
	}
	c.sleepRequestLocked("a", &nodeConn{}, now) // a repeat from the closing connection: ignored
	c.sweepOfflineNodes(now.Add(time.Hour))
	c.nt.mu.Lock()
	notified := c.nt.offlined["a"]
	c.nt.mu.Unlock()
	if notified {
		t.Fatal("a sleeping node was reported offline")
	}
	c.nodeAwakeLocked(c.nodes["a"], now.Add(2*time.Hour))
	if c.nodes["a"].AsleepSince != nil || c.nodes["a"].WakeFailed {
		t.Fatal("still marked asleep after connecting")
	}
	c.mu.Unlock()
	time.Sleep(20 * time.Millisecond) // the answer goroutines
}

func stubWake(t *testing.T) func() int {
	t.Helper()
	var mu sync.Mutex
	sent := 0
	old := sendWake
	sendWake = func(string, []byte) error { mu.Lock(); sent++; mu.Unlock(); return nil }
	t.Cleanup(func() { sendWake = old })
	return func() int { mu.Lock(); defer mu.Unlock(); return sent }
}

func asleepController(t *testing.T) *Controller {
	c := sleepController(t)
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
	c.mu.Lock()
	c.sleepRequestLocked("a", c.peekLiveLocked("a").conn, time.Now())
	c.mu.Unlock()
	if !c.nodeAsleepForTest("a") {
		t.Fatal("setup: node a is not asleep")
	}
	return c
}

func (c *Controller) nodeAsleepForTest(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.asleepLocked(id)
}

func TestWakeSleepersFor(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	no := func(string) bool { return false }
	for name, got := range map[string]bool{
		"another node":  c.wakeSleepersFor("b", nil),
		"another model": c.wakeSleepersFor(chatModelPref+"m2", nil),
		"want says no":  c.wakeSleepersFor("auto", no),
	} {
		if got || sent() != 0 {
			t.Fatalf("%s: woke the sleeping node (%v, %d packets)", name, got, sent())
		}
	}
	c.mu.Lock()
	c.nodes["a"].Hours = &WorkHours{From: "00:00", To: "00:01", Days: []int{(int(time.Now().Weekday()) + 3) % 7}}
	c.mu.Unlock()
	if c.wakeSleepersFor("auto", nil) {
		t.Fatal("woke a node outside its working hours")
	}
	c.mu.Lock()
	c.nodes["a"].Hours = nil
	c.mu.Unlock()

	if !c.wakeSleepersFor(chatModelPref+"m1", nil) || sent() != 2 { // both targets
		t.Fatalf("not woken for its model: %d packets", sent())
	}
	if !c.wakeSleepersFor("a", nil) || !c.wakeSleepersFor("auto", func(id string) bool { return id == "a" }) || sent() != 2 {
		t.Fatalf("a repeat inside wakeResend must wait without sending again: %d packets", sent())
	}
	c.mu.Lock()
	trying := !c.peekLiveLocked("a").wakeTry.IsZero()
	c.liveLocked("a").woken = time.Now().Add(-wakeResend)
	c.mu.Unlock()
	if !trying {
		t.Fatal("no wake try noted")
	}
	if !c.wakeSleepersFor("auto", nil) || sent() != 4 {
		t.Fatalf("packet not sent again after wakeResend: %d", sent())
	}

	// It never comes back: marked, reported once in place of the offline notice, no longer waited for.
	c.mu.Lock()
	c.sweepSleepLocked(time.Now().Add(wakeGrace - time.Second))
	early := c.nodes["a"].WakeFailed
	c.sweepSleepLocked(time.Now().Add(wakeGrace + time.Second))
	failed := c.nodes["a"].WakeFailed
	c.nt.mu.Lock()
	offlined := c.nt.offlined["a"]
	c.nt.mu.Unlock()
	c.mu.Unlock()
	if early || !failed || !offlined {
		t.Fatalf("wake failure: early %v failed %v offlined %v", early, failed, offlined)
	}
	if c.wakeSleepersFor("auto", nil) {
		t.Fatal("still waiting for a node that did not wake")
	}
	// The Wake button gives it a fresh try.
	if err := c.wakeNode("a"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	trying = !c.peekLiveLocked("a").wakeTry.IsZero()
	failed = c.nodes["a"].WakeFailed
	c.mu.Unlock()
	if !trying || failed {
		t.Fatal("a manual wake did not start a fresh try")
	}
}

// A task with no worker wakes a sleeping node even with "wake for work" off,
// and an ordinary offline node stays as it was.
func TestWakeForWorkWakesSleepers(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	c.mu.Lock()
	c.peekLiveLocked("b").conn = nil // plainly offline, never asked to sleep
	c.mu.Unlock()
	c.wakeForWork("", time.Time{}, nil)
	if sent() != 2 {
		t.Fatalf("%d packets, want 2 (the sleeping node only)", sent())
	}
}

// A chat for a model on a sleeping node waits for it instead of failing with
// "no node", and gets it once the node has connected again.
func TestChatWaitsForSleepingNode(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	c.mu.Lock()
	c.peekLiveLocked("b").conn = nil
	c.mu.Unlock()
	go func() {
		time.Sleep(700 * time.Millisecond)
		c.mu.Lock()
		c.nodeAwakeLocked(c.nodes["a"], time.Now())
		c.liveLocked("a").conn = &nodeConn{}
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m1", InferenceRdy: true, IdleUnloaded: true}
		c.mu.Unlock()
	}()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	id, err := c.acquireNodeWhere(ctx, "auto", nil, nil, 5*time.Second)
	if err != nil || id != "a" {
		t.Fatalf("got %q, %v", id, err)
	}
	if sent() == 0 {
		t.Fatal("no wake packet sent")
	}
	// With the node marked "did not wake", the same call fails at once.
	c.mu.Lock()
	c.peekLiveLocked("a").conn = nil
	now := time.Now()
	c.nodes["a"].AsleepSince, c.nodes["a"].WakeFailed = &now, true
	c.mu.Unlock()
	start := time.Now()
	if _, err := c.acquireNodeWhere(ctx, "auto", nil, nil, 5*time.Second); err == nil || time.Since(start) > 2*time.Second {
		t.Fatalf("want a fast failure, got %v after %s", err, time.Since(start))
	}
}

func TestWakeForTyping(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	c.mu.Lock()
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: "m2", InferenceRdy: true}
	c.mu.Unlock()
	c.wakeForTyping("auto")               // b can answer
	c.wakeForTyping(chatModelPref + "m2") // b has it
	c.wakeForTyping(chatPlanner)
	if sent() != 0 {
		t.Fatalf("woke a sleeping node although a connected one serves the chat: %d", sent())
	}
	c.wakeForTyping(chatModelPref + "m1")
	if sent() != 2 {
		t.Fatalf("typing for a model on the sleeping node: %d packets", sent())
	}
}

// A node that stays off is tried again for as long as something waits, and reported once.
func TestDidNotWakeIsReportedOnce(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	since := time.Now()
	reports := func() (n int) {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		for _, x := range c.nt.recent {
			if x.Event == "node_offline" {
				n++
			}
		}
		return n
	}
	for i := range 4 {
		c.wakeForWork("", since, nil)
		if i > 0 && c.wakeSleepersFor("a", nil) {
			t.Error("a chat waits for a node that did not wake")
		}
		c.mu.Lock()
		c.sweepSleepLocked(time.Now().Add(wakeGrace + time.Second))
		c.liveLocked("a").woken = time.Now().Add(-wakeEvery - time.Second)
		c.mu.Unlock()
	}
	if sent() != 8 {
		t.Errorf("%d packets, want 8", sent())
	}
	waitFor(t, func() bool { return reports() > 0 })
	// A person's Wake is answered anew, also while a try for the waiting task is still open.
	c.wakeForWork("", since, nil)
	if err := c.wakeNode("a"); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	if c.nodes["a"].WakeFailed {
		t.Error("a person pressed Wake and the node is still marked as not waking")
	}
	c.sweepSleepLocked(time.Now().Add(wakeGrace + time.Second))
	c.mu.Unlock()
	waitFor(t, func() bool { return reports() >= 2 })
	if n := reports(); n != 2 {
		t.Errorf("%d reports, want 2: one for the waiting task, one for the person", n)
	}
}

// A node that was awake while the task waited, and had no model for it, is not switched on and off all night.
func TestWakeForWorkLeavesANodeThatWasNoUse(t *testing.T) {
	sent := stubWake(t)
	c := asleepController(t)
	c.mu.Lock()
	c.liveLocked("a").hb = &Heartbeat{}
	c.mu.Unlock()
	c.wakeForWork("", time.Now().Add(-time.Hour), nil)
	if sent() != 0 {
		t.Error("woken again")
	}
	c.wakeForWork("", time.Now(), nil)
	if sent() == 0 {
		t.Error("a new task does not wake it")
	}
}

// A packet that cannot be sent is tried again after the same wait as one that was.
func TestWakeForWorkWaitsAfterAFailedSend(t *testing.T) {
	stubWake(t)
	tries := 0
	sendWake = func(string, []byte) error { tries++; return errors.New("no route") }
	c := asleepController(t)
	c.wakeForWork("", time.Now(), nil)
	first := tries
	c.wakeForWork("", time.Now(), nil)
	if first == 0 || tries != first {
		t.Errorf("%d tries, then %d", first, tries)
	}
}

func TestNodeThatAnswersNobodyDoesNotKeepARole(t *testing.T) {
	now := time.Now()
	for name, set := range map[string]func(c *Controller){
		"paused": func(c *Controller) { c.peekLiveLocked("b").hb.Paused = true },
		"game":   func(c *Controller) { c.peekLiveLocked("b").hb.GPUYielding = true },
		"outside its": func(c *Controller) {
			c.nodes["b"].Hours = &WorkHours{From: "00:00", To: "00:01", Days: []int{(int(now.Weekday()) + 3) % 7}}
		},
	} {
		c := sleepController(t)
		c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "always"}, {Role: roleGeneral, Keep: "demand"}}
		c.mu.Lock()
		c.liveLocked("b").hb = &Heartbeat{LoadedModel: "m1", InferenceRdy: true}
		beside := c.onlyAlwaysReadyLocked("a")
		set(c)
		alone := c.onlyAlwaysReadyLocked("a")
		c.mu.Unlock()
		if beside != "" || alone != roleCoding {
			t.Errorf("%s: %q beside a working node, %q beside this one", name, beside, alone)
		}
	}
}
