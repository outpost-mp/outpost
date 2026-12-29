package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// loanRig is a controller with nodes that have been connected for a while and have reported, a library, and a
// stand-in for the load itself that makes the node report the new model.
type loanRig struct {
	c     *Controller
	mu    sync.Mutex
	loads []string // "node model ctx" of every load that ran
	fail  error    // what the next loads return
	early bool     // with fail: the load fails before anything is sent to the node (a download, a copy)
	in    func(id string, ml ModelLoad)
}

func newLoanRig(t *testing.T, nodes map[string]string) *loanRig {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}, models: map[string]*ModelRec{},
		pipelines: map[string]*pipeline{}, tasks: map[string]*Task{}}
	retireTasksAtCleanup(t, c)
	r := &loanRig{c: c}
	for _, m := range []string{"own", "task-model", "other", "bigger"} {
		c.models[m] = &ModelRec{Name: m, Status: "ready", Ctx: 2048}
	}
	for id, model := range nodes {
		c.nodes[id] = &NodeRec{ID: id, Name: id}
		if model != "" {
			c.nodes[id].LoadPrefs = &ModelLoad{Name: model, Ctx: 8192}
		}
		r.online(id, model)
	}
	c.pipelineStub = func(ctx context.Context, id string, ml ModelLoad) error {
		r.mu.Lock()
		err, in, early := r.fail, r.in, r.early
		r.loads = append(r.loads, id+" "+ml.Name+" "+itoa(ml.Ctx))
		r.mu.Unlock()
		if err == nil || !early {
			c.loanSent(id) // as loadPipeline does right before it sends model.load
		}
		if in != nil {
			in(id, ml)
		}
		if err != nil {
			return err
		}
		c.mu.Lock()
		c.liveLocked(id).hb = &Heartbeat{InferenceRdy: true, LoadedModel: ml.Name, recv: time.Now()}
		c.mu.Unlock()
		return nil
	}
	return r
}

// online connects a node an hour ago and has it report model now.
func (r *loanRig) online(id, model string) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	r.c.liveLocked(id).conn = &nodeConn{since: time.Now().Add(-time.Hour)}
	r.c.liveLocked(id).hb = &Heartbeat{InferenceRdy: model != "", LoadedModel: model, recv: time.Now()}
}

func (r *loanRig) ran() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.loads...)
}

// task adds a task in the given state whose card lists swaps.
func (r *loanRig) task(t *testing.T, id, status string, swaps ...ModelSwap) *Task {
	tk := &Task{ID: id, Title: "demo " + id, Status: status, AutoModels: true, dir: t.TempDir(), ModelSwaps: swaps}
	r.c.mu.Lock()
	r.c.tasks[id] = tk
	r.c.mu.Unlock()
	return tk
}

// borrow loads model on a node for a task, as prepareTaskModels does.
func (r *loanRig) borrow(t *testing.T, node, model, task string) {
	t.Helper()
	if err := r.c.loadForTask(shortCtx(t), node, model, task); err != nil {
		t.Fatalf("the task's load: %v", err)
	}
}

func (r *loanRig) loan(id string) *TaskLoan {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if p := r.c.nodes[id].LoadPrefs; p != nil && p.Loan != nil {
		ln := *p.Loan
		return &ln
	}
	return nil
}

func (r *loanRig) prefs(id string) string {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	if p := r.c.nodes[id].LoadPrefs; p != nil {
		return p.Name + " " + itoa(p.Ctx)
	}
	return ""
}

// pass runs one look at the loans and waits for what it started.
func (r *loanRig) pass(t *testing.T, now time.Time) {
	t.Helper()
	r.c.loanPass(now)
	waitUntil(t, "the put-back to end", func() bool {
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		for _, lv := range r.c.lives {
			if lv.loanBack != nil {
				return false
			}
		}
		return true
	})
}

func swapStates(tk *Task) string {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	var out []string
	for _, s := range tk.ModelSwaps {
		out = append(out, s.State)
	}
	return strings.Join(out, " ")
}

func setStatus(tk *Task, s string) {
	tk.mu.Lock()
	tk.Status = s
	tk.mu.Unlock()
}

// A task's load notes on the node what it ran before, with its settings; when the task has ended the node gets
// exactly that back, and the note is gone.
func TestATaskModelGoesBackWhenTheTaskEnded(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	ln := r.loan("n1")
	if ln == nil || ln.Task != "t1" || ln.Model != "task-model" || ln.Prev == nil || ln.Prev.Name != "own" || ln.Prev.Ctx != 8192 || ln.Prev.Loan != nil {
		t.Fatalf("the note on the node: %+v", ln)
	}
	if !ln.Sent {
		t.Fatal("the note does not say that the load went to the node")
	}
	r.pass(t, time.Now())
	if got := r.ran(); len(got) != 1 || r.loan("n1") == nil {
		t.Fatalf("a running task's model was touched: %v", got)
	}
	setStatus(tk, "done")
	r.c.settleSwaps(tk)
	if swapStates(tk) != "loaded" || tk.SwapsOver {
		t.Fatalf("before the put-back: %q, over %v", swapStates(tk), tk.SwapsOver)
	}
	r.pass(t, time.Now())
	if got := r.ran(); !slices.Equal(got, []string{"n1 task-model 2048", "n1 own 8192"}) {
		t.Fatalf("loads: %v", got)
	}
	if r.loan("n1") != nil || r.prefs("n1") != "own 8192" {
		t.Errorf("after the put-back the node says %q, loan %+v", r.prefs("n1"), r.loan("n1"))
	}
	if swapStates(tk) != "restored" || !tk.SwapsOver {
		t.Errorf("the card: %q, over %v", swapStates(tk), tk.SwapsOver)
	}
	r.pass(t, time.Now())
	if len(r.ran()) != 2 {
		t.Error("put back twice")
	}
}

// What the node keeps on disk must hold the loan, or a restart forgets it; and it must come back as it was.
func TestTheLoanIsSavedWithTheNode(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "running")
	r.borrow(t, "n1", "task-model", "t1")
	r.c.mu.Lock()
	b, err := json.Marshal(r.c.nodes["n1"])
	r.c.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	var back NodeRec
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if ln := back.LoadPrefs.Loan; ln == nil || ln.Task != "t1" || ln.Prev == nil || ln.Prev.Name != "own" || !sameLoan(back.LoadPrefs, r.loan("n1")) {
		t.Fatalf("read back: %s", b)
	}
}

// Nothing of the loan goes to a node: a node saves the load settings it is sent, and keeps nothing of a task.
func TestTheLoanIsNotSentToNodes(t *testing.T) {
	src, err := os.ReadFile("controller_models_nodeops.go")
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`func \(c \*Controller\) loadPipeline\([^\n]*\n\tml\.Loan = nil`).Match(src) {
		t.Error("loadPipeline must take the loan off the load settings before anything else")
	}
	// Every model.load is sent from the pipeline (or the vLLM half of it, which loadPipeline calls).
	files, _ := os.ReadDir(".")
	for _, f := range files {
		name := f.Name()
		if !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") || strings.HasPrefix(name, "node") {
			continue
		}
		b, _ := os.ReadFile(name)
		if strings.Contains(string(b), `send("model.load"`) && name != "controller_models_nodeops.go" && name != "controller_vllm.go" {
			t.Errorf("%s sends model.load itself: the loan would go to the node", name)
		}
	}
	b, _ := json.Marshal(ModelLoad{Name: "m"})
	if strings.Contains(string(b), "loan") {
		t.Errorf("a load without a loan mentions one: %s", b)
	}
}

