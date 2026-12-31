package main

// Per-node models for tasks. When the owner approves a plan with "Pick models
// for each node" on, the controller loads the best-fit model (best_fit.go) on
// each node that allows it (NodeRec.TaskModels) before any subtask starts, and
// puts each node's previous model back when the task has ended. A failed load
// leaves the node on its current model; the task carries on with what is
// loaded. Models are only switched before work starts, never during a subtask.
// What a node ran before is written into the node's own saved record when the
// load starts, and putting it back is the work of task_loans.go.
//
// pickTaskModels is pure so the choice can be tested without a cluster.

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"sync"
	"time"
)

// defaultModelCapGB is the most a task may download for its models unless
// the owner sets another cap on the plan card.
const defaultModelCapGB = 60

// taskModelWait is how long a task waits for its model loads before it starts
// with whatever is loaded.
const taskModelWait = 3 * time.Hour

// How long a load waits for other tasks' calls on the node to end: before a
// task starts (then the node keeps its model) and when putting a model back.
const restoreFreeWait = 30 * time.Minute

// prepareFreeWait is a variable so that tests need not wait.
var prepareFreeWait = 10 * time.Minute

// ModelSwap is one model change a task made (or proposes) on one node.
type ModelSwap struct {
	Node     string     `json:"node"`
	NodeName string     `json:"node_name,omitempty"`
	Model    string     `json:"model"`
	Label    string     `json:"label,omitempty"`
	Bytes    int64      `json:"bytes"`
	Download bool       `json:"download"` // not on the node yet
	Prev     string     `json:"prev,omitempty"`
	PrevLoad *ModelLoad `json:"prev_load,omitempty"` // how the previous model was loaded, for the restore
	State    string     `json:"state,omitempty"`     // "" (proposed) | loading | loaded | failed | restored | kept
	Error    string     `json:"error,omitempty"`
	Skip     string     `json:"skip,omitempty"` // why the node keeps its model (preview only)
}

// pickCand is what pickTaskModels knows about one node.
type pickCand struct {
	Node      string
	OptIn     bool
	Busy      bool   // pooled, a helper, already setting up a model
	Current   string // loaded model, "" if none
	CurBytes  int64
	Best      string // best-fit pick, "" if none
	BestBytes int64
	OnNode    bool // the pick's files are already on the node
}

// pickTaskModels chooses which nodes switch model for a task with work
// subtasks. A node switches only when it opted in, is free, has a pick that
// differs from (and is not smaller than) what it has loaded. The biggest
// picks come first, at most one node per subtask, and downloads stop at the
// cap. Returns the swaps and, for the preview, why each other node keeps its
// model.
func pickTaskModels(cands []pickCand, work int, capBytes int64) (swaps []ModelSwap, kept []ModelSwap) {
	sorted := append([]pickCand(nil), cands...)
	sort.SliceStable(sorted, func(i, j int) bool {
		if sorted[i].BestBytes != sorted[j].BestBytes {
			return sorted[i].BestBytes > sorted[j].BestBytes
		}
		return sorted[i].Node < sorted[j].Node
	})
	var downloaded int64
	used := 0
	keep := func(c pickCand, why string) {
		kept = append(kept, ModelSwap{Node: c.Node, Model: c.Current, Prev: c.Current, Skip: why})
	}
	for _, c := range sorted {
		switch {
		case !c.OptIn:
			keep(c, "not allowed to change model")
		case c.Busy:
			keep(c, "busy setting up or pooling a model")
		case c.Best == "":
			keep(c, "no model fits")
		case c.Best == c.Current:
			keep(c, "already has the best model")
		case c.Current != "" && c.BestBytes <= c.CurBytes:
			keep(c, "its model is already as big")
		case used >= work:
			keep(c, "not needed: fewer subtasks than nodes")
		case !c.OnNode && capBytes > 0 && downloaded+c.BestBytes > capBytes:
			keep(c, "download would pass the cap")
		default:
			if !c.OnNode {
				downloaded += c.BestBytes
			}
			used++
			swaps = append(swaps, ModelSwap{Node: c.Node, Model: c.Best, Bytes: c.BestBytes, Download: !c.OnNode, Prev: c.Current})
		}
	}
	return swaps, kept
}

