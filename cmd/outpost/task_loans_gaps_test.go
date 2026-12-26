package main

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for models on loan to a task: that every step is on disk at once, so that a restart finds it, and the edges of
// the times that a put-back waits.

// onDisk is a node's load settings as a restarted controller would read them.
func (r *loanRig) onDisk(t *testing.T, id string) *ModelLoad {
	t.Helper()
	b, err := os.ReadFile(r.c.nodesPath())
	if err != nil {
		t.Fatal(err)
	}
	var list []*NodeRec
	if err := json.Unmarshal(b, &list); err != nil {
		t.Fatal(err)
	}
	for _, n := range list {
		if n.ID == id {
			return n.LoadPrefs
		}
	}
	t.Fatalf("%s is not in the node list on disk", id)
	return nil
}

// savedSwaps is a task's card as it is on disk: "state previous-model" for each change.
func savedSwaps(t *testing.T, tk *Task) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(tk.dir, "task.json"))
	if err != nil {
		t.Fatal(err)
	}
	var on Task
	if err := json.Unmarshal(b, &on); err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, s := range on.ModelSwaps {
		out = append(out, strings.TrimSpace(s.State+" "+s.Prev))
	}
	return strings.Join(out, ", ")
}

func TestEveryStepOfALoanIsOnDisk(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"}, ModelSwap{Node: "n9", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	if p := r.onDisk(t, "n1"); p == nil || p.Loan == nil || !p.Loan.Sent || p.Loan.Task != "t1" {
		t.Fatalf("after the load: %+v", p)
	}
	// A second task keeps the model as it is and joins.
	other := r.task(t, "t2", "running")
	was := r.loan("n1").At
	r.c.mu.Lock()
	r.c.joinLoansLocked("t2", []ModelSwap{{Node: "nowhere"}, {Node: "n1"}})
	r.c.mu.Unlock()
	if p := r.onDisk(t, "n1"); p == nil || p.Loan == nil || !p.Loan.names("t2") || !p.Loan.names("t1") || !p.Loan.At.After(was) {
		t.Fatalf("after a second task joined: %+v", p)
	}
	if p := r.onDisk(t, "n1"); p.Name != "task-model" || p.Ctx != 2048 {
		t.Errorf("joining changed the load settings: %+v", p)
	}
	setStatus(tk, "done")
	setStatus(other, "done")
	r.c.settleSwaps(tk) // the change on n9 has no loan
	if got := savedSwaps(t, tk); got != "loaded, kept" {
		t.Errorf("the card on disk after the run: %q", got)
	}
	r.pass(t, time.Now())
	if p := r.onDisk(t, "n1"); p == nil || p.Loan != nil || p.Name != "own" || p.Ctx != 8192 {
		t.Errorf("after the put-back: %+v", p)
	}
	if got := savedSwaps(t, tk); got != "restored own, kept" {
		t.Errorf("the card on disk after the put-back: %q", got)
	}
	ev := r.c.placeEventsFor(&User{ID: adminID, Role: roleAdmin})
	if len(ev) == 0 || !strings.Contains(ev[len(ev)-1].Why, "demo t1") || ev[len(ev)-1].Model != "own" || ev[len(ev)-1].Node != "n1" {
		t.Errorf("what the Nodes page says about it: %+v", ev)
	}
	if n := strings.Count(taskLogText(tk), "Put own back on n1"); n != 1 {
		t.Errorf("the log of the task says it %d times: %s", n, taskLogText(tk))
	}
	if strings.Contains(taskLogText(other), "Put own back") {
		t.Error("so does the log of the task that only joined")
	}
}

func taskLogText(tk *Task) string {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	b, _ := json.Marshal(tk.Events)
	return string(b)
}

// The ways a loan ends without a load are on disk as well.
func TestALoanThatEndsWithoutALoadIsOnDisk(t *testing.T) {
	for name, c := range map[string]struct {
		do   func(r *loanRig, tk *Task)
		want string
		card string
	}{
		"asked for by name": {func(r *loanRig, tk *Task) { r.c.endLoan("n1") }, "task-model", "kept"},
		"to be kept":        {func(r *loanRig, tk *Task) { tk.KeepModels = true; r.c.loanPass(time.Now()) }, "task-model", "kept"},
		"never got there": {func(r *loanRig, tk *Task) {
			r.c.nodes["n1"].LoadPrefs.Loan.Sent = false
			r.online("n1", "own")
			r.c.loanPass(time.Now())
		}, "own", "restored own"},
	} {
		r := newLoanRig(t, map[string]string{"n1": "own"})
		tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
		r.borrow(t, "n1", "task-model", "t1")
		c.do(r, tk)
		if p := r.onDisk(t, "n1"); p == nil || p.Loan != nil || p.Name != c.want {
			t.Errorf("%s: %+v", name, p)
		}
		if got := savedSwaps(t, tk); got != c.card || !tk.SwapsOver {
			t.Errorf("%s: the card on disk %q, want %q; over %v", name, got, c.card, tk.SwapsOver)
		}
		if len(r.ran()) != 1 {
			t.Errorf("%s: loads %v", name, r.ran())
		}
	}
}

