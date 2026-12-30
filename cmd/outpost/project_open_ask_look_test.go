package main

import (
	"strings"
	"testing"
	"time"
)

// heldRig is a project chat with the plan "stats" that its owner asked to see, and a second task held by it.
func heldRig(t *testing.T) (c *Controller, p *Project, main *Chat, plan, held *Task) {
	t.Helper()
	c, p, main, th, set := openAskRig(t)
	retireTasksAtCleanup(t, c)
	p.slot <- struct{}{} // a task that starts waits here
	set(main, ChatMsg{Role: "user", Text: "Add mean() to stats.py"}, ChatMsg{Role: "assistant", Text: "Started."})
	set(th)
	plan = planThatWaits(t, c, p, "k1", "stats", th.ID)
	plan.PlanOnly, plan.Prompt = true, "Add median() to stats.py"
	held = planThatWaits(t, c, p, "k2", "stats mean", main.ID)
	held.Prompt, held.FromChat = "Add mean() to stats.py", true
	plan.Created, held.Created = time.Now().Add(-2*time.Minute), time.Now().Add(-time.Minute)
	h := c.openHoldOf(p, main.ID, "stats mean", held.Prompt)
	if len(h.plans) != 1 || h.plans[0] != plan.ID || h.why != planWaits("stats", false) {
		t.Fatalf("not held by the plan: %+v", h)
	}
	held.OpenAsk, held.OpenAskPlans = h.why, h.plans
	return c, p, main, plan, held
}

func planThatWaits(t *testing.T, c *Controller, p *Project, id, title, chat string) *Task {
	t.Helper()
	tk := gapTask(t, c, p, id, "", "awaiting_approval")
	tk.Title, tk.ChatID = title, chat
	tk.Plan = &Plan{Title: title, Subtasks: []PlanSubtask{{ID: "t1", Title: "a", Files: []string{"stats.py"}}}}
	tk.Messages = []TaskMessage{{ID: "m1", Role: "assistant", Kind: "plan", Plan: tk.Plan, Round: 1}}
	return tk
}

func holdNow(tk *Task) (status, why string, self int) {
	tk.mu.Lock()
	defer tk.mu.Unlock()
	return tk.Status, tk.OpenAsk, tk.SelfStarted
}

// On the real cluster two tasks still waited for a plan that was approved and built.
func TestHeldTaskStartsOnceThePlanIsApproved(t *testing.T) {
	for _, legacy := range []bool{false, true} { // legacy: saved by a version that kept only the words, looked at while the plan waits
		c, _, _, plan, held := heldRig(t)
		if legacy {
			held.OpenAskPlans = nil
		}
		c.lookAtHolds()
		if st, why, _ := holdNow(held); st != "awaiting_approval" || why != planWaits("stats", false) {
			t.Fatalf("started before the plan was approved: %s %q", st, why)
		}
		woke := c.askKick.wait()
		if code, msg := c.approvePlan(plan, approveOpts{}); code != 200 {
			t.Fatal(code, msg)
		}
		select {
		case <-woke:
		default:
			t.Error("the approval wakes nobody")
		}
		c.lookAtHolds()
		if st, why, self := holdNow(held); st == "awaiting_approval" || why != "" || self != 1 {
			t.Errorf("legacy %v: still held: %s %q %d", legacy, st, why, self)
		}
	}
}