// helperNodesLocked are nodes lending their memory to another node's model.
func (c *Controller) helperNodesLocked() map[string]bool {
	h := map[string]bool{}
	for _, n := range c.nodes {
		for _, id := range n.Pool {
			h[id] = true
		}
	}
	return h
}

// taskModelPlan works out the swaps for a task now. c.mu must not be held.
func (c *Controller) taskModelPlan(t *Task) (swaps, kept []ModelSwap) {
	swaps, kept, _ = c.planTaskModels(t, false)
	return swaps, kept
}

// planTaskModels is taskModelPlan. With join the plan is about to be used: the task joins the loans of the nodes it
// leaves as they are (joinLoansLocked) under the same lock as the look at them, so that no put-back can begin in
// between and take a model the plan counts on. ok is false, and nothing is planned, while one is under way.
func (c *Controller) planTaskModels(t *Task, join bool) (swaps, kept []ModelSwap, ok bool) {
	t.mu.Lock()
	work := 0
	if t.Plan != nil {
		work = len(t.Plan.Subtasks)
	}
	label := t.NodeLabel
	capGB := t.ModelCapGB
	t.mu.Unlock()
	if capGB <= 0 {
		capGB = defaultModelCapGB
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if join {
		for _, lv := range c.lives {
			if lv.loanBack != nil {
				return nil, nil, false
			}
		}
	}
	helpers := c.helperNodesLocked()
	var cands []pickCand
	labels := map[string]string{}
	for id, n := range c.nodes {
		if c.peekLiveLocked(id).conn == nil || (label != "" && !hasLabel(n.Labels, label)) {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		pc := pickCand{Node: id, OptIn: n.taskModelsOn(), Busy: c.setupOnLocked(id) || len(n.Pool) > 0 || helpers[id]}
		if hb != nil && (hb.Paused || hb.GPUYielding || hb.Engine != "") {
			pc.Busy = true // a game has its GPU, or an attached server's model cannot be swapped, and a vLLM model is loaded by hand
		}
		if hb != nil {
			pc.Current = hb.LoadedModel
			if !c.manualOnlyLocked(hb.LoadedModel) { // the task does not use such a model, however big it is
				pc.CurBytes = c.loadedModelBytesLocked(id)
			}
		}
		if pc.OptIn && !pc.Busy {
			opts, _ := c.loadOptionsFor(id, 3)
			rank := 0
			for _, o := range opts {
				if o.Rank > 0 && !o.other && (rank == 0 || o.Rank < rank) {
					rank = o.Rank
					pc.Best, pc.BestBytes, pc.OnNode = o.Name, o.Bytes, o.OnNode
					labels[o.Name] = o.Label
				}
			}
		}
		cands = append(cands, pc)
	}
	swaps, kept = pickTaskModels(cands, work, int64(capGB*(1<<30)))
	for i := range swaps {
		s := &swaps[i]
		s.NodeName, s.Label = c.nodeLabelLocked(s.Node), labels[s.Model]
		if n := c.nodes[s.Node]; n != nil && n.LoadPrefs != nil && n.LoadPrefs.Name == s.Prev {
			pl := *n.LoadPrefs
			pl.Loan = nil
			s.PrevLoad = &pl
		}
	}
	for i := range kept {
		kept[i].NodeName = c.nodeLabelLocked(kept[i].Node)
	}
	if join {
		c.joinLoansLocked(t.ID, kept) // a node left as it is may run an earlier task's model: this task works with it too
	}
	return swaps, kept, true
}

// nodeLabelLocked is the node's display name. c.mu must be held.
func (c *Controller) nodeLabelLocked(id string) string {
	if n := c.nodes[id]; n != nil && n.Name != "" {
		return n.Name
	}
	return id
}

// handleTaskModelPlan shows the plan card what "Pick models for each node"
// would do right now.
func (c *Controller) handleTaskModelPlan(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	swaps, kept := c.taskModelPlan(t)
	if swaps == nil {
		swaps = []ModelSwap{}
	}
	if kept == nil {
		kept = []ModelSwap{}
	}
	writeJSON(w, 200, map[string]any{"swaps": swaps, "kept": kept, "default_cap_gb": defaultModelCapGB})
}

// prepareTaskModels loads the chosen models before the task's work starts.
// It does nothing unless the task asked for it, and nothing again on a resume
// (the swaps are saved with the task). A run after the previous models were put
// back (Try again, Redo, Re-run) loads them again.
func (c *Controller) prepareTaskModels(ctx context.Context, t *Task) {
	// A put-back that began just before this run was started is waited for: the node's model is on its way out,
	// and what the run finds after it decides whether it picks again. A task that picks models waits for a put-back
	// on any node: it plans with what the nodes run, and a node in the middle of one still reports the model that goes.
	t.mu.Lock()
	picks := t.AutoModels && (t.ModelSwaps == nil || t.SwapsOver)
	t.mu.Unlock()
	if busy, _ := c.loansBusy(t.ID, picks); busy {
		t.logf("info", "Waiting: a node's previous model is being put back; this run picks its models after that.")
	}
	for busy, _ := c.loansBusy(t.ID, picks); busy && ctx.Err() == nil; busy, _ = c.loansBusy(t.ID, picks) {
		select {
		case <-ctx.Done():
		case <-time.After(200 * time.Millisecond):
		}
	}
	_, back := c.loansBusy(t.ID, false) // a put-back that did not work: the node may run nothing, so this run picks again
	t.mu.Lock()
	want := t.AutoModels && (t.ModelSwaps == nil || t.SwapsOver || back)
	t.mu.Unlock()
	if !want {
		return
	}
	swaps, _, ok := c.planTaskModels(t, true)
	for ; !ok; swaps, _, ok = c.planTaskModels(t, true) { // a put-back that began since the wait above
		select {
		case <-ctx.Done():
			return
		case <-time.After(200 * time.Millisecond):
		}
	}
	held := c.loanSwapsOf(t.ID, swaps) // nodes that still run a model of an earlier round of this task: they stay on the card
	t.mu.Lock()
	t.ModelSwaps, t.SwapsOver = append(append([]ModelSwap{}, swaps...), held...), false
	t.saveLocked()
	t.mu.Unlock()
	if len(swaps) == 0 {
		t.logf("info", "Pick models for each node: every node keeps its model.")
		return
	}
	wctx, cancel := context.WithTimeout(ctx, taskModelWait)
	defer cancel()
	var wg sync.WaitGroup
	for i := range swaps {
		i := i
		s := swaps[i]
		what := "Loading"
		if s.Download {
			what = fmt.Sprintf("Downloading %s and loading", humanBytes(s.Bytes))
		}
		t.logf("info", "%s %s on %s for this task.", what, s.Model, c.nodeLabel(s.Node))
		c.setSwapState(t, i, "loading", "")
		wg.Add(1)
		go func() {
			defer wg.Done()
			err := c.loadForTask(wctx, s.Node, s.Model, t.ID)
			if err != nil {
				if ctx.Err() != nil {
					return
				}
				t.logf("warn", "Could not load %s on %s (%v); it keeps its current model.", s.Model, c.nodeLabel(s.Node), err)
				c.setSwapState(t, i, "failed", err.Error())
				return
			}
			t.logf("info", "Loaded %s on %s.", s.Model, c.nodeLabel(s.Node)) // also a sign of life after a long download (tasks_stalled.go)
			c.setSwapState(t, i, "loaded", "")
			c.recordPlace(PlaceEvent{Node: s.Node, Action: "load", Model: s.Model, Label: s.Label, Prev: s.Prev, Task: t.ID, Why: "for {task}"})
		}()
	}
	wg.Wait()
}

// swapsOver reports whether no model is on a node for the task any more.
func swapsOver(swaps []ModelSwap) bool {
	for _, s := range swaps {
		if s.State != "restored" && s.State != "kept" && s.State != "failed" {
			return false
		}
	}
	return true
}

func (c *Controller) setSwapState(t *Task, i int, state, errText string) {
	t.mu.Lock()
	if i < len(t.ModelSwaps) {
		t.ModelSwaps[i].State, t.ModelSwaps[i].Error = state, errText
		t.saveLocked()
	}
	t.mu.Unlock()
}

func orNothing(s string) string {
	if s == "" {
		return "no model"
	}
	return s
}

// loadForTask gets a model into the library if needed (catalog models are
// added with direct storage: the node downloads them) and loads it.
// task is the task the model is for ("" for a chat or a placement): the node is then on loan to it (task_loans.go).
func (c *Controller) loadForTask(ctx context.Context, id, name, task string) error {
	// What a person loads on the node from here on stays, also while the model is still fetched for the library.
	ctx = context.WithValue(ctx, sinceHandKey{}, planNote{hand: c.handSeq(id), auto: task != ""})
	if err := c.ensureInLibrary(ctx, name); err != nil {
		return err
	}
	c.mu.Lock()
	m := c.models[name]
	c.mu.Unlock()
	if m == nil {
		return errors.New("the model is not in the library: add it on the Models page")
	}
	if task != "" && c.isManualOnly(name) {
		return errManualOnly
	}
	ml := ModelLoad{Name: name, Ctx: m.Ctx}
	if task != "" {
		ml.Loan = &TaskLoan{Task: task}
	}
	return c.loadWithPrefs(ctx, id, ml, prepareFreeWait)
}

// A load refused because the node was taken by something else: nothing was tried.
var (
	errNodeStayedBusy = errors.New("the node stayed busy with other work")
	errNodeSettingUp  = errors.New("the node is already setting up a model")
)

// errChangedByHand: a person loaded or unloaded a model on the node after this load was planned. Theirs stays.
var errChangedByHand = errors.New("somebody loaded or unloaded a model on the node meanwhile")

// sinceHandKey carries a planNote: the node's count of a person's changes (handSeq) at the time a load was planned.
type sinceHandKey struct{}

// planNote is what a load was planned with. auto: no person chose the node, so the load is given up when the node
// stops taking work while the load waits for it.
type planNote struct {
	hand int
	auto bool
}

// errNodeRests: the node was paused, or gave its card away, while a load nobody pressed waited for it.
var errNodeRests = errors.New("the node was paused meanwhile")

// noTurn reports whether a load ended without saying anything about the model: the node was taken by something
// else, or a person changed its model.
func noTurn(err error) bool {
	return errors.Is(err, errNodeSettingUp) || errors.Is(err, errNodeStayedBusy) || errors.Is(err, errChangedByHand) || errors.Is(err, errNodeRests)
}

// loadWithPrefs runs a load the way the Load button does and waits for it. With ml.Loan set it is a task's load, a
// request's that borrows the node (Task loanRequest), or the put-back after one (task_loans.go); any other load ends
// a loan the node was on, because it replaces the node's saved load settings, which is where the loan is written.
//
// It is never the Load button itself: a person who loads or unloads a model on the node while this one waits or runs
// wins (errChangedByHand, pipeline.gives). That holds for Undo and Pick best for the whole cluster too, which come
// through here: the later choice of a person is the one that stays.
func (c *Controller) loadWithPrefs(ctx context.Context, id string, ml ModelLoad, freeWait time.Duration) error {
	note, planned := ctx.Value(sinceHandKey{}).(planNote)
	if !planned {
		note = planNote{hand: c.handSeq(id), auto: ml.Loan != nil && !ml.Loan.Back}
	}
	hand := note.hand
	// Wait for calls running on the node (other tasks) to end; once the
	// pipeline is set the node takes no new work until the load is done.
	// It stands in line for that (fairline.go), or on a busy cluster the node would never be found free: nobody behind it
	// starts a call there meanwhile, and it does not jump ahead of those who came first.
	spot := c.line.join(lineUser(ctx))
	defer c.leaveLine(spot)
	c.line.want(spot, []string{id})
	deadline := time.Now().Add(freeWait)
	for {
		woke := c.nodeWake.wait()
		blocked := c.line.blocked(spot, id) // before c.mu: the line's lock is never taken under it
		c.mu.Lock()
		if c.peekLiveLocked(id).reserved == 0 && !blocked || time.Now().After(deadline) || ctx.Err() != nil {
			break
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
		case <-woke:
		case <-time.After(time.Second):
		}
	}
	// c.mu is held here.
	if c.peekLiveLocked(id).reserved > 0 {
		c.mu.Unlock()
		return errNodeStayedBusy
	}
	if ctx.Err() != nil {
		c.mu.Unlock()
		return ctx.Err()
	}
	pctx, cancel := context.WithCancel(ctx)
	p := newPipeline(cancel)
	p.gives = true
	n := c.nodes[id]
	m := c.models[ml.Name]
	switch {
	case n == nil || c.peekLiveLocked(id).conn == nil:
		c.mu.Unlock()
		cancel()
		return errors.New(msgNodeOffline)
	case c.peekLiveLocked(id).hand != hand:
		c.mu.Unlock()
		cancel()
		return errChangedByHand
	case note.auto && c.peekLiveLocked(id).hb != nil && (c.peekLiveLocked(id).hb.Paused || c.peekLiveLocked(id).hb.GPUYielding):
		c.mu.Unlock()
		cancel()
		return errNodeRests // it takes no work now: no model either (the wait above can be minutes)
	case c.setupOnLocked(id):
		c.mu.Unlock()
		cancel()
		return errNodeSettingUp
	case !c.canLoadOnLocked(m, id):
		c.mu.Unlock()
		cancel()
		return fmt.Errorf("%s is not ready in the library: check its download on the Models page", ml.Name)
	case c.otherCopyLocked(id, m) || c.otherCopyLocked(id, c.models[ml.Draft]): // before anything changes on the node or in its record
		name := ml.Name
		if !c.otherCopyLocked(id, m) {
			name = ml.Draft
		}
		label := c.nodeLabelLocked(id)
		c.mu.Unlock()
		cancel()
		return otherCopyErr(label, name)
	}
	if ml.Ctx <= 0 {
		ml.Ctx = m.Ctx
	}
	if ml.Loan != nil {
		if ml.Loan.Back {
			if !sameLoan(n.LoadPrefs, ml.Loan) { // somebody changed the node since the put-back was decided: it is theirs now
				c.mu.Unlock()
				cancel()
				return errLoanGone
			}
		} else if ml.Loan.Task == loanRequest {
			var home *ModelLoad
			if ml.Loan, home = c.borrowLocked(id, ml.Name); home != nil {
				ml = *home // its own model again, as it ran it before it was borrowed
			}
		} else {
			ml.Loan = c.newLoanLocked(id, ml.Loan.Task, ml.Name)
		}
	}
	c.pipelines[id] = p
	before := n.LoadPrefs
	p.before = before
	prefs := ml
	n.LoadPrefs = &prefs
	c.saveNodesLocked()
	c.mu.Unlock()
	c.leaveLine(spot)
	defer c.endPipeline(id, p)
	if ml.Loan != nil {
		c.nodesSavedNow() // on disk before the node hears of the load: a loan that a crash loses leaves the model there for good
	}
	run := c.loadPipeline
	if c.pipelineStub != nil {
		run = c.pipelineStub
	}
	err := run(pctx, id, ml)
	c.giveBackLoan(id, p, before, &prefs, err)
	if err != nil && ctx.Err() == nil && c.handSeq(id) != hand {
		// A person's Load or Unload ended it (pipeline.gives). That says nothing about the model, and the node's
		// progress on the page is the person's load now.
		return fmt.Errorf("%w: %s was not loaded there", errChangedByHand, ml.Name)
	}
	if err != nil && pctx.Err() == nil {
		c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "failed", Error: explainErr(err)})
	}
	return err
}

