package main

import (
	"errors"
	"testing"
	"time"
)

// A load that replaced a task's loan in the node's settings, and then did not happen, gives the loan back: the node
// still runs the task's model and goes back to its own when the task has ended.
func TestALoadThatDidNotHappenKeepsTheLoan(t *testing.T) {
	for _, tc := range []struct {
		name  string
		err   error
		early bool // it failed before the node was told
		says  bool // the node reported the failure
		keeps bool
	}{
		{"the node is answering", errAnswering, false, true, true},
		{"the download failed", errors.New("the download failed"), true, false, true},
		{"the node never answered", errors.New("timed out waiting for model.load"), false, false, false},
		{"something newer on the node", errLoadReplaced, false, true, false},
		{"rolled back, with two different reports", errors.New("llama-server exited: first try"), false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newLoanRig(t, map[string]string{"n1": "own"})
			tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
			r.borrow(t, "n1", "task-model", "t1")
			r.fail, r.early = tc.err, tc.early
			r.in = func(id string, ml ModelLoad) {
				r.c.loanPass(time.Now()) // a look while the loan is off writes on the card that the model stays
				if tc.says {
					r.c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: tc.err.Error()})
				}
			}
			if err := r.c.loadForTask(shortCtx(t), "n1", "other", ""); err == nil {
				t.Fatal("the load worked")
			}
			r.fail, r.in = nil, nil
			if !tc.keeps {
				if r.loan("n1") != nil || r.prefs("n1") != "other 2048" {
					t.Fatalf("loan %+v, settings %q", r.loan("n1"), r.prefs("n1"))
				}
				return
			}
			if ln := r.loan("n1"); ln == nil || ln.Task != "t1" || swapStates(tk) != "loaded" || tk.SwapsOver {
				t.Fatalf("loan %+v, card %q over %v", r.loan("n1"), swapStates(tk), tk.SwapsOver)
			}
			setStatus(tk, "done")
			r.pass(t, time.Now())
			if r.loan("n1") != nil || r.prefs("n1") != "own 8192" || swapStates(tk) != "restored" {
				t.Errorf("after the task: loan %+v, settings %q, card %q, loads %v", r.loan("n1"), r.prefs("n1"), swapStates(tk), r.ran())
			}
		})
	}
}

// The same for the Load button, against a node that answers over its connection.
func TestARefusedLoadButtonKeepsTheLoan(t *testing.T) {
	c, g := loadFixture(t)
	c.nodes["a"].Pool = nil
	loan := &TaskLoan{Task: "t1", Model: "task-model", At: time.Now()}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: loan}
	g.fails("model.load", "model.load", "m", errAnswering.Error())
	if w := loadReq(c, "a", `{"name":"m","ctx":2048}`); w.Code != 200 {
		t.Fatal(w.Body)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	a := savedNode(c, "a")
	if a.LoadPrefs == nil || a.LoadPrefs.Name != "task-model" || a.LoadPrefs.Loan == nil || a.LoadPrefs.Loan.Task != "t1" || a.LoadDue != "" {
		t.Errorf("saved: %+v, due %q", a.LoadPrefs, a.LoadDue)
	}
}

// A report names only the model: after a load of the same model, a failure may be the older load's.
func TestAReportAboutTheSameModelBringsNoLoanBack(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "running")
	r.borrow(t, "n1", "task-model", "t1")
	r.fail = errAnswering
	r.in = func(id string, ml ModelLoad) {
		r.c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: errAnswering.Error()})
	}
	if err := r.c.loadForTask(shortCtx(t), "n1", "task-model", ""); err == nil {
		t.Fatal("the load worked")
	}
	if r.loan("n1") != nil {
		t.Errorf("loan %+v", r.loan("n1"))
	}
}

// A person pauses the download, or loads something else over a chat's load that is still getting its model: the node
// was never told of either, so the loan stays with it.
func TestAPausedOrTakenOverLoadKeepsTheLoan(t *testing.T) {
	for _, takeOver := range []bool{false, true} {
		c, g := loadFixture(t)
		c.nodes["a"].Pool = nil
		loan := &TaskLoan{Task: "t1", Model: "task-model", At: time.Now()}
		had := &ModelLoad{Name: "task-model", Loan: loan}
		c.nodes["a"].LoadPrefs = had
		if takeOver {
			// A chat's load has saved over the loan and is still busy with its download.
			chat := newPipeline(func() {})
			chat.gives, chat.before = true, had
			c.nodes["a"].LoadPrefs = &ModelLoad{Name: "chat-model"}
			c.pipelines["a"] = chat
		}
		g.answer["model.load"] = nil
		g.answer["model.push"], g.answer["model.fetch"] = nil, nil // the download never ends
		c.nodes["a"].Hello.Models = nil
		if w := loadReq(c, "a", `{"name":"m","ctx":2048}`); w.Code != 200 {
			t.Fatal(w.Body)
		}
		waitFor(t, func() bool { return len(g.told()) > 0 && g.told()[len(g.told())-1] != "model.load m" })
		c.mu.Lock()
		p := c.pipelines["a"]
		c.mu.Unlock()
		p.cancel() // as Pause does
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
		if a := savedNode(c, "a"); a.LoadPrefs == nil || a.LoadPrefs.Loan == nil || a.LoadPrefs.Loan.Task != "t1" {
			t.Errorf("taken over %v: saved %+v", takeOver, a.LoadPrefs)
		}
	}
}
