package main

import (
	"testing"
	"time"
)

// More that keeps a node awake, and what no longer does.
func TestSleepRefusalsAtTheirEdges(t *testing.T) {
	now := time.Now()
	ended := now
	for name, tc := range map[string]struct {
		change func(c *Controller)
		stays  bool
	}{
		"an update that ended":  {func(c *Controller) { c.liveLocked("a").update = &UpdateStatus{State: "done", Updated: now} }, false},
		"an update that failed": {func(c *Controller) { c.liveLocked("a").update = &UpdateStatus{State: "failed", Updated: now} }, false},
		"an update nobody heard from": {func(c *Controller) {
			c.liveLocked("a").update = &UpdateStatus{State: "sent", Updated: now.Add(-opStaleAfter - time.Minute)}
		}, false},
		"a tuning run that ended":     {func(c *Controller) { c.liveLocked("a").tune = &tuneRun{Ended: &ended} }, false},
		"a pool of its own":           {func(c *Controller) { c.nodes["a"].Pool = []string{"b"} }, true},
		"a node that never connected": {func(c *Controller) { c.nodes["a"].Hello = nil }, true},
		"an update of all nodes":      {func(c *Controller) { c.rollout = &rolloutState{State: "rolling"} }, true},
	} {
		c := sleepController(t)
		c.settings.Roles = []RoleCfg{{Role: roleCoding, Keep: "demand"}, {Role: roleGeneral, Keep: "demand"}}
		tc.change(c)
		if why := c.sleepRefusalLocked(c.nodes["a"], now); (why != "") != tc.stays {
			t.Errorf("%s: %q", name, why)
		}
	}
}

// The last node that runs commands stays awake; one that is paused, away or outside its hours does not stand in for it.
func TestWhoElseRunsCommands(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(c *Controller)
		only   bool
	}{
		"another one runs them": {func(*Controller) {}, false},
		"the other is away":     {func(c *Controller) { c.liveLocked("b").conn = nil }, true},
		"the other is paused":   {func(c *Controller) { c.liveLocked("b").hb = &Heartbeat{Paused: true} }, true},
		"the other just came":   {func(c *Controller) { c.liveLocked("b").hb = nil }, false},
		"the other is deleted":  {func(c *Controller) { delete(c.nodes, "b") }, true},
		"this one does not":     {func(c *Controller) { c.nodes["a"].ExecEnabled = false; c.nodes["b"].ExecEnabled = false }, false},
	} {
		c := sleepController(t)
		c.nodes["a"].ExecEnabled, c.nodes["b"].ExecEnabled = true, true
		tc.change(c)
		if got := c.onlyExecNodeLocked("a"); got != tc.only {
			t.Errorf("%s: %v", name, got)
		}
	}
	if sleepController(t).onlyExecNodeLocked("gone") {
		t.Error("a deleted node")
	}
}

// A wake packet begins the wait for a node once; the wait ends with the node back, or with one report that it did not wake.
func TestWaitForANodeToWake(t *testing.T) {
	c := asleepController(t)
	now := time.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	id := ""
	for k, n := range c.nodes {
		if n.AsleepSince != nil {
			id = k
		}
	}
	n, lv := c.nodes[id], c.liveLocked(id)
	n.WakeFailed = true
	if c.asleepLocked(id) {
		t.Error("a node that did not wake counts as asleep: calls would wait for it")
	}
	c.wakeTryLocked("gone", now, true)
	if c.wakeTryLocked(id, now.Add(-time.Minute), false); !n.WakeFailed || c.asleepLocked(id) {
		t.Error("a packet for waiting work gives a node that did not wake a fresh try, as only a person may")
	}
	if c.wakeTryLocked(id, now, true); lv.wakeTry != now || n.WakeFailed || !c.asleepLocked(id) {
		t.Fatalf("a new try: since %v, failed %v", lv.wakeTry, n.WakeFailed)
	}
	if c.wakeTryLocked(id, now.Add(time.Second), true); lv.wakeTry != now {
		t.Error("another packet began the wait anew")
	}
	if c.sweepSleepLocked(now.Add(wakeGrace)); n.WakeFailed || lv.wakeTry.IsZero() {
		t.Error("given up before its time")
	}
	if c.sweepSleepLocked(now.Add(wakeGrace + time.Second)); !n.WakeFailed || !lv.wakeTry.IsZero() {
		t.Error("it did not wake, and nobody says so")
	}
	c.nt.mu.Lock()
	if !c.nt.offlined[id] {
		t.Error("it would be reported as offline once more")
	}
	c.nt.mu.Unlock()
	events := len(c.nodeEventsStore().events[id])
	if c.sweepSleepLocked(now.Add(2 * wakeGrace)); len(c.nodeEventsStore().events[id]) != events {
		t.Error("reported twice")
	}
	c.wakeTryLocked(id, now, true)
	if c.nodeAwakeLocked(n, now); n.AsleepSince != nil || n.WakeFailed || !lv.wakeTry.IsZero() {
		t.Error("awake again, and still waited for")
	}
	if c.wakeTryLocked(id, now, true); !lv.wakeTry.IsZero() {
		t.Error("a node that is not asleep is waited for")
	}
	lv.wakeTry = now // it came back some other way
	if c.sweepSleepLocked(now.Add(2 * wakeGrace)); n.WakeFailed || !lv.wakeTry.IsZero() {
		t.Error("a node that is awake did not wake")
	}
}
