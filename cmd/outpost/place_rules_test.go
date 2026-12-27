package main

import (
	"context"
	"errors"
	"testing"
	"time"
)

// A call looks for ready nodes first and takes its slot afterwards. A load that claimed the node in between used to
// stop the model under the call (found by TestPlaceOrders, once in 200 orders: the two must meet within microseconds).
func TestNoSlotWhileAModelIsSetUp(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own"})
	c := r.c
	c.mu.Lock()
	c.pipelines["a"] = newPipeline(func() {})
	c.mu.Unlock()
	if c.tryReserve("a") {
		t.Fatal("a call got a slot on a node whose model is being replaced")
	}
	c.mu.Lock()
	c.pipelines["a"] = &pipeline{release: true} // a copy to the node, which leaves its model alone
	c.mu.Unlock()
	if !c.tryReserve("a") {
		t.Fatal("a copy of a file to the node keeps calls off its model")
	}
	c.releaseNode("a")
	c.mu.Lock()
	delete(c.pipelines, "a")
	c.mu.Unlock()
	if !c.tryReserve("a") {
		t.Fatal("no slot on a free node")
	}
}

// A load that was planned for a node waits there for running calls to end. What a person loads or unloads on the node
// meanwhile stays: the planned load gives up instead of replacing it a moment later.
func TestAPlannedLoadGivesWayToAPerson(t *testing.T) {
	for _, what := range []string{"load", "unload"} {
		t.Run(what, func(t *testing.T) {
			r := newLoanRig(t, map[string]string{"a": "own"})
			c := r.c
			if !c.tryReserve("a") { // a call runs there
				t.Fatal("no slot")
			}
			done := make(chan error, 1)
			go func() {
				done <- c.loadWithPrefs(context.Background(), "a", ModelLoad{Name: "other", Loan: &TaskLoan{Task: loanRequest}}, 5*time.Second)
			}()
			time.Sleep(50 * time.Millisecond) // it waits for the call
			c.mu.Lock()
			c.handLocked("a") // as handleLoadModel and handleUnloadModel do
			if what == "load" {
				c.nodes["a"].LoadPrefs = &ModelLoad{Name: "bigger"}
			} else {
				c.nodes["a"].LoadPrefs = nil
			}
			c.mu.Unlock()
			c.releaseNode("a")
			select {
			case err := <-done:
				if !errors.Is(err, errChangedByHand) {
					t.Fatalf("the planned load said %v, it should give up", err)
				}
			case <-time.After(5 * time.Second):
				t.Fatal("the planned load never ended")
			}
			if got := r.ran(); len(got) != 0 {
				t.Fatalf("the planned load went ahead after a person's %s: %v", what, got)
			}
			if p := r.prefs("a"); what == "load" && p != "bigger 0" || what == "unload" && p != "" {
				t.Fatalf("the node's load settings are %q after a person's %s", p, what)
			}
		})
	}
}

// A model that a request loads over the one a node runs is on loan: the node gets its own model back when the
// borrowed one was left alone for borrowQuiet. A node that ran nothing keeps what a request loaded.
func TestARequestBorrowsANode(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own", "b": ""})
	c := r.c
	for _, id := range []string{"a", "b"} {
		if err := c.loadWithPrefs(shortCtx(t), id, ModelLoad{Name: "other", Loan: &TaskLoan{Task: loanRequest}}, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	if ln := r.loan("a"); ln == nil || ln.Task != loanRequest || ln.prevName() != "own" {
		t.Fatalf("the node that ran a model is not on loan: %+v", ln)
	}
	if ln := r.loan("b"); ln != nil {
		t.Fatalf("a node that ran nothing has nothing to get back, and is on loan: %+v", ln)
	}
	c.chatSw.touch("a", "other") // as runChatLoad does when the load has ended
	r.pass(t, time.Now().Add(borrowQuiet-time.Minute))
	if p := r.prefs("a"); p != "other 2048" {
		t.Fatalf("the borrowed model was taken away before it was left alone for long enough: %q", p)
	}
	r.pass(t, time.Now().Add(borrowQuiet+11*time.Minute))
	if p := r.prefs("a"); p != "own 8192" || r.loan("a") != nil {
		t.Fatalf("the node did not get its own model back: %q, loan %+v", p, r.loan("a"))
	}
	if p := r.prefs("b"); p != "other 2048" {
		t.Fatalf("the node that ran nothing lost the model a request loaded: %q", p)
	}
}
