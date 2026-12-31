package main

// The planner picker of the message box: a paid model for just the plan of a task (Task.AfterPlan: once the plan
// is approved, a planner on the owner's nodes takes over), and Claude or OpenRouter for one message or for a whole
// conversation of a project (cloudPick).

import (
	"context"
	"errors"
	"strings"
	"time"
)

// afterSame in an approval keeps the paid planner for the whole task.
const afterSame = "same"

// checkAfterPlan checks who takes over once a plan is approved: "" (nobody), "auto" or "node:<id>".
func (c *Controller) checkAfterPlan(after string) error {
	if after == "" || after == "auto" {
		return nil
	}
	if !strings.HasPrefix(after, "node:") || c.checkPlanner(after, "") != nil {
		return errors.New("only Auto or a node can take over after the plan: pick one of them")
	}
	return nil
}

// setAfterPlanLocked takes the choice that came with an approval: afterSame keeps the paid planner, "" changes nothing.
func (t *Task) setAfterPlanLocked(after string) {
	if after == "" || !isCloudPlanner(t.Planner) {
		return
	}
	if t.AfterPlan = after; after == afterSame {
		t.AfterPlan = ""
	}
}

// handOver gives an approved task to the planner that takes over after the plan. It runs once the task's own models
// are loaded and before anything is written, so no fix, review or rewrite is paid for. "Auto" waits for a node with a
// model ready, as the subtasks do. False when the task was stopped meanwhile.
func (c *Controller) handOver(ctx context.Context, t *Task) bool {
	t.mu.Lock()
	after, planner, model, orModel, label := t.AfterPlan, t.Planner, t.ClaudeModel, t.ORModel, t.NodeLabel
	t.mu.Unlock()
	if after == "" {
		return ctx.Err() == nil
	}
	byAuto := false
	by, next := c.plannerLabel(planner, model, orModel), after
	if c.checkAfterPlan(after) != nil { // the node was removed since
		next = "auto"
	}
	since := time.Now()
	for said := false; next == "auto"; {
		woke := c.nodeWake.wait() // before the look, so a heartbeat in between still wakes us
		if p, err := c.autoPlanner(); err == nil {
			next, byAuto = p, true
			break
		}
		if !said {
			said = true
			t.logf("info", "Waiting for a node with a model ready to take over from %s.", by)
		}
		c.wakeForWork(label, since, nil) // a node may have gone to sleep while the plan waited for approval; each at most once in 10 minutes
		select {
		case <-ctx.Done():
			return false
		case <-woke:
		case <-time.After(5 * time.Second):
		}
	}
	nextLabel := c.plannerLabel(next, "", "")
	t.mu.Lock()
	if ctx.Err() != nil {
		t.mu.Unlock()
		return false
	}
	t.Planner, t.AutoPlanner, t.AfterPlan, t.PlannedBy, t.EstimateUSD = next, byAuto, "", by, 0
	t.saveLocked()
	t.mu.Unlock()
	t.logf("info", "%s made the plan; %s takes over from here.", by, nextLabel)
	return true
}

// localAfter is the node (byAuto: chosen by Auto) that takes over from the paid planner of an approved plan when a follow-up comes before the
// hand-over; false when there is nothing to hand over or no node
// is ready. t.mu must not be held.
func (c *Controller) localAfter(t *Task) (next string, byAuto, ok bool) {
	t.mu.Lock()
	after, approved := t.AfterPlan, t.Approved != nil
	t.mu.Unlock()
	if after == "" || !approved {
		return "", false, false
	}
	if after == "auto" || c.checkAfterPlan(after) != nil {
		p, err := c.autoPlanner()
		return p, true, err == nil
	}
	return after, false, true
}

// ---------- a paid model in a project's conversation ----------

// chatCloudPref starts the picker values that answer a project conversation with a paid model:
// "cloud:claude:<model>" or "cloud:openrouter" (the model set in Settings).
const chatCloudPref = "cloud:"

type cloudPick struct{ planner, model string }

func isCloudNode(node string) bool { return strings.HasPrefix(node, chatCloudPref) }

// projectOnlyNode: a picker value that only answers in a project's conversation.
func projectOnlyNode(node string) bool { return node == chatPlanner || isCloudNode(node) }

const msgProjectOnlyNode = "the project's planner, Claude and OpenRouter only answer in a project conversation"

func parseCloudPick(node string) cloudPick {
	planner, model, _ := strings.Cut(strings.TrimPrefix(node, chatCloudPref), ":")
	return cloudPick{planner, model}
}

// pickedPlanner is projectPlanner for a paid model the person picked for a message.
func (c *Controller) pickedPlanner(pick cloudPick, uid string) (planner, model, orModel string, maxUSD float64, err error) {
	c.mu.Lock()
	set := c.settings
	c.mu.Unlock()
	planner, model, orModel, maxUSD = pick.planner, pick.model, set.OpenRouterModel, set.DefaultCapUSD
	if model == "" {
		model = set.ClaudeModel
	}
	switch {
	case !isCloudPlanner(planner):
		err = errors.New("pick Claude, OpenRouter or a node to answer")
	case !c.userMayPay(uid):
		err = errors.New(msgNoPaid)
	case planner == "claude" && c.anthropicKey() == "":
		err = errors.New("add a Claude API key in Settings → API keys, or pick another model")
	case planner == "claude" && !set.knowsClaude(model):
		err = errors.New("this Claude model is not in the list any more: pick another one")
	default:
		err = c.checkPlanner(planner, orModel)
	}
	return
}

// pickNodeLocked takes the picker's choice that came with a message. once keeps the chat's own choice and uses this
// one for the next answer only. A choice that needs a project is ignored elsewhere. ch.mu must be held.
func (ch *Chat) pickNodeLocked(node string, once bool) {
	ch.onceNode = ""
	if node == "" || (projectOnlyNode(node) && ch.ProjectID == "") {
		return
	}
	if once {
		if ch.onceNode = node; isCloudNode(ch.Node) {
			ch.Node = chatPlanner // "this message" ends an earlier "whole chat"
		}
		return
	}
	ch.Node = node
}
