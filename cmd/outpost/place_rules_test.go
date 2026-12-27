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
	c.pipelines["a"] = &pipeline{gives: true} // as loadWithPrefs sets it
	c.mu.Unlock()
	if c.tryReserve("a") {
		t.Fatal("a call got a slot on a node whose model is being replaced")
	}
	c.mu.Lock()
	c.pipelines["a"] = &pipeline{byHand: true} // a person's Load: while it downloads, the old model answers on
	c.mu.Unlock()
	if !c.tryReserve("a") {
		t.Fatal("a person's Load keeps calls off the model that still runs")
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
			planned := context.WithValue(context.Background(), sinceHandKey{}, planNote{hand: c.handSeq("a"), auto: true})
			go func() {
				done <- c.loadWithPrefs(planned, "a", ModelLoad{Name: "other", Loan: &TaskLoan{Task: loanRequest}}, 5*time.Second)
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

// A person's Load ends a load that a request started and that is already running. The request hears that the node was
// changed by hand, and nothing is noted against the model: the next request may load it elsewhere at once.
func TestALoadEndedByAPersonIsNoFailure(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own"})
	c := r.c
	in := make(chan struct{})
	r.mu.Lock()
	r.fail = context.Canceled // what a cancelled pipeline says
	r.in = func(id string, ml ModelLoad) {
		close(in)
		c.mu.Lock()
		c.handLocked(id) // the person's Load, which cancels this one (handleLoadModel)
		c.mu.Unlock()
	}
	r.mu.Unlock()
	err := c.loadWithPrefs(context.Background(), "a", ModelLoad{Name: "other", Loan: &TaskLoan{Task: loanRequest}}, time.Second)
	<-in
	if !errors.Is(err, errChangedByHand) || !noTurn(err) {
		t.Fatalf("the load said %v", err)
	}
	c.noteLoadFailed("a", "other", err)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.failedThereLocked("a", "other").IsZero() || len(c.peekLiveLocked("a").turnedDown) != 0 {
		t.Fatal("a load that a person ended counts against the model on that node")
	}
}

// Two requests borrow a node one after the other: the second one's model gets the long quiet time of a request too,
// and a request for the node's own model ends the borrowing with the node as it was.
func TestRequestsBorrowInTurn(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own"})
	c := r.c
	borrow := func(name string) {
		t.Helper()
		if err := c.loadWithPrefs(shortCtx(t), "a", ModelLoad{Name: name, Loan: &TaskLoan{Task: loanRequest}}, time.Second); err != nil {
			t.Fatal(err)
		}
	}
	borrow("other")
	borrow("bigger")
	ln := r.loan("a")
	if ln == nil || ln.prevName() != "own" || ln.quiet() != borrowQuiet {
		t.Fatalf("the second request's loan: %+v", ln)
	}
	ln.Was = append(ln.Was, LoanWas{Task: "t1", Model: "task-model"})
	if ln.quiet() != loanQuiet {
		t.Fatal("a loan that took over a task's keeps the task's quiet time")
	}
	ln.Was = ln.Was[:len(ln.Was)-1]
	borrow("own")
	if p := r.prefs("a"); p != "own 8192" || r.loan("a") != nil {
		t.Fatalf("a request for the node's own model: settings %q, loan %+v", p, r.loan("a"))
	}
}

// A node that is paused while a load nobody pressed waits for it gets no model.
func TestNoPlannedLoadOnANodeThatRests(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own"})
	c := r.c
	c.mu.Lock()
	c.liveLocked("a").hb.Paused = true
	c.mu.Unlock()
	err := c.loadWithPrefs(shortCtx(t), "a", ModelLoad{Name: "other", Loan: &TaskLoan{Task: loanRequest}}, time.Second)
	if !errors.Is(err, errNodeRests) || len(r.ran()) != 0 {
		t.Fatalf("%v, loads %v", err, r.ran())
	}
	if p := r.prefs("a"); p != "own 8192" {
		t.Fatalf("the node's settings changed: %q", p)
	}
}

// A node's report can be some seconds older than the end of a load. Until it reports again, what it names is the model
// from before: no planner changes it, and a loan notes the model it was told to load as what goes back.
func TestAReportOlderThanTheLastLoad(t *testing.T) {
	r := newLoanRig(t, map[string]string{"a": "own"})
	c := r.c
	c.mu.Lock()
	c.nodes["a"].Hello = &Hello{}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "bigger", Ctx: 4096} // a person's Load, which has just ended
	c.liveLocked("a").setupEnd = time.Now().Add(time.Second)       // after the node's last report, which names "own"
	if l := c.nodeLookLocked("a", nil, time.Now()); !l.unsure || l.wait() == "" {
		t.Errorf("a planner would change the node now: %+v", l)
	}
	if ln := c.newLoanLocked("a", "t1", "task-model"); ln.prevName() != "bigger" {
		t.Errorf("the loan would put %q back, the person loaded bigger", ln.prevName())
	}
	c.liveLocked("a").hb = &Heartbeat{InferenceRdy: true, LoadedModel: "bigger", recv: time.Now().Add(2 * time.Second)}
	if l := c.nodeLookLocked("a", nil, time.Now()); l.unsure {
		t.Error("the node has reported since")
	}
	c.mu.Unlock()
}
