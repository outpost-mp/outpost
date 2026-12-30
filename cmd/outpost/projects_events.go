package main

import (
	"time"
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