// A no to the plan is no yes to more of the same work: it waits for a click, with the reason as it is now.
func TestHeldTaskAfterAPlanThatWasNotApproved(t *testing.T) {
	for name, x := range map[string]struct {
		do   func(c *Controller, p *Project, plan, held *Task)
		says string
	}{
		"stopped": {func(c *Controller, _ *Project, plan, _ *Task) { plan.setStatus("cancelled") }, `the plan "stats", which this waited for, was stopped`},
		"failed":  {func(c *Controller, _ *Project, plan, _ *Task) { plan.setStatus("failed") }, "could not be made"},
		"deleted": {func(c *Controller, _ *Project, plan, _ *Task) { c.deleteTaskNow(plan) }, "is not there any more"},
		"deleted, only the words saved": {func(c *Controller, _ *Project, plan, held *Task) {
			held.OpenAskPlans = nil
			c.deleteTaskNow(plan)
		}, "is not there any more"},
		"planned again": {func(c *Controller, _ *Project, plan, _ *Task) { plan.setStatus("planning") }, "still waits for you"},
		"replaced by a newer plan": {func(c *Controller, p *Project, plan, _ *Task) {
			plan.setStatus("cancelled")
			n := planThatWaits(t, c, p, "k3", "stats with tests", plan.ChatID)
			n.PlanOnly, plan.ReplacedBy = true, n.ID
		}, planWaits("stats with tests", false)},
		"stopped, and another plan in its thread": {func(c *Controller, p *Project, plan, _ *Task) {
			plan.setStatus("cancelled")
			planThatWaits(t, c, p, "k3", "colors", plan.ChatID).PlanOnly = true
		}, `the plan "stats", which this waited for, was stopped`},
		"approved, then stopped": {func(c *Controller, _ *Project, plan, _ *Task) {
			now := time.Now()
			plan.Approved = &now
			plan.setStatus("cancelled")
		}, "was stopped"},
		"approved before the update": {func(c *Controller, _ *Project, plan, held *Task) {
			now := time.Now()
			plan.Approved, held.OpenAskPlans = &now, nil
			plan.setStatus("done")
		}, "can start when you say so"},
		"one approved, one stopped": {func(c *Controller, p *Project, plan, held *Task) {
			now := time.Now()
			plan.Approved = &now
			planThatWaits(t, c, p, "k3", "stats page", "").Status = "cancelled"
			held.OpenAskPlans = append(held.OpenAskPlans, "k3")
		}, `the plan "stats page"`},
		"one approved, one waits": {func(c *Controller, p *Project, plan, held *Task) {
			now := time.Now()
			plan.Approved = &now
			planThatWaits(t, c, p, "k3", "stats page", "")
			held.OpenAskPlans = append(held.OpenAskPlans, "k3")
		}, planWaits("stats page", false)},
	} {
		t.Run(name, func(t *testing.T) {
			c, p, _, plan, held := heldRig(t)
			x.do(c, p, plan, held)
			c.lookAtHolds()
			n := len(held.Messages)
			c.lookAtHolds() // and says it once
			st, why, _ := holdNow(held)
			if st != "awaiting_approval" || !strings.Contains(why, x.says) || len(held.Messages) != n {
				t.Errorf("%s %q, %d then %d messages", st, why, n, len(held.Messages))
			}
			if code, _ := c.approvePlan(held, approveOpts{HeldBlocked: true}); code != 403 {
				t.Errorf("a program approved it: %d", code)
			}
		})
	}
}

// Nothing starts by itself past another reason, or past the person who is at work on this plan.
func TestHeldTaskKeepsItsOtherHolds(t *testing.T) {
	for name, x := range map[string]struct {
		do   func(main *Chat, held *Task)
		says string
	}{
		"deletes a file":   {func(_ *Chat, held *Task) { held.Plan.Delete = []string{"old.py"} }, "deletes old.py"},
		"outside text":     {func(_ *Chat, held *Task) { held.HoldReason = taintedHold }, taintedHold},
		"asked for a plan": {func(_ *Chat, held *Task) { held.PlanOnly = true }, planOnlyHold},
		"held back since": {func(main *Chat, _ *Task) {
			main.Messages = append(main.Messages, ChatMsg{ID: "late", Role: "user", Text: "Don't build the mean() for stats.py yet", ByHand: true, At: time.Now()})
		}, "Don't build the mean()"},
		"wrote about the plan": {func(_ *Chat, held *Task) {
			held.Messages = append(held.Messages, TaskMessage{Role: "user", Text: "hm", Round: 1})
		}, "starts when you approve it"},
	} {
		t.Run(name, func(t *testing.T) {
			c, _, main, plan, held := heldRig(t)
			x.do(main, held)
			now := time.Now()
			plan.Approved = &now
			c.lookAtHolds()
			if st, _, _ := holdNow(held); st != "awaiting_approval" || !strings.Contains(held.Messages[len(held.Messages)-1].Text, x.says) {
				t.Errorf("%s, %+v", st, held.Messages)
			}
		})
	}
}

// A question that waits for an answer goes before a plan: only a plan's yes starts the work by itself.
func TestAQuestionHoldsBeforeAPlan(t *testing.T) {
	c, p, main, _, _ := heldRig(t)
	q := gapTask(t, c, p, "k0", "", "awaiting_answers")
	q.Title, q.ChatID = "stats mean", main.ID
	q.Messages = []TaskMessage{{ID: "m1", Kind: "questions", Time: time.Now(), Questions: []Question{{ID: "q", Question: "Should mean() in stats.py skip None?", Options: []string{"Yes", "No"}}}}}
	if h := c.openHoldOf(p, main.ID, "stats mean", "Add mean() to stats.py"); len(h.plans) != 0 || !strings.Contains(h.why, "skip None") {
		t.Errorf("%+v", h)
	}
}

// The plan it waits for is approved while its own is being made.
func TestHeldTaskLooksWhenItsPlanIsReady(t *testing.T) {
	for status, starts := range map[string]bool{"done": true, "awaiting_approval": false, "cancelled": false} {
		tk := runChatPlan(t, dicePlan, nil, func(c *Controller, tk *Task) {
			first := &Task{ID: "first", Title: "stats", Status: status, Round: 1, PlanOnly: true}
			if starts {
				first.Approved = new(time.Time)
			}
			c.tasks[first.ID] = first
			tk.OpenAsk, tk.OpenAskPlans = planWaits("stats", false), []string{first.ID}
		})
		tk.mu.Lock()
		if (tk.Approved != nil) != starts || (tk.OpenAsk == "") != starts {
			t.Errorf("%s: %v %q", status, tk.Approved, tk.OpenAsk)
		}
		tk.mu.Unlock()
	}
}
