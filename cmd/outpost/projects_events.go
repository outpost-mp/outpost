package main

import (
	"fmt"
	"strings"
	"time"

	"outpost/internal/llm"
)

// maxProjectEvents is how many notices a project keeps; the oldest drop off.
const maxProjectEvents = 60

// ProjectEvent is a short notice about a change to the project (its instructions, its planner,
// a memory saved for it, files uploaded). The conversation shows them as quiet lines between
// the messages, so a change never happens silently. Old binaries ignore the field.
type ProjectEvent struct {
	At   time.Time `json:"at"`
	Kind string    `json:"kind"` // instructions | planner | memory | upload | git
	Text string    `json:"text"`
}

// projectEvent records a notice and saves the project. Call it without holding p.mu.
func (c *Controller) projectEvent(p *Project, kind, text string) {
	if p == nil || text == "" {
		return
	}
	p.mu.Lock()
	p.Events = append(p.Events, ProjectEvent{At: time.Now().UTC(), Kind: kind, Text: text})
	if n := len(p.Events); n > maxProjectEvents {
		p.Events = append([]ProjectEvent(nil), p.Events[n-maxProjectEvents:]...)
	}
	p.mu.Unlock()
	_ = p.save()
}

// projectEventsCopy returns a copy of the project's notices for the overview.
func (p *Project) projectEventsCopy() []ProjectEvent {
	p.mu.Lock()
	defer p.mu.Unlock()
	return append([]ProjectEvent{}, p.Events...)
}

// knownPlanner refuses a planner setting that names nothing: a typed or scripted value is checked before it is
// saved. Whether a paid one has its API key is for the task that uses it to say (checkPlanner).
func (c *Controller) knownPlanner(p string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.knownPlannerLocked(p)
}

func (c *Controller) knownPlannerLocked(p string) error {
	switch p {
	case "", "auto", "auto_api", "claude", "openrouter":
		return nil
	}
	id, node := strings.CutPrefix(p, "node:")
	if node && c.nodes[id] != nil {
		return nil
	}
	return fmt.Errorf("unknown planner %q: use auto, auto_api, claude, openrouter or node:<id> of a node on the Nodes page", clipRunes(p, 80))
}

const plannerNoteStart = "Planner changed to "

// plannerName is a planner setting in words. model also names the model a node has loaded now.
func (c *Controller) plannerName(planner, claudeModel string, model bool) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	switch planner {
	case "":
		return "the default"
	case "auto":
		return "Auto"
	case "auto_api":
		return "Auto, then paid"
	case "claude":
		return llm.ClaudeLabel(firstNonEmpty(claudeModel, c.settings.ClaudeModel))
	case "openrouter":
		return openRouterLabel(c.settings.OpenRouterModel)
	}
	id := strings.TrimPrefix(planner, "node:")
	n := c.nodes[id]
	if n == nil {
		if strings.HasPrefix(planner, "node:") || strings.HasPrefix(planner, "nd_") {
			return "a node that has since been removed"
		}
		return planner // a note already in words
	}
	if name := c.chatNodeModelLocked(id); model && name != "" {
		return name + " on " + displayName(n)
	}
	return "the local model on " + displayName(n)
}

// readablePlannerNotes puts words in place of the ids that older notes were saved with.
func (c *Controller) readablePlannerNotes(events []ProjectEvent) []ProjectEvent {
	for i, e := range events {
		v, ok := strings.CutPrefix(e.Text, plannerNoteStart)
		if !ok || e.Kind != "planner" {
			continue
		}
		switch {
		case v == "claude": // which Claude model it was then is not known
			v = "Claude"
		case v == "openrouter":
			v = "OpenRouter"
		case v == "auto" || v == "auto_api" || strings.HasPrefix(v, "node:") || strings.HasPrefix(v, "nd_"):
			v = c.plannerName(v, "", false)
		}
		events[i].Text = plannerNoteStart + v
	}
	return events
}
