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
	"time"
)

// TaskLoan says a node runs a model for a task, and what goes back when the task no longer needs it.
type TaskLoan struct {
	Task  string `json:"task"`
	Model string `json:"model"` // what the task loaded
	// Was are models earlier loans put on this node, newest first: a later load that never got as far as the node
	// (a failed download) leaves one of them running, and it is a task's model all the same.
	Was  []string   `json:"was,omitempty"`
	Prev *ModelLoad `json:"prev,omitempty"` // what the node ran before any task changed it; nil: no model
	At   time.Time  `json:"at"`             // when the task's load started
	// Due is when the task was first found to need the model no longer; zero while it still does.
	Due time.Time `json:"due"`
	// Failed: the controller knows the task's load ended without the model being loaded. Without it, a node that
	// still reports its previous model may only not have got to the load yet: it checks the file first, for minutes.
	Failed bool `json:"failed,omitempty"`
	// Back: the load settings this note is in are already Prev's, and its load is under way or was cut off.
	// Tries counts those loads, Tried is when the last one started.
	Back  bool      `json:"back,omitempty"`
	Tries int       `json:"tries,omitempty"`
	Tried time.Time `json:"tried"`
}

// These are variables so that tests need not wait.
var (
	loanTick   = 30 * time.Second   // how often the notes are looked at when nothing wakes the check
	loanQuiet  = 10 * time.Minute   // a node used since the task ended keeps the model until it was left alone this long
	loanExpiry = 7 * 24 * time.Hour // a model that could not go back for this long stays
	loanRetry  = 5 * time.Minute    // between two tries to load the previous model
	loanTries  = 3                  // tries to load the previous model before the node is left as it is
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
	switch old := n.LoadPrefs; {
	case old != nil && old.Loan != nil:
		// Already on loan, to this task or another: what the node goes back to stays what it ran before any task.
		if old.Loan.Prev != nil {
			p := *old.Loan.Prev
			ln.Prev = &p
		}
		for _, m := range append([]string{old.Loan.Model}, old.Loan.Was...) {
			if m != model && len(ln.Was) < 8 {
				ln.Was = append(ln.Was, m)
			}
		}
	case old != nil && (cur == "" || old.Name == cur):
		// With no model reported, the node's load settings say what it is meant to run: one that has just started
		// is still loading it again and reports none until then.
		p := *old
		ln.Prev = &p
	case cur != "":
		ln.Prev = &ModelLoad{Name: cur}
	}
	return ln
}

// runs reports whether model is one a task put on the node under this loan.
func (ln *TaskLoan) runs(model string) bool {
	if model == ln.Model {
		return true
	}
	for _, m := range ln.Was {
		if m == model {
			return true
		}
	}
	return false
}

// loanLoadFailed notes that a task's load ended without the model being loaded, if the node still carries that
// loan. Not for a load that was stopped: the node may yet finish it.
func (c *Controller) loanLoadFailed(id, task, model string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil && n.LoadPrefs != nil && n.LoadPrefs.Loan != nil {
		if ln := n.LoadPrefs.Loan; ln.Task == task && ln.Model == model && !ln.Back {
			ln.Failed = true
			c.saveNodesLocked()
		}
	}
}

// endLoan takes the loan off a node whose model somebody asked for by name and was told is already loaded: it is
// theirs from then on.
func (c *Controller) endLoan(id string) {
	c.mu.Lock()
	n := c.nodes[id]
	if n == nil || n.LoadPrefs == nil || n.LoadPrefs.Loan == nil || n.LoadPrefs.Loan.Back {
		c.mu.Unlock()
		return
	}
	ln := *n.LoadPrefs.Loan
	n.LoadPrefs.Loan = nil
	c.saveNodesLocked()
	c.mu.Unlock()
	c.noteSwap(&ln, id, "kept", "", "", "")
}

