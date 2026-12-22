package main

import (
	"testing"
	"time"
)

// NC-4: a node removed in the web UI is not reported "offline for 5 minutes" afterwards, and
// does not fire the node_offline event.
func TestRemovedNodeIsNotReportedOffline(t *testing.T) {
	c := loadTestController(t)
	c.mu.Lock()
	delete(c.conns, "b") // no live connection: handleNodeDelete would close it later
	c.lastSeen = map[string]time.Time{"b": time.Now()}
	c.mu.Unlock()
	deleteNode(t, c, "b")
	c.mu.Lock()
	if _, ok := c.lastSeen["b"]; ok {
		t.Error("the removed node is still in the last-seen list")
	}
	// A message that was already on its way from the removed node puts the time back.
	c.lastSeen["b"] = time.Now()
	c.sweepOfflineNodes(time.Now().Add(nodeOfflineAfter + time.Minute))
	_, kept := c.lastSeen["b"]
	c.mu.Unlock()
	if kept {
		t.Error("the sweep kept a node that has no record")
	}
	time.Sleep(150 * time.Millisecond) // a notification is delivered from a goroutine
	c.nt.mu.Lock()
	recent, offlined := len(c.nt.recent), c.nt.offlined["b"]
	c.nt.mu.Unlock()
	if recent != 0 || offlined {
		t.Errorf("a removed node was reported offline (%d notifications)", recent)
	}
	c.trig.init()
	select {
	case ev := <-c.trig.ch:
		t.Errorf("a removed node fired the event %s", ev.Kind)
	default:
	}
}
