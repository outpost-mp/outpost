package main

// The dispatch loop executeTask: running subtasks on nodes, repo writes.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"fmt"
	"go/parser"
	"go/token"
	"log"
	"maps"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// How long a run of executeTask that ends waits for the subtasks it started, and how long the next one waits for that
// run. Both only matter after a Stop (or a fault): a subtask then ends as soon as its call does. The bound is for one
// that hangs all the same: Stop must not hang with it. Variables so that tests need not wait.
var (
	subtaskStopWait = 30 * time.Second
	workStopWait    = 45 * time.Second // longer, so that the earlier run gives up first
)

// beginWork makes this the task's run that works on its files, once the run before it (stopped a moment ago) and
// every subtask that one started have ended: they could still write a file or a status that this run has begun anew.
// It does not look at the run's own context, or a third run could start while the first still writes. The function it
// returns ends the work, after waiting for this run's own subtasks.
func (t *Task) beginWork(subs *sync.WaitGroup) (end func()) {
	mine := make(chan struct{})
	t.mu.Lock()
	before := t.work
	t.work = mine
	t.mu.Unlock()
	if before != nil {
		select {
		case <-before:
		default: // said in the task too: it shows as running while nothing happens
			t.logf("info", "Waiting for the run that was stopped to end its last call.")
			select {
			case <-before:
			case <-time.After(workStopWait):
				log.Printf("task %s: the run before this one has not ended after %s; going on beside it", t.ID, workStopWait)
			}
		}
	}
	return func() {
		ended := make(chan struct{})
		go func() { subs.Wait(); close(ended) }()
		select {
		case <-ended:
		case <-time.After(subtaskStopWait): // the program's log, not the task's: after a fault its lock may be held (crash.go)
			log.Printf("task %s: a subtask of a run that ended is still working after %s; not waiting for it any longer", t.ID, subtaskStopWait)
		}
		close(mine)
	}
}