// Whoever else loads or unloads a model on the node replaces its load settings, and the loan with them: the model
// is theirs, even when it has the same name as the task's.
func TestALoadBySomebodyElseEndsTheLoan(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"}, ModelSwap{Node: "n2", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	r.borrow(t, "n2", "task-model", "t1")
	// A chat (chat_switch.go) loads the very same model on n1; a person unloads n2 (handleUnloadModel).
	if err := r.c.loadForTask(shortCtx(t), "n1", "task-model", ""); err != nil {
		t.Fatal(err)
	}
	r.c.mu.Lock()
	r.c.nodes["n2"].LoadPrefs = nil
	r.c.mu.Unlock()
	setStatus(tk, "done")
	r.c.settleSwaps(tk)
	before := len(r.ran())
	r.pass(t, time.Now())
	if len(r.ran()) != before || r.prefs("n1") != "task-model 2048" {
		t.Errorf("a model somebody else loaded was replaced: %v", r.ran())
	}
	if swapStates(tk) != "kept kept" || !tk.SwapsOver {
		t.Errorf("the card: %q, over %v", swapStates(tk), tk.SwapsOver)
	}
}

// The faults the restart read found: each is a state as a restart or a Stop leaves it.
func TestLoansAfterARestart(t *testing.T) {
	old := time.Now().Add(-time.Hour)
	// started makes the controller one that has just started with this on disk.
	started := func(r *loanRig) time.Time {
		r.c.loansAtStart()
		return r.c.loanStart
	}

	t.Run("the controller ended while the model was being put back", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
		// The put-back had started: the load settings are already the previous model's, the node still runs the task's.
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "own", Ctx: 8192, Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old, Due: old, Back: true, Tries: 1, Tried: old}}
		start := started(r)
		r.pass(t, start.Add(time.Minute))
		if len(r.ran()) != 0 {
			t.Fatal("put back at once after a restart: a chat may have been using the node")
		}
		r.pass(t, start.Add(loanQuiet+time.Second))
		if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || r.loan("n1") != nil || swapStates(tk) != "restored" {
			t.Errorf("loads %v, loan %+v, card %q", got, r.loan("n1"), swapStates(tk))
		}
	})

	t.Run("cut off after the node had its model back", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "own"})
		tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "own", Ctx: 8192, Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old, Due: old, Back: true, Tries: 1, Tried: old}}
		start := started(r)
		r.pass(t, start.Add(loanQuiet+time.Second))
		if len(r.ran()) != 0 || r.loan("n1") != nil || r.prefs("n1") != "own 8192" || swapStates(tk) != "restored" {
			t.Errorf("loads %v, loan %+v, card %q", r.ran(), r.loan("n1"), swapStates(tk))
		}
	})

	t.Run("an interrupted task keeps its model until it is stopped", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		tk := r.task(t, "t1", "interrupted", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old}}
		start := started(r)
		r.pass(t, start.Add(24*time.Hour))
		if len(r.ran()) != 0 || r.loan("n1") == nil || swapStates(tk) != "loaded" {
			t.Fatalf("a task that waits for Resume lost its model: %v", r.ran())
		}
		setStatus(tk, "cancelled") // Stop: no run to end, so nothing but the loan check sees to the model
		r.pass(t, start.Add(24*time.Hour))
		if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || swapStates(tk) != "restored" {
			t.Errorf("loads %v, card %q", got, swapStates(tk))
		}
	})

	t.Run("a follow-up plan that cleared the task's list", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		tk := r.task(t, "t1", "awaiting_approval") // approvePlan sets ModelSwaps to nil
		tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "s1"}}}
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old, Due: old}}
		start := started(r)
		r.pass(t, start.Add(time.Hour))
		if len(r.ran()) != 0 || !r.loan("n1").Due.IsZero() {
			t.Fatalf("the task goes on, but its model was put back or is still counted as owed: %v", r.ran())
		}
		setStatus(tk, "running")
		r.c.prepareTaskModels(shortCtx(t), tk)
		if swapStates(tk) != "loaded" || tk.ModelSwaps[0].Prev != "own" {
			t.Fatalf("the new round's card does not list the model the node still runs for it: %+v", tk.ModelSwaps)
		}
		setStatus(tk, "done")
		r.c.settleSwaps(tk)
		r.pass(t, start.Add(2*time.Hour))
		if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || swapStates(tk) != "restored" {
			t.Errorf("loads %v, card %q", got, swapStates(tk))
		}
	})

	t.Run("a deleted task", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "gone", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old}}
		start := started(r)
		r.pass(t, start.Add(loanQuiet+time.Second))
		if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || r.loan("n1") != nil {
			t.Errorf("loads %v", got)
		}
	})

	t.Run("a node that was offline, then came back", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old, Due: old}}
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn, r.c.liveLocked("n1").hb = nil, nil
		r.c.mu.Unlock()
		start := started(r)
		later := start.Add(3 * 24 * time.Hour)
		r.pass(t, later)
		if len(r.ran()) != 0 || r.loan("n1") == nil || swapStates(tk) != "loaded" {
			t.Fatalf("an offline node was given up on, or loaded: %v, %q", r.ran(), swapStates(tk))
		}
		// Back, but only just: it may still be loading its model again, and reports none yet.
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn = &nodeConn{since: later.Add(-10 * time.Second)}
		r.c.liveLocked("n1").hb = &Heartbeat{recv: later}
		r.c.mu.Unlock()
		r.pass(t, later)
		if len(r.ran()) != 0 || r.loan("n1") == nil {
			t.Fatalf("decided before the node had settled: %v", r.ran())
		}
		// A report from before it reconnected says nothing either.
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn = &nodeConn{since: later.Add(-time.Hour)}
		r.c.liveLocked("n1").hb = &Heartbeat{LoadedModel: "task-model", recv: later.Add(-2 * time.Hour)}
		r.c.mu.Unlock()
		r.pass(t, later)
		if len(r.ran()) != 0 {
			t.Fatalf("decided on a report from before the node reconnected: %v", r.ran())
		}
		r.c.mu.Lock()
		r.c.liveLocked("n1").hb = &Heartbeat{LoadedModel: "task-model", recv: later}
		r.c.mu.Unlock()
		r.pass(t, later)
		if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || swapStates(tk) != "restored" {
			t.Errorf("loads %v, card %q", got, swapStates(tk))
		}
	})

	t.Run("a model loaded by an Outpost from before loans", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model"})
		tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded", Error: "the node stayed busy with other work"},
			ModelSwap{Node: "n1", Model: "other", State: "loading"})
		start := started(r)
		r.pass(t, start.Add(24*time.Hour))
		if len(r.ran()) != 0 || r.prefs("n1") != "task-model 8192" {
			t.Fatalf("a model nobody can vouch for was replaced: %v", r.ran())
		}
		if swapStates(tk) != "kept failed" || !tk.SwapsOver {
			t.Errorf("the card still says under way: %q, over %v", swapStates(tk), tk.SwapsOver)
		}
	})

	t.Run("a load that was under way", func(t *testing.T) {
		r := newLoanRig(t, map[string]string{"n1": "task-model", "n2": "own"})
		tk := r.task(t, "t1", "interrupted", ModelSwap{Node: "n1", Model: "task-model", State: "loading"}, ModelSwap{Node: "n2", Model: "task-model", State: "loading"})
		for _, id := range []string{"n1", "n2"} {
			r.c.nodes[id].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: old, Sent: true}}
		}
		start := started(r)
		if swapStates(tk) != "loaded failed" {
			t.Fatalf("the card: %q", swapStates(tk))
		}
		setStatus(tk, "cancelled")
		r.pass(t, start.Add(time.Hour))
		// n1 had finished the load by itself and gets its model back. n2 still reports its own, but may only not have
		// got to the task's load yet (a node checks the file first, for minutes): its own model is loaded again, which
		// replaces a load that waits. Dropping the loan there would leave the task's model on it for good.
		got := r.ran()
		slices.Sort(got)
		if !slices.Equal(got, []string{"n1 own 8192", "n2 own 8192"}) || r.loan("n2") != nil || r.prefs("n2") != "own 8192" {
			t.Errorf("loads %v, n2 %q %+v", got, r.prefs("n2"), r.loan("n2"))
		}
		if swapStates(tk) != "restored failed" {
			t.Errorf("the card: %q", swapStates(tk))
		}
	})
}

