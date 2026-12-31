package main

// A task that was started beside a plan its owner asked to see first waits for that plan (openAsk). The plan is approved,
// stopped or deleted later, so the reason is looked at again then: when a plan or a task changes, once after a start of
// the controller, every minute in case a change was missed, and when the waiting task's own plan is ready.
//
//   - every plan it waited for was approved: it starts by itself, as it would have beside an approved plan, unless
//     something else holds it or the owner held it back in the meantime;
//   - one was stopped (also after a yes), could not be made or was deleted: that is no yes to more of the same work. It
//     keeps waiting for a click, and says what happened;
//   - one still waits: so does this task, and its reason names that plan.

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	askTick        = time.Minute
	planWaitsEnd   = " that you asked to see first still waits for you"
	planWaitsOut   = "a question or a plan of another task still waits for you" // its words may come from outside: not quoted
	planGoneHold   = "the plan that this waited for is not there any more, so you decide whether this one starts"
	planPassedHold = "the plan %q that this waited for was approved, so this one can start when you say so"
	planEndedHold  = "the plan %s, which this waited for, %s, so you decide whether this one starts"
)

// planWaits is the reason that names a plan the owner asked to see first, or that only a model says they did.
func planWaits(name string, marked bool) string {
	if s := fmt.Sprintf("the plan %q", clip(oneLine(name), 80)); !marked {
		return s + planWaitsEnd
	} else {
		return s + " for the same work still waits for you"
	}
}

// askLook is what openAsk's reason has become.
type askLook struct {
	was      string       // the reason that was looked at
	why      string       // the reason now, "" when nothing is left to wait for
	plans    []string     // the plans it still waits for
	byAnswer bool         // what ended it was an answer
	asked    *heldAsk     // the question it still waits for
	again    *TaskMessage // the owner's answer, which the plan has to be made again with
}

// lookAgain looks at the plans that a task waits for. ok is false when it waits for none. The caller holds no lock.
func (c *Controller) lookAgain(t *Task) (l askLook, ok bool) {
	t.mu.Lock()
	why, plans, created, asked := t.OpenAsk, slices.Clone(t.OpenAskPlans), t.Created, t.OpenAskOf
	title, prompt, pid, owner, first := t.Title, t.Prompt, t.ProjectID, t.Owner, t.Round <= 1
	t.mu.Unlock()
	if why == "" || !first { // it holds the first plan only (clickHoldLocked)
		return l, false
	}
	l = askLook{was: why}
	old := false // it may have waited for days: an update of Outpost is no reason to start it
	if asked != nil || strings.HasPrefix(why, notAnsweredStart) {
		return c.lookAtAnswer(t, l, asked)
	}
	if len(plans) == 0 {
		if !strings.HasSuffix(why, planWaitsEnd) {
			return l, false
		}
		// Saved by a version that kept only the words: the plan with that name.
		for _, o := range c.projectTasksOf(pid) {
			o.mu.Lock()
			if o != t && o.PlanOnly && o.Owner == owner && !o.Created.After(created) && planWaits(o.planNameLocked(), false) == why {
				plans = append(plans, o.ID)
			}
			o.mu.Unlock()
		}
		old = true
		if len(plans) == 0 {
			l.why = planGoneHold
			return l, true
		}
	}
	ended := ""
	for _, id := range plans {
		o := c.getTask(id)
		if o == nil {
			ended = firstNonEmpty(ended, planGoneHold)
			continue
		}
		o = c.newerPlan(o)
		out := c.taskOutside(o)
		o.mu.Lock()
		oid, name, status, approved, marked := o.ID, o.planNameLocked(), o.Status, o.Approved != nil, o.PlanMarked
		o.mu.Unlock()
		switch {
		case approved && status != "cancelled":
			if old {
				ended = firstNonEmpty(ended, fmt.Sprintf(planPassedHold, clip(oneLine(name), 80)))
			}
		case taskEnded(status):
			quoted, how := fmt.Sprintf("%q", clip(oneLine(name), 80)), "was stopped"
			if out {
				quoted = "of another task"
			}
			if status == "failed" {
				how = "could not be made"
			}
			ended = firstNonEmpty(ended, fmt.Sprintf(planEndedHold, quoted, how))
		default:
			l.plans = append(l.plans, oid)
			if l.why == "" {
				if l.why = planWaits(name, marked); out {
					l.why = planWaitsOut
				}
			}
		}
	}
	switch {
	case ended != "": // whatever the others come to, a person decides
		l.why, l.plans = ended, nil
	case len(l.plans) == 0:
		l.why = c.heldBackSince(t, created, title+"\n"+prompt)
	}
	return l, true
}