func (c *Controller) executeTask(ctx context.Context, t *Task) {
	var subs sync.WaitGroup // the subtasks' own goroutines
	endWork := t.beginWork(&subs)
	ctx, stop := context.WithCancel(ctx)
	defer func() { // after leaveLine below: nobody waits in line behind a run that ends
		stop()
		endWork()
	}()
	if ctx.Err() != nil {
		return // stopped or deleted while it waited for the run before it: none of the plan's renames or deletes any more
	}
	if c.holdForProject(t) {
		return
	}
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil {
		c.failTask(t, errors.New("the task has no plan: start it again"))
		return
	}
	if err := c.applyFileOps(t, plan); err != nil {
		c.failTask(t, err)
		return
	}
	specs := map[string]PlanSubtask{}
	for _, s := range plan.Subtasks {
		specs[s.ID] = s
	}
	t.mu.Lock()
	t.settleSubtasksLocked() // rows an earlier run left as being written would be passed over below
	for _, st := range t.Subtasks {
		if st.Status == "pending" {
			t.Looked = false // files are about to be written: the screenshots get a new review
		}
		if sp, ok := specs[st.ID]; ok && st.RedoNote != "" && st.Status == "pending" {
			sp.Instructions += "\n\nNote from the user for this redo: " + st.RedoNote
			specs[st.ID] = sp
		}
	}
	t.mu.Unlock()
	c.warnPlanFit(t, plan)
	type doneMsg struct {
		id  string
		err error
	}
	done := make(chan doneMsg, len(plan.Subtasks))
	spot := c.line.join(t.Owner) // the task's place among everything that waits for a node (fairline.go)
	defer c.leaveLine(spot)
	running := 0
	waitingLogged := false
	var waitingSince time.Time
	readySince := map[string]time.Time{}
	waited := map[string]time.Duration{} // how long placed subtasks waited, for one that comes back
	weakLogged := map[string]bool{}
	restSaid := map[string]bool{} // nodes the log has said sit out spare copies
	tooWeak := map[string]bool{}  // subtasks whose first model gave no usable answer: they go to the strongest
	bonMode := c.bestOfMode()
	groups := map[string]*bonGroup{} // best-of-N groups of running subtasks
	var groupsMu sync.Mutex
	needs, measured := fileNeeds{}, time.Now()
	var gaveWay time.Time // when a spare copy last ended for another person
	for {
		if ctx.Err() != nil {
			return
		}
		woke := c.nodeWake.wait() // before the look, so a node released in between still wakes us
		// Pick subtasks whose dependencies are done.
		t.mu.Lock()
		state := map[string]*SubtaskState{}
		pending, failed := 0, 0
		for _, s := range t.Subtasks {
			state[s.ID] = s
			switch s.Status {
			case "pending":
				pending++
			case "failed":
				failed++
			}
		}
		var ready []string
		for _, s := range t.Subtasks {
			if s.Status != "pending" {
				continue
			}
			ok := true
			for _, d := range specs[s.ID].DependsOn {
				if state[d] == nil || state[d].Status != "done" {
					ok = false
				}
			}
			if ok {
				ready = append(ready, s.ID)
			}
		}
		pid := t.ProjectID
		t.mu.Unlock()
		// A paused project: what is under way ends, and nothing new is placed.
		paused := c.projectPaused(pid)
		if paused {
			ready = nil
			if running == 0 && c.holdForProject(t) {
				return
			}
		}
		if pending == 0 && running == 0 {
			if failed > 0 {
				if c.failDiskFull(t) {
					return
				}
				c.failTask(t, fmt.Errorf("%s could not be completed", countOf(failed, "subtask")))
				return
			}
			break
		}
		if len(ready) == 0 && running == 0 && !paused {
			if c.failDiskFull(t) {
				return
			}
			c.failTask(t, errors.New("the remaining subtasks depend on subtasks that failed: open the failed ones to see why, then use Resume"))
			return
		}
		workers := c.taskWorkers(t)
		_, named := c.namedWorkers(t) // only for the subtasks a person sent there
		t.mu.Lock()
		stuck := len(workers) == 0 && slices.ContainsFunc(ready, func(id string) bool { return !slices.Contains(named, state[id].Prefer) })
		t.mu.Unlock()
		if stuck && len(ready) > 0 && running == 0 {
			if !waitingLogged {
				waitingSince = time.Now()
			}
			c.wakeForWork(t.NodeLabel, waitingSince, t.names) // on every pass: each node at most once in 10 minutes
		}
		if stuck && len(ready) > 0 && running == 0 && !waitingLogged {
			if err := c.onlyByHand(func(id string) bool { return len(c.workersWithLabel([]string{id}, t.NodeLabel)) > 0 }); err != nil {
				t.logf("warn", "Waiting for a node with a loaded model: %v.", err)
			} else if t.NodeLabel != "" {
				t.logf("warn", "Waiting for a node labelled %q with a loaded model.", t.NodeLabel)
			} else {
				t.logf("warn", "Waiting for a node with a loaded model. Load one on the Nodes page.")
			}
			waitingLogged = true
		}
		if time.Since(measured) > 15*time.Second { // the person may have changed a file meanwhile
			clear(needs)
			measured = time.Now()
		}
		// Hard subtasks choose first, so they get the strongest free node.
		rank := map[string]int{"hard": 0, "normal": 1, "easy": 2}
		sort.SliceStable(ready, func(i, j int) bool {
			return rank[normDifficulty(specs[ready[i]].Difficulty)] < rank[normDifficulty(specs[ready[j]].Difficulty)]
		})
		t.mu.Lock()
		lang := ""
		if t.Plan != nil {
			lang = t.Plan.Language
		}
		t.mu.Unlock()
		everyone := c.scoreNodesLang(append(slices.Clone(workers), named...), lang)
		scores := withoutTiny(slices.DeleteFunc(slices.Clone(everyone), func(n nodeScore) bool { return slices.Contains(named, n.ID) }))
		placed := 0
		var waiting []func(node string) bool // for each subtask left without a node: would it take this one?
		var held []func(node string) bool    // for each subtask that left a free node alone to wait for a better one: would it take this one?
		var newGroups []*bonGroup
		var newSpecs []PlanSubtask
		var newWriters []string
		for _, id := range ready {
			if _, ok := readySince[id]; !ok {
				readySince[id] = time.Now()
			}
			t.mu.Lock()
			prefer := state[id].Prefer
			t.mu.Unlock()
			if prefer == "" && tooWeak[id] {
				prefer = "strongest"
			}
			if prefer == "planner" {
				placed++
				delete(readySince, id)
				running++
				subs.Add(1)
				c.redoByPlanner(ctx, t, specs[id], state[id], func(err error) { done <- doneMsg{id, err}; subs.Done() }) // reported last
				continue
			}
			free := c.inTurn(spot, c.freeScores(scores, ""))
			if prefer != "" && prefer != "strongest" { // the person chose the node
				if i := slices.IndexFunc(everyone, func(n nodeScore) bool { return n.ID == prefer }); i >= 0 && !c.isReserved(prefer) && !c.line.blocked(spot, prefer) {
					free = everyone[i : i+1] // also when its model is tiny
				}
			}
			since := time.Since(readySince[id])
			diff := normDifficulty(specs[id].Difficulty)
			if prefer == "strongest" {
				diff = "hard"
			}
			roomy := func(ns []nodeScore) []nodeScore {
				if (prefer == "" || prefer == "strongest") && !tooWeak[id] {
					return c.roomyNodes(t, specs[id], ns, scores, since, needs)
				}
				return ns
			}
			wouldTake := func(node string) bool {
				// Only what the pick above can really take: a node it leaves out (a tiny model beside a bigger one) would be
				// kept from everybody else by this task's place in the line, though the task never takes it.
				if node != prefer && !slices.ContainsFunc(scores, func(n nodeScore) bool { return n.ID == node }) {
					return false
				}
				one := roomy([]nodeScore{scoreOf(scores, node)})
				if len(one) > 0 && prefer != "" && prefer != "strongest" {
					return node == prefer || since > preferWait && slices.ContainsFunc(scores, func(n nodeScore) bool { return n.ID == node }) // as preferredNode
				}
				return len(one) > 0 && chooseNodeSteered(diff, one, scores, since, prefer == "") != ""
			}
			if len(free) == 0 {
				waiting = append(waiting, wouldTake)
				continue
			}
			if free = roomy(free); len(free) == 0 {
				held, waiting = append(held, wouldTake), append(waiting, wouldTake)
				if !weakLogged[id] && since > 15*time.Second {
					weakLogged[id] = true
					t.logf("info", "%s waits for a node with a bigger context: its files do not fit on the free ones.", id)
				}
				continue
			}
			node, plain := chooseNodeWhy(diff, free, scores, time.Since(readySince[id]))
			note := ""
			if prefer == "strongest" {
				node = plain // "strongest" means the strongest tier, whatever the scorecard says
			} else if prefer == "" && node != "" && plain != "" && node != plain {
				note = scorecardNote(specs[id].ID, scoreOf(free, node), scoreOf(free, plain), scoreLang(lang), c.nodeLabel)
			}
			if prefer != "" && prefer != "strongest" {
				node = c.preferredNode(t, state[id], free, time.Since(readySince[id]))
			}
			if node == "" {
				held = append(held, wouldTake)
			}
			if node == "" && (prefer == "" || prefer == "strongest") && !weakLogged[id] && muchWeaker(free, scores) && time.Since(readySince[id]) > 15*time.Second {
				weakLogged[id] = true
				t.logf("info", "%s waits for a stronger model: the free ones are much smaller, and the bigger one is busy.", id)
			}
			if node == "" || !c.takeSlot(spot, node) {
				waiting = append(waiting, wouldTake)
				continue // a hard subtask waiting for the strongest model, or the node was just taken
			}
			placed++
			waited[id] = time.Since(readySince[id])
			delete(readySince, id)
			waitingLogged = false
			if note != "" && prefer == "" {
				t.logf("info", "%s", note)
			}
			t.mu.Lock()
			st := state[id]
			now := time.Now()
			st.Status, st.Node, st.Started, st.Error = "running", node, &now, ""
			st.NodeName = c.nodeLabel(node)
			t.saveLocked()
			t.mu.Unlock()
			running++
			var grp *bonGroup
			if bonEligible(bonMode, specs[id]) {
				grp = &bonGroup{}
				groupsMu.Lock()
				groups[id] = grp
				groupsMu.Unlock()
				newGroups, newSpecs, newWriters = append(newGroups, grp), append(newSpecs, specs[id]), append(newWriters, node)
			}
			subs.Add(1)
			go func(id, node string, grp *bonGroup) {
				defer subs.Done()
				var once sync.Once
				primary := node
				release := func() { once.Do(func() { c.releaseNode(primary) }) }
				// A subtask's run ends alone after a fault, like its task's (crash.go).
				defer func() {
					if p := recover(); p != nil {
						c.crashSurvived("subtask "+id+" of task "+t.ID, p, &t.mu)
						release()
						if grp != nil { // runBestOf did not get to end its extra copies
							for _, e := range grp.seal() {
								e.cancel()
							}
							groupsMu.Lock()
							delete(groups, id)
							groupsMu.Unlock()
						}
						done <- doneMsg{id, fmt.Errorf("internal error in Outpost (%s); the controller log has the details", crashMsg(p))}
					}
				}()
				var err error
				if grp != nil {
					node, err = c.runBestOf(ctx, t, specs[id], node, grp, release)
					groupsMu.Lock()
					delete(groups, id)
					groupsMu.Unlock()
				} else {
					err = c.runSubtask(ctx, t, specs[id], node)
				}
				release()
				if err == nil && ctx.Err() == nil {
					t.mu.Lock()
					review := t.Review
					t.mu.Unlock()
					if review && specs[id].Kind != "investigate" {
						c.reviewSubtask(ctx, t, specs[id], node)
					}
					t.mu.Lock()
					// Not after a Stop: a Try again or a new plan may already have set the subtask to pending for the next
					// run. Left as it is, it is settled when that run begins, or when this one ends (settleSubtasksLocked).
					if ctx.Err() == nil {
						st := t.subtask(id)
						now := time.Now()
						st.Status, st.Ended = "done", &now
						t.saveLocked()
					}
					t.mu.Unlock()
				}
				done <- doneMsg{id, err}
			}(id, node, grp)
		}
		// Stand in line for the nodes the others would take. Looked at again on every pass: how long a subtask has waited
		// decides what it settles for.
		var wants []string
		for _, n := range everyone {
			if slices.ContainsFunc(waiting, func(takes func(string) bool) bool { return takes(n.ID) }) {
				wants = append(wants, n.ID)
			}
		}
		c.wantNodes(spot, wants)
		// Best-of-N: spare nodes nobody is waiting for take extra copies of a
		// subtask that just started; if a ready subtask finds no free node,
		// extra copies give theirs up.
		unplaced := len(ready) - placed
		free := c.freeScores(scores, "")
		if unplaced == 0 {
			for i, grp := range newGroups {
				free = slices.DeleteFunc(free, func(n nodeScore) bool { return c.line.wanted(spot, n.ID) }) // somebody else's call goes first
				picked, rested := c.pickCopies(scoreOf(scores, newWriters[i]), free, c.roomyNodes(t, newSpecs[i], free, scores, 0, needs))
				var got []string
				for _, n := range picked {
					if c.tryReserve(n) {
						got = append(got, n)
					}
				}
				c.noteRested(rested, got)
				for _, n := range rested {
					if !restSaid[n.ID] && !slices.Contains(got, n.ID) {
						restSaid[n.ID] = true
						r := c.copyRecordOf(n.ID, n.Model)
						t.logf("info", "%s sits out spare copies for now: its version was picked %d of the last %d times with %s.", c.nodeLabel(n.ID), r.picked(), len(r.Results), n.Model)
					}
				}
				if len(got) < 1 {
					continue // the next subtask's files may fit where these did not
				}
				c.launchExtras(ctx, t, grp, newSpecs[i], got)
				free = c.freeScores(scores, "")
			}
		} else if len(free) == 0 || len(held) > 0 {
			groupsMu.Lock()
			gs := make([]*bonGroup, 0, len(groups))
			ids := make([]string, 0, len(groups))
			for id, g := range groups {
				gs, ids = append(gs, g), append(ids, id)
			}
			groupsMu.Unlock()
			need := unplaced
			var on func(node string) bool
			if len(free) > 0 { // only a copy on a node that a held back subtask would take is in the way
				need = len(held)
				on = func(node string) bool {
					return slices.ContainsFunc(held, func(takes func(string) bool) bool { return takes(node) })
				}
			}
			for i, g := range gs {
				if need <= 0 {
					break
				}
				need -= c.cancelExtras(t, g, ids[i], need, on)
			}
		}
		// A spare copy is not worth another person's wait either. One gives way at a time, and has a moment to end.
		spare := map[string]*bonGroup{}
		if time.Since(gaveWay) > 2*time.Second {
			groupsMu.Lock()
			maps.Copy(spare, groups)
			groupsMu.Unlock()
		}
		for id, g := range spare {
			if c.cancelExtras(t, g, id, 1, func(node string) bool { return c.line.wantedByOthers(spot, node) }) > 0 {
				gaveWay = time.Now()
				break
			}
		}
		if len(waiting) == 0 {
			woke = nil // nothing waits for a node
		}
		if running == 0 && len(waiting) > 0 {
			c.awaitTurn(ctx, spot, woke, 2*time.Second)
			continue
		}
		select {
		case <-ctx.Done():
			return
		case m := <-done:
			running--
			clear(needs) // it wrote files
			if errors.Is(m.err, errCancelled) {
				return
			}
			if errors.Is(m.err, errRequeue) {
				t.mu.Lock()
				st := state[m.id]
				st.Status, st.Node, st.NodeName, st.Started = "pending", "", "", nil
				t.saveLocked()
				t.mu.Unlock()
				if d, ok := waited[m.id]; ok {
					readySince[m.id] = time.Now().Add(-d) // it does not wait for a stronger model all over again
				}
				continue
			}
			if errors.Is(m.err, errTooWeak) && !tooWeak[m.id] {
				tooWeak[m.id] = true
				t.logf("info", "%s: %v; a stronger model gets it.", m.id, m.err)
				t.mu.Lock()
				st := state[m.id]
				st.Status, st.Node, st.NodeName, st.Started = "pending", "", "", nil
				t.saveLocked()
				t.mu.Unlock()
				continue
			}
			if m.err != nil && c.projectPaused(pid) {
				t.mu.Lock()
				st := state[m.id]
				st.Status, st.Node, st.NodeName, st.Started = "pending", "", "", nil // tried again after Resume
				t.saveLocked()
				t.mu.Unlock()
				continue
			}
			if m.err != nil {
				// Last resort: the planner writes the subtask itself, unless its files could not be saved either.
				err := c.canSave("the task's files")
				if err == nil {
					t.logf("warn", "Subtask %s failed on workers (%v); asking the planner to write it.", m.id, m.err)
					c.wantNodes(spot, nil) // or the planner's own call would wait behind this task's place for good
					err = c.plannerWritesSubtask(ctx, t, specs[m.id])
				} else {
					t.logf("error", "Subtask %s failed: %v", m.id, err)
				}
				if errors.Is(err, errCancelled) {
					return
				}
				t.mu.Lock()
				st := state[m.id]
				now := time.Now()
				st.Ended = &now
				if err != nil {
					st.Status, st.Error = "failed", explainErr(err)
				} else {
					st.Status, st.ByPlanner, st.Error = "done", true, ""
				}
				t.saveLocked()
				t.mu.Unlock()
			}
		case <-woke:
		case <-time.After(2 * time.Second):
		}
	}
	c.leaveLine(spot) // what follows makes calls of its own
	if c.holdForProject(t) {
		return
	}
	c.visualCheck(ctx, t)
	if ctx.Err() != nil {
		return
	}
	c.testAndFix(ctx, t)
}

