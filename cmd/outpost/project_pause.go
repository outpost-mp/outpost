package main

// Pausing a project: nothing in it starts until it is resumed.
//
// A task of a paused project is "interrupted" with ProjectPaused set, and PausedFrom says which step it goes back to.
// Every run starts through startTask, which holds it there; a run that is under way finishes the step it is on and is
// held at the next one (holdForProject), or at once on "Stop it now". A task that waits at a spending cap or for a paid
// service keeps that pause, which resuming the project does not lift.

import (
	"cmp"
	"encoding/json"
	"log"
	"net/http"
	"slices"
	"time"
)

// pauseResearchPoll is how often research that waits for a paused project looks again. A variable for tests.
var pauseResearchPoll = time.Second

const msgProjectPaused = "This project is paused. Resume the project to go on with its tasks."

// projectPausedLocked is projectPaused for a caller that holds c.mu.
func (c *Controller) projectPausedLocked(id string) bool {
	p := c.projects[id]
	return p != nil && p.paused.Load()
}

func (c *Controller) projectPaused(id string) bool {
	if id == "" {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.projectPausedLocked(id)
}

// holdForProject holds the task when its project is paused, ending its run, and reports whether it did. No lock of the
// task may be held. pauseMu keeps a Resume from coming between the look and the mark, which would leave the task held
// in a project that runs.
func (c *Controller) holdForProject(t *Task) bool {
	c.pauseMu.Lock()
	defer c.pauseMu.Unlock()
	t.mu.Lock()
	pid := t.ProjectID
	t.mu.Unlock()
	if !c.projectPaused(pid) {
		return false
	}
	return c.holdTask(t)
}

// holdTask marks a task as waiting for its project's Resume and ends its run. c.pauseMu is held.
func (c *Controller) holdTask(t *Task) bool {
	t.mu.Lock()
	if t.deleted || taskEnded(t.Status) {
		t.mu.Unlock()
		return false
	}
	cancel := t.cancel
	t.mu.Unlock()
	if cancel != nil {
		cancel() // before the status, as Stop does: the run writes nothing once its context has ended
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.deleted || taskEnded(t.Status) {
		return false
	}
	if !c.dropPendingCIFixLocked(t) {
		t.holdLocked()
	}
	return true
}

// holdLocked writes the held state. t.mu is held.
func (t *Task) holdLocked() {
	from := t.Status
	switch from {
	case "interrupted", "paused_cap":
		from = t.PausedFrom
	}
	if from == "queued" {
		from = "" // worked out from the plan (resumeFromLocked)
	}
	said := t.ProjectPaused
	t.Status, t.PausedFrom, t.ProjectPaused = "interrupted", from, true
	t.AutoResume, t.CapKind, t.PausedWhy = false, "", ""
	t.settleSubtasksLocked()
	if !said {
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Paused with the project. It goes on when the project is resumed."})
	}
	t.saveLocked()
}

// projectTasksOf are the project's tasks, oldest first.
func (c *Controller) projectTasksOf(pid string) []*Task {
	c.mu.Lock()
	var out []*Task
	for _, t := range c.tasks {
		if t.ProjectID == pid {
			out = append(out, t)
		}
	}
	c.mu.Unlock()
	slices.SortFunc(out, func(a, b *Task) int { return cmp.Compare(a.ID, b.ID) })
	return out
}

// setPaused saves who paused the project and when; a zero at resumes it. A save that fails changes nothing.
// c.pauseMu is held.
func (p *Project) setPaused(at time.Time, by string) error {
	p.mu.Lock()
	wasAt, wasBy := p.PausedAt, p.PausedBy
	p.PausedAt, p.PausedBy = at, by
	p.mu.Unlock()
	if err := p.save(); err != nil {
		p.mu.Lock()
		p.PausedAt, p.PausedBy = wasAt, wasBy
		p.mu.Unlock()
		return err
	}
	p.paused.Store(!at.IsZero())
	return nil
}

// pauseProject stops the project from starting anything. A step under way is finished first, unless now is set.
func (c *Controller) pauseProject(p *Project, by string, now bool) error {
	c.pauseMu.Lock()
	var err error
	if !p.paused.Load() {
		err = p.setPaused(time.Now(), by)
	}
	c.pauseMu.Unlock()
	if err != nil {
		return err
	}
	for _, t := range c.projectTasksOf(p.ID) {
		c.pauseMu.Lock()
		t.mu.Lock()
		status, auto := t.Status, t.AutoResume
		t.mu.Unlock()
		// A task at a cap or without its paid service keeps that pause.
		waitsToResume := status == "interrupted" && auto
		if p.paused.Load() && (waitsToResume || now && status != "paused_cap" && t.running()) {
			c.holdTask(t)
		}
		c.pauseMu.Unlock()
	}
	c.loanKick.fire()
	return nil
}

// resumeProject starts again what the pause held, oldest first.
func (c *Controller) resumeProject(p *Project) error {
	c.pauseMu.Lock()
	err := p.setPaused(time.Time{}, "")
	c.pauseMu.Unlock()
	if err != nil {
		return err
	}
	for _, t := range c.projectTasksOf(p.ID) {
		c.resumeHeld(t)
	}
	return nil
}

func (c *Controller) resumeHeld(t *Task) {
	t.actMu.Lock()
	defer t.actMu.Unlock()
	t.mu.Lock()
	held, status, from := t.ProjectPaused && t.Status == "interrupted" && !t.deleted, t.Status, t.PausedFrom
	if held {
		t.ProjectPaused = false
	}
	t.mu.Unlock()
	if held {
		c.restartTask(t, status, from, "Resumed with the project.")
	}
}

func (c *Controller) handlePauseProject(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Now bool `json:"now"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	c.pauseResume(w, r, func(p *Project) error { return c.pauseProject(p, c.me(r).ID, req.Now) })
}

func (c *Controller) handleResumeProject(w http.ResponseWriter, r *http.Request) {
	c.pauseResume(w, r, c.resumeProject)
}

func (c *Controller) pauseResume(w http.ResponseWriter, r *http.Request, do func(*Project) error) {
	if refuseInbox(w, r.PathValue("id"), "paused") {
		return
	}
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	if err := do(p); err != nil {
		log.Printf("project %s: %v", p.ID, explainErr(err))
		writeJSON(w, 500, map[string]string{"error": explainErr(err)})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
