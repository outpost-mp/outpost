package main

// The spending caps are checked against what was spent. A call that is under way has spent nothing yet, so calls made
// side by side (a plan's subtasks, several tasks) each saw the same room and passed the cap together. Each call now
// holds its estimate until its cost is counted.

import (
	"context"
	"math"
	"sync"
)

// capHolds is what the paid calls of tasks that are under way may still cost.
type capHolds struct {
	mu    sync.Mutex
	total float64            // all of them, against the monthly cap
	task  map[string]float64 // by task id, against its own cap
	proj  map[string]float64 // by project id, against the project's cap
	freed chan struct{}      // closed when one of them ends
}

// capFit is fitOutput for one call of a task under its caps (its own, its project's, the monthly one), less what the calls under way hold. When it fits it holds
// the estimate: release must be called once the cost is counted. When it fits only without the calls under way, wait is
// closed when one of them ends. Else kind and est say which cap to pause for.
func (c *Controller) capFit(t *Task, taskCap float64, estFor func(int) float64, want, need int) (maxOut int, release func(), wait <-chan struct{}, est float64, kind string) {
	h := &c.holds
	h.mu.Lock()
	defer h.mu.Unlock()
	t.mu.Lock()
	id, taskRoom, pid := t.ID, taskCap-t.CostUSD, t.ProjectID // read here: a call that just ended is counted or still held
	t.mu.Unlock()
	month := math.Inf(1)
	if limit, spent := c.monthlyCap(); limit > 0 {
		month = limit - spent
	}
	project := math.Inf(1)
	if limit, spent := c.projectCap(pid); limit > 0 {
		project = limit - spent
	}
	// What it would get with nothing under way. An answer is only cut short for money already spent: what is held
	// may well come back, so a call that would get less because of it waits instead.
	freeOut, free, fits := fitOutput(estFor, want, need, min(month, project, taskRoom))
	maxOut, est, ok := fitOutput(estFor, want, need, min(month-h.total, project-h.proj[pid], taskRoom-h.task[id]))
	if fits && free <= 0 {
		maxOut, est, ok = freeOut, free, true // a model that costs nothing waits for nobody
	}
	if fits && h.total > 0 && (!ok || maxOut < freeOut) {
		if h.freed == nil {
			h.freed = make(chan struct{})
		}
		return 0, nil, h.freed, free, ""
	}
	if !ok {
		if _, e, fits := fitOutput(estFor, want, need, month); !fits {
			return 0, nil, nil, e, "monthly"
		}
		if _, e, fits := fitOutput(estFor, want, need, project); !fits {
			return 0, nil, nil, e, "project"
		}
		return 0, nil, nil, est, ""
	}
	if h.task == nil {
		h.task, h.proj = map[string]float64{}, map[string]float64{}
	}
	h.total += est
	h.task[id] += est
	h.proj[pid] += est
	var once sync.Once
	return maxOut, func() {
		once.Do(func() {
			h.mu.Lock()
			defer h.mu.Unlock()
			h.total -= est
			if h.task[id] -= est; h.task[id] < 1e-9 {
				delete(h.task, id)
			}
			if h.proj[pid] -= est; h.proj[pid] < 1e-9 {
				delete(h.proj, pid)
			}
			if len(h.task) == 0 {
				h.total = 0 // no rounding left over
			}
			if h.freed != nil {
				close(h.freed)
				h.freed = nil
			}
		})
	}, nil, est, ""
}

// wake has whoever waits look again, after a cap was changed.
func (h *capHolds) wake() {
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.freed != nil {
		close(h.freed)
		h.freed = nil
	}
}

// waitForHold waits for one of the calls under way to end.
func waitForHold(ctx context.Context, wait <-chan struct{}) error {
	select {
	case <-wait:
		return nil
	case <-ctx.Done():
		return errCancelled
	}
}