// unloadUndone unloads a model whose automatic load a person undid (handlePlacementUndo), and keeps the lineup from
// loading it there again.
func (c *Controller) unloadUndone(ev *PlaceEvent) error {
	id := ev.Node
	for deadline := time.Now().Add(restoreFreeWait); ; time.Sleep(time.Second) {
		c.mu.Lock()
		busy := c.peekLiveLocked(id).reserved > 0
		c.mu.Unlock()
		if !busy {
			break
		}
		if time.Now().After(deadline) {
			return errNodeStayedBusy
		}
	}
	c.mu.Lock()
	if err := c.undoRefusedLocked(ev); err != nil { // looked at again: the wait may have been long
		c.mu.Unlock()
		return err
	}
	n, lv := c.nodes[id], c.liveLocked(id)
	if lv.unloading != nil {
		c.mu.Unlock()
		return errNodeSettingUp
	}
	was := &unloadedNode{hand: lv.hand, prefs: n.LoadPrefs, due: n.LoadDue, noted: []string{ev.Model}} // (no pool: undoRefusedLocked)
	lv.unloading = was
	n.LoadPrefs = nil
	c.saveNodesLocked()
	c.noteUndoneLocked(id, ev.Model) // before the node hears of it: the lineup may look at any moment
	c.mu.Unlock()
	err := c.tellNode(id, "model.unload", struct{}{})
	c.endUnload(id, was, err == nil)
	return err
}

