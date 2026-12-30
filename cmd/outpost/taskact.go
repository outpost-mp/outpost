package main

import (
	"bytes"
	"hash/fnv"
	"io"
	"net/http"
	"strconv"
)

// Two people, or two tabs, acting on one task in the same moment. Most task actions look at the task's status, let go of
// its lock, and then act (put files back, start the planner). Two of them side by side both saw the old status: two
// messages to a finished task started two rounds, and Undo beside a new message changed files the planner was reading.
// taskAct lets one action at a time through for each task, so the second one sees what the first one did.

// taskAct wraps the handlers that change what a task is doing. Task.actMu is taken before every other lock, and only
// here, in handleActDo and where a CI fix starts by itself (ciFailed); the runs themselves (planTask, execTask) never take it.
func (c *Controller) taskAct(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		t := c.getTask(r.PathValue("id"))
		if t == nil {
			h(w, r) // it says so in its own words
			return
		}
		// Read the request first: a slow upload must not keep the others waiting, Stop least of all.
		r.Body = http.MaxBytesReader(w, r.Body, maxImageBodyBytes)
		b, err := io.ReadAll(r.Body)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": msgBadRequest})
			return
		}
		r.Body = io.NopCloser(bytes.NewReader(b))
		t.actMu.Lock()
		defer t.actMu.Unlock()
		if err := c.restoreTree(r.Context(), t); err != nil { // it may read or change the files
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
		h(w, r)
	}
}

const (
	msgPlanChanged = "the plan has changed since you opened it: read the new one, then approve it"
	msgAskChanged  = "the questions have changed since you opened them: answer the new ones"
)

// staleCard reports whether seen, the message id of the plan or the questions that the person had on the screen, is not
// the newest one of the task any more. An empty seen (the API, the command line client) is never stale.
func (t *Task) staleCard(kind, seen string) bool {
	if seen == "" {
		return false
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if m := t.Messages[i]; m.Kind == kind && !m.Superseded {
			return m.ID != seen
		}
	}
	return true
}

// msgStatusLocked is the task's status as a new message sees it. t.mu must be held.
func (t *Task) msgStatusLocked() string {
	if t.Status == "paused_cap" && t.PausedFrom == "planning" {
		return "planning" // the planner resumes with the note once the cap is raised
	}
	return t.Status
}

// addIfStill does add under t.mu when the task still is where the message was meant for. The run goes on by itself, so
// it can finish between reading the status and adding the note: a note to a planner that has just finished was never read.
func (t *Task) addIfStill(status string, add func()) (now string, ok bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now = t.msgStatusLocked(); now != status {
		return now, false
	}
	add()
	return now, true
}

// writeTextChanged refuses to save a text over one that somebody else saved after the person opened it. now is that
// newer text; the page shows it and asks.
func writeTextChanged(w http.ResponseWriter, what, now string) {
	writeJSON(w, 409, map[string]any{"error": what + " changed since you opened it, so nothing was saved: load it again and add your change", "text_changed": true, "now": now})
}

// textRev is a short fingerprint of a saved text, to see that it changed.
func textRev(b []byte) string {
	h := fnv.New64a()
	_, _ = h.Write(b)
	return strconv.FormatUint(h.Sum64(), 36)
}