const workerSystem = `You are a careful coding worker on a team. Write complete, working code for the files you are assigned, following the plan's interfaces exactly so your files fit with your teammates' files.

` + fileFormatHelp + `
Output only your assigned files, with no explanations before or after. When the request shows a file as too long to write out again, change that file with edit blocks as described there, not as a complete file.`

// subtaskResult is what a worker produced for a subtask, before it is written.
type subtaskResult struct {
	files map[string]string
	resp  *llmResponse
}

// runSubtask asks a worker node to write a subtask's files, retrying with feedback.
func (c *Controller) runSubtask(ctx context.Context, t *Task, spec PlanSubtask, node string) error {
	if spec.Kind == "investigate" {
		return c.investigate(ctx, t, spec, node)
	}
	res, err := c.generateSubtask(ctx, t, spec, node, "", true)
	if err != nil {
		return err
	}
	if ctx.Err() != nil {
		return errCancelled // the answer came after Stop: nothing of a stopped run is written any more
	}
	return c.commitSubtask(t, spec, node, res)
}

// fitsInTime says whether a node writing tps tokens a second (0: unknown) finishes an answer of that many tokens well
// within the time a call may take.
func fitsInTime(tokens int, tps float64) bool {
	return tps <= 0 || float64(tokens) < tps*inferTimeout.Seconds()*2/3
}

