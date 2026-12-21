package main

import (
	"context"
	"testing"
	"time"
)

// A waiter that took the channel before fire wakes; one that takes it after waits for the next fire.
func TestWakeupFire(t *testing.T) {
	var w wakeup
	ch := w.wait()
	w.fire()
	select {
	case <-ch:
	default:
		t.Fatal("fire did not wake the waiter")
	}
	ch2 := w.wait()
	select {
	case <-ch2:
		t.Fatal("a channel taken after fire is already closed")
	default:
	}
	w.fire()
	w.fire() // no waiter: must not panic on a closed channel
}

// A node's report ends the controller's wait at once, not at its next one-second look.
func TestNodeOpWaitWakesOnReport(t *testing.T) {
	c := loadTestController(t)
	c.nodeOps = map[string]*nodeOpView{}
	c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "loading"})
	go func() {
		time.Sleep(50 * time.Millisecond)
		c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "ready"})
	}()
	start := time.Now()
	if err := c.waitNodeOp(context.Background(), "a", "model.load", "m", time.Minute); err != nil {
		t.Fatal(err)
	}
	if d := time.Since(start); d > 600*time.Millisecond {
		t.Fatalf("the wait took %s after a report at 50 ms; it should end within a few ms of it", d)
	}
}

// A chat waiting for a busy node takes it as soon as the slot is released.
func TestAcquireWakesOnRelease(t *testing.T) {
	c := chatController(t)
	c.conns["n"] = &nodeConn{}
	id, err := c.acquireNodeWhere(context.Background(), "auto", nil, nil, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		time.Sleep(50 * time.Millisecond)
		c.releaseNode(id)
	}()
	for range 5 { // a few rounds, so a lucky tick cannot pass the test
		start := time.Now()
		id2, err := c.acquireNodeWhere(context.Background(), "auto", nil, nil, 5*time.Second)
		if err != nil {
			t.Fatal(err)
		}
		if d := time.Since(start); d > 400*time.Millisecond {
			t.Fatalf("took the freed node after %s; it should be within a few ms of the release", d)
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			c.releaseNode(id2)
		}()
	}
}
