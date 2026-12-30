package main

// Nodes on loan to a task. When a task loads a model on a node (tasks_models.go), the node's saved load settings
// get a note: which task the model is for and what the node ran before (TaskLoan, in NodeRec.LoadPrefs.Loan, saved
// in nodes.json). That note is the only thing a put-back goes by:
//
//   - Every other load or unload replaces or clears the node's load settings (the Load and Unload buttons, a chat
//     that loads a model, hands-off placement, pooling, an attached server), and the note goes with them. So a model
//     somebody else asked for is never taken for the task's, even when it has the same name, and no code path has to
//     remember to say so.
//   - The note outlives the controller and the task: a restart, a deleted task, a follow-up plan that clears the
//     task's own list (ModelSwaps, which is only what the card shows) all leave it where it is.
//   - A node holds one note. A second task that changes the node's model takes over the first one's "before", so
//     the node goes back to what it ran before any task, in one load.
//
// loanPass is the one place a model is put back. It looks at every note twice a minute and when a task ends, and
// puts a node's previous model back once the task has ended or is gone, the node is connected and has reported, and
// nobody is using it. Until then it leaves the node alone and looks again, so a node that was offline, busy or
// still starting gets its turn later. Whatever cannot be told apart safely ends with the note taken off and the
// model left loaded. Nodes need nothing new for this: it reads the loaded model from their heartbeats and sends
// the same load and unload messages as ever.

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"
)

// TaskLoan says a node runs a model for a task, and what goes back when the task no longer needs it.
type TaskLoan struct {
	Task  string `json:"task"`
	Model string `json:"model"` // what the task loaded
	// Was are the earlier loans of this node that this one took over, newest first: a later load that never got as
	// far as the node (a failed download) leaves an earlier task's model running, and that task may still need it.
	// The node goes back only when every task named here has ended.
	Was  []LoanWas  `json:"was,omitempty"`
	Prev *ModelLoad `json:"prev,omitempty"` // what the node ran before any task changed it; nil: no model
	At   time.Time  `json:"at"`             // when the task's load started
	// Due is when the task was first found to need the model no longer; zero while it still does.
	Due time.Time `json:"due"`
	// Sent: a load of a task's model was sent to the node under this loan or one it took over. Without it nothing
	// can still arrive there. With it, a node that reports its previous model may only not have got to the load
	// yet: it checks the file first, for minutes.
	Sent bool `json:"sent,omitempty"`
	// Back: the load settings this note is in are already Prev's, and its load is under way or was cut off.
	// Tries counts those loads, Tried is when the last one started.
	Back  bool      `json:"back,omitempty"`
	Tries int       `json:"tries,omitempty"`
	Tried time.Time `json:"tried"`
}

// LoanWas is an earlier loan of a node, taken over by a later one.
type LoanWas struct {
	Task  string `json:"task"`
	Model string `json:"model"`
}

// These are variables so that tests need not wait.
var (
	loanTick   = 30 * time.Second   // how often the notes are looked at when nothing wakes the check
	loanQuiet  = 10 * time.Minute   // a node used since the task ended keeps the model until it was left alone this long
	loanExpiry = 7 * 24 * time.Hour // a model that could not go back for this long stays
	loanRetry  = 5 * time.Minute    // between two tries to load the previous model
	loanTries  = 3                  // tries to load the previous model before the node is left as it is
	loanUnload = 30 * time.Second   // how long an unload waits for the node to report that it runs no model
)

var errLoanGone = errors.New("the node's model was changed meanwhile")

// sameLoan reports whether the load settings still carry this loan.
func sameLoan(prefs *ModelLoad, ln *TaskLoan) bool {
	return prefs != nil && prefs.Loan != nil && ln != nil &&
		prefs.Loan.Task == ln.Task && prefs.Loan.Model == ln.Model && prefs.Loan.At.Equal(ln.At)
}