// Two tasks changed the same node: it goes back to what it ran before either, in one load, when the second ends.
func TestTwoTasksOnOneNode(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	a := r.task(t, "a", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	b := r.task(t, "b", "running", ModelSwap{Node: "n1", Model: "bigger", State: "loaded"})
	r.borrow(t, "n1", "task-model", "a")
	r.borrow(t, "n1", "bigger", "b")
	if ln := r.loan("n1"); ln.Task != "b" || ln.Prev == nil || ln.Prev.Name != "own" || ln.Prev.Ctx != 8192 {
		t.Fatalf("the second task's note: %+v", ln)
	}
	setStatus(a, "done")
	r.c.settleSwaps(a)
	r.pass(t, time.Now())
	if len(r.ran()) != 2 || swapStates(a) != "loaded" {
		t.Fatalf("the first task ending touched the node the second one uses: %v, %q", r.ran(), swapStates(a))
	}
	setStatus(b, "failed")
	r.c.settleSwaps(b)
	r.pass(t, time.Now())
	if got := r.ran(); len(got) != 3 || got[2] != "n1 own 8192" || swapStates(b) != "restored" || swapStates(a) != "restored" || !a.SwapsOver {
		t.Errorf("loads %v, cards %q and %q", got, swapStates(a), swapStates(b))
	}
}

// With "put the previous models back" off, the model stays and the loan is over.
func TestKeepModelsEndsTheLoan(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	tk.KeepModels = true
	r.borrow(t, "n1", "task-model", "t1")
	r.pass(t, time.Now())
	if len(r.ran()) != 1 || r.loan("n1") != nil || r.prefs("n1") != "task-model 2048" || swapStates(tk) != "kept" {
		t.Errorf("loads %v, loan %+v, card %q", r.ran(), r.loan("n1"), swapStates(tk))
	}
}

// A node that had no model gets the task's model unloaded, and its load settings cleared only once the node was told.
func TestANodeThatHadNoModelIsUnloaded(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": ""})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	if ln := r.loan("n1"); ln == nil || ln.Prev != nil {
		t.Fatalf("%+v", ln)
	}
	// Its connection cannot send: nothing changes, and it is tried again.
	r.pass(t, time.Now())
	if r.loan("n1") == nil || swapStates(tk) != "loaded" {
		t.Fatalf("given up without telling the node: %q", swapStates(tk))
	}
	sent := recordingNode(t, r.c, "n1")
	r.c.mu.Lock()
	r.c.liveLocked("n1").conn.since = time.Now().Add(-time.Hour)
	r.c.mu.Unlock()
	// The message leaves, but the node never says that it ran: the loan stays, and the unload is sent again.
	defer func(d time.Duration) { loanUnload = d }(loanUnload)
	loanUnload = 300 * time.Millisecond
	r.pass(t, time.Now())
	waitUntil(t, "the unload to arrive", func() bool { return slices.Contains(sent(), "model.unload") })
	if r.loan("n1") == nil || swapStates(tk) != "loaded" {
		t.Fatalf("the loan ended on a message that may have been lost: %q", swapStates(tk))
	}
	loanUnload = 20 * time.Second
	go func() {
		for len(sent()) < 2 {
			time.Sleep(10 * time.Millisecond)
		}
		time.Sleep(50 * time.Millisecond)
		r.c.setNodeOp("n1", OpStatus{Op: "model.unload", State: "done"}) // the node's answer
	}()
	r.pass(t, time.Now())
	if r.prefs("n1") != "" || swapStates(tk) != "restored" || !tk.SwapsOver {
		t.Errorf("settings %q, card %q", r.prefs("n1"), swapStates(tk))
	}
	if hb := r.c.hbOf("n1"); hb == nil || hb.LoadedModel != "" {
		t.Error("the node's last report still names the model it was just told to unload")
	}
}

// The previous model fails to load: tried again after a while, three times, then the node is left as it is, with
// the reason on the card.
func TestAPutBackThatFailsIsGivenUpAfterThreeTries(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	r.fail = errors.New("no room")
	now := time.Now()
	r.pass(t, now)
	if ln := r.loan("n1"); ln == nil || !ln.Back || ln.Tries != 1 || len(r.ran()) != 2 {
		t.Fatalf("after the first failure: %+v, %v", ln, r.ran())
	}
	r.pass(t, now.Add(time.Minute))
	if len(r.ran()) != 2 {
		t.Fatal("tried again at once")
	}
	for i := 1; i <= 2; i++ {
		// loanBack stamps the real time of each try, so each pass is a retry gap after now.
		r.pass(t, time.Now().Add(time.Duration(i)*loanRetry+time.Minute))
	}
	if len(r.ran()) != 4 || r.loan("n1") == nil {
		t.Fatalf("tries: %v", r.ran())
	}
	r.pass(t, time.Now().Add(loanRetry+time.Minute))
	if len(r.ran()) != 4 || r.loan("n1") != nil || swapStates(tk) != "kept" || !strings.Contains(tk.ModelSwaps[0].Error, "3 tries") || !tk.SwapsOver {
		t.Errorf("loads %v, loan %+v, card %+v", r.ran(), r.loan("n1"), tk.ModelSwaps)
	}
}

// A previous model that is in the library but not ready cannot be loaded: nothing is started for it, twice a minute
// for days, and it goes back once its download is done.
func TestAPutBackWaitsForAModelThatIsNotReady(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	status := func(s string) {
		r.c.mu.Lock()
		r.c.models["own"].Status = s
		r.c.mu.Unlock()
	}
	for _, s := range []string{"failed", "paused", "downloading"} {
		status(s)
		r.c.loanPass(time.Now())
		if busy, _ := r.c.loansBusy("t1", true); busy {
			t.Errorf("%s: a put-back was started", s)
		}
		r.pass(t, time.Now())
	}
	if ln := r.loan("n1"); ln == nil || ln.Tries != 0 || len(r.ran()) != 1 || swapStates(tk) != "loaded" {
		t.Fatalf("loan %+v, loads %v, card %q", ln, r.ran(), swapStates(tk))
	}
	status("ready")
	r.pass(t, time.Now())
	if got := r.ran(); len(got) != 2 || got[1] != "n1 own 8192" || r.loan("n1") != nil || swapStates(tk) != "restored" {
		t.Errorf("loads %v, loan %+v, card %q", got, r.loan("n1"), swapStates(tk))
	}
}

