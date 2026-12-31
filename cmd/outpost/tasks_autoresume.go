package main

import (
	"fmt"
	"strings"
	"time"
)

// autoResumeWait is how long after a restart the controller waits for a node
// with a loaded model before leaving interrupted tasks for the user.
const autoResumeWait = 10 * time.Minute

// autoResumeEligible says whether an interrupted task may resume without the
// user. Only tasks on a local planner qualify: Claude and OpenRouter cost
// money, so a restart must never spend it. Tasks that stopped at the spending
// cap also wait for the user. An approved plan that a node takes over counts as local: nothing more is paid for.
func autoResumeEligible(t *Task) bool {
	return strings.HasPrefix(resumePlanner(t), "node:") && t.PausedFrom != "paused_cap"
}

// resumePlanner is who goes on with an interrupted task ("node:" when any node may). t.mu must be held.
func resumePlanner(t *Task) string {
	switch {
	case t.Approved == nil || t.AfterPlan == "":
		return t.Planner
	case t.AfterPlan == "auto":
		return "node:"
	}
	return t.AfterPlan
}

// nudgeResume wakes autoResumeInterrupted at once; called on every node
// heartbeat, so a task resumes the moment its node reports a loaded model.
func (c *Controller) nudgeResume() {
	select {
	case c.resumeWake <- struct{}{}:
	default:
	}
}

// autoResumeInterrupted resumes the tasks loadTasks marked, each as soon as
// its planner node can run inference. It wakes on every node heartbeat
// (nudgeResume) and also checks every tick, for up to wait.
func (c *Controller) autoResumeInterrupted(wait, tick time.Duration) {
	deadline := time.Now().Add(wait)
	for {
		// Copy the list and let go of c.mu before taking any task's lock: task
		// dispatch holds a task's lock while it takes c.mu (nodeLabel), so
		// holding both the other way round can freeze the controller.
		c.mu.Lock()
		off := c.settings.AutoResumeOff || c.safeMode || crashRepeat.Load() // crash.go: not after a second crash within the hour
		all := make([]*Task, 0, len(c.tasks))
		for _, t := range c.tasks {
			all = append(all, t)
		}
		c.mu.Unlock()
		var cands []*Task
		for _, t := range all {
			t.mu.Lock()
			if t.AutoResume {
				cands = append(cands, t)
			}
			t.mu.Unlock()
		}
		if len(cands) == 0 {
			return
		}
		ready := map[string]bool{}
		for _, id := range c.workerNodes() {
			ready[id] = true
		}
		timedOut := time.Now().After(deadline)
		waiting := false
		for _, t := range cands {
			t.mu.Lock()
			still := t.AutoResume && t.Status == "interrupted"
			status, from := t.Status, t.PausedFrom
			node := strings.TrimPrefix(resumePlanner(t), "node:")
			up := ready[node] || node == "" && len(ready) > 0
			act := !still || off || up || timedOut
			if act {
				t.AutoResume = false
				if !still || !up || off {
					t.saveLocked() // restartTask saves the resumed ones
				}
			}
			t.mu.Unlock()
			if !act {
				waiting = true
			}
			if !act || !still {
				continue
			}
			said := restartStopped // left for the Resume button, and told in the project chat
			switch {
			case off:
			case up:
				c.restartTask(t, status, from, "The controller restarted, so this task resumed automatically; finished subtasks were kept.")
				continue
			case node == "":
				said = fmt.Sprintf("No node came back with a loaded model within %d minutes. Click Resume when one is ready.", int(wait/time.Minute))
				t.logf("warn", "%s", said)
			default:
				said = fmt.Sprintf("Node %s did not come back with a loaded model within %d minutes. Click Resume when it is ready.", c.nodeLabel(node), int(wait/time.Minute))
				t.logf("warn", "%s", said)
			}
			t.mu.Lock()
			t.PausedSaid = said
			t.saveLocked()
			t.mu.Unlock()
			c.pauseToChat(t)
		}
		if !waiting {
			return
		}
		select {
		case <-c.resumeWake:
		case <-time.After(tick):
		}
	}
}