// newLoanLocked is the note for a task's load that is about to start on a node. c.mu must be held.
func (c *Controller) newLoanLocked(id, task, model string) *TaskLoan {
	ln := &TaskLoan{Task: task, Model: model, At: time.Now()}
	n := c.nodes[id]
	cur := ""
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		cur = hb.LoadedModel
	}
	hb := c.peekLiveLocked(id).hb
	switch old := n.LoadPrefs; {
	case old != nil && old.Loan != nil:
		// Already on loan, to this task or another: what the node goes back to stays what it ran before any task.
		if old.Loan.Prev != nil {
			p := *old.Loan.Prev
			ln.Prev = &p
		}
		ln.Sent = old.Loan.Sent
		for _, w := range old.Loan.all() {
			if (w.Task != task || w.Model != model) && len(ln.Was) < 8 {
				ln.Was = append(ln.Was, w)
			}
		}
	case old != nil && old.Name == cur && cur != "":
		p := *old
		ln.Prev = &p
	case c.stillLoadingLocked(id):
		// The node is on its way to its load settings, and still names the model from before (load_due.go).
		p := *old
		ln.Prev = &p
	case c.reportIsOldLocked(id):
		// A setup has ended there since the node last reported, so the model it names is the one from before: its
		// settings are the newer word. (A person loaded a model, a task took the node seconds later, and the node
		// went back to the model the person had replaced.)
		p := *old
		ln.Prev = &p
	case cur != "":
		ln.Prev = &ModelLoad{Name: cur}
	case old != nil && (hb == nil || c.modelComingBackLocked(id, time.Now()) != "" || c.opUnderWayLocked(id, old.Name)):
		// No model reported, by a node that has not reported at all, has only just connected, or is at work on the
		// model of its load settings (checking the file of a big model takes minutes): it is still loading that
		// model again, and that is what goes back. A node that has been up for a while
		// and runs nothing had none, whatever its settings say (a load that failed leaves them behind).
		p := *old
		ln.Prev = &p
	}
	return ln
}

// opUnderWayLocked reports whether the node's last reported operation is about model and has not ended.
// c.mu must be held.
func (c *Controller) opUnderWayLocked(id, model string) bool {
	op := c.peekLiveLocked(id).op
	return op != nil && op.Target == model && op.State != "failed" && op.State != "done" && op.State != "ready"
}

// runs reports whether model is one a task put on the node under this loan or one it took over.
func (ln *TaskLoan) runs(model string) bool {
	for _, w := range ln.all() {
		if w.Model == model {
			return true
		}
	}
	return false
}

// names reports whether the loan, or one it took over, is the task's.
func (ln *TaskLoan) names(task string) bool {
	for _, w := range ln.all() {
		if w.Task == task {
			return true
		}
	}
	return false
}

// all is the loan and those it took over, as task and model.
func (ln *TaskLoan) all() []LoanWas {
	return append([]LoanWas{{ln.Task, ln.Model}}, ln.Was...)
}

// joinLoansLocked puts the task's name on the loans of nodes that its plan leaves as they are (kept, from taskModelPlan)
// and that run a model an earlier task loaded. Such a task loads nothing and so got no note of its own: once the
// earlier task had ended and the node was left alone for a while (the task waits for an answer, or for Resume), the
// node went back to its previous model, or to none, under a task that had planned with the one it found. The task
// is added to those the loan names, so the node goes back only when it has ended too. The loan stays that of the
// task that loaded the model, and so does the choice whether the model stays at the end. c.mu must be held.
func (c *Controller) joinLoansLocked(task string, kept []ModelSwap) {
	changed := false
	for _, k := range kept {
		n, hb := c.nodes[k.Node], c.peekLiveLocked(k.Node).hb
		if n == nil || n.LoadPrefs == nil || n.LoadPrefs.Loan == nil || hb == nil {
			continue
		}
		old, cur := n.LoadPrefs.Loan, hb.LoadedModel
		// Not while a load is under way there, or its previous model is on its way back (planTaskModels does not plan then).
		if cur == "" || !old.runs(cur) || old.names(task) || c.peekLiveLocked(k.Node).loanBack != nil || c.pipelines[k.Node] != nil || c.stillLoadingLocked(k.Node) {
			continue
		}
		ln := *old
		ln.Was = append([]LoanWas{{Task: task, Model: cur}}, old.Was...)
		// A new time: a check that listed the loan before this (loanPass) found it due, and must not act on that.
		ln.At, ln.Due = time.Now(), time.Time{}
		if !ln.At.After(old.At) { // two changes within one step of a coarse clock (Windows): At tells them apart
			ln.At = old.At.Add(time.Nanosecond)
		}
		if old.Back {
			// Between two tries to put the previous model back: the load settings are that model's, and the node
			// still runs the task's. They become the running model's again, as in endLoan.
			prefs := ModelLoad{Name: cur}
			if m := c.models[cur]; m != nil {
				prefs.Ctx = m.Ctx
			}
			n.LoadPrefs = &prefs
			ln.Back, ln.Tries, ln.Tried = false, 0, time.Time{}
		}
		n.LoadPrefs.Loan = &ln
		changed = true
	}
	if changed {
		c.saveNodesLocked()
	}
}

