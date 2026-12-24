package main

import (
	"fmt"
	"testing"
	"time"
)

// A node that disconnected keeps its last-seen time through a controller restart.
func TestLastSeenSurvivesRestart(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir, nodes: map[string]*NodeRec{"n1": {ID: "n1"}, "n2": {ID: "n2"}},
		lastSeen: map[string]time.Time{}, conns: map[string]*nodeConn{}}
	seen := time.Now().Add(-time.Hour).Truncate(time.Second)

	c.mu.Lock()
	c.lastSeen["n1"] = seen
	c.saveLastSeenLocked("n1", 0) // what a disconnect does
	c.mu.Unlock()

	c2 := &Controller{dataDir: dir, nodes: map[string]*NodeRec{}, lastSeen: map[string]time.Time{}}
	if err := c2.loadNodes(); err != nil {
		t.Fatal(err)
	}
	c2.mu.Lock()
	defer c2.mu.Unlock()
	if got, ok := c2.lastSeenOfLocked("n1"); !ok || !got.Equal(seen) {
		t.Fatalf("n1 last seen = %v, %v; want %v", got, ok, seen)
	}
	if _, ok := c2.lastSeenOfLocked("n2"); ok {
		t.Fatal("n2 never connected but has a last-seen time")
	}
	if len(c2.lastSeen) != 0 {
		t.Fatal("the in-memory map must stay empty so no offline alerts fire at start-up")
	}
	// A fresh connection in this run wins over the saved time.
	now := time.Now()
	c2.lastSeen["n1"] = now
	if got, _ := c2.lastSeenOfLocked("n1"); !got.Equal(now) {
		t.Fatal("this run's time should win")
	}
}

// The saved last-seen times of a cluster are brought up to date together: each at its own moment would write the whole
// node list again for every node in turn, day and night.
func TestLastSeenTimesAreSavedTogether(t *testing.T) {
	now := time.Now()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, lastSeen: map[string]time.Time{}, conns: map[string]*nodeConn{}, jobs: map[string]*JobRec{}}
	for i := range 10 {
		id, at := fmt.Sprint("n", i), now.Add(-time.Duration(i)*30*time.Second)
		c.nodes[id], c.conns[id] = &NodeRec{ID: id, LastSeenAt: &at}, &nodeConn{}
	}
	saves, last := 0, *c.nodes["n0"].LastSeenAt
	for s := 0; s < 3600; s += 5 {
		at := now.Add(time.Duration(s) * time.Second)
		for id := range c.conns {
			c.lastSeen[id] = at
		}
		c.sweepOnce(at)
		first := *c.nodes["n0"].LastSeenAt
		if !first.Equal(last) {
			saves, last = saves+1, first
		}
		for id, n := range c.nodes {
			if saves > 0 && !n.LastSeenAt.Equal(first) {
				t.Fatalf("%s was saved at another time than n0: %v and %v", id, n.LastSeenAt, first)
			}
			if age := at.Sub(*n.LastSeenAt); age > lastSeenSaveEvery {
				t.Fatalf("the saved time of %s is %v old", id, age)
			}
		}
	}
	if saves < 11 || saves > 13 {
		t.Errorf("the node list was saved %d times in an hour, want one every 5 minutes", saves)
	}
}