// errTooWeak ends a subtask on a model that twice left files out while a stronger one is ready. A third try on a tiny
// model nearly always fails the same way.
var errTooWeak = errors.New("two answers without the files")

// strongerReady says whether a worker of the task has a model of a higher size class than node's and no smaller context.
// Not for a subtask the person sent to one node (Redo).
func (c *Controller) strongerReady(t *Task, spec PlanSubtask, node string) bool {
	t.mu.Lock()
	pinned := t.subtask(spec.ID).Prefer != ""
	t.mu.Unlock()
	if pinned {
		return false
	}
	scores := c.scoreNodesLang(c.taskWorkers(t), "")
	mine := scoreOf(scores, node).Tier
	return slices.ContainsFunc(scores, func(n nodeScore) bool { return n.Tier > mine && c.nodeCtx(n.ID) >= c.nodeCtx(node) })
}

// savedFilesText shows a worker the files its earlier answers finished, as far as room goes, so the rest fits them.
func savedFilesText(files []string, kept map[string]string, room int) string {
	var b strings.Builder
	for _, f := range files {
		if text := kept[f]; text != "" && b.Len()+len(text) < room {
			fmt.Fprintf(&b, "<<<FILE %s>>>\n%s<<<END>>>\n", f, text)
		}
	}
	if b.Len() == 0 {
		return ""
	}
	return "\n\nSaved from your previous answers (do not write these again):\n" + b.String()
}

// mayBeEmpty says whether a file with nothing in it is a normal thing to write.
func mayBeEmpty(f string) bool {
	switch path.Base(f) {
	case "__init__.py", "requirements.txt", "py.typed", ".gitkeep", ".nojekyll":
		return true
	}
	return false
}