// loanSent notes, on disk, that a task's load is about to be sent to the node (loadPipeline calls it right before
// each send). From then on a node that still reports its previous model proves nothing. A put-back's own load
// does not count: it is the previous model that it sends. A person's load is no longer the controller's to finish (load_due.go).
func (c *Controller) loanSent(id string) {
	c.mu.Lock()
	if p := c.pipelines[id]; p != nil {
		p.told = true
	}
	n := c.nodes[id]
	mark := n != nil && n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && !n.LoadPrefs.Loan.Back && !n.LoadPrefs.Loan.Sent
	if mark {
		n.LoadPrefs.Loan.Sent = true
		c.saveNodesLocked()
	}
	if c.dropLoadDueLocked(id) {
		c.saveNodesLocked() // now, not soon
		mark = true
	}
	c.mu.Unlock()
	if mark {
		c.nodesSavedNow()
	}
}

// giveBackLoan puts a node's loan back after a load that was nobody's loan failed and left the loan behind. A
// person's load, or a chat's, replaces the load settings the loan is written in before the node has said whether it
// will do it. When it then does not happen (the node is answering a request, the download failed), the node may well
// still run the task's model, and without the loan it kept that model until somebody loaded another.
//
// Only when it is certain that the load will not arrive any more: the node was never told of it, or the node itself
// reported that it failed (a time limit or a dropped connection proves nothing). A report names only the model, so
// after a load of the same model as the settings from before, it may be an older load's: then nothing changes.
// written is what the load saved as the node's settings, before what they replaced. Whoever has changed them since,
// or started another setup, wins. loanPass then does what it does for any loan: it looks at what the node runs.
// Call it before the pipeline ends.
func (c *Controller) giveBackLoan(id string, p *pipeline, before, written *ModelLoad, err error) {
	if err == nil || before == nil || before.Loan == nil {
		return
	}
	c.mu.Lock()
	n := c.nodes[id]
	said := c.opResultLocked(id, "model.load", written.Name)
	final := !p.told || written.Name != before.Name && said != nil && said.State == "failed" && said.Error != opReplaced
	// A pool has its own way back (pool_retry.go), and its helpers have been changed for the new load already.
	if n == nil || c.pipelines[id] != p || n.LoadPrefs != written || written.Loan != nil || len(n.Pool) > 0 || !final {
		c.mu.Unlock()
		return
	}
	n.LoadPrefs = before // LoadDue is the pipeline's to clear (endPipeline): a closing controller keeps it
	ln := *before.Loan
	c.saveNodesLocked()
	c.mu.Unlock()
	c.loanStandsAgain(id, &ln)
}

// loanStandsAgain sets the tasks' cards right after a node's loan was given back: a look at them while it was gone
// (settleCards) wrote that the model stays.
func (c *Controller) loanStandsAgain(id string, ln *TaskLoan) {
	for _, w := range ln.all() {
		t := c.getTask(w.Task)
		if t == nil {
			continue
		}
		t.mu.Lock()
		hit := false
		for i := range t.ModelSwaps {
			if s := &t.ModelSwaps[i]; !t.deleted && s.Node == id && s.Model == w.Model && s.State == "kept" {
				s.State, s.Error, hit = "loaded", "", true
			}
		}
		if hit {
			t.SwapsOver = false
			t.saveLocked()
		}
		t.mu.Unlock()
	}
}

// endLoan makes the model a node runs for a task somebody's own: they asked for it by name and were told it is
// already loaded. Only when the node really reports a task's model and no load is under way there: while the
// task's load is still on its way the node reports its previous model, and the loan must stay.
func (c *Controller) endLoan(id string) {
	c.mu.Lock()
	n := c.nodes[id]
	hb := c.peekLiveLocked(id).hb
	if n == nil || n.LoadPrefs == nil || n.LoadPrefs.Loan == nil || hb == nil || c.pipelines[id] != nil || c.stillLoadingLocked(id) || !n.LoadPrefs.Loan.runs(hb.LoadedModel) {
		c.mu.Unlock()
		return
	}
	ln := *n.LoadPrefs.Loan
	if !ln.Back && hb.LoadedModel != ln.Model {
		// An earlier task's model runs, and the load of the task whose loan this is may still be on its way to the
		// node (stopped while the node checked the file): the loan stays, so that it is seen to.
		c.mu.Unlock()
		return
	}
	if ln.Back {
		// A put-back was tried and the task's model is still there: the load settings are the previous model's.
		// They become this model's; a put-back that waits finds the loan gone.
		prefs := ModelLoad{Name: hb.LoadedModel}
		if m := c.models[prefs.Name]; m != nil {
			prefs.Ctx = m.Ctx
		}
		n.LoadPrefs = &prefs
	} else {
		n.LoadPrefs.Loan = nil
	}
	c.saveNodesLocked()
	c.mu.Unlock()
	c.noteSwap(&ln, id, "kept", "", "", "")
}