// Somebody unloads the node while its previous model is on the way back: the node is theirs.
func TestAChangeDuringThePutBackWins(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	r.in = func(id string, ml ModelLoad) {
		r.c.mu.Lock()
		r.c.nodes[id].LoadPrefs = nil // Unload (handleUnloadModel)
		r.c.mu.Unlock()
	}
	r.pass(t, time.Now())
	if r.prefs("n1") != "" || swapStates(tk) != "kept" {
		t.Errorf("settings %q, card %q", r.prefs("n1"), swapStates(tk))
	}
}

func TestLoanVerdicts(t *testing.T) {
	now := time.Now()
	due := now.Add(-time.Minute)
	type setup func(c *Controller, ln *TaskLoan)
	for _, tc := range []struct {
		name string
		do   setup
		due  bool
		keep bool
		want loanVerdict
		why  string
	}{
		{"the task's model, nobody using it", nil, true, false, loanGo, ""},
		{"the task still needs it", nil, false, false, loanWait, ""},
		{"the task asked to keep it", nil, true, true, loanEnd, ""},
		{"nothing loaded any more", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.LoadedModel = "" }, true, false, loanGo, ""},
		{"still its own model, the task's load was sent and may be on its way", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.LoadedModel = "own"; ln.Sent = true }, true, false, loanGo, ""},
		{"still its own model, nothing was ever sent", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.LoadedModel = "own" }, true, false, loanIsBack, ""},
		{"its own model after a put-back that may not have arrived", func(c *Controller, ln *TaskLoan) {
			c.liveLocked("n").hb.LoadedModel = "own"
			ln.Sent, ln.Back, ln.Tries, ln.Tried = true, true, 1, now.Add(-time.Hour)
		}, true, false, loanGo, ""},
		{"an earlier task's model, the later load never arrived", func(c *Controller, ln *TaskLoan) { ln.Model, ln.Was = "bigger", []LoanWas{{"t0", "task-model"}} }, true, false, loanGo, ""},
		{"a chat answered with it a minute ago", func(c *Controller, ln *TaskLoan) { c.chatSw.touch("n", "task-model") }, true, false, loanWait, ""},
		{"a week has passed, but the controller was off for it", func(c *Controller, ln *TaskLoan) {
			ln.Due = now.Add(-loanExpiry - time.Hour)
			c.loanStart = now.Add(-time.Hour)
		}, true, false, loanGo, ""},
		{"something else, not through the controller", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.LoadedModel = "other" }, true, false, loanEnd, ""},
		{"offline", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").conn = nil }, true, false, loanWait, ""},
		{"no report yet", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb = nil }, true, false, loanWait, ""},
		{"a call is running", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").reserved = 1 }, true, false, loanWait, ""},
		{"used a minute ago, after the task ended", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").lastCall = now.Add(-30 * time.Second) }, true, false, loanWait, ""},
		{"used only before the task ended", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").lastCall = now.Add(-2 * time.Minute) }, true, false, loanGo, ""},
		{"used after the task ended, quiet since", func(c *Controller, ln *TaskLoan) {
			ln.Due = now.Add(-time.Hour)
			c.liveLocked("n").lastCall = now.Add(-loanQuiet - time.Second)
		}, true, false, loanGo, ""},
		{"owed from before a restart a minute ago", func(c *Controller, ln *TaskLoan) { c.loanStart = now.Add(-30 * time.Second) }, true, false, loanWait, ""},
		{"the task ended after a restart 3 minutes ago", func(c *Controller, ln *TaskLoan) { ln.Due = now; c.loanStart = now.Add(-3 * time.Minute) }, true, false, loanWait, ""},
		{"owed from before a restart an hour ago", func(c *Controller, ln *TaskLoan) { ln.Due = now.Add(-2 * time.Hour); c.loanStart = now.Add(-time.Hour) }, true, false, loanGo, ""},
		{"paused", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.Paused = true }, true, false, loanWait, ""},
		{"the GPU is lent to another program", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.GPUYielding = true }, true, false, loanWait, ""},
		{"a model is being set up", func(c *Controller, ln *TaskLoan) { c.pipelines["n"] = newPipeline(func() {}) }, true, false, loanWait, ""},
		{"a server of its own", func(c *Controller, ln *TaskLoan) { c.liveLocked("n").hb.Engine = "vLLM" }, true, false, loanEnd, ""},
		{"a week has passed", func(c *Controller, ln *TaskLoan) { ln.Due = now.Add(-loanExpiry - time.Hour) }, true, false, loanEnd, "own could not be put back for 7 days"},
		{"the previous model left the library", func(c *Controller, ln *TaskLoan) { delete(c.models, "own") }, true, false, loanEnd, "own is no longer in the library"},
		{"tried a moment ago", func(c *Controller, ln *TaskLoan) { ln.Back, ln.Tries, ln.Tried = true, 1, now.Add(-time.Minute) }, true, false, loanWait, ""},
		{"tried three times", func(c *Controller, ln *TaskLoan) { ln.Back, ln.Tries, ln.Tried = true, 3, now.Add(-time.Hour) }, true, false, loanEnd, "own did not load after 3 tries"},
	} {
		c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n": {ID: "n", Name: "n"}}, models: map[string]*ModelRec{"own": {Name: "own", Status: "ready"}}, pipelines: map[string]*pipeline{}}
		c.liveLocked("n").conn = &nodeConn{since: now.Add(-time.Hour)}
		c.liveLocked("n").hb = &Heartbeat{LoadedModel: "task-model", recv: now}
		ln := &TaskLoan{Task: "t", Model: "task-model", Prev: &ModelLoad{Name: "own"}, At: now.Add(-time.Hour), Due: due}
		c.nodes["n"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: ln}
		if tc.do != nil {
			tc.do(c, ln)
		}
		c.mu.Lock()
		got, why, _ := c.loanVerdictLocked("n", ln, tc.due, tc.keep, now)
		c.mu.Unlock()
		if got != tc.want || why != tc.why {
			t.Errorf("%s: verdict %d %q, want %d %q", tc.name, got, why, tc.want, tc.why)
		}
	}
}

// A call that was already running when the task ended counts as use from the moment the check sees it.
func TestARunningCallStartsTheQuietTime(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "done")
	r.borrow(t, "n1", "task-model", "t1")
	now := time.Now()
	r.c.mu.Lock()
	r.c.liveLocked("n1").lastCall = now.Add(-time.Hour) // a chat's long answer, started before the task ended
	r.c.liveLocked("n1").reserved = 1
	r.c.mu.Unlock()
	r.pass(t, now)
	r.c.mu.Lock()
	r.c.liveLocked("n1").reserved = 0
	r.c.mu.Unlock()
	r.pass(t, now.Add(time.Minute))
	if len(r.ran()) != 1 {
		t.Fatal("put back right after a chat's answer ended")
	}
	r.pass(t, now.Add(loanQuiet+time.Second))
	if len(r.ran()) != 2 {
		t.Error("never put back")
	}
}