// generateSubtask gets the files for a subtask from one node without writing
// them. extra marks a best-of-N copy: it adds to the label and does not count
// as an attempt on the subtask.
func (c *Controller) generateSubtask(ctx context.Context, t *Task, spec PlanSubtask, node, extra string, primary bool) (*subtaskResult, error) {
	ctxTokens := c.nodeCtx(node)
	budget, maxOut := workerBudget(ctxTokens)
	answer := min(wholeFileMax, maxOut*3) // the longest file it is asked to write out again
	feedback := ""
	ask, temp := spec.Files, 0.2
	kept := map[string]string{} // files earlier answers finished
	cutWarned := map[string]bool{}
	short := map[string]bool{} // files whose new version was sent back for being much shorter
	cuts := 0                  // answers that stopped at the length limit
	var lastErr error
	for attempt := 1; attempt <= workerAttempts; attempt++ {
		user, shown := c.subtaskPrompt(t, spec, budget-len(feedback), answer, true)
		t.mu.Lock()
		plan := t.Plan
		t.mu.Unlock()
		// Judged before the rest of the project is added: that part shortens files to its own fixed limit, whatever the
		// model's context, and a bigger context would not change it.
		cut := promptWasCut(user)
		if primary && attempt == 1 {
			for f, sf := range shown {
				if sf.part && t.askedPlan().rewrites(f) {
					return nil, fmt.Errorf("%s is to be written anew, but %s has no room for all of it: give its model a larger context, or let Claude do it", f, c.nodeLabel(node))
				}
			}
		}
		user += restOfProject(t.repoDir(), plan, spec, budget-len(feedback)-len(user))
		user += deletedText(t, budget-len(feedback)-len(user)) + feedback + shown.skeleton(ask)
		if attempt == 1 && cut {
			c.warnContextCut(t, cutWarned, spec, shown, node, ctxTokens)
		}
		label := fmt.Sprintf("%s · %s%s (attempt %d)", t.Title, spec.ID, extra, attempt)
		t.logf("info", "%s: %s → %s (attempt %d)", spec.ID, spec.Title, c.nodeLabel(node), attempt)
		resp, err := c.nodeCall(ctx, t, node, llmRequest{System: workerSystem, User: user, MaxTokens: maxOut, Temperature: temp, Label: label, Sub: spec.ID}, false)
		if err != nil && !errors.Is(err, errCancelled) && isNodeProblem(err) {
			t.logf("warn", "%s is not ready (%v); %s goes back in the queue.", c.nodeLabel(node), err, spec.ID)
			if !c.nodeByHand(node) { // else it is fine, for whoever picked its model
				c.coolDown(node, 15*time.Second)
			}
			return nil, errRequeue
		}
		if primary {
			t.mu.Lock()
			t.subtask(spec.ID).Attempts++
			t.mu.Unlock()
		}
		if err != nil {
			if errors.Is(err, errCancelled) {
				return nil, err
			}
			lastErr = err
			continue
		}
		got := maps.Clone(kept)
		asked := t.askedPlan()
		wrong := shown.take(resp, spec.Files, asked, short, got)
		var missing []string
		for _, f := range spec.Files {
			if text, ok := got[f]; strings.TrimSpace(text) == "" && !(ok && mayBeEmpty(f)) {
				missing = append(missing, f)
				delete(got, f)
			}
		}
		if len(missing) > 0 {
			saved := len(got) > len(kept) // this answer finished a file, so the next one is asked for less
			stuck := false                // cut off, and the next try would be asked the same way with the same room
			lastErr = fmt.Errorf("missing %s", strings.Join(missing, ", "))
			why := "" // for the model: what was wrong with what the answer had for them
			for _, f := range missing {
				if w := wrong[f]; w != "" {
					lastErr = fmt.Errorf("the changes for %s could not be used: %s", f, firstLine(w, 200))
					why += "\n\nWhat you wrote for " + f + " was not used: " + w + "."
				}
			}
			if why == "" {
				t.logf("warn", "%s: the answer had no %s; asking for the rest.", spec.ID, strings.Join(missing, ", "))
			} else {
				t.logf("warn", "%s: %v; asking again.", spec.ID, lastErr)
			}
			feedback = "\n\nYour previous answer did not include complete content for: " + strings.Join(missing, ", ") +
				". The other files are saved. Output only these missing files, using the <<<FILE path>>> ... <<<END>>> format."
			kept, ask = got, missing
			if resp.Looped {
				lastErr = fmt.Errorf("the model kept repeating the same lines before %s was complete: try a bigger model", strings.Join(missing, ", "))
				feedback = "\n\nYour previous answer got stuck repeating the same lines before these files were complete: " + strings.Join(missing, ", ") +
					". The other files are saved. Write only these files now, each one complete and compact, and write nothing twice."
				temp = 0.6 // at the same temperature it tends to run into the same loop
			} else if resp.Cut {
				// Asking the same again would stop at the same place: keep the files it finished, ask only for the
				// rest and give the answer as much room as the context allows.
				lastErr = fmt.Errorf("the answer reached its length limit (%d tokens) before %s was complete: split the file, or load the model with a bigger context", maxOut, strings.Join(missing, ", "))
				// More room is for new files. One that exists is changed in place from now on, which is short.
				cuts++
				answer = 0
				inPlace := !slices.ContainsFunc(missing, func(f string) bool { sf, exists := shown[f]; return !exists || !sf.part && asked.rewrites(f) })
				// Edits that are cut off again get more room too, if the answer was writing them. One with no edit block
				// in it was only talking, or wrote the whole file after all: more room is more of that.
				room := min(maxOut*2, ctxTokens/2)
				grow := room > maxOut && (!inPlace || cuts > 1 && strings.Contains(resp.Text, "<<<EDIT ") && fitsInTime(room, resp.TokensPerSec))
				next := ""
				switch {
				case grow:
					next = "; giving it more room"
				case cuts == 1:
					next = "; asking for only the lines that change"
				}
				t.logf("warn", "%s: that answer was cut off at %d tokens before %s was complete%s.", spec.ID, maxOut, strings.Join(missing, ", "), next)
				stuck = cuts > 1 && !grow && !saved
				feedback = "\n\nYour previous answer was too long and was cut off before these files were complete: " + strings.Join(missing, ", ") +
					". Write only these files now, each one complete, and keep them compact."
				if slices.ContainsFunc(missing, isTestFilePath) {
					feedback += " Write far fewer tests: at most 6, one per thing the user asked for."
				}
				if grow {
					maxOut = room
				}
				budget = (ctxTokens-maxOut)*3 - len(workerSystem) - 1500
			}
			if why != "" || slices.ContainsFunc(missing, func(f string) bool {
				sf, exists := shown[f]
				return sf.edit || exists && resp.Cut && !asked.rewrites(f)
			}) {
				feedback = "\n\nYour previous answer had nothing usable for: " + strings.Join(missing, ", ") + "." + why + "\n\nWhat was usable is saved. Answer again for these files only."
				if resp.Cut && !resp.Looped { // without this the model is not told why, and writes as much again
					feedback += " It was cut off for being too long: think briefly, explain nothing, and keep each edit block to the few lines that change."
				}
			}
			if primary && (attempt == 2 || stuck) && len(kept) == 0 && c.strongerReady(t, spec, node) {
				return nil, fmt.Errorf("%w (%v)", errTooWeak, lastErr)
			}
			if stuck {
				if !t.cloudPlanner() {
					// The planner writes it now: another try here would end at the same place.
					return nil, lastErr
				}
				temp = 0.6 // a paid planner is not asked any sooner, so the last try at least does not run the same way
			}
			feedback += savedFilesText(spec.Files, kept, budget/3)
			continue
		}
		files := map[string]string{}
		for _, f := range spec.Files {
			files[f] = got[f]
		}
		return &subtaskResult{files: files, resp: resp}, nil
	}
	return nil, lastErr
}

// commitSubtask writes a generated result into the task's files.
func (c *Controller) commitSubtask(t *Task, spec PlanSubtask, node string, res *subtaskResult) error {
	for _, f := range spec.Files {
		if err := t.writeFile(f, res.files[f]); err != nil {
			return err
		}
	}
	t.touch(spec.Files...)
	resp := res.resp
	t.mu.Lock()
	st := t.subtask(spec.ID)
	now := time.Now()
	st.Status, st.Ended, st.TokPerSec = "written", &now, resp.TokensPerSec
	st.Model = c.loadedModelName(node)
	t.saveLocked()
	t.mu.Unlock()
	c.recordSpeed(node, resp.TokensPerSec)
	t.logf("info", "%s written on %s (%s output tokens, %.1f tok/s).", spec.ID, c.nodeLabel(node), fmtInt(resp.OutTokens), resp.TokensPerSec)
	return nil
}