// loansBusy reports whether a model is being put back right now on a node that is, or just was, on loan to the
// task (with any: on any node), and whether a put-back for the task was started and has not worked (yet).
func (c *Controller) loansBusy(task string, any bool) (busy, back bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, lv := range c.lives {
		busy = busy || any && lv.loanBack != nil
		for _, t := range lv.loanBack {
			busy = busy || t == task
		}
	}
	for _, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && n.LoadPrefs.Loan.names(task) {
			back = back || n.LoadPrefs.Loan.Back
		}
	}
	return busy, back
}

func (ln *TaskLoan) prevName() string {
	if ln.Prev == nil {
		return ""
	}
	return ln.Prev.Name
}

// loanSwapsOf lists, for the task's card, the nodes that still run a model for this task and are not in swaps: a
// new round's plan left them as they are.
func (c *Controller) loanSwapsOf(task string, swaps []ModelSwap) []ModelSwap {
	in := map[string]bool{}
	for _, s := range swaps {
		in[s.Node] = true
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []ModelSwap
	for id, n := range c.nodes {
		if n.LoadPrefs == nil || n.LoadPrefs.Loan == nil || in[id] {
			continue
		}
		ln := n.LoadPrefs.Loan
		for _, w := range ln.all() { // its own loan, or one it joined (joinLoansLocked)
			if w.Task == task && !ln.Back {
				out = append(out, ModelSwap{Node: id, NodeName: c.nodeLabelLocked(id), Model: w.Model, Prev: ln.prevName(), State: "loaded"})
				break
			}
		}
	}
	sortSwaps(out)
	return out
}

func sortSwaps(s []ModelSwap) {
	for i := 1; i < len(s); i++ {
		for j := i; j > 0 && s[j].Node < s[j-1].Node; j-- {
			s[j], s[j-1] = s[j-1], s[j]
		}
	}
}

// running reports whether a run of the task is under way.
func (t *Task) running() bool {
	t.mu.Lock()
	done := t.done
	t.mu.Unlock()
	return underWay(done)
}

// underWay reports whether the run that closes done has not ended.
func underWay(done chan struct{}) bool {
	if done == nil {
		return false
	}
	select {
	case <-done:
		return false
	default:
		return true
	}
}

// settleSwaps brings the task's list of model changes in line with the nodes, when no load of the task is under
// way any more (its run ended, it was stopped while it waited, the controller started). A change whose node no
// longer carries the task's loan has nothing left to put back: somebody changed the node, or an older Outpost
// loaded it and left no note. The others stay "loaded" until loanPass has put the node's model back.
func (c *Controller) settleSwaps(t *Task) {
	t.mu.Lock()
	run := t.done
	t.mu.Unlock()
	c.settleSwapsOf(t, run, false, time.Now())
}

// settleCards does that for every task with a change that is still open. The loan of such a task
// can go at any time, with no word to the task: whoever loads or unloads a model on the node replaces the load
// settings the loan is in. loanPass calls it, because nothing else looks at the card again after the task's run.
func (c *Controller) settleCards(now time.Time) {
	c.mu.Lock()
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		run, open := t.done, swapsOpen(t.ModelSwaps)
		t.mu.Unlock()
		if open {
			c.settleSwapsOf(t, run, underWay(run), now)
		}
	}
}

// swapsOpen reports whether the list has a change that is not settled yet.
func swapsOpen(swaps []ModelSwap) bool {
	return slices.ContainsFunc(swaps, func(s ModelSwap) bool { return s.State == "loading" || s.State == "loaded" })
}

