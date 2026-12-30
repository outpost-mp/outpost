package main

// A CI watch is noted in its task's folder (ciwatch.json) while it runs, so that a restarted
// controller, after an update for instance, carries on waiting for the checks.

import (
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

func dropCIWatch(t *Task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.dir != "" {
		_ = os.Remove(ciWatchFile(t))
	}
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
		b, err := os.ReadFile(ciWatchFile(t))
		if err != nil {
			continue
		}
		var w ciWatch
		p := c.getProject(t.ProjectID)
		if json.Unmarshal(b, &w) != nil || w.SHA == "" || p == nil || time.Since(w.Since) > ciResumeMaxAge && !p.paused.Load() {
			dropCIWatch(t)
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
			c.watchCIFrom(t, p, w.SHA, w.Round, w.Since)
		}()
	}
}
