package main

// Task chains: a saved task can name another saved task of the same person to run when
// one of its runs ends ("then run"), for example a review after a build, or a changelog
// after a review. The next task starts in its own project with that project's files, as
// any run of a saved task would. A chain stops when the next step is missing, belongs to
// someone else, would repeat a step, is the 11th step, or when the finished task did not
// end the way the chain asked for.

import (
	"errors"
	"fmt"
	"log"
	"time"
)

// maxChainSteps is how many tasks one chain may start in a row, the first included.
const maxChainSteps = 10

// setThen validates and stores the chain link of t (a copy being edited or a new one).
// An empty then clears it. Someone else's saved task, itself and anything that would
// lead back to itself are refused.
func (c *Controller) setThen(t *Template, then, when string) error {
	if then == "" {
		t.Then, t.ThenWhen = "", ""
		return nil
	}
	switch when {
	case "", "passed", "always":
	default:
		return errors.New(`"then_when" is "passed" or "always"`)
	}
	if when == "" {
		when = "passed"
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	seen := map[string]bool{t.ID: true}
	for next, hops := then, 0; next != ""; hops++ {
		n := c.templateLocked(next)
		if n == nil || ownerID(n.Owner) != ownerID(t.Owner) {
			return errors.New("no such saved task to run next")
		}
		if seen[next] || hops >= maxChainSteps {
			return errors.New("that would make the chain run in a circle or longer than 10 steps")
		}
		seen[next] = true
		next = n.Then
	}
	if t.Headless {
		if n := c.templateLocked(then); n != nil && !n.Headless {
			return errors.New("a headless saved task can only be followed by another headless one (nobody is there to answer questions)")
		}
	}
	t.Then, t.ThenWhen = then, when
	return nil
}

// chainNext is called when a task ends: failed or done. It starts the next saved task of the
// chain if the rules allow it. It never fails the finished task.
func (c *Controller) chainNext(t *Task) {
	c.fireTaskEvent(t) // event triggers (triggers.go): every task that ends done or failed passes here
	c.chainFrom(t, false)
}

// chainAfterFix is called when a CI fix (projects_ci.go) ended a round once more. If the round's chain was held back by
// failing tests and nothing else, and they pass now, the chain goes on. Everything else followed the round's first end.
func (c *Controller) chainAfterFix(t *Task) { c.chainFrom(t, true) }

func (c *Controller) chainFrom(t *Task, afterFix bool) {
	t.mu.Lock()
	tplID, owner, status, tests, declined, round := t.Template, t.Owner, t.Status, t.TestStatus, t.Declined, t.Round
	if afterFix && (t.ChainHeld == 0 || t.ChainHeld != round || status != "done" || tests != "passed") {
		t.mu.Unlock()
		return
	}
	if t.ChainHeld != 0 { // taken off before anything starts, so that a round's chain starts once
		t.ChainHeld = 0
		t.saveLocked()
	}
	chain := append([]string(nil), t.Chain...)
	t.mu.Unlock()
	if tplID == "" || (status != "done" && status != "failed") {
		return
	}
	c.mu.Lock()
	tpl := c.templateLocked(tplID)
	paused := c.settings.SchedulesPaused
	var then, when string
	if tpl != nil {
		then, when = tpl.Then, tpl.ThenWhen
	}
	c.mu.Unlock()
	if then == "" {
		return
	}
	stop := func(why string) {
		log.Printf("chain: stopped after saved task %s: %s", tplID, why)
		c.mu.Lock()
		if n := c.templateLocked(then); n != nil {
			now := time.Now()
			n.addRunLocked(TplRun{At: now, Kind: "not_started", Note: "Chain stopped: " + why})
			c.saveTemplatesLocked()
		}
		c.mu.Unlock()
	}
	if paused {
		stop("schedules are paused")
		return
	}
	ok := status == "done" && tests != "failing"
	if when == "always" {
		ok = true
	}
	if !ok { // the chain was asked to go on only after a pass; nothing to report
		if status == "done" {
			t.mu.Lock()
			if t.Round == round {
				t.ChainHeld = round
				t.saveLocked()
			}
			t.mu.Unlock()
		}
		return
	}
	if declined {
		stop("a command was skipped (not approved) in the previous step")
		return
	}
	if len(chain) == 0 {
		chain = []string{tplID}
	}
	for _, id := range chain {
		if id == then {
			stop("the next step already ran in this chain")
			return
		}
	}
	if len(chain) >= maxChainSteps {
		stop("a chain stops after 10 steps")
		return
	}
	c.mu.Lock()
	next := c.templateLocked(then)
	var req createReq
	headless := false
	nextOwner := ""
	if next != nil {
		req, headless, nextOwner = next.Request, next.Headless, next.Owner
	}
	c.mu.Unlock()
	switch {
	case next == nil:
		stop("the next saved task no longer exists")
		return
	case ownerID(nextOwner) != ownerID(owner):
		stop("the next saved task belongs to someone else")
		return
	}
	c.mu.Lock()
	active := c.activeUserLocked(ownerID(nextOwner)) != nil
	c.mu.Unlock()
	if !active {
		stop("the account that owns it is disabled")
		return
	}
	tk, _, err := c.createTask(req, nil, createOpts{Template: then, Unattended: headless, Chain: append(chain, then)})
	now := time.Now()
	c.mu.Lock()
	if n := c.templateLocked(then); n != nil {
		if err != nil {
			n.addRunLocked(TplRun{At: now, Kind: "not_started", Note: "Chain: " + err.Error()})
		} else {
			n.LastRun, n.LastTask, n.LastNote = &now, tk.ID, ""
			n.addRunLocked(TplRun{At: now, Task: tk.ID, Kind: "chain", Note: fmt.Sprintf("After %q", tplName(c, tplID))})
		}
		c.saveTemplatesLocked()
	}
	c.mu.Unlock()
	if err != nil {
		go c.deliverNotificationTo(owner, "failed", "Task chain", "The next step did not start: "+err.Error(), "")
	}
}

func tplName(c *Controller, id string) string {
	if t := c.templateLocked(id); t != nil {
		return t.Name
	}
	return id
}