// A loan whose task ended while the controller was off waits out the quiet time from the start on, and that is saved;
// one whose task goes on is not touched.
func TestLoansFoundAtTheStart(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "task-model", "n2": "task-model", "n3": "task-model", "n4": "own"})
	r.task(t, "ended", "done")
	r.task(t, "waits", "interrupted")
	old, earlier := time.Now().Add(-time.Hour), time.Now().Add(-30*time.Minute).Truncate(time.Second)
	for id, ln := range map[string]*TaskLoan{"n1": {Task: "ended", At: old}, "n2": {Task: "waits", At: old}, "n3": {Task: "ended", At: old, Due: earlier}} {
		ln.Model = "task-model"
		r.c.nodes[id].LoadPrefs = &ModelLoad{Name: "task-model", Loan: ln}
	}
	r.c.loansAtStart()
	if got := r.onDisk(t, "n1").Loan.Due; !got.Before(r.c.loanStart) || r.c.loanStart.Sub(got) > time.Minute {
		t.Errorf("a task that had ended: due %v, started %v", got, r.c.loanStart)
	}
	if got := r.loan("n2").Due; !got.IsZero() {
		t.Errorf("a task that goes on is due %v", got)
	}
	if got := r.loan("n3").Due; !got.Equal(earlier) {
		t.Errorf("one that was due already is due %v, not %v", got, earlier)
	}
	// Once the task goes on, a time noted earlier is taken off; when it ends again, the clock starts then.
	r.c.nodes["n2"].LoadPrefs.Loan.Due = earlier
	now := time.Now()
	r.c.loanPass(now)
	if ln := r.onDisk(t, "n2").Loan; ln == nil || !ln.Due.IsZero() {
		t.Errorf("the task goes on, and on disk its model is owed: %+v", ln)
	}
	setStatus(r.c.getTask("waits"), "done")
	r.c.mu.Lock()
	r.c.liveLocked("n2").reserved = 1
	r.c.mu.Unlock()
	r.c.loanPass(now)
	if ln := r.onDisk(t, "n2").Loan; ln == nil || !ln.Due.Equal(now) {
		t.Errorf("the task ended, and on disk: %+v", ln)
	}
}