// settleSwapsOf is settleSwaps for a task whose last run was run (Task.done). It does nothing once a newer run has
// begun: that one may be loading models, and settles the list when it ends.
//
// A load that was under way when the controller ended may have gone on without it, and only the node can say what
// became of it. So it stays "loading" until the node has reported and settled (loadUnknownLocked). live is for a run
// that is still under way: then only a load the node has finished is written, for a task that went on after a restart
// before that was known. The rest is the run's own, or is settled when it ends.
func (c *Controller) settleSwapsOf(t *Task, run chan struct{}, live bool, now time.Time) {
	type on struct {
		model   string
		cur     string
		unknown bool
	}
	c.mu.Lock()
	held := map[string]on{}
	for id, n := range c.nodes {
		if n.LoadPrefs == nil || n.LoadPrefs.Loan == nil {
			continue
		}
		for _, w := range n.LoadPrefs.Loan.all() {
			if w.Task != t.ID {
				continue
			}
			o := on{model: w.Model}
			if hb := c.peekLiveLocked(id).hb; hb != nil {
				o.cur = hb.LoadedModel
			}
			o.unknown = run == nil && c.loadUnknownLocked(id, w.Model, now) // no run since the controller started
			held[id] = o
			break
		}
	}
	back := map[string]bool{} // nodes whose model is being put back for the task: the loan may be off already, and loanBack writes the card
	for id, lv := range c.lives {
		back[id] = slices.Contains(lv.loanBack, t.ID)
	}
	c.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.done != run {
		return
	}
	changed, over := false, true
	for i := range t.ModelSwaps {
		s := &t.ModelSwaps[i]
		h, ok := held[s.Node]
		ok = ok && h.model == s.Model
		was := s.State
		switch {
		case back[s.Node]:
		case s.State == "loading" && ok && h.cur == s.Model:
			s.State = "loaded" // the node finished the load although nobody waited for it
		case live:
		case s.State == "loading" && ok && h.unknown:
			continue // does not count below: Try again before this is known picks models anew
		case s.State == "loading":
			s.State, s.Error = "failed", "stopped while it was loading"
		case s.State == "loaded" && !ok:
			s.State, s.Error = "kept", ""
		}
		changed, over = changed || s.State != was, over && swapsOver(t.ModelSwaps[i:i+1])
	}
	if !live && taskEnded(t.Status) && over != t.SwapsOver {
		t.SwapsOver, changed = over, true
	}
	if changed {
		t.saveLocked()
	}
}

// notSettledLocked reports whether it cannot be known yet what the node runs: it is offline, has not reported since it
// connected, may still be loading its last model again, or restarts. c.mu must be held.
func (c *Controller) notSettledLocked(id string, now time.Time) bool {
	hb, nc := c.peekLiveLocked(id).hb, c.peekLiveLocked(id).conn
	return nc == nil || hb == nil || !hb.recv.After(nc.since) || now.Sub(nc.since) < modelBackWait || c.restartingLocked(id, now)
}

// loadUnknownLocked reports whether a load of model that the node does not show as loaded may still be on its way.
// c.mu must be held.
func (c *Controller) loadUnknownLocked(id, model string, now time.Time) bool {
	return c.notSettledLocked(id, now) || c.opUnderWayLocked(id, model)
}

// noteSwap writes what became of a loan on the cards of the tasks it names, and in the log of the task whose
// loan it is, for those that are still there.
func (c *Controller) noteSwap(ln *TaskLoan, node, state, why, logLevel, logText string) {
	for i, w := range ln.all() {
		t := c.getTask(w.Task)
		if t == nil {
			continue
		}
		t.mu.Lock()
		if t.deleted {
			t.mu.Unlock()
			continue
		}
		hit := false
		for j := range t.ModelSwaps {
			s := &t.ModelSwaps[j]
			if s.Node == node && s.Model == w.Model && (s.State == "loaded" || s.State == "loading") {
				s.State, s.Error, hit = state, why, true
				if state == "restored" {
					s.Prev = ln.prevName()
				}
			}
		}
		// A model that was put back is gone also for a task that was started again in that very moment: its run
		// picks anew (prepareTaskModels waits for the put-back before it looks). A task that goes on and merely
		// lost a node to somebody keeps its list, so that a Resume does not load everything again.
		if hit && (taskEnded(t.Status) || state == "restored") {
			t.SwapsOver = swapsOver(t.ModelSwaps)
		}
		if hit {
			t.saveLocked()
		}
		t.mu.Unlock()
		if logText != "" && i == 0 {
			t.logf(logLevel, "%s", logText)
		}
	}
}

// loanIsDue reports whether no task the loan names needs the node any longer, and whether the task whose loan it
// is asked for its models to stay.
func (c *Controller) loanIsDue(ln *TaskLoan) (due, keep bool) {
	due, keep = c.loanDue(ln.Task)
	for _, w := range ln.Was {
		d, _ := c.loanDue(w.Task)
		due = due && d
	}
	return due, keep
}

