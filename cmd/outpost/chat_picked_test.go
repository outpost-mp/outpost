package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A chat set to one node that cannot answer says so about that node, also while other nodes have a model.
func TestPickedNodeThatIsAwayIsNamed(t *testing.T) {
	c := chatController(t)
	c.mu.Lock()
	c.liveLocked("n").conn = &nodeConn{since: time.Now().Add(-time.Hour)}
	c.nodes["away"] = &NodeRec{ID: "away", Name: "desk"}
	c.mu.Unlock()
	if len(c.workerNodes()) == 0 {
		t.Fatal("no other node is ready")
	}
	try := func(pref string, conn *nodeConn, hb *Heartbeat, want string) {
		t.Helper()
		c.mu.Lock()
		c.liveLocked("away").conn, c.liveLocked("away").hb = conn, hb
		c.mu.Unlock()
		_, err := c.acquireModelNode(context.Background(), pref, "", 100*time.Millisecond)
		if err == nil || !strings.Contains(err.Error(), want) || strings.Contains(err.Error(), "no node has") {
			t.Errorf("%v, want %q", err, want)
		}
	}
	on := &nodeConn{since: time.Now()}
	try("away", nil, nil, "desk is offline")
	try("away", on, &Heartbeat{Paused: true}, "desk is paused")
	try("away", on, &Heartbeat{Paused: true, PausedBy: "battery"}, "desk is a laptop on battery")
	try("away", on, &Heartbeat{}, "desk has no model ready")
	try("gone", on, &Heartbeat{}, "was removed")
}