// The times are kept to the point.
func TestHowLongAPutBackWaits(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name string
		do   func(c *Controller, ln *TaskLoan)
		want loanVerdict
	}{
		{"used just the quiet time ago", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").lastCall = now.Add(-loanQuiet) }, loanGo},
		{"used a moment less ago", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").lastCall = now.Add(-loanQuiet + 1) }, loanWait},
		{"used in the moment the task ended", func(c *Controller, ln *TaskLoan) { ln.Due = now.Add(-time.Minute); c.liveLocked("n").lastCall = ln.Due }, loanWait},
		{"started just the quiet time ago", func(c *Controller, ln *TaskLoan) { c.loanStart = now.Add(-loanQuiet) }, loanGo},
		{"started a moment less ago", func(c *Controller, ln *TaskLoan) { c.loanStart = now.Add(-loanQuiet + 1) }, loanWait},
		{"owed for just a week", func(c *Controller, ln *TaskLoan) { ln.Due = now.Add(-loanExpiry) }, loanGo},
		{"owed for longer", func(c *Controller, ln *TaskLoan) { ln.Due = now.Add(-loanExpiry - 1) }, loanEnd},
		{"tried just the retry time ago", func(c *Controller, ln *TaskLoan) { ln.Tries, ln.Tried = 1, now.Add(-loanRetry) }, loanGo},
		{"tried a moment less ago", func(c *Controller, ln *TaskLoan) { ln.Tries, ln.Tried = 1, now.Add(-loanRetry+1) }, loanWait},
		{"connected just long enough ago", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").conn.since = now.Add(-modelBackWait) }, loanGo},
		{"connected a moment less ago", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").conn.since = now.Add(-modelBackWait + 1) }, loanWait},
		{"a model being placed there", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").placing = &placing{} }, loanWait},
		{"a model of its own that is not ready", func(c *Controller, ln *TaskLoan) { c.models["own"].Status = "failed" }, loanWait},
	} {
		c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, models: map[string]*ModelRec{"own": {Name: "own", Status: "ready"}}, pipelines: map[string]*pipeline{}}
		c.liveLocked("n").conn = &nodeConn{since: now.Add(-30 * 24 * time.Hour)}
		c.liveLocked("n").hb = &Heartbeat{LoadedModel: "task-model", recv: now}
		ln := &TaskLoan{Task: "t", Model: "task-model", Prev: &ModelLoad{Name: "own"}, Due: now.Add(-time.Hour)}
		c.nodes["n"] = &NodeRec{ID: "n", Name: "n", LoadPrefs: &ModelLoad{Name: "task-model", Loan: ln}}
		tc.do(c, ln)
		c.mu.Lock()
		got, why, _ := c.loanVerdictLocked("n", ln, true, false, now)
		c.mu.Unlock()
		if got != tc.want {
			t.Errorf("%s: verdict %d %q, want %d", tc.name, got, why, tc.want)
		}
	}
}

// Who a put-back holds up: the task it is for, and with any also every other one.
func TestWhoWaitsForAPutBack(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own", "n3": "own"})
	c := r.c
	check := func(when, task string, any, busy, back bool) {
		t.Helper()
		if b, k := c.loansBusy(task, any); b != busy || k != back {
			t.Errorf("%s, %s (any %v): busy %v, back %v; want %v, %v", when, task, any, b, k, busy, back)
		}
	}
	check("nothing on loan", "t1", true, false, false)
	c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "own", Loan: &TaskLoan{Task: "t1", Model: "task-model", Back: true}}
	c.nodes["n2"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t2", Model: "task-model"}}
	check("between two tries", "t1", true, false, true)
	check("between two tries", "t2", true, false, false)
	c.lives["n1"].loanBack = []string{"t1", "t0"}
	check("during one", "t1", false, true, true)
	check("during one", "t0", false, true, false)
	check("during one", "t2", false, false, false)
	check("during one", "t2", true, true, false)
}

// The card of a new round lists the nodes that still run something for the task, in order, once each.
func TestWhichNodesStillRunSomethingForATask(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "", "n2": "", "n3": "", "n4": "", "n5": "", "n6": ""})
	on := func(id string, ln *TaskLoan) { r.c.nodes[id].LoadPrefs = &ModelLoad{Name: ln.Model, Loan: ln} }
	on("n5", &TaskLoan{Task: "t1", Model: "bigger", Was: []LoanWas{{"t1", "task-model"}}})
	on("n4", &TaskLoan{Task: "t2", Model: "other", Was: []LoanWas{{"t1", "task-model"}}, Prev: &ModelLoad{Name: "own"}})
	on("n3", &TaskLoan{Task: "t1", Model: "task-model", Back: true})
	on("n2", &TaskLoan{Task: "t1", Model: "task-model"})
	on("n1", &TaskLoan{Task: "t2", Model: "other"})
	r.c.nodes["n6"].LoadPrefs = &ModelLoad{Name: "own"}
	list := func(in []ModelSwap) (out []string) {
		for _, s := range r.c.loanSwapsOf("t1", in) {
			out = append(out, strings.TrimSpace(s.Node+" "+s.Model+" "+s.State+" "+s.Prev))
		}
		return out
	}
	if got := list(nil); !slices.Equal(got, []string{"n2 task-model loaded", "n4 task-model loaded own", "n5 bigger loaded"}) {
		t.Errorf("all of them: %q", got)
	}
	if got := list([]ModelSwap{{Node: "n4"}}); !slices.Equal(got, []string{"n2 task-model loaded", "n5 bigger loaded"}) {
		t.Errorf("without the one that the card has: %q", got)
	}
}

// A load that failed for good leaves a word in the log with the reason, and none when the node was only busy.
func TestAPutBackThatFailsSaysWhy(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	r.mu.Lock()
	r.fail = errors.New("not enough memory for it")
	r.mu.Unlock()
	r.pass(t, time.Now())
	if s := taskLogText(tk); !strings.Contains(s, "Could not put own back on n1") || !strings.Contains(s, "not enough memory") {
		t.Errorf("the log: %s", s)
	}
	if p := r.onDisk(t, "n1"); p == nil || p.Loan == nil || p.Loan.Tries != 1 || !p.Loan.Back {
		t.Errorf("on disk: %+v", p)
	}
}