// ensureInLibrary adds a catalog model to the library (direct storage) and
// waits until its files are resolved.
func (c *Controller) ensureInLibrary(ctx context.Context, name string) error {
	c.mu.Lock()
	m := c.models[name]
	if m == nil || m.Status == "failed" {
		ce := catalogEntry(name)
		if ce == nil {
			c.mu.Unlock()
			return fmt.Errorf("%s is neither in the library nor in the catalog", name)
		}
		m = modelFromCatalog(ce, "direct")
		c.models[name] = m
		c.startModelWorkLocked(m)
	}
	c.mu.Unlock()
	for {
		c.mu.Lock()
		st, e := m.Status, m.Error
		c.mu.Unlock()
		switch st {
		case "ready":
			return nil
		case "failed":
			return fmt.Errorf("adding %s to the library failed: %s", name, e)
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Second):
		}
	}
}

func catalogEntry(id string) *CatalogEntry {
	cat := catalogNow()
	for i := range cat {
		if cat[i].ID == id {
			return &cat[i]
		}
	}
	return nil
}

// modelFromCatalog is a new library record for a catalog entry.
func modelFromCatalog(ce *CatalogEntry, storage string) *ModelRec {
	m := &ModelRec{Added: time.Now(), Ctx: ce.Ctx, Storage: storage, Name: ce.ID, Label: ce.Label, Repo: ce.Repo}
	m.HFFiles = append([]string{}, ce.Files...)
	if ce.MMProj != "" {
		m.HFFiles = append(m.HFFiles, ce.MMProj)
	}
	return m
}

// runWithTaskModels runs the task's execution phase between loading its
// models and the point where the previous ones may go back. They only go back once
// the task has ended (done, failed or cancelled): a task paused for an answer, or
// stopped by a controller restart, keeps its models for when it goes on.
func (c *Controller) runWithTaskModels(ctx context.Context, t *Task) {
	if c.holdForProject(t) {
		return
	}
	c.prepareTaskModels(ctx, t)
	if c.handOver(ctx, t) {
		c.executeTask(ctx, t)
	}
	over := func() bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		return taskEnded(t.Status) || t.deleted // a deleted task keeps the status it had
	}
	if ctx.Err() != nil { // a cancel may mark the task cancelled a moment later; a delete waits for this to return
		for end := time.Now().Add(2 * time.Second); !over() && time.Now().Before(end); {
			time.Sleep(50 * time.Millisecond)
		}
	}
	if over() {
		c.settleSwaps(t) // the put-back itself starts once this run has ended (loanPass, woken by startTask)
	}
}

func taskEnded(status string) bool {
	switch status {
	case "done", "failed", "cancelled":
		return true
	}
	return false
}
