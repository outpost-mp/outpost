package main

// A pull request can be done with, checks and all, and conflict only later, when its base branch moves on while it
// waits for a person. No watch looks at it then, so this one asks now and then: only after the base branch has moved.
// With a planner on a node the watch is started again, which solves the conflict (projects_conflicts.go). With a paid
// planner nothing is spent unasked: the task says so and has the button that starts it.

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"
)

const clashMaxAge = 30 * 24 * time.Hour // a pull request of a task left alone for longer is not asked about

var (
	clashFirst = 5 * time.Minute
	clashEvery = 30 * time.Minute
)

func (c *Controller) clashLoop() {
	for wait := clashFirst; ; wait = clashEvery {
		time.Sleep(wait)
		c.clashSweep(context.Background(), time.Now())
	}
}

// clashSweep looks at every open pull request of a finished task that nothing watches.
func (c *Controller) clashSweep(ctx context.Context, now time.Time) {
	c.mu.Lock()
	if c.safeMode || crashRepeat.Load() {
		c.mu.Unlock()
		return
	}
	var tasks []*Task
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	bases := map[string]string{} // project and branch -> its newest commit, fetched once a sweep
	for _, t := range tasks {
		c.clashLook(ctx, t, now, bases)
	}
}

func (c *Controller) clashLook(ctx context.Context, t *Task, now time.Time, bases map[string]string) {
	t.mu.Lock()
	open := t.Status == "done" && !t.deleted && !t.Pushing && !t.TreeGone && t.GitBranch != "" && t.PR != "" && t.MergedSHA == "" && t.CIFixRun == 0 &&
		(t.Ended == nil || now.Sub(*t.Ended) < clashMaxAge)
	base, owner, round, asked, stopped := t.GitBase, t.Owner, t.Round, t.ClashBase, t.CIStopped
	t.mu.Unlock()
	p := c.getProject(t.ProjectID)
	if !open || p == nil || c.projectPaused(p.ID) || c.accountOff(p.Owner) {
		return
	}
	p.mu.Lock()
	push, mine := p.GitPush, owns(owner, p.Owner)
	p.mu.Unlock()
	if _, watched := ciWatching.Load(t.ID); watched || !push || !mine {
		return
	}
	key := p.ID + " " + base
	tip, seen := bases[key]
	if !seen {
		tip = c.newestBase(p, base)
		bases[key] = tip
	}
	if tip == "" || tip == asked {
		return
	}
	looked := func() {
		t.mu.Lock()
		t.ClashBase = tip
		t.saveLocked()
		t.mu.Unlock()
	}
	ctx, cancel := context.WithTimeout(ctx, time.Minute)
	defer cancel()
	out, err := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	head := strings.TrimSpace(out)
	if err != nil || head == stopped { // given up on this commit already: its button starts it again
		return
	}
	out, err = c.taskGit(ctx, p, t, "rev-list", "--count", head+".."+tip)
	if n, _ := strconv.Atoi(strings.TrimSpace(out)); err != nil || n == 0 {
		looked()
		return
	}
	h, err := c.host(ctx, p)
	if err != nil {
		return
	}
	switch state, _ := c.conflictState(ctx, h, p, t, head); state {
	case mergeUnknown, mergeClaimed: // asked again next time
		return
	case mergeFine:
		looked()
		return
	}
	looked()
	t.actMu.Lock() // nothing of a person's comes in between, and a push meanwhile has a watch of its own
	defer t.actMu.Unlock()
	if _, watched := ciWatching.Load(t.ID); watched {
		return
	}
	paid := t.cloudPlanner()
	t.mu.Lock()
	if t.Round != round || t.Status != "done" || t.Pushing || t.CIFixRun != 0 || t.deleted {
		t.mu.Unlock()
		return
	}
	// What Outpost had left to a person stays theirs to merge.
	left := t.FinishStopped == head
	if left {
		t.FinishOff, t.FinishStopped = true, ""
	}
	if paid {
		if t.CIRound != round {
			t.CIRound, t.CIFixes, t.CITried = round, 0, nil
		}
		t.CIStopped = head // Try again (handleCIMore) watches the commit, and the watch solves it
	}
	link := t.PR
	t.saveLocked()
	t.mu.Unlock()
	if left {
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Finish: finishStoppedMsg, Text: "The merge of this pull request stays with you, as it was not merged before."})
	}
	if !paid {
		c.rewatchCI(t, p, head, round, 0)
		return
	}
	msg := fmt.Sprintf("Pull request #%d now conflicts with %s. Your planner is a paid one, so nothing is spent unasked: press Try again and Outpost solves it.", pullNumberOf(link), base)
	t.logf("warn", "%s", msg)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg, CIMore: head})
	c.notifyTask(t, "failed", msg)
}