// Stop on a task that waits for Resume, and deleting a task, wake the check; so does the end of a run.
func TestStoppingAnInterruptedTaskPutsItsModelsBack(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "task-model"})
	tk := r.task(t, "t1", "interrupted", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: time.Now().Add(-time.Hour)}}
	woke := r.c.loanKick.wait()
	req := httptest.NewRequest("POST", "/api/tasks/t1/cancel", nil)
	req.SetPathValue("id", "t1")
	r.c.handleCancelTask(httptest.NewRecorder(), req)
	select {
	case <-woke:
	default:
		t.Fatal("Stop did not wake the loan check")
	}
	r.pass(t, time.Now())
	if got := r.ran(); !slices.Equal(got, []string{"n1 own 8192"}) || swapStates(tk) != "restored" {
		t.Errorf("loads %v, card %q", got, swapStates(tk))
	}
}

// A task's load that failed before anything went to the node (a download): the node never left its model, nothing
// can still arrive there, and only its settings go back. A load that was sent and then failed, or was stopped,
// proves nothing while the node reports its own model, which it does for minutes while it checks the file: its own
// model is loaded again, which replaces a load that waits, and only then is the loan over.
func TestAFailedTaskLoad(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own"})
	tk := r.task(t, "t1", "running")
	r.fail, r.early = errors.New("the download failed"), true
	if err := r.c.loadForTask(shortCtx(t), "n1", "task-model", "t1"); err == nil {
		t.Fatal("the load worked")
	}
	r.early = false
	if err := r.c.loadForTask(shortCtx(t), "n2", "task-model", "t1"); err == nil {
		t.Fatal("the load worked")
	}
	r.fail = nil
	if r.loan("n1").Sent || !r.loan("n2").Sent {
		t.Fatalf("sent: n1 %v, n2 %v", r.loan("n1").Sent, r.loan("n2").Sent)
	}
	setStatus(tk, "done")
	r.pass(t, time.Now())
	if got := r.ran(); len(got) != 3 || got[2] != "n2 own 8192" {
		t.Errorf("loads %v", got)
	}
	for _, id := range []string{"n1", "n2"} {
		if r.loan(id) != nil || r.prefs(id) != "own 8192" {
			t.Errorf("%s: loan %+v, settings %q", id, r.loan(id), r.prefs(id))
		}
	}
}

// A put-back whose load failed proves nothing either: the loan stays although the node reports its own model.
func TestAFailedPutBackDoesNotEndTheLoanOnTheNodesOldReport(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "done")
	r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: time.Now().Add(-time.Hour), Sent: true}}
	r.fail, r.early = errors.New("the connection dropped"), true // Stop while the node checks the file, then the put-back fails
	r.pass(t, time.Now())
	if ln := r.loan("n1"); ln == nil || !ln.Back {
		t.Fatalf("the loan: %+v", ln)
	}
	r.pass(t, time.Now().Add(time.Second))
	if r.loan("n1") == nil {
		t.Fatal("the loan was dropped on the node's old report: the task's model would arrive and stay")
	}
	r.fail = nil
	r.pass(t, time.Now().Add(loanRetry+time.Minute))
	if r.loan("n1") != nil || r.prefs("n1") != "own 8192" || len(r.ran()) != 2 {
		t.Errorf("loan %+v, settings %q, loads %v", r.loan("n1"), r.prefs("n1"), r.ran())
	}
}

// A second load on a node on loan that never reaches the node (a failed download) leaves the first task's model
// there: it is still a task's model, and the node still goes back to its own.
func TestASecondLoadThatFailsKeepsTheFirstModelOnLoan(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	a := r.task(t, "a", "running")
	b := r.task(t, "b", "running")
	r.borrow(t, "n1", "task-model", "a")
	r.fail, r.early = errors.New("the download failed"), true
	if err := r.c.loadForTask(shortCtx(t), "n1", "bigger", "b"); err == nil {
		t.Fatal("the load worked")
	}
	r.fail = nil
	if ln := r.loan("n1"); ln == nil || !ln.runs("task-model") || !ln.runs("bigger") || !ln.names("a") || ln.Prev.Name != "own" {
		t.Fatalf("the note: %+v", ln)
	}
	// The second task ends while the first, whose model the node really runs, goes on: nothing is put back.
	setStatus(b, "done")
	r.pass(t, time.Now())
	if len(r.ran()) != 2 || r.loan("n1") == nil {
		t.Fatalf("the model of a task that goes on was replaced: %v", r.ran())
	}
	setStatus(a, "done")
	r.pass(t, time.Now())
	if got := r.ran(); len(got) != 3 || got[2] != "n1 own 8192" || r.loan("n1") != nil {
		t.Errorf("loads %v, loan %+v", got, r.loan("n1"))
	}
}

// A node that has just started reports no model while it loads its own again. A task's load there must note that
// model as what goes back, not "none": the person's model would be unloaded when the task ends. A node that has
// been up for a while and runs nothing had none, whatever its settings still say after a load that failed.
func TestWhatGoesBackOnANodeThatReportsNoModel(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own", "n3": "own"})
	r.task(t, "t1", "running")
	r.c.mu.Lock()
	r.c.liveLocked("n1").conn = &nodeConn{since: time.Now().Add(-10 * time.Second)}
	r.c.liveLocked("n1").hb = &Heartbeat{recv: time.Now()}
	r.c.liveLocked("n2").hb = nil
	r.c.liveLocked("n3").hb = &Heartbeat{recv: time.Now()} // connected an hour ago
	r.c.mu.Unlock()
	for _, id := range []string{"n1", "n2", "n3"} {
		r.borrow(t, id, "task-model", "t1")
	}
	for _, id := range []string{"n1", "n2"} {
		if ln := r.loan(id); ln == nil || ln.Prev == nil || ln.Prev.Name != "own" || ln.Prev.Ctx != 8192 {
			t.Errorf("%s: what goes back: %+v", id, ln)
		}
	}
	if ln := r.loan("n3"); ln == nil || ln.Prev != nil {
		t.Errorf("n3 ran nothing, but would get a model that never loaded: %+v", ln.Prev)
	}
}

// Try again in the moment a put-back runs: the run waits for it and then loads its models anew, instead of
// working without them while the card says "loaded".
func TestTryAgainDuringAPutBackPicksAgain(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "done", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "s1"}}}
	r.borrow(t, "n1", "task-model", "t1")
	inLoad, goOn := make(chan struct{}), make(chan struct{})
	r.in = func(id string, ml ModelLoad) {
		if ml.Name == "own" {
			close(inLoad)
			<-goOn
		}
	}
	r.c.loanPass(time.Now())
	<-inLoad
	setStatus(tk, "running") // Try again
	prepared := make(chan struct{})
	go func() { r.c.prepareTaskModels(shortCtx(t), tk); close(prepared) }()
	select {
	case <-prepared:
		t.Fatal("the run went on while its model was being taken away")
	case <-time.After(300 * time.Millisecond):
	}
	r.in = nil
	close(goOn)
	<-prepared
	tk.mu.Lock()
	over, n := tk.SwapsOver, len(tk.ModelSwaps)
	tk.mu.Unlock()
	if over || n != 0 { // picked again: this rig has no node that allows a change, so the new list is empty, not the old one
		t.Errorf("the run kept the old list: over %v, %d changes", over, n)
	}
	// And a put-back that has not begun does not begin once the task runs.
	r.borrow(t, "n1", "task-model", "t1")
	before := len(r.ran())
	r.pass(t, time.Now())
	if len(r.ran()) != before {
		t.Error("a running task's model was put back")
	}
}

