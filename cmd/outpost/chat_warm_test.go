package main

import (
	"testing"
	"time"
)

func TestWarmTarget(t *testing.T) {
	c := chatController(t)
	// Two nodes: "a" answers now, "b" unloaded its model for idleness.
	c.nodes["a"] = &NodeRec{ID: "a", Name: "a"}
	c.nodes["b"] = &NodeRec{ID: "b", Name: "b"}
	c.liveLocked("a").conn, c.liveLocked("b").conn = &nodeConn{}, &nodeConn{}
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m1", InferenceRdy: true}
	c.liveLocked("b").hb = &Heartbeat{LoadedModel: "m2", InferenceRdy: true, IdleUnloaded: true}
	c.peekLiveLocked("n").conn = nil
	c.peekLiveLocked("n").hb = nil

	if got := c.warmTarget("auto", ""); got != "" {
		t.Errorf("another node answers right now: warmed %q", got)
	}
	if got := c.warmTarget("b", ""); got != "b" {
		t.Errorf("pinned to the idle node: got %q", got)
	}
	if got := c.warmTarget("a", ""); got != "" {
		t.Errorf("pinned node is loaded: got %q", got)
	}
	if got := c.warmTarget(chatModelPref+"m2", ""); got != "b" {
		t.Errorf("model m2 only on the idle node: got %q", got)
	}
	if got := c.warmTarget(chatModelPref+"m1", ""); got != "" {
		t.Errorf("model m1 is loaded on a: got %q", got)
	}
	if got := c.warmTarget(chatPlanner, ""); got != "" {
		t.Errorf("planner chats are not warmed: got %q", got)
	}
	// Nothing loaded anywhere: wake the idle one.
	c.peekLiveLocked("a").hb.IdleUnloaded = true
	if got := c.warmTarget("auto", ""); got != "a" {
		t.Errorf("all idle: want the first, got %q", got)
	}
	// The chat's own node comes first.
	if got := c.warmTarget("auto", "b"); got != "b" {
		t.Errorf("chat's last node: got %q", got)
	}
	// A paused node is left alone, whether the chat is pinned to it or it answered last.
	c.peekLiveLocked("b").hb.Paused = true
	if got := c.warmTarget("b", ""); got != "" {
		t.Errorf("pinned to a paused node: got %q", got)
	}
	if got := c.warmTarget("auto", "b"); got == "b" {
		t.Error("the paused node answered last and was warmed")
	}
	c.peekLiveLocked("b").hb.Paused = false
	// A node that was just asked is left alone for a while.
	c.liveLocked("b").warmed = time.Now()
	if got := c.warmTarget("b", ""); got != "" {
		t.Errorf("cooldown: got %q", got)
	}
	// A node that yields its GPU to a game is not woken.
	c.peekLiveLocked("a").hb.GPUYielding = true
	if got := c.warmTarget("a", ""); got != "" {
		t.Errorf("yielding: got %q", got)
	}
}