// loansBusy reports whether a model is being put back right now on a node on loan to the task, and whether a
// put-back for it was started and has not worked (yet).
func (c *Controller) loansBusy(task string) (busy, back bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && n.LoadPrefs.Loan.Task == task {
			busy = busy || c.peekLiveLocked(id).loanBusy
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
		if ln := n.LoadPrefs.Loan; ln.Task == task && !ln.Back {
			out = append(out, ModelSwap{Node: id, NodeName: c.nodeLabelLocked(id), Model: ln.Model, Prev: ln.prevName(), State: "loaded"})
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
	type on struct {
		model string
		cur   string
	}
	c.mu.Lock()
	held := map[string]on{}
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && n.LoadPrefs.Loan.Task == t.ID {
			o := on{model: n.LoadPrefs.Loan.Model}
			if hb := c.peekLiveLocked(id).hb; hb != nil {
				o.cur = hb.LoadedModel
			}
			held[id] = o
		}
	}
	c.mu.Unlock()
	t.mu.Lock()
	defer t.mu.Unlock()
	changed := false
	for i := range t.ModelSwaps {
		s := &t.ModelSwaps[i]
		h, ok := held[s.Node]
		ok = ok && h.model == s.Model
		was := s.State
		switch {
		case s.State == "loading" && ok && h.cur == s.Model:
			s.State = "loaded" // the node finished the load although nobody waited for it
		case s.State == "loading":
			s.State, s.Error = "failed", "stopped while it was loading"
		case s.State == "loaded" && !ok:
			s.State, s.Error = "kept", ""
		}
		changed = changed || s.State != was
	}
	if over := swapsOver(t.ModelSwaps); taskEnded(t.Status) && over != t.SwapsOver {
		t.SwapsOver, changed = over, true
	}
	if changed {
		t.saveLocked()
	}
}

// noteSwap writes what became of a loan on the task's card and in its log, if the task is still there.
func (c *Controller) noteSwap(ln *TaskLoan, node, state, why, logLevel, logText string) {
	t := c.getTask(ln.Task)
	if t == nil {
		return
	}
	t.mu.Lock()
	if t.deleted {
		t.mu.Unlock()
		return
	}
	for i := range t.ModelSwaps {
		s := &t.ModelSwaps[i]
		if s.Node == node && s.Model == ln.Model && (s.State == "loaded" || s.State == "loading") {
			s.State, s.Error = state, why
			if state == "restored" {
				s.Prev = ln.prevName()
			}
		}
	}
	// Also for a task that was started again in this very moment: its models are gone, so its run picks anew
	// (prepareTaskModels waits for a put-back under way before it looks).
	t.SwapsOver = swapsOver(t.ModelSwaps)
	t.saveLocked()
	t.mu.Unlock()
	if logText != "" {
		t.logf(logLevel, "%s", logText)
	}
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
		id   string
		task string
	}
	var loans []held
	for id, n := range c.nodes {
		if n.LoadPrefs != nil && n.LoadPrefs.Loan != nil {
			loans = append(loans, held{id, n.LoadPrefs.Loan.Task})
		}
	}
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, h := range loans {
		if due, _ := c.loanDue(h.task); !due {
			continue
		}
		c.mu.Lock()
		if n := c.nodes[h.id]; n != nil && n.LoadPrefs != nil && n.LoadPrefs.Loan != nil && n.LoadPrefs.Loan.Task == h.task && n.LoadPrefs.Loan.Due.IsZero() {
			n.LoadPrefs.Loan.Due = start.Add(-time.Second)
			c.saveNodesSoonLocked()
		}
		c.mu.Unlock()
	}
	for _, t := range tasks {
		t.mu.Lock()
		has := false
		for _, s := range t.ModelSwaps {
			has = has || s.State == "loading" || s.State == "loaded"
		}
		t.mu.Unlock()
		if has && !t.running() {
			c.settleSwaps(t)
		}
	}
}