// subtask returns the state of one of the plan's subtasks. A worker that finishes after a follow-up replaced
// the list gets a state that belongs to nothing, so its notes go nowhere instead of adding a subtask.
func (t *Task) subtask(id string) *SubtaskState {
	if s := t.subtaskIfAny(id); s != nil {
		return s
	}
	return &SubtaskState{ID: id}
}

// answerSkeleton ends a worker's prompt with the exact blocks to fill in, one per assigned file in
// order. Small models copy a shape they are shown far more reliably than they follow a sentence
// about it, and are less tempted to write a neighbour's file or return a fragment.
func answerSkeleton(files []string) string {
	var b strings.Builder
	b.WriteString("\nAnswer with exactly these blocks, in this order, and nothing else. Replace each (complete file) line with the whole file:\n")
	for _, f := range files {
		fmt.Fprintf(&b, "<<<FILE %s>>>\n(complete file)\n<<<END>>>\n", f)
	}
	return b.String()
}

// subtaskPromptWith builds a worker prompt; withCurrent adds the current
// content of existing files the subtask changes (not wanted for reviews,
// which see the new content anyway).
func (c *Controller) subtaskPromptWith(t *Task, spec PlanSubtask, budget int, withCurrent bool) string {
	prompt, _ := c.subtaskPrompt(t, spec, budget, wholeFileMax, withCurrent)
	return prompt
}

// subtaskPrompt also returns what the prompt shows of the files to change. Those of more than answer bytes are changed in place.
func (c *Controller) subtaskPrompt(t *Task, spec PlanSubtask, budget, answer int, withCurrent bool) (string, shownFiles) {
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	var b strings.Builder
	b.WriteString(t.instructionsBlock() + c.limitsBlock(t))
	fmt.Fprintf(&b, "Project: %s\n%s\nLanguage: %s\n", plan.Title, plan.Summary, plan.Language)
	if plan.TestCommand != "" {
		fmt.Fprintf(&b, "Tests run with: %s\n", plan.TestCommand)
	}
	// The planner's instructions leave out details the person gave: an exact format, an example, a name.
	if req := roundRequestText(t); req != "" {
		fmt.Fprintf(&b, "\nWhat the user asked for, in their own words. Do only your own subtask, but where this is more exact than your instructions (names, formats, examples), follow this:\n%s\n", clipText(req, min(6000, max(1000, budget/6))))
	}
	b.WriteString(quotedBlock(t, min(6000, max(1000, budget/6))))
	b.WriteString("\nAll subtasks (other workers write the files not assigned to you):\n")
	for _, s := range plan.Subtasks {
		fmt.Fprintf(&b, "- %s %s: %s\n", s.ID, s.Title, strings.Join(s.Files, ", "))
	}
	fmt.Fprintf(&b, "\nYour subtask %s: %s\n%s\n\nWrite these files: %s\n", spec.ID, spec.Title, spec.Instructions, strings.Join(spec.Files, ", "))
	// Small models go by what they read last, and the planner's retelling can lose a detail of an example.
	b.WriteString(examplesBlock(roundRequestText(t)) + differsBlock(plan))
	if slices.ContainsFunc(spec.Files, isTestFilePath) {
		// Shown code with a mistake in it, small models write a test that expects the mistake.
		b.WriteString("In tests, take every expected value from what the user asked for, never from what the code does now. If the code is wrong, its test must fail. " +
			"Write few and short tests: one for each thing the user asked for and one for each kind of mistake, at most 10 in a file. Where only the values differ, use one test with a table of cases.\n")
	}
	b.WriteString(goPackageNote(t.repoDir(), plan, spec.Files))
	if note := t.steeringText(); note != "" {
		b.WriteString(note)
	}
	// Files this subtask changes that already exist (follow-up rounds).
	var existing []string
	for _, f := range spec.Files {
		if _, err := os.Stat(filepath.Join(t.repoDir(), filepath.FromSlash(f))); err == nil {
			existing = append(existing, f)
		}
	}
	reports := c.dependencyReports(t, spec)
	var shown shownFiles
	if len(existing) > 0 && withCurrent {
		var text string
		text, shown = showFiles(t.repoDir(), existing, budget/2-b.Len(), answer, t.askedPlan(), spec.Title+"\n"+spec.Instructions+"\n"+roundRequestText(t)+"\n"+t.steeringText()+reports,
			"\nCurrent content of the existing files you are changing. Output each one complete, with your changes. Whatever the request does not ask to change must keep working as it does now: options and where they are given, defaults, names, output:\n")
		b.WriteString(text)
	}
	b.WriteString(reports)
	// Dependencies' files, trimmed to fit the worker's context window.
	var depFiles []string
	for _, d := range spec.DependsOn {
		for _, s := range plan.Subtasks {
			if s.ID == d {
				depFiles = append(depFiles, s.Files...)
			}
		}
	}
	if len(depFiles) > 0 {
		b.WriteString("\nFiles you depend on (already written):\n")
		remaining := budget - b.Len()
		indexed := repoNeedsIndex(t.repoDir(), budget*2)
		for _, f := range depFiles {
			data, err := os.ReadFile(filepath.Join(t.repoDir(), filepath.FromSlash(f)))
			if err != nil {
				continue
			}
			s := string(data)
			if indexed {
				// Large project: declarations only, not whole files.
				s = declsText(t.repoDir(), f)
			}
			if remaining <= 200 {
				fmt.Fprintf(&b, "<<<FILE %s>>>\n(omitted to fit the context window)\n<<<END>>>\n", f)
				continue
			}
			if len(s) > remaining-100 {
				s = s[:cutRune(s, remaining-100)] + "\n…(truncated)\n"
			}
			fmt.Fprintf(&b, "<<<FILE %s>>>\n%s<<<END>>>\n", f, s)
			remaining -= len(s) + len(f) + 30
		}
	}
	return b.String(), shown
}

