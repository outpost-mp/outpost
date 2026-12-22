package main

// Rewind: put a finished task's files back to how they were after request N, using the
// per-round copies in rounds/<n>/ (tasks_rounds.go). Every request after N is undone,
// newest first. By default the thread is rewound too: the later messages stay in the thread but
// are marked superseded (dimmed), as after editing a message. With files_only the thread is left
// as it is and an event line notes what was put back.

import (
	"net/http"
	"strconv"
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
	restored, err := t.rewindTo(req.Round)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	n := strconv.Itoa(req.Round)
	t.mu.Lock()
	t.Touched, t.ResultBytes, t.Artifacts = nil, 0, nil
	note := "Rewound to after request " + n + ": " + countOf(restored, "file") + " put back. The thread is kept."
	if !req.FilesOnly {
		for i := range t.Messages {
			if t.Messages[i].Round > req.Round {
				t.Messages[i].Superseded = true
				t.Messages[i].Pending = false
			}
		}
		note = "Rewound to after request " + n + ": " + countOf(restored, "file") + " put back. Later requests stay above, dimmed."
	}
	t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: note})
	t.mu.Unlock()
	t.logf("info", "Rewound to after request %s (%d files, files_only=%v).", n, restored, req.FilesOnly)
	writeJSON(w, 200, map[string]any{"ok": true, "files": restored})
}
