package main

// Rewind: put a finished task's files back to how they were after request N, using the
// per-round copies in rounds/<n>/ (tasks_rounds.go). Every request after N is undone,
// newest first. By default the thread is rewound too: the later messages stay in the thread but
// are marked superseded (dimmed), as after editing a message. With files_only the thread is left
// as it is and an event line notes what was put back.

import (
	"net/http"
	"slices"
	"strconv"
	"time"
)

// rewindTo undoes every kept round after n and returns how many files were put back.
func (t *Task) rewindTo(n int) (int, error) {
	nums := t.roundNumbers()
	restored := 0
	for i := len(nums) - 1; i >= 0 && nums[i] > n; i-- {
		k, err := t.undoRound(nums[i])
		restored += k
		if err != nil {
			return restored, err
		}
	}
	return restored, nil
}

// rewindable reports whether rewinding to after request n would change anything.
func (t *Task) rewindable(n int) bool {
	if !t.idle() {
		return false
	}
	t.mu.Lock()
	later := t.Round > n
	t.mu.Unlock()
	if !later {
		return false
	}
	for _, r := range t.roundNumbers() {
		if r > n {
			return true
		}
	}
	return false
}

// planAsOf is the newest live plan up to request n, with its subtasks as the project's files show them, and the round
// it ran in, 0 when it was only proposed. The files must be back already.
func (t *Task) planAsOf(n int) (plan *Plan, subs []*SubtaskState, round int) {
	subs = []*SubtaskState{}
	ran, finished := false, false
	t.mu.Lock()
	for _, m := range t.Messages {
		if m.Kind == "plan" && m.Plan != nil && !m.Superseded && m.Round <= n {
			cp := *m.Plan
			plan, round, ran, finished = &cp, m.Round, false, false
		}
		if plan != nil && m.Kind == "result" && !m.Superseded && m.Round == round {
			ran, finished = true, true
		}
	}
	t.mu.Unlock()
	if plan == nil {
		return nil, subs, 0
	}
	ran = ran || slices.Contains(t.roundNumbers(), max(round, 1)) // it wrote files
	wrote := readManifest(t.roundDir(max(round, 1))).Files
	for _, s := range plan.Subtasks {
		st := &SubtaskState{ID: s.ID, Status: "done"}
		// A round with a result finished every subtask. In one that stopped or failed, a file that is there may be
		// from before, so only what the round wrote counts, and a step with no file to show for it runs again.
		if !finished && len(s.Files) == 0 {
			st.Status = "pending"
		}
		for _, f := range s.Files {
			if p, err := safeJoin(t.repoDir(), f); err != nil || !fileExists(p) || !finished && wrote[shortRel(f)] == "" {
				st.Status = "pending" // it was not written, so a retry still has to
			}
		}
		if !ran {
			st.Status = "pending"
		}
		subs = append(subs, st)
	}
	if !ran {
		round = 0
	}
	return plan, subs, round
}

// takePlanLocked gives the task the plan from planAsOf after a rewind to request n, so that Re-run plan and the retries
// work on the plan the thread shows, not on the one just taken back. A plan that is not from a later request stays, with
// what is known about its subtasks. t.mu must be held.
func (t *Task) takePlanLocked(n int, plan *Plan, subs []*SubtaskState, round int) {
	later := t.Plan == nil
	for _, m := range t.Messages {
		later = later || m.Kind == "plan" && m.Round > n
	}
	if !later {
		return
	}
	t.Plan, t.Subtasks = plan, subs
	if round == 0 {
		t.Approved = nil // it was proposed, never started
		return
	}
	if t.Approved == nil {
		now := time.Now()
		t.Approved = &now
	}
	t.FileOpsFor, t.FileOpsRound = t.Approved, round // its deletes and renames are done
}

// handleRewind takes {"round": N, "files_only": bool}.
func (c *Controller) handleRewind(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Round     int  `json:"round"`
		FilesOnly bool `json:"files_only"`
	}
	if err := readJSONBody(w, r, &req); err != nil || req.Round < 1 {
		writeJSON(w, 400, map[string]string{"error": "that request number is not in this task: reload the page"})
		return
	}
	if !t.idle() {
		writeJSON(w, 409, map[string]string{"error": "the task is still working: press Stop, or wait until it has finished"})
		return
	}
	if !t.rewindable(req.Round) {
		writeJSON(w, 409, map[string]string{"error": "no later request changed any files, so there is nothing to put back"})
		return
	}
	restored, err := c.putBack(t, req.Round)
	if err != nil {
		writeFilesErr(w, err)
		return
	}
	n := strconv.Itoa(req.Round)
	plan, subs, round := t.planAsOf(req.Round)
	t.mu.Lock()
	t.Touched, t.ResultBytes, t.Artifacts, t.FixNote, t.TestsRewritten = nil, 0, nil, "", nil
	note := "Rewound to after request " + n + ": " + countOf(restored, "file") + " put back. The thread is kept."
	if !req.FilesOnly {
		for i := range t.Messages {
			if t.Messages[i].Round > req.Round {
				t.Messages[i].Superseded = true
				t.Messages[i].Pending = false
			}
		}
		t.takePlanLocked(req.Round, plan, subs, round)
		note = "Rewound to after request " + n + ": " + countOf(restored, "file") + " put back. Later requests stay above, dimmed."
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: note})
	t.mu.Unlock()
	c.noteLosses(t) // what waited for a person may be gone, or a loss from before is back
	t.logf("info", "Rewound to after request %s (%d files, files_only=%v).", n, restored, req.FilesOnly)
	writeJSON(w, 200, map[string]any{"ok": true, "files": restored})
}