// loanDue reports whether the task needs its models no longer (it ended, or it is gone), and whether it asked
// for them to stay.
func (c *Controller) loanDue(task string) (due, keep bool) {
	t := c.getTask(task)
	if t == nil {
		return true, false
	}
	if t.running() {
		return false, false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.deleted || taskEnded(t.Status), t.KeepModels && !t.deleted
}

// loanLoop puts models back for as long as the controller runs.
func (c *Controller) loanLoop() {
	c.loansAtStart()
	for {
		woke := c.loanKick.wait()
		c.loanPass(time.Now())
		select {
		case <-woke:
		case <-time.After(loanTick):
		}
	}
}

// loansAtStart runs once, after the nodes and the tasks are loaded. Loans whose task had already ended are
// marked as from before this run, so that they wait out loanQuiet first (who used the node before the restart is
// not known any more), and every task's card is brought in line with the nodes.
func (c *Controller) loansAtStart() {
	c.mu.Lock()
	if c.loanStart.IsZero() {
		c.loanStart = time.Now()
	}
	start := c.loanStart
	type held struct {
		id string
		ln TaskLoan
	}
	var loans []held
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil {
			loans = append(loans, held{id, *n.LoadPrefs.Loan})
		}
	}
	c.mu.Unlock()
	for _, h := range loans {
		if due, _ := c.loanIsDue(&h.ln); !due {
			continue
		}
		c.mu.Lock()
		if n := c.nodes[h.id]; n != nil && sameLoan(n.LoadPrefs, &h.ln) && n.LoadPrefs.Loan.Due.IsZero() {
			n.LoadPrefs.Loan.Due = start.Add(-time.Second)
			c.saveNodesSoonLocked()
		}
		c.mu.Unlock()
	}
	c.settleCards(start)
}

// loanPass looks at every node on loan once and starts what can be done now. Then it brings the tasks' cards in line.
func (c *Controller) loanPass(now time.Time) {
	type held struct {
		id string
		ln TaskLoan
	}
	c.mu.Lock()
	var loans []held
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil {
			loans = append(loans, held{id, *n.LoadPrefs.Loan})
		}
	}
	c.mu.Unlock()
	for _, h := range loans {
		due, keep := c.loanIsDue(&h.ln)
		c.loanStep(h.id, h.ln, due, keep, now)
	}
	c.settleCards(now)
}

// What loanStep does with a node on loan.
type loanVerdict int

const (
	loanWait   loanVerdict = iota // not now: look again at the next pass
	loanEnd                       // take the note off and leave the node as it is
	loanIsBack                    // it already runs its previous model: only the load settings go back
	loanGo                        // put the previous model back now
)

