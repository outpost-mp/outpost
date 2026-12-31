package main

// A CI watch is noted in its task's folder (ciwatch.json) while it runs, so that a restarted
// controller, after an update for instance, carries on waiting for the checks.

import (
	"context"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"
)

const ciResumeMaxAge = 24 * time.Hour // an older watch is dropped: nobody is waiting for it any more

type ciWatch struct {
	SHA   string    `json:"sha"`
	Round int       `json:"round"`
	Since time.Time `json:"since"`
	// Base: it watches the base branch after the task's merge, not the task's own branch (projects_finish_base.go).
	Base *baseWatch `json:"base,omitempty"`
	// Review: what Task.CIBack goes back from is a reading of the pull request, not a fix after failing checks.
	Review bool `json:"review,omitempty"`
}

// watchFrom goes on with a watch, whichever kind it is.
func (c *Controller) watchFrom(t *Task, p *Project, w ciWatch) {
	if w.Base != nil {
		c.watchBase(t, p, w)
		return
	}
	c.watchCIFrom(t, p, w.SHA, w.Round, w.Since)
}

func ciWatchFile(t *Task) string { return filepath.Join(t.dir, "ciwatch.json") }

func saveCIWatch(t *Task, w ciWatch) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.deleted || t.dir == "" {
		return
	}
	b, _ := json.Marshal(w)
	if err := writeFileAtomic(ciWatchFile(t), b, 0o600); err != nil {
		log.Printf("task %s: could not note the CI watch, so a restart would end it: %v", t.ID, explainErr(err))
	}
}

// key is what ciWatching holds while the watch runs.
func (w ciWatch) key() string {
	if w.Base != nil {
		return w.Base.key()
	}
	return w.SHA
}

// dropCIWatch removes the note of the watch with this key: another one may have written its own meanwhile.
func dropCIWatch(t *Task, key string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dir == "" {
		return
	}
	var w ciWatch
	if b, err := os.ReadFile(ciWatchFile(t)); err == nil && json.Unmarshal(b, &w) == nil && w.key() != key {
		return
	}
	_ = os.Remove(ciWatchFile(t))
}

// resumeCIWatches starts again every watch a restart cut off. watchCI itself ends one whose task has
// moved on, and counts its time limit from when the watch first began, after one look at the checks.
// In safe mode or after repeated crashes nothing is resumed (a watch can start a fix); the notes stay
// for the next start.
func (c *Controller) resumeCIWatches() {
	c.mu.Lock()
	if c.safeMode || crashRepeat.Load() {
		c.mu.Unlock()
		return
	}
	tasks := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		var w ciWatch
		t.mu.Lock()
		back := t.CIBack
		if back != nil && t.Status == "done" { // its fix was cut off before it changed anything
			w, t.CIBack = *back, nil
			w.Since = time.Now()
			t.saveLocked()
		} else {
			back = nil
		}
		t.mu.Unlock()
		if back == nil {
			b, err := os.ReadFile(ciWatchFile(t))
			if err != nil {
				go c.offerStuckCI(context.Background(), t)
				continue
			}
			if json.Unmarshal(b, &w) != nil {
				w = ciWatch{}
			}
		}
		p := c.getProject(t.ProjectID)
		if w.SHA == "" && w.Base == nil || p == nil || time.Since(w.Since) > ciResumeMaxAge && !p.paused.Load() {
			dropCIWatch(t, w.key())
			t.closeKeptOf(keepFix)
			continue
		}
		t.mu.Lock()
		node, onNode := strings.CutPrefix(t.Planner, "node:")
		t.mu.Unlock()
		go func() {
			// A failed check starts a fix at once: give the planner's node time to come back first.
			for end := time.Now().Add(autoResumeWait); onNode && !slices.Contains(c.workerNodes(), node) && time.Now().Before(end); {
				time.Sleep(time.Second)
			}
			c.watchFrom(t, p, w)
			if t.idle() && !p.paused.Load() { // no fix began, so the one before the restart has nothing left to ask
				t.closeKeptOf(keepFix)
			}
		}()
	}
}