// planNameLocked is what a task's plan is called in a reason. t.mu is held.
func (t *Task) planNameLocked() string { return firstNonEmpty(t.Title, clip(t.Prompt, 1500)) }

// newerPlan is the plan that took the place of o (stopReplacedPlans), or o itself. A plan that a person stopped was
// refused, whatever else was planned after it.
func (c *Controller) newerPlan(o *Task) *Task {
	for range 20 { // each is newer than the one before; the count is only a guard
		o.mu.Lock()
		by := o.ReplacedBy
		o.mu.Unlock()
		n := c.getTask(by)
		if by == "" || n == nil {
			break
		}
		o = n
	}
	return o
}

// heldBackSince is what the owner wrote after the task was made that holds this work back, as a reason, or "".
func (c *Controller) heldBackSince(t *Task, created time.Time, about string) string {
	work := workWords(about)
	for _, l := range slices.Backward(c.ownerToldFor(t, time.Now()).all) {
		if !l.at.After(created) {
			break
		}
		if asksForPlan(l.text) || askFirst(l.text) != "" {
			if sharesWork(work, workWords(l.text)) {
				return fmt.Sprintf("you wrote %q", clip(oneLine(l.text), 200))
			}
		} else if l.typed && goAheadRe.MatchString(l.text) {
			break
		}
	}
	return ""
}

// applyLocked takes the new reason over, and reports whether it did. t.mu is held.
func (l askLook) applyLocked(t *Task) bool {
	if t.OpenAsk != l.was || l.again != nil { // with an answer to plan with: lookAtHold, once this plan is there
		return false
	}
	t.OpenAsk, t.OpenAskPlans, t.OpenAskOf = l.why, l.plans, l.asked
	return true
}

// lookAtHold looks at one waiting task again and starts it when nothing holds it any more.
func (c *Controller) lookAtHold(t *Task) {
	t.actMu.Lock() // as taskAct: not beside a click
	defer t.actMu.Unlock()
	l, ok := c.lookAgain(t)
	if !ok {
		return
	}
	told := c.ownerToldFor(t, time.Now())
	t.mu.Lock()
	plan := t.Plan
	if t.Status != "awaiting_approval" || t.deleted || plan == nil || t.OpenAsk != l.was {
		t.mu.Unlock() // its plan looks for itself once it is ready (planTask)
		return
	}
	t.mu.Unlock()
	ownerHold := ""
	if l.why == "" {
		ownerHold = told.holdText(t.repoDir(), plan)
	}
	if l.again != nil {
		c.planWithAnswer(t, plan, l)
		return
	}
	t.mu.Lock()
	if t.Status != "awaiting_approval" || t.deleted || t.Plan != plan || l.why == l.was && slices.Equal(l.plans, t.OpenAskPlans) || !l.applyLocked(t) {
		t.mu.Unlock()
		return
	}
	hold := l.why
	if hold == "" {
		hold = joinHolds(autoApproveHold(t, plan), ownerHold, plan)
	}
	shown := 0
	for _, m := range t.Messages {
		if m.Kind == "plan" && m.Round == t.Round && !m.Remade {
			shown++
		}
	}
	switch {
	case hold != "":
		if l.why != l.was {
			t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Waiting for you: " + hold + "."})
		} else {
			t.saveLocked()
		}
	case !t.FromChat || t.Round != 1 || shown != 1 || wroteSincePlan(t.Messages): // they are at work on this plan themselves
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "What this waited for is settled. It starts when you approve it."})
	default:
		now := time.Now()
		t.Approved, t.SelfStarted, t.Status = &now, t.Round, "running"
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Started on its own: what it waited for is settled (" + l.settled() + "). Stop it any time."})
		t.mu.Unlock()
		t.logf("info", "Started on its own: what it waited for is settled.")
		c.stopReplacedPlans(t)
		c.startTask(t, c.execTask)
		return
	}
	t.mu.Unlock()
}

// lookAtHolds looks at every waiting task, oldest first.
func (c *Controller) lookAtHolds() {
	c.mu.Lock()
	all := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		all = append(all, t)
	}
	c.mu.Unlock()
	all = slices.DeleteFunc(all, func(t *Task) bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.OpenAsk == "" || t.Status != "awaiting_approval"
	})
	sortTasksByCreated(all)
	for _, t := range all {
		c.lookAtHold(t)
	}
}

// askLoop does so for as long as the controller runs.
func (c *Controller) askLoop() {
	for {
		woke := c.askKick.wait()
		c.lookAtHolds()
		select {
		case <-woke:
		case <-time.After(askTick):
		}
	}
}