// loanVerdictLocked decides for one node on loan. why is what the task's card says when the model stays, warn
// what its log says. It may set the loan's Due. c.mu must be held.
func (c *Controller) loanVerdictLocked(id string, ln *TaskLoan, due, keep bool, now time.Time) (v loanVerdict, why, warn string) {
	if !due {
		if !ln.Due.IsZero() { // the task goes on after all (Try again, a follow-up): the clock starts anew at its next end
			ln.Due = time.Time{}
			c.saveNodesSoonLocked()
		}
		return loanWait, "", ""
	}
	if keep {
		return loanEnd, "", ""
	}
	if ln.Due.IsZero() {
		ln.Due = now
		c.saveNodesSoonLocked()
	}
	name, back := c.nodeLabelLocked(id), orNothing(ln.prevName())
	stays := func(why string) (loanVerdict, string, string) {
		return loanEnd, why, fmt.Sprintf("%s keeps %s: %s.", name, ln.Model, why)
	}
	owed := ln.Due
	if owed.Before(c.loanStart) {
		owed = c.loanStart // the time starts anew with the controller: how long it was off is not known to count
	}
	if now.Sub(owed) > loanExpiry {
		return stays(fmt.Sprintf("%s could not be put back for %s", back, daysText(loanExpiry)))
	}
	if ln.Prev != nil && c.models[ln.Prev.Name] == nil {
		return stays(ln.Prev.Name + " is no longer in the library")
	}
	hb := c.peekLiveLocked(id).hb
	reserved, lastCall, placing := c.peekLiveLocked(id).reserved, c.peekLiveLocked(id).lastCall, c.peekLiveLocked(id).placing != nil
	if c.notSettledLocked(id, now) {
		return loanWait, "", "" // offline, or just back and perhaps still loading its model again: not known yet what it runs
	}
	if hb.Engine != "" {
		return loanEnd, "", "" // a server of its own runs there now
	}
	if reserved > 0 {
		c.liveLocked(id).lastCall = now // in use: noted here, because a long call may have started before the task ended
		return loanWait, "", ""
	}
	if hb.Paused || hb.GPUYielding || c.setupOnLocked(id) || placing {
		return loanWait, "", ""
	}
	if ln.Prev != nil && hb.LoadedModel == ln.Prev.Name && !ln.Sent {
		// It runs what it ran before, and no load of the borrowed model was ever sent to it (its download failed, say):
		// nothing can still arrive, and nobody is using a borrowed model. Not held up by the quiet time below, which a
		// busy node may never have, while its saved settings name a model it does not run.
		return loanIsBack, "", ""
	}
	quiet := ln.quiet() // longer for a model that a chat or a request borrowed the node for (place_rules.go)
	if now.Sub(c.loanStart) < quiet {
		return loanWait, "", "" // the controller has just started: who used the node before that is not known any more
	}
	last := lastCall
	if !last.Before(ln.Due) && now.Sub(last) < quiet {
		return loanWait, "", "" // a chat, another task or an API client used it since the task ended
	}
	cur := hb.LoadedModel
	if cur != "" && now.Sub(c.chatSw.lastUsed(id, cur)) < quiet {
		return loanWait, "", "" // a chat answered with it a moment ago, perhaps before the task ended: its person may be typing
	}
	if ln.Task == loanRequest && now.Sub(ln.At) < quiet {
		return loanWait, "", "" // just borrowed: whoever asked for it has not had the time to use it
	}
	switch {
	case ln.runs(cur) || cur == "" || ln.Prev != nil && cur == ln.Prev.Name:
		// The last case: a task's load was sent, and the node reports its previous model. The load may have failed,
		// or the node has not got to it yet (it checks the file first), and after a put-back that failed the same
		// holds. So the previous model is loaded again: a newer load replaces one that waits, and only the node's
		// word that the newer one is loaded ends the loan.
		if ln.Prev != nil && (c.otherCopyLocked(id, c.models[ln.Prev.Name]) || c.otherCopyLocked(id, c.models[ln.Prev.Draft])) {
			return stays("another file has the name " + ln.Prev.Name + " in the library now, and only a load by hand replaces the node's copy")
		}
		if ln.Tries >= loanTries {
			return loanEnd, fmt.Sprintf("%s did not load after %d tries", back, ln.Tries), fmt.Sprintf("Could not put %s back on %s.", back, name)
		}
		if !ln.Tried.IsZero() && now.Sub(ln.Tried) < loanRetry {
			return loanWait, "", ""
		}
		if ln.Prev != nil && !c.canLoadOnLocked(c.models[ln.Prev.Name], id) {
			return loanWait, "", "" // its download failed or is not done: a load would be refused before it reached the node
		}
		return loanGo, "", ""
	}
	return loanEnd, "", "" // changed without the controller (the node's own menu, a server attached and removed)
}

// loanStep decides for one node and starts what is to be done. Everything is checked under one lock: the loan
// may have gone, or changed, since the pass listed it.
func (c *Controller) loanStep(id string, seen TaskLoan, due, keep bool, now time.Time) {
	c.mu.Lock()
	n := c.nodes[id]
	if n == nil || !sameLoan(n.LoadPrefs, &seen) || c.peekLiveLocked(id).loanBack != nil {
		c.mu.Unlock()
		return
	}
	v, why, warn := c.loanVerdictLocked(id, n.LoadPrefs.Loan, due, keep, now)
	ln := *n.LoadPrefs.Loan
	switch v {
	case loanEnd:
		n.LoadPrefs.Loan = nil
		c.saveNodesLocked()
	case loanIsBack:
		prefs := *ln.Prev
		n.LoadPrefs = &prefs
		c.saveNodesLocked()
	case loanGo:
		tasks := make([]string, 0, 1+len(ln.Was))
		for _, w := range ln.all() {
			tasks = append(tasks, w.Task)
		}
		c.liveLocked(id).loanBack = tasks
	}
	c.mu.Unlock()
	switch v {
	case loanEnd:
		c.noteSwap(&ln, id, "kept", why, "warn", warn)
	case loanIsBack:
		c.noteSwap(&ln, id, "restored", "", "", "")
	case loanGo:
		go c.loanBack(id, ln)
	}
}

func daysText(d time.Duration) string {
	return countOf(int(d/(24*time.Hour)), "day")
}