// A chat that answered with the task's model a moment ago keeps it, also when that was before the task ended.
func TestAChatThatJustUsedTheModelKeepsIt(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "done")
	r.borrow(t, "n1", "task-model", "t1")
	r.c.chatSw.touch("n1", "task-model")
	now := time.Now()
	r.pass(t, now.Add(time.Minute))
	if len(r.ran()) != 1 {
		t.Fatal("replaced under a chat")
	}
	r.pass(t, now.Add(loanQuiet+time.Minute))
	if len(r.ran()) != 2 {
		t.Error("never put back")
	}
}

// Asked for by name in a chat and told "already loaded": the model is that person's now. Not while the task's load
// is still on its way and the node reports its previous model: the loan must stay, or the task's model arrives and
// nothing ever puts the node's own back.
func TestAskingForTheLoadedModelByNameEndsTheLoan(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own", "n3": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	r.c.endLoan("n1")
	if r.loan("n1") != nil || swapStates(tk) != "kept" || tk.SwapsOver {
		t.Fatalf("loan %+v, card %q, picks again %v", r.loan("n1"), swapStates(tk), tk.SwapsOver)
	}
	// n2: the task's load is under way, the node still reports "own", and somebody asks for "own".
	r.c.nodes["n2"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: time.Now(), Sent: true}}
	r.c.endLoan("n2")
	r.c.mu.Lock()
	r.c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "task-model", recv: time.Now()}
	r.c.pipelines["n2"] = newPipeline(func() {})
	r.c.mu.Unlock()
	r.c.endLoan("n2") // nor while a load is being set up there
	if r.loan("n2") == nil {
		t.Fatal("the loan was ended while the task's load was on its way")
	}
	r.c.mu.Lock()
	delete(r.c.pipelines, "n2")
	r.c.mu.Unlock()
	// n3: a put-back failed and the task's model is still there; asked for by name it stays, with settings of its own.
	r.c.nodes["n3"].LoadPrefs = &ModelLoad{Name: "own", Ctx: 8192, Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: time.Now(), Sent: true, Back: true, Tries: 1}}
	r.c.mu.Lock()
	r.c.liveLocked("n3").hb = &Heartbeat{LoadedModel: "task-model", recv: time.Now()}
	r.c.mu.Unlock()
	r.c.endLoan("n3")
	if r.loan("n3") != nil || r.prefs("n3") != "task-model 2048" {
		t.Errorf("n3: loan %+v, settings %q", r.loan("n3"), r.prefs("n3"))
	}
	setStatus(tk, "done")
	before := len(r.ran())
	r.pass(t, time.Now().Add(time.Hour))
	if got := r.ran(); len(got) != before+1 || got[before] != "n2 own 8192" {
		t.Errorf("loads after the task ended: %v", got[before:])
	}
}

// The calls that tie the loans into the rest are in place. Each was taken out once without a test noticing.
func TestLoansAreWiredIn(t *testing.T) {
	for file, wants := range map[string][]string{
		"cluster_tools.go":             {"if cur := ct.loadedOn(id); cur == pk.name {\n\t\tct.c.endLoan(id)"},
		"controller_models_nodeops.go": {"c.loanSent(id)\n\tif err := nc.send(\"model.load\", ml); err != nil"},
		"controller_vllm.go":           {"c.loanSent(id)\n\tif err := nc.send(\"model.load\", ml)"},
		"model_use.go":                 {"range n.keptModels()", "keep := n.keptModels()", "keep[ln.Prev.Name], keep[ln.Prev.Draft] = true, true"},
		"chat_switch.go":               {"keep := n.keptModels()"},
		"tasks_models.go":              {"if ml.Loan != nil {\n\t\tc.nodesSavedNow()", "c.loadForTask(wctx, s.Node, s.Model, t.ID)", "c.settleSwaps(t)"},
		"tasks_http.go":                {"defer c.loanKick.fire()", "c.loanKick.fire()      // nodes that ran a model for it"},
		"controller.go":                {"go c.loanLoop()"},
	} {
		b, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		for _, w := range wants {
			if !strings.Contains(string(b), w) {
				t.Errorf("%s no longer has %q", file, w)
			}
		}
	}
	// Every model.load that goes to a node is announced on the loan first.
	for _, file := range []string{"controller_models_nodeops.go", "controller_vllm.go"} {
		b, _ := os.ReadFile(file)
		if n, m := strings.Count(string(b), `nc.send("model.load"`), strings.Count(string(b), "c.loanSent(id)\n\tif err := nc.send(\"model.load\""); n != m {
			t.Errorf("%s sends model.load %d times, %d of them after loanSent", file, n, m)
		}
	}
}

// What a later loan must carry over from the one it replaces, and what a put-back must not claim.
func TestTheLoanKeepsWhatItKnows(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "a", "done")
	r.task(t, "b", "done")
	r.borrow(t, "n1", "task-model", "a") // sent
	r.fail, r.early = errors.New("the download failed"), true
	if err := r.c.loadForTask(shortCtx(t), "n1", "bigger", "b"); err == nil {
		t.Fatal("the load worked")
	}
	if ln := r.loan("n1"); ln == nil || !ln.Sent {
		t.Fatalf("the later loan forgot that a task's load went to the node: %+v", ln)
	}
	// A put-back of its own model that fails before it is sent: Back is set, and nothing new was sent by it.
	r.c.mu.Lock()
	r.c.nodes["n1"].LoadPrefs.Loan.Sent = false
	r.c.mu.Unlock()
	r.early = false
	r.pass(t, time.Now())
	if ln := r.loan("n1"); ln == nil || !ln.Back || ln.Sent {
		t.Fatalf("a put-back's own load counts as a task's load sent: %+v", ln)
	}
	// A put-back decided on a loan that somebody replaced meanwhile does not load.
	r.fail = nil
	stale := *r.loan("n1")
	r.c.mu.Lock()
	r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "other"} // a person's load
	r.c.mu.Unlock()
	ml := ModelLoad{Name: "own", Loan: &stale}
	before := len(r.ran())
	if err := r.c.loadWithPrefs(shortCtx(t), "n1", ml, 0); !errors.Is(err, errLoanGone) || len(r.ran()) != before || r.prefs("n1") != "other 0" {
		t.Errorf("err %v, loads %v, settings %q", err, r.ran()[before:], r.prefs("n1"))
	}
}

// A node at work on its own model long after it connected (checking a big file) is not noted as having had none.
func TestANodeStillCheckingItsOwnModelKeepsItAsBefore(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "t1", "running")
	r.c.mu.Lock()
	r.c.liveLocked("n1").hb = &Heartbeat{recv: time.Now()}
	r.c.mu.Unlock()
	r.c.setNodeOp("n1", OpStatus{Op: "model.verify", Target: "own", State: "verifying"})
	r.borrow(t, "n1", "task-model", "t1")
	if ln := r.loan("n1"); ln == nil || ln.Prev == nil || ln.Prev.Name != "own" {
		t.Fatalf("what goes back: %+v", ln)
	}
}

