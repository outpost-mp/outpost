package main

import (
	"context"
	"net/http"
	"strings"
	"time"
)

// A review that a person asks for, without a merge: the same reading and the same fixes as before a merge by itself
// (projects_finish_review.go), for a project that does not merge by itself or a pull request a person keeps.
// Task.ReviewOnly is set from the click to the end of the last reading, and while it is set finishes is false. It holds
// the task's round, so it means nothing any more once a person has the task do something else.

func (t *Task) reviewOnly() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.reviewOnlyLocked()
}

func (t *Task) reviewOnlyLocked() bool { return t.ReviewOnly != 0 && t.ReviewOnly == t.Round }

// reviewStopped ends a review that a person asked for alone and says why. False: there is none in this round.
func (c *Controller) reviewStopped(t *Task, round int, why string) bool {
	t.mu.Lock()
	if t.Round != round || !t.reviewOnlyLocked() {
		t.mu.Unlock()
		return false
	}
	t.ReviewOnly = 0
	t.saveLocked()
	t.mu.Unlock()
	msg := "The review of the pull request stopped: " + why + "."
	t.logf("warn", "%s", msg)
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: msg})
	c.notifyTask(t, "failed", "Its pull request needs a look. "+msg)
	return true
}

func (t *Task) endReviewOnly() {
	t.mu.Lock()
	if t.ReviewOnly != 0 {
		t.ReviewOnly = 0
		t.saveLocked()
	}
	t.mu.Unlock()
}

// waitToReview keeps a watch that is through while a pause holds the review that comes next, and reports whether it did.
func (c *Controller) waitToReview(t *Task, p *Project, sha string, round int) (waited bool) {
	for c.projectPaused(p.ID) {
		t.mu.Lock()
		waits := t.reviewOnlyLocked() && t.Round == round && !t.deleted
		t.mu.Unlock()
		if v, _ := ciWatching.Load(t.ID); !waits || v != sha || !t.idle() {
			return waited
		}
		waited = true
		ciSleep(ciPoll)
	}
	return waited
}

// reviewNext reads the pull request once nothing is left to watch on it, whatever the checks said. After failing ones the
// task is at work on them, and the watch on that fix comes here.
func (c *Controller) reviewNext(t *Task, p *Project, sha string, round int) {
	if t.reviewOnly() {
		c.startReview(t, p, sha, round)
	}
}

// pullEnded says that a pull request was merged or closed on the server, where Outpost may not have seen it: fixes pushed
// to its branch would reach nobody. "" when it is open, or when the server does not say.
func (c *Controller) pullEnded(ctx context.Context, p *Project, link string) string {
	ctx, cancel := context.WithTimeout(ctx, 15*time.Second)
	defer cancel()
	st, err := c.askPull(ctx, p, link)
	switch {
	case err != nil:
		return ""
	case st.Merged:
		return "its pull request is merged already"
	case st.Closed:
		return "its pull request was closed: open it again first"
	}
	return ""
}

// handleTaskReview: POST /api/tasks/{id}/review has the task read its pull request and fix what it finds, and never merges.
// taskAct holds t.actMu.
func (c *Controller) handleTaskReview(w http.ResponseWriter, r *http.Request) {
	refuse := func(code int, why string) { writeJSON(w, code, map[string]string{"error": why}) }
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		refuse(404, msgNotFound)
		return
	}
	p := c.getProject(t.ProjectID)
	idle := t.idle()
	t.mu.Lock()
	pr, merged, done, round := t.PR, t.MergedSHA != "", t.Status == "done", t.Round
	t.mu.Unlock()
	switch {
	case p == nil || t.GitBranch == "" || pr == "":
		refuse(409, "this task has no pull request of its own")
		return
	case merged:
		refuse(409, "its pull request is merged already")
		return
	case !owns(t.Owner, p.Owner):
		refuse(409, "only the project owner's tasks push to git, so its fixes could not be pushed")
		return
	case !idle || !done:
		refuse(409, "this task has to be done first")
		return
	case c.projectPaused(p.ID):
		refuse(409, "the project is paused")
		return
	}
	if _, on := ciWatching.Load(t.ID); on && c.finishes(t, p) {
		refuse(409, "Outpost reviews this pull request by itself before it merges it. To keep it from merging, press Leave it to me first")
		return
	}
	if over := c.pullEnded(r.Context(), p, pr); over != "" {
		refuse(409, over)
		return
	}
	head, err := c.taskGit(r.Context(), p, t, "rev-parse", "HEAD")
	if err != nil {
		refuse(409, err.Error())
		return
	}
	t.mu.Lock()
	if t.Round != round || t.Status != "done" {
		t.mu.Unlock()
		refuse(409, "this task is working again")
		return
	}
	t.ReviewOnly = round
	if t.SelfReview != nil { // everything is read again; what is open stays open until its file changes
		rv := *t.SelfReview
		rv.Fixes, rv.Clean, rv.Files = 0, "", nil
		t.SelfReview = &rv
	}
	t.saveLocked()
	t.mu.Unlock()
	if _, on := ciWatching.Load(t.ID); on {
		t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Outpost reviews the pull request once its checks are through. It does not merge it."})
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	// Should the watch have ended this moment, it waits for actMu and then finds the task at work.
	if !c.startReviewHeld(t, p, strings.TrimSpace(head), round) {
		t.endReviewOnly()
		refuse(409, "this task is working again")
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}