// loanPass looks at every node on loan once and starts what can be done now.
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
		due, keep := c.loanDue(h.ln.Task)
		c.loanStep(h.id, h.ln, due, keep, now)
	}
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
		owed = c.loanStart // time the controller was off does not count
	}
	if now.Sub(owed) > loanExpiry {
		return stays(fmt.Sprintf("%s could not be put back for %s", back, daysText(loanExpiry)))
	}
	if ln.Prev != nil && c.models[ln.Prev.Name] == nil {
		return stays(ln.Prev.Name + " is no longer in the library")
	}
	hb, nc := c.peekLiveLocked(id).hb, c.peekLiveLocked(id).conn
	reserved, lastCall, placing := c.peekLiveLocked(id).reserved, c.peekLiveLocked(id).lastCall, c.peekLiveLocked(id).placing != nil
	if nc == nil || hb == nil || !hb.recv.After(nc.since) || now.Sub(nc.since) < modelBackWait || c.restartingLocked(id, now) {
		return loanWait, "", "" // offline, or just back and perhaps still loading its model again: not known yet what it runs
	}
	if hb.Engine != "" {
		return loanEnd, "", "" // a server of its own runs there now
	}
	if reserved > 0 {
		c.liveLocked(id).lastCall = now // in use: noted here, because a long call may have started before the task ended
		return loanWait, "", ""
	}
	if hb.Paused || hb.GPUYielding || c.pipelines[id] != nil || placing {
		return loanWait, "", ""
	}
	last := lastCall
	if ln.Due.Before(c.loanStart) && last.Before(c.loanStart) {
		last = c.loanStart // owed from before this run of the controller: who used the node before is not known
	}
	if !last.Before(ln.Due) && now.Sub(last) < loanQuiet {
		return loanWait, "", "" // a chat, another task or an API client used it since the task ended
	}
	cur := hb.LoadedModel
	if cur != "" && now.Sub(c.chatSw.lastUsed(id, cur)) < loanQuiet {
		return loanWait, "", "" // a chat answered with it a moment ago, perhaps before the task ended: its person may be typing
	}
	switch {
	case ln.Prev != nil && cur == ln.Prev.Name && (ln.Back || ln.Failed):
		// It runs what it ran before, and no load of the task's model can still be on its way: that load failed, or
		// the put-back was sent after it.
		return loanIsBack, "", ""
	case ln.runs(cur) || cur == "" || ln.Prev != nil && cur == ln.Prev.Name:
		// The last case: a task's load was stopped, and the node still reports its previous model. It may only not
		// have got to the load yet (it checks the file first), so the previous model is loaded again: a newer load
		// replaces one that waits.
		if ln.Tries >= loanTries {
			return loanEnd, fmt.Sprintf("%s did not load after %d tries", back, ln.Tries), fmt.Sprintf("Could not put %s back on %s.", back, name)
		}
		if !ln.Tried.IsZero() && now.Sub(ln.Tried) < loanRetry {
			return loanWait, "", ""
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
	if n == nil || !sameLoan(n.LoadPrefs, &seen) || c.peekLiveLocked(id).loanBusy {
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
		c.liveLocked(id).loanBusy = true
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

// loanBack puts a node's previous model back, or unloads the task's model when it had none. loanStep set
// loanBusy for it.
func (c *Controller) loanBack(id string, ln TaskLoan) {
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("loanBack", p)()
		}
		c.mu.Lock()
		if lv := c.lives[id]; lv != nil { // not through liveLocked: a node removed meanwhile gets no new record
			lv.loanBusy = false
		}
		c.mu.Unlock()
	}()
	if due, keep := c.loanDue(ln.Task); !due || keep {
		return // the task was started again in this moment: the next pass decides anew
	}
	name, back := c.nodeLabel(id), orNothing(ln.prevName())
	title := ln.Task
	owner := ""
	if t := c.getTask(ln.Task); t != nil {
		t.mu.Lock()
		title, owner = t.Title, t.Owner
		t.mu.Unlock()
	}
	ours := func() *NodeRec { // c.mu held: the node, while it still carries this loan
		if n := c.nodes[id]; n != nil && sameLoan(n.LoadPrefs, &ln) {
			return n
		}
		return nil
	}
	restored := func() {
		c.recordPlace(PlaceEvent{Node: id, Action: "load", Model: back, Why: fmt.Sprintf("task %q ended; put the previous model back", title)})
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
		if err := nc.send("model.unload", struct{}{}); err != nil {
			return
		}
		c.mu.Lock()
		n := ours()
		if n != nil {
			n.LoadPrefs = nil
			c.saveNodesLocked()
		}
		c.mu.Unlock()
		if n != nil {
			restored()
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