// loanBack puts a node's previous model back, or unloads the task's model when it had none. loanStep marked the
// node (nodeLive.loanBack) for it, and the mark stays until the tasks' cards are written: a run that starts
// meanwhile waits for exactly that (prepareTaskModels).
func (c *Controller) loanBack(id string, ln TaskLoan) {
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("loanBack", p)()
		}
		c.mu.Lock()
		if lv := c.lives[id]; lv != nil { // not through liveLocked: a node removed meanwhile gets no new record
			lv.loanBack = nil
		}
		c.mu.Unlock()
	}()
	if due, keep := c.loanIsDue(&ln); !due || keep {
		return // the task was started again in this moment: the next pass decides anew
	}
	name, back := c.nodeLabel(id), orNothing(ln.prevName())
	owner := ""
	if t := c.getTask(ln.Task); t != nil {
		t.mu.Lock()
		owner = t.Owner
		t.mu.Unlock()
	}
	ours := func() *NodeRec { // c.mu held: the node, while it still carries this loan
		if n := c.nodes[id]; n != nil && sameLoan(n.LoadPrefs, &ln) {
			return n
		}
		return nil
	}
	restored := func() {
		ended := "{task} ended"
		if ln.Task == loanRequest {
			ended = fmt.Sprintf("%s was not used for %d minutes", ln.Model, max(int(ln.quiet()/time.Minute), 1))
		}
		if ln.Prev == nil {
			c.recordPlace(PlaceEvent{Node: id, Action: "unload", Model: ln.Model, Task: ln.Task, Why: ended + "; the node ran no model before it"})
		} else {
			c.recordPlace(PlaceEvent{Node: id, Action: "load", Model: back, Task: ln.Task, Why: ended + "; put the previous model back"})
		}
		c.noteSwap(&ln, id, "restored", "", "info", fmt.Sprintf("Put %s back on %s.", back, name))
	}
	if ln.Prev == nil {
		c.mu.Lock()
		nc := c.peekLiveLocked(id).conn
		// Looked at again: a chat may have taken the node, or a load begun, since the pass decided.
		if ours() == nil || nc == nil || c.peekLiveLocked(id).reserved > 0 || c.pipelines[id] != nil || c.peekLiveLocked(id).placing != nil {
			c.mu.Unlock()
			return
		}
		c.mu.Unlock()
		// The message first: cut off between the two, the node still carries the loan and is unloaded again.
		sent := time.Now()
		if err := nc.send("model.unload", struct{}{}); err != nil {
			return
		}
		// The node's own word that it runs nothing ends the loan, not the message having left: it may have been lost
		// with a dying connection, and a run that starts now must not find the model still reported.
		gone := false
		for end := sent.Add(loanUnload); !gone && time.Now().Before(end); time.Sleep(100 * time.Millisecond) {
			c.mu.Lock()
			hb, op := c.peekLiveLocked(id).hb, c.peekLiveLocked(id).op
			gone = hb != nil && hb.LoadedModel == "" && hb.recv.After(sent) ||
				op != nil && op.Op == "model.unload" && (op.State == "done" || op.State == "ready") && op.Updated.After(sent)
			c.mu.Unlock()
		}
		if !gone {
			return // the next pass sends it again
		}
		c.mu.Lock()
		n := ours()
		if n != nil {
			n.LoadPrefs = nil
			c.saveNodesLocked()
			// Its next report may be a minute away, and until then the last one would still name the model: a run
			// that starts now would plan with a model that is gone. A copy, because others may hold the old one.
			if old := c.peekLiveLocked(id).hb; old != nil && old.LoadedModel != "" {
				hb := *old
				hb.LoadedModel, hb.InferenceRdy, hb.IdleUnloaded = "", false, false
				c.liveLocked(id).hb = &hb
			}
		}
		c.mu.Unlock()
		if n != nil {
			restored()
		} else {
			c.noteSwap(&ln, id, "kept", "", "", "")
		}
		return
	}
	ml := *ln.Prev
	try := ln
	try.Back, try.Tries, try.Tried = true, ln.Tries+1, time.Now()
	ml.Loan = &try
	ctx, cancel := context.WithTimeout(asUser(context.Background(), owner), taskModelWait)
	err := c.loadWithPrefs(ctx, id, ml, 5*time.Second)
	cancel()
	c.mu.Lock()
	n := ours()
	if n == nil {
		// Unloaded or loaded anew by somebody while this waited or loaded: theirs now.
		c.mu.Unlock()
		c.noteSwap(&ln, id, "kept", "", "", "")
		return
	}
	if err == nil {
		n.LoadPrefs.Loan = nil
		c.saveNodesLocked()
		c.mu.Unlock()
		restored()
		return
	}
	started := n.LoadPrefs.Loan.Back && n.LoadPrefs.Loan.Tries == try.Tries
	c.mu.Unlock()
	if started { // not merely busy or offline: the load itself failed; loanStep tries again later, loanTries times
		if t := c.getTask(ln.Task); t != nil {
			t.logf("warn", "Could not put %s back on %s: %v", back, name, explainErr(err))
		}
	}
}