// restOfProject shows a worker the project's files that are neither its own nor its dependencies', as far as room goes. The
// planner sees all of them, but its instructions leave out details: a worker that was to add export.go to an expense tracker
// made up the fields of the Expense type, and one that was to read orders.json made up a field name.
func restOfProject(repo string, plan *Plan, spec PlanSubtask, room int) string {
	room = min(room, restOfProjectMax)
	shown, others := map[string]bool{}, map[string]bool{}
	for _, f := range spec.Files {
		shown[f] = true
	}
	for _, s := range plan.Subtasks {
		for _, f := range s.Files {
			if slices.Contains(spec.DependsOn, s.ID) {
				shown[f] = true
			}
			others[f] = true
		}
	}
	var files []repoFile
	for _, f := range promptFiles(repo) {
		if !shown[f.Path] && f.Bytes > 0 {
			files = append(files, f)
		}
	}
	ext := map[string]bool{}
	for _, f := range spec.Files {
		ext[path.Ext(f)] = true
	}
	// The likely most useful first, since room may end: the same language, then the rest, tests last; small before large.
	rank := func(f repoFile) int {
		switch {
		case isTestFilePath(f.Path):
			return 2
		case ext[path.Ext(f.Path)]:
			return 0
		}
		return 1
	}
	sort.SliceStable(files, func(i, j int) bool {
		if a, b := rank(files[i]), rank(files[j]); a != b {
			return a < b
		}
		return files[i].Bytes < files[j].Bytes
	})
	var b strings.Builder
	left := 0
	for _, f := range files {
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(f.Path)))
		if err != nil || !textFile(data) {
			continue
		}
		text, note := strings.TrimRight(string(data), "\n")+"\n", ""
		if len(text) > room/2 || b.Len()+len(text) > room {
			text, note = declsText(repo, f.Path), " (shortened)"
		}
		if others[f.Path] {
			note += " (another subtask changes this file)"
		}
		if text == "" || b.Len()+len(text)+len(f.Path)+80 > room {
			left++
			continue
		}
		fmt.Fprintf(&b, "=== %s%s ===\n%s", f.Path, note, text)
	}
	if b.Len() == 0 {
		return ""
	}
	if left > 0 {
		fmt.Fprintf(&b, "(%s not shown)\n", countOf(left, "more file"))
	}
	return "\nThe rest of the project as it is now, for the names, types and data formats your files must fit. Do not output these files:\n" + b.String()
}

// deletedText shows a worker what the files deleted this round had in them, as far as room goes: a plan that splits a file
// deletes it before the first subtask starts, and the parts were then written from the plan's description alone. A file
// that .outpostignore hides stays hidden.
func deletedText(t *Task, room int) string {
	room = min(room, restOfProjectMax)
	var b strings.Builder
	ig := loadIgnore(t.repoDir())
	for _, f := range t.deletedFiles() {
		if ig.ignored(f) {
			continue
		}
		data, err := t.deletedFile(f)
		if err != nil || !textFile(data) || b.Len()+len(data)+len(f)+40 > room {
			continue
		}
		fmt.Fprintf(&b, "=== %s ===\n%s\n", f, strings.TrimRight(string(data), "\n"))
	}
	if b.Len() == 0 {
		return ""
	}
	return "\nFiles deleted in this change, as they were. What your files take over from them must behave exactly the same. Do not import or output these files:\n" + b.String()
}

// restOfProjectMax limits restOfProject to about 3,000 tokens: a slow node reads those in one to two minutes.
const restOfProjectMax = 9000

// goPackageNote names the package of the Go files a worker writes: the one of the files already in that folder, or main when
// the plan has a main.go there. Workers that do not see each other's files put "package roman" beside "package main".
func goPackageNote(repo string, plan *Plan, files []string) string {
	var out strings.Builder
	done := map[string]bool{}
	for _, f := range files {
		dir := path.Dir(f)
		if path.Ext(f) != ".go" || done[dir] {
			continue
		}
		done[dir] = true
		pkg := ""
		for _, s := range plan.Subtasks {
			if slices.Contains(s.Files, path.Join(dir, "main.go")) {
				pkg = "main"
			}
		}
		if pkg == "" {
			if has := goPackagesOf(repo, dir); len(has) > 0 {
				pkg = has[0]
			}
		}
		if pkg == "" {
			continue
		}
		where := "the project's top folder"
		if dir != "." {
			where = dir + "/"
		}
		fmt.Fprintf(&out, "All Go files directly in %s belong to one package: start them with `package %s`, and do not import that package from there.\n", where, pkg)
	}
	return out.String()
}

// goPackagesOf are the packages of the Go files in a folder of the project, without tests and files with a build tag.
func goPackagesOf(repo, dir string) []string {
	var out []string
	names, _ := filepath.Glob(filepath.Join(repo, filepath.FromSlash(dir), "*.go"))
	for _, n := range names {
		b, err := os.ReadFile(n)
		if err != nil || strings.HasSuffix(n, "_test.go") || bytes.Contains(b, []byte("//go:build ")) {
			continue
		}
		if a, err := parser.ParseFile(token.NewFileSet(), n, b, parser.PackageClauseOnly); err == nil && !slices.Contains(out, a.Name.Name) {
			out = append(out, a.Name.Name)
		}
	}
	return out
}

// goPackageClash refuses a new Go file whose package differs from its folder's: with it nothing there compiles any more.
// Fixers write such a file to try something out (a debug.go with its own main) and leave it behind.
func goPackageClash(repo, rel, content string) string {
	if path.Ext(rel) != ".go" || strings.HasSuffix(rel, "_test.go") || strings.Contains(content, "//go:build ") {
		return ""
	}
	a, err := parser.ParseFile(token.NewFileSet(), rel, content, parser.PackageClauseOnly)
	if err != nil {
		return ""
	}
	if has := goPackagesOf(repo, path.Dir(rel)); len(has) > 0 && !slices.Contains(has, a.Name.Name) {
		return fmt.Sprintf("error: not written: the Go files in that folder are `package %s`, and with a `package %s` file beside them nothing there compiles. To try something out, write a test, or put a program in its own folder.", has[0], a.Name.Name)
	}
	return ""
}

func writeRepoFile(repo, rel, content string) error {
	if inGitDir(rel) {
		return fmt.Errorf("refusing to write inside .git: %s", rel)
	}
	p, err := safeJoin(repo, rel)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	mode := os.FileMode(0o644)
	if st, err := os.Stat(p); err == nil && st.Mode().IsRegular() {
		mode = st.Mode().Perm() // keep an existing script executable
	}
	return writeFileAtomic(p, []byte(content), mode)
}

