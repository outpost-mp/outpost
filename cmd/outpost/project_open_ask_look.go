package main

// A task that was started beside a plan its owner asked to see first waits for that plan (openAsk). The plan is approved,
// stopped or deleted later, so the reason is looked at again then: when a plan or a task changes, once after a start of
// the controller, every minute in case a change was missed, and when the waiting task's own plan is ready.
//
//   - every plan it waited for was approved: it starts by itself, as it would have beside an approved plan, unless
//     something else holds it or the owner held it back in the meantime;
//   - one was stopped, failed or was deleted without having been approved: that is no yes to more of the same work. It
//     keeps waiting for a click, and says what happened;
//   - one still waits: so does this task, and its reason names that plan.

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	askTick       = time.Minute
	planWaitsEnd  = " that you asked to see first still waits for you"
	planWaitsOut  = "a question or a plan of another task still waits for you" // its words may come from outside: not quoted
	planGoneHold  = "the plan that this waited for was deleted before you approved it, so you decide whether this one starts"
	planEndedHold = "the plan %s, which you asked to see first, %s, so you decide whether this one starts"
)

// planWaits is the reason that names a plan the owner asked to see first.
func planWaits(name string) string {
	return fmt.Sprintf("the plan %q", clip(oneLine(name), 80)) + planWaitsEnd
}

// askLook is what openAsk's reason has become.
type askLook struct {
	was   string   // the reason that was looked at
	why   string   // the reason now, "" when nothing is left to wait for
	plans []string // the plans it still waits for
}

// lookAgain looks at the plans that a task waits for. ok is false when it waits for none. The caller holds no lock.
func (c *Controller) lookAgain(t *Task) (l askLook, ok bool) {
	t.mu.Lock()
	why, plans, created := t.OpenAsk, slices.Clone(t.OpenAskPlans), t.Created
	title, prompt, pid, owner, first := t.Title, t.Prompt, t.ProjectID, t.Owner, t.Round <= 1
	t.mu.Unlock()
	if why == "" || !first { // it holds the first plan only (clickHoldLocked)
		return l, false
	}
	l = askLook{was: why}
	if len(plans) == 0 {
		if !strings.HasSuffix(why, planWaitsEnd) {
			return l, false
		}
		// Saved by a version that kept only the words: the plan with that name.
		for _, o := range c.projectTasksOf(pid) {
			o.mu.Lock()
			if o != t && o.PlanOnly && o.Owner == owner && !o.Created.After(created) && planWaits(o.planNameLocked()) == why {
				plans = append(plans, o.ID)
			}
			o.mu.Unlock()
		}
		if len(plans) == 0 {
			l.why = planGoneHold
			return l, true
		}
	}
	ended := ""
	for _, id := range plans {
		o := c.getTask(id)
		if o != nil {
			if n := c.newerPlan(o, t); n != nil {
				o = n
			}
		}
		if o == nil {
			ended = firstNonEmpty(ended, planGoneHold)
			continue
		}
		out := c.taskOutside(o)
		o.mu.Lock()
		oid, name, status, approved := o.ID, o.planNameLocked(), o.Status, o.Approved != nil
		o.mu.Unlock()
		switch {
		case approved:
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
				if l.why = planWaits(name); out {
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

// newerPlan is the plan that took the place of o in its thread after o ended without a yes (stopReplacedPlans), or nil.
func (c *Controller) newerPlan(o, waiting *Task) (n *Task) {
	o.mu.Lock()
	chat, pid, owner, created, over := o.ChatID, o.ProjectID, o.Owner, o.Created, taskEnded(o.Status) && o.Approved == nil
	o.mu.Unlock()
	if !over || chat == "" || c.isMainChat(chat) {
		return nil
	}
	newest := created
	for _, x := range c.projectTasksOf(pid) {
		if x == o || x == waiting {
			continue
		}
		x.mu.Lock()
		if x.ChatID == chat && x.Owner == owner && x.PlanOnly && x.Created.After(newest) {
			n, newest = x, x.Created
		}
		x.mu.Unlock()
	}
	return n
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
	if t.OpenAsk != l.was {
		return false
	}
	t.OpenAsk, t.OpenAskPlans = l.why, l.plans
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
		if m.Kind == "plan" && m.Round == t.Round {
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
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "The plan that this waited for was approved. This one starts when you approve it."})
	default:
		now := time.Now()
		t.Approved, t.SelfStarted, t.Status = &now, t.Round, "running"
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Started on its own: you approved the plan that it waited for. Stop it any time."})
		t.mu.Unlock()
		t.logf("info", "Started on its own: the plan that it waited for was approved.")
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