// A second task with "Pick models for each node" that starts while the first one's model is still waiting to go
// back finds the node already on its pick and loads nothing. It works with that model all the same: the node must
// not go back under it while it waits for an answer, and goes back when both have ended.
func TestALaterTaskThatKeepsABorrowedModelHoldsItToo(t *testing.T) {
	for _, between := range []bool{false, true} {
		r := newLoanRig(t, map[string]string{"n1": "own"})
		a := r.task(t, "a", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
		r.borrow(t, "n1", "task-model", "a")
		setStatus(a, "done")
		r.c.settleSwaps(a)
		if between { // a put-back that failed: the load settings are the previous model's until the next try
			r.mu.Lock()
			r.fail = errors.New("no room")
			r.mu.Unlock()
			r.pass(t, time.Now())
			r.mu.Lock()
			r.fail = nil
			r.mu.Unlock()
			if ln := r.loan("n1"); ln == nil || !ln.Back {
				t.Fatalf("between two tries the note is %+v", ln)
			}
		}
		before := len(r.ran())
		b := r.task(t, "b", "running") // approved in that moment: the node already runs the model it would pick
		r.c.prepareTaskModels(shortCtx(t), b)
		if len(r.ran()) != before {
			t.Fatalf("between %v: the second task loaded something: %v", between, r.ran())
		}
		r.pass(t, time.Now().Add(time.Hour)) // it waits for an answer; nobody has used the node for an hour
		if len(r.ran()) != before {
			t.Fatalf("between %v: the model was taken from under the second task: %v", between, r.ran())
		}
		if ln := r.loan("n1"); ln == nil || ln.Task != "a" || !ln.names("b") || ln.Prev == nil || ln.Prev.Name != "own" || ln.Prev.Ctx != 8192 || ln.Back {
			t.Fatalf("between %v: the note on the node: %+v", between, ln)
		}
		if r.prefs("n1") != "task-model 2048" {
			t.Errorf("between %v: the node's load settings are %q", between, r.prefs("n1"))
		}
		if swapStates(b) != "loaded" || swapStates(a) != "loaded" {
			t.Errorf("between %v: the cards say %q and %q", between, swapStates(a), swapStates(b))
		}
		setStatus(b, "done")
		r.c.settleSwaps(b)
		r.pass(t, time.Now().Add(2*time.Hour))
		if got := r.ran(); len(got) != before+1 || got[before] != "n1 own 8192" || r.loan("n1") != nil {
			t.Fatalf("between %v: after both ended: loads %v, note %+v", between, got, r.loan("n1"))
		}
		if swapStates(b) != "restored" || swapStates(a) != "restored" {
			t.Errorf("between %v: the cards say %q and %q", between, swapStates(a), swapStates(b))
		}
	}
}

// A task without "Pick models for each node" joins no loan, a node that runs something else than a task's model
// is not joined, and a task joins once.
func TestOnlyATaskThatPicksModelsJoinsALoan(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own", "n3": "own"})
	a := r.task(t, "a", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
	r.borrow(t, "n1", "task-model", "a")
	r.borrow(t, "n3", "task-model", "a")
	r.online("n3", "other") // changed without the controller: not a task's model any more
	setStatus(a, "done")
	plain := r.task(t, "p", "running")
	plain.AutoModels = false
	r.c.prepareTaskModels(shortCtx(t), plain)
	if ln := r.loan("n1"); ln == nil || ln.names("p") || r.loan("n2") != nil {
		t.Fatalf("notes: %+v and %+v", ln, r.loan("n2"))
	}
	again := r.task(t, "a2", "running")
	r.c.prepareTaskModels(shortCtx(t), again)
	kept := []ModelSwap{{Node: "n1", Model: "task-model"}, {Node: "n2", Model: "own"}, {Node: "n3", Model: "other"}, {Node: "gone"}}
	r.c.mu.Lock()
	r.c.joinLoansLocked("a2", kept) // once more, as after a put-back that failed: it joins once
	r.c.mu.Unlock()
	if ln := r.loan("n1"); ln == nil || ln.Task != "a" || !ln.names("a2") || len(ln.Was) != 1 || r.loan("n2") != nil {
		t.Fatalf("notes after a task that picks: %+v and %+v", ln, r.loan("n2"))
	}
	if ln := r.loan("n3"); ln == nil || ln.names("a2") {
		t.Fatalf("a node that runs another model was joined: %+v", ln)
	}
}

// The task that loaded the model decides whether it stays at the end, not one that only found it there.
func TestJoiningALoanLeavesTheKeepChoiceToTheTaskThatLoaded(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	a := r.task(t, "a", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
	a.KeepModels = true
	r.borrow(t, "n1", "task-model", "a")
	b := r.task(t, "b", "running")
	r.c.prepareTaskModels(shortCtx(t), b)
	setStatus(a, "done")
	r.pass(t, time.Now())
	if ln := r.loan("n1"); ln == nil || !ln.names("b") {
		t.Fatalf("the first task ended and the note is %+v: the second one still works with the model", ln)
	}
	setStatus(b, "done")
	r.pass(t, time.Now().Add(time.Hour))
	if got := r.ran(); len(got) != 1 || r.loan("n1") != nil || r.prefs("n1") != "task-model 2048" {
		t.Fatalf("the model was to stay: loads %v, note %+v, settings %q", got, r.loan("n1"), r.prefs("n1"))
	}
	if swapStates(a) != "kept" || swapStates(b) != "kept" {
		t.Errorf("the cards say %q and %q", swapStates(a), swapStates(b))
	}
}

// A task that picks models plans with what the nodes run. While another task's model is on its way back the node
// still reports that model, so the plan waits for the put-back.
func TestATaskThatPicksWaitsForAPutBackOnAnyNode(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	a := r.task(t, "a", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
	r.borrow(t, "n1", "task-model", "a")
	setStatus(a, "done")
	hold, loading := make(chan struct{}), make(chan struct{})
	r.mu.Lock()
	r.in = func(string, ModelLoad) { close(loading); <-hold }
	r.mu.Unlock()
	r.c.loanPass(time.Now())
	<-loading
	b := r.task(t, "b", "running")
	planned := make(chan struct{})
	go func() { r.c.prepareTaskModels(shortCtx(t), b); close(planned) }()
	select {
	case <-planned:
		t.Fatal("the second task planned while the node's previous model was being put back")
	case <-time.After(time.Second):
	}
	close(hold)
	select {
	case <-planned:
	case <-time.After(20 * time.Second):
		t.Fatal("the second task still waits after the put-back")
	}
	if r.loan("n1") != nil || r.prefs("n1") != "own 8192" || swapStates(b) != "" {
		t.Errorf("after the put-back: note %+v, settings %q, second card %q", r.loan("n1"), r.prefs("n1"), swapStates(b))
	}
}

// Somebody loads or unloads a model on a node after the task's run has ended, or while the task waits: the loan goes
// with the load settings, and the card must say so while the controller runs, not only after its next start.
func TestTheCardFollowsALoanThatGoesAfterTheRun(t *testing.T) {
	for status, over := range map[string]bool{"done": true, "awaiting_approval": false} {
		r := newLoanRig(t, map[string]string{"n1": "own", "n2": "own"})
		tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"}, ModelSwap{Node: "n2", Model: "task-model", State: "loaded"})
		r.borrow(t, "n1", "task-model", "t1")
		r.borrow(t, "n2", "task-model", "t1")
		setStatus(tk, status)
		r.c.settleSwaps(tk)
		r.c.mu.Lock()
		r.c.liveLocked("n2").conn = nil // away: its model cannot go back yet
		r.c.mu.Unlock()
		if err := r.c.loadForTask(shortCtx(t), "n1", "task-model", ""); err != nil { // the same model, by a chat
			t.Fatal(err)
		}
		if swapStates(tk) != "loaded loaded" {
			t.Fatalf("before the check: %q", swapStates(tk))
		}
		r.pass(t, time.Now())
		if swapStates(tk) != "kept loaded" || tk.SwapsOver {
			t.Errorf("%s: the card says %q, over %v", status, swapStates(tk), tk.SwapsOver)
		}
		r.c.mu.Lock()
		r.c.nodes["n2"].LoadPrefs = nil // the Unload button
		r.c.mu.Unlock()
		r.pass(t, time.Now())
		if swapStates(tk) != "kept kept" || tk.SwapsOver != over {
			t.Errorf("%s: the card says %q, over %v", status, swapStates(tk), tk.SwapsOver)
		}
	}
}

// The check leaves the card alone while a run is under way, while the model is being put back (the loan may be off
// already), and when a new run has begun since it looked.
func TestTheCardIsNotSettledUnderARunOrAPutBack(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", State: "loaded"})
	run := make(chan struct{})
	tk.mu.Lock()
	tk.done = run
	tk.mu.Unlock()
	r.pass(t, time.Now()) // the node carries no loan at all
	if swapStates(tk) != "loaded" {
		t.Errorf("under a run: %q", swapStates(tk))
	}
	close(run)
	r.c.settleSwapsOf(tk, nil, false, time.Now()) // decided on for an earlier run
	if swapStates(tk) != "loaded" {
		t.Errorf("for an earlier run: %q", swapStates(tk))
	}
	r.c.mu.Lock()
	r.c.liveLocked("n1").loanBack = []string{"t1"}
	r.c.mu.Unlock()
	r.c.loanPass(time.Now())
	if swapStates(tk) != "loaded" {
		t.Errorf("during the put-back: %q", swapStates(tk))
	}
	r.c.mu.Lock()
	r.c.liveLocked("n1").loanBack = nil
	r.c.mu.Unlock()
	r.pass(t, time.Now())
	if swapStates(tk) != "kept" {
		t.Errorf("after it: %q", swapStates(tk))
	}
}

// After a restart no node has reported yet. A load that was under way is not called failed before its node could say
// what became of it.
func TestALoadUnderWayAtARestartIsDecidedByTheNode(t *testing.T) {
	restarted := func(t *testing.T, status string) (*loanRig, *Task, time.Time) {
		r := newLoanRig(t, map[string]string{"n1": "own"})
		tk := r.task(t, "t1", status, ModelSwap{Node: "n1", Model: "task-model", State: "loading"})
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "task-model", Loan: &TaskLoan{Task: "t1", Model: "task-model", Prev: &ModelLoad{Name: "own", Ctx: 8192}, At: time.Now(), Sent: true}}
		r.c.mu.Lock()
		r.c.liveLocked("n1").conn, r.c.liveLocked("n1").hb = nil, nil
		r.c.mu.Unlock()
		r.c.loansAtStart()
		r.pass(t, r.c.loanStart)
		if swapStates(tk) != "loading" {
			t.Fatalf("%s: before the node is back the card says %q", status, swapStates(tk))
		}
		return r, tk, r.c.loanStart
	}
	back := func(r *loanRig, since time.Time, model string) {
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		r.c.liveLocked("n1").conn = &nodeConn{since: since}
		r.c.liveLocked("n1").hb = &Heartbeat{LoadedModel: model, recv: since.Add(time.Second)}
	}
	t.Run("it finished the load", func(t *testing.T) {
		r, tk, start := restarted(t, "interrupted")
		back(r, start, "task-model")
		r.pass(t, start.Add(2*time.Second))
		if swapStates(tk) != "loaded" {
			t.Errorf("the card: %q", swapStates(tk))
		}
	})
	t.Run("it did not", func(t *testing.T) {
		r, tk, start := restarted(t, "interrupted")
		back(r, start, "")
		r.pass(t, start.Add(2*time.Second))
		if swapStates(tk) != "loading" {
			t.Errorf("a node that has only just connected: %q", swapStates(tk))
		}
		r.c.setNodeOp("n1", OpStatus{Op: "model.verify", Target: "task-model", State: "verifying"})
		r.pass(t, start.Add(modelBackWait+time.Second))
		if swapStates(tk) != "loading" {
			t.Errorf("a node still at work on it: %q", swapStates(tk))
		}
		r.c.setNodeOp("n1", OpStatus{Op: "model.load", Target: "task-model", State: "failed"})
		r.pass(t, start.Add(modelBackWait+time.Second))
		if swapStates(tk) != "failed" {
			t.Errorf("after it said so: %q", swapStates(tk))
		}
	})
	t.Run("the task went on first", func(t *testing.T) {
		r, tk, start := restarted(t, "running")
		run := make(chan struct{})
		tk.mu.Lock()
		tk.done = run
		tk.mu.Unlock()
		r.pass(t, start.Add(time.Hour))
		if swapStates(tk) != "loading" {
			t.Errorf("under a run, node away: %q", swapStates(tk))
		}
		back(r, start, "task-model")
		r.pass(t, start.Add(2*time.Second))
		if swapStates(tk) != "loaded" {
			t.Errorf("under a run, load finished: %q", swapStates(tk))
		}
		close(run)
	})
	t.Run("stopped before it is known", func(t *testing.T) {
		r, tk, start := restarted(t, "interrupted")
		setStatus(tk, "cancelled")
		r.c.settleSwaps(tk)
		if swapStates(tk) != "loading" || !tk.SwapsOver {
			t.Errorf("the card %q; Try again picks models: %v", swapStates(tk), tk.SwapsOver)
		}
		back(r, start, "task-model")
		r.pass(t, start.Add(2*time.Second))
		if swapStates(tk) != "loaded" || tk.SwapsOver {
			t.Errorf("then: %q, over %v", swapStates(tk), tk.SwapsOver)
		}
	})
}

// The plan and the joining are one step under c.mu: a put-back that began since the task last looked makes the task
// wait and plan again, and none can begin between the two.
func TestATaskPlansAndJoinsInOneStep(t *testing.T) {
	r := newLoanRig(t, map[string]string{"n1": "own"})
	r.task(t, "a", "done")
	r.borrow(t, "n1", "task-model", "a")
	b := r.task(t, "b", "running")
	mark := func(tasks []string) {
		r.c.mu.Lock()
		r.c.liveLocked("n1").loanBack = tasks
		r.c.mu.Unlock()
	}
	mark([]string{"a"})
	if _, kept, ok := r.c.planTaskModels(b, true); ok || kept != nil || r.loan("n1").names("b") {
		t.Fatalf("planned during a put-back: %v, %v, note %+v", ok, kept, r.loan("n1"))
	}
	if _, kept, ok := r.c.planTaskModels(b, false); !ok || len(kept) != 1 || r.loan("n1").names("b") {
		t.Errorf("the preview on the plan card: %v, %v, note %+v", ok, kept, r.loan("n1"))
	}
	mark(nil)
	r.c.mu.Lock()
	r.c.nodes["n1"].LoadPrefs.Loan.At = time.Now().Add(time.Minute) // as with a clock that has not moved on since the load
	r.c.mu.Unlock()
	seen := *r.loan("n1") // a check has listed the loan and found it due
	if _, kept, ok := r.c.planTaskModels(b, true); !ok || len(kept) != 1 || !r.loan("n1").names("b") || !r.loan("n1").At.After(seen.At) {
		t.Fatalf("not joined: %v, %v, note %+v", ok, kept, r.loan("n1"))
	}
	r.c.loanStep("n1", seen, true, false, time.Now().Add(time.Hour))
	if busy, _ := r.c.loansBusy("a", true); busy || len(r.ran()) != 1 {
		t.Errorf("the model was taken from under the plan: %v", r.ran())
	}
}