// repoSnapshot returns the project's files as text for a planner prompt.
func repoSnapshot(repo string, budget int) string {
	return repoSnapshotFirst(repo, budget, "")
}

// repoSnapshotFirst is repoSnapshot, but files whose names appear in hint (a
// test output) come first, so they are the last to be left out of a small
// prompt. When not all files fit, a third of the budget is for the declarations
// of the others, and what has no room even for those is counted, so the text
// stays within budget for any number of files.
func repoSnapshotFirst(repo string, budget int, hint string) string {
	files := promptFiles(repo)
	if hint != "" {
		sort.SliceStable(files, func(i, j int) bool {
			return strings.Contains(hint, path.Base(files[i].Path)) && !strings.Contains(hint, path.Base(files[j].Path))
		})
	}
	const lastLine = 60 // room for the count at the end
	whole, rest := budget, 0
	var total int64
	for _, f := range files {
		total += f.Bytes + int64(len(f.Path)+len("<<<FILE >>>\n<<<END>>>\n"))
	}
	if total > int64(budget) {
		whole = budget * 2 / 3
		rest = budget - whole - lastLine
	}
	var b strings.Builder
	left := 0
	for _, f := range files {
		size := int(f.Bytes) + len(f.Path) + len("<<<FILE >>>\n<<<END>>>\n")
		if size > whole && rest <= 0 {
			left++ // no room for any of it: not worth reading
			continue
		}
		data, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(f.Path)))
		if err != nil {
			continue
		}
		if block := fmt.Sprintf("<<<FILE %s>>>\n%s<<<END>>>\n", f.Path, data); len(block) <= whole {
			b.WriteString(block)
			whole -= len(block)
			continue
		}
		if hint != "" && strings.Contains(hint, path.Base(f.Path)) && whole/2 >= minParts { // the one it is about: the places that matter
			parts := fileParts(f.Path, string(data), hint, whole/2)
			b.WriteString(parts)
			whole -= len(parts)
			continue
		}
		block := fmt.Sprintf("<<<FILE %s>>>\n(omitted: too large for this prompt; declarations follow)\n%s<<<END>>>\n", f.Path, declsText(repo, f.Path))
		if len(block) > rest {
			block = fmt.Sprintf("<<<FILE %s>>>\n(omitted: too large for this prompt)\n<<<END>>>\n", f.Path)
		}
		if len(block) > rest {
			left++
			continue
		}
		b.WriteString(block)
		rest -= len(block)
	}
	if left > 0 {
		fmt.Fprintf(&b, "(%s not shown: no room)\n", countOf(left, "more file"))
	}
	return b.String()
}

func (c *Controller) plannerBudget(t *Task) int {
	t.mu.Lock()
	planner, orModel := t.Planner, t.ORModel
	t.mu.Unlock()
	if planner == "claude" {
		return 400000
	}
	if planner == "openrouter" {
		ctxTok := 128000 // unknown model: assume a common window
		if m := openRouterCatalog().Get(orModel); m != nil && m.Ctx > 0 {
			ctxTok = m.Ctx
		}
		return min(400000, max(8000, (ctxTok-16384)*3))
	}
	ctxTok := c.nodeCtx(strings.TrimPrefix(planner, "node:"))
	return max(ctxTok-4096, ctxTok/2) * 3 // a 4,096-token context still leaves half for the prompt
}

const plannerWriteSystem = `You are the lead engineer. A worker could not complete a subtask, so you write its files yourself, following the plan's interfaces exactly.

` + fileFormatHelp + `
When the request shows a file as too long to write out again, change that file with edit blocks as described there, not as a complete file.`

func (c *Controller) plannerWritesSubtask(ctx context.Context, t *Task, spec PlanSubtask) error {
	if spec.Kind == "investigate" {
		return c.investigate(ctx, t, spec, "")
	}
	user, shown := c.subtaskPrompt(t, spec, c.plannerBudget(t)/2, wholeFileMax, true)
	user += "\n\nCurrent project files:\n" + repoSnapshot(t.repoDir(), c.plannerBudget(t)/2)
	shown.seenIn(user)
	got, short, feedback := map[string]string{}, map[string]bool{}, ""
	maxOut := t.plannerOut(16000, cloudWriteOut)
	if !slices.ContainsFunc(spec.Files, func(f string) bool { return !shown[f].edit }) {
		maxOut = editOut // only edits are asked for: an answer that needs more is the whole file after all, and would be paid for nothing
	}
	for try := 1; ; try++ {
		resp, err := c.plannerCall(ctx, t, llmRequest{System: plannerWriteSystem, User: user + feedback + shown.skeleton(spec.Files), MaxTokens: maxOut, MinTokens: writeNeed, Temperature: 0.2, Label: "Writing " + spec.ID})
		if err != nil {
			return err
		}
		wrong := shown.take(resp, spec.Files, t.askedPlan(), short, got)
		var lost error
		feedback = ""
		for _, f := range spec.Files {
			if text, ok := got[f]; strings.TrimSpace(text) != "" || ok && mayBeEmpty(f) {
				continue
			}
			switch {
			case wrong[f] != "":
				lost = cmp.Or(lost, fmt.Errorf("the planner's changes for %s could not be used: %s", f, firstLine(wrong[f], 200)))
				feedback += "\n\nWhat you wrote for " + f + " was not used: " + wrong[f] + "."
			case resp.Cut:
				lost = cmp.Or(lost, fmt.Errorf("the planner's answer was cut off before %s was complete: %s", f, cutReason(resp)))
			default:
				why := ""
				if t.cloudPlanner() && strings.TrimSpace(resp.Text) == "" {
					why = ": " + paidEmptyReason(resp)
				}
				lost = cmp.Or(lost, fmt.Errorf("the planner did not write %s%s", f, why))
			}
		}
		if lost == nil {
			break
		}
		if feedback == "" || try == 2 { // only an answer that can be put right is worth a second call
			return lost
		}
		t.logf("warn", "%s: %v; asking again.", spec.ID, lost)
		feedback = "\n\nYour previous answer could not be used." + feedback
	}
	if ctx.Err() != nil {
		return errCancelled // the answer came after Stop: nothing of a stopped run is written any more
	}
	for _, f := range spec.Files {
		if err := t.writeFile(f, got[f]); err != nil {
			return err
		}
	}
	t.touch(spec.Files...)
	return nil
}
