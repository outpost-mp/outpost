package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

func opTestController() *Controller {
	return &Controller{nodes: map[string]*NodeRec{"n": {ID: "n"}}, conns: map[string]*nodeConn{"n": {}}, nodeOps: map[string]*nodeOpView{}}
}

func record(c *Controller, st OpStatus) {
	c.mu.Lock()
	c.recordNodeOpLocked("n", st)
	c.mu.Unlock()
}

// Another operation's status replaces the node's newest one before the waiter looks: the
// waiter still sees its own operation's result.
func TestWaitSeesResultAfterAnotherOperationOverwritesIt(t *testing.T) {
	c := opTestController()
	record(c, OpStatus{Op: "model.push", Target: "m", State: "downloading"})
	record(c, OpStatus{Op: "model.push", Target: "m", State: "done"})
	record(c, OpStatus{Op: "model.fetch", Target: "img", State: "downloading"}) // overwrites the newest
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	if err := c.waitNodeOp(ctx, "n", "model.push", "m", time.Minute); err != nil {
		t.Fatalf("the finished push was lost: %v", err)
	}
}

// A failure keeps its message too, and a copy's bad-peer list is read from it.
func TestWaitSeesFailureAfterOverwrite(t *testing.T) {
	c := opTestController()
	record(c, OpStatus{Op: "model.push", Target: "m", State: "failed", Error: "hash mismatch", BadPeers: []string{"p1"}})
	record(c, OpStatus{Op: "model.remove", Target: "x", State: "removing"})
	err := c.waitNodeOp(context.Background(), "n", "model.push", "m", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "hash mismatch") {
		t.Fatalf("err = %v", err)
	}
	c.mu.Lock()
	st := c.opResultLocked("n", "model.push", "m")
	c.mu.Unlock()
	if st == nil || len(st.BadPeers) != 1 {
		t.Fatalf("bad peers lost: %+v", st)
	}
}

// A new run of an operation clears its old result, so a waiter does not return at once.
func TestNewRunClearsOldResult(t *testing.T) {
	c := opTestController()
	record(c, OpStatus{Op: "model.push", Target: "m", State: "done"})
	record(c, OpStatus{Op: "model.push", Target: "m", State: "downloading"})
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	if err := c.waitNodeOp(ctx, "n", "model.push", "m", time.Minute); err == nil {
		t.Fatal("an old result ended the wait for a new run")
	}
}
