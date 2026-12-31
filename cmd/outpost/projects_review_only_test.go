package main

import (
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func askReview(c *Controller, id string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+id+"/review", nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	c.taskAct(c.handleTaskReview)(w, r) // as the route does: it holds actMu
	return w
}

// With merging off, a review reads, fixes, pushes and reads again. It merges nothing, also when the project's owner turns
// merging on in the middle of it.
func TestReviewOnlyNeverMerges(t *testing.T) {
	for _, turnedOn := range []bool{false, true} {
		c, p, h := finishFixture(t)
		p.mu.Lock()
		on := p.Finish
		p.Finish = nil
		p.mu.Unlock()
		var reads atomic.Int32
		h.say = func(system, user string) string {
			switch system {
			case pullReviewSystem:
				reads.Add(1)
				if turnedOn {
					p.mu.Lock()
					p.Finish = on
					p.mu.Unlock()
				}
				if strings.Contains(user, "+new") {
					return findings("a.txt", "new", "It says new.")
				}
			case remarkSystem:
				if !strings.Contains(user, "+new") {
					return `{"why":"gone","real":false}`
				}
			case pullAskSystem:
			default:
				return "<<<FILE a.txt>>>\nbetter\n<<<END>>>\n"
			}
			return ""
		}
		a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
		c.exportRound(a, p)
		waitEvent(t, a, "CI: the checks on")
		if reads.Load() != 0 {
			t.Fatal("read without being asked")
		}
		if w := askReview(c, a.ID); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		waitEvent(t, a, "found nothing to fix. It is not merged")
		a.waitStopped()
		if gotFile := gitT(t, h.bare, "show", a.GitBranch+":a.txt"); gotFile != "better" || reads.Load() != 2 {
			t.Errorf("%q, %d readings\n%s", gotFile, reads.Load(), taskEvents(a))
		}
		if _, watched := ciWatching.Load(a.ID); watched {
			t.Error("still watched")
		}
		if merged, _ := h.count(); merged != 0 || a.reviewOnly() || a.Status != "done" || a.CIBack != nil {
			t.Errorf("%d merged, %+v\n%s", merged, a.CIBack, taskEvents(a))
		}
		if turnedOn {
			continue
		}
		if w := askReview(c, a.ID); w.Code != 200 { // the same change is read again when a person asks
			t.Fatal(w.Code, w.Body)
		}
		waitFor(t, func() bool { return reads.Load() == 3 && a.idle() && !a.reviewOnly() })
	}
}

// A review that cannot be done says so, offers no merge, and leaves the task done.
func TestReviewOnlyStops(t *testing.T) {
	c, p, h := finishFixture(t)
	p.mu.Lock()
	p.Finish = nil
	p.mu.Unlock()
	h.say = func(system, _ string) string {
		if system == pullReviewSystem {
			return "Looks good to me!"
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	if w := askReview(c, a.ID); w.Code != 409 {
		t.Errorf("without a pull request: %d", w.Code)
	}
	c.exportRound(a, p)
	waitEvent(t, a, "CI: the checks on")
	if w := askReview(c, a.ID); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	waitEvent(t, a, "The review of the pull request stopped: Outpost could not read its own pull request")
	a.waitStopped()
	if merged, _ := h.count(); merged != 0 || a.Status != "done" || a.reviewOnly() || a.FinishStopped != "" || hasEvent(a, "Not merged") {
		t.Errorf("%d merged, %s\n%s", merged, a.Status, taskEvents(a))
	}
	a.mu.Lock()
	a.MergedSHA = "abc"
	a.mu.Unlock()
	if w := askReview(c, a.ID); w.Code != 409 {
		t.Errorf("merged: %d", w.Code)
	}
}

// Asked for while the checks still run, the review waits for them, and for the end of a pause. Cancelled checks do
// not keep it from reading.
func TestReviewOnlyWaitsForTheWatch(t *testing.T) {
	c, p, h := finishFixture(t)
	p.mu.Lock()
	p.Finish = nil
	p.mu.Unlock()
	var reads atomic.Int32
	h.say = func(system, _ string) string {
		if system == pullReviewSystem {
			reads.Add(1)
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "CI: the checks on")
	watched := func() bool { _, on := ciWatching.Load(a.ID); return on }
	waitFor(t, func() bool { return !watched() })
	sha := gitT(t, h.bare, "rev-parse", a.GitBranch)
	h.set(func() { h.checks[sha] = "" })
	c.rewatchCI(a, p, sha, a.Round, 0)
	waitFor(t, watched)
	if w := askReview(c, a.ID); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	p.paused.Store(true)
	h.set(func() { h.checks[sha] = "cancelled" })
	waitFor(t, func() bool { return hasEvent(a, "were cancelled") })
	time.Sleep(50 * time.Millisecond)
	if reads.Load() != 0 || !a.reviewOnly() || !watched() {
		t.Fatalf("%d readings during the pause\n%s", reads.Load(), taskEvents(a))
	}
	p.paused.Store(false)
	waitEvent(t, a, "found nothing to fix. It is not merged")
	a.waitStopped()
	if merged, _ := h.count(); merged != 0 || reads.Load() != 1 {
		t.Errorf("%d merged, %d readings", merged, reads.Load())
	}
}

// Every way out says so and leaves nothing behind that starts a review later: a fix after failing checks that is
// not made, and a new request. When the owner chooses the merge during a pause, the merge comes.
func TestReviewOnlyEnds(t *testing.T) {
	start := func(t *testing.T) (*Controller, *Project, *finishHub, *Task, string) {
		c, p, h := finishFixture(t)
		a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
		a.FinishOff = true
		c.exportRound(a, p)
		waitEvent(t, a, "CI: the checks on")
		sha := gitT(t, h.bare, "rev-parse", a.GitBranch)
		h.set(func() { h.checks[sha] = "" })
		c.rewatchCI(a, p, sha, a.Round, 0)
		waitFor(t, func() bool { _, on := ciWatching.Load(a.ID); return on })
		if w := askReview(c, a.ID); w.Code != 200 {
			t.Fatal(w.Code, w.Body)
		}
		return c, p, h, a, sha
	}
	t.Run("the checks are not fixed", func(t *testing.T) {
		_, _, h, a, sha := start(t)
		writeAt(t, filepath.Join(a.repoDir(), "a.txt"), "by hand\n") // no longer what was checked, so it is not fixed
		h.set(func() { h.checks[sha] = "failure" })
		waitEvent(t, a, "The review of the pull request stopped: its checks failed")
		a.waitStopped()
		if a.reviewOnly() || !a.idle() {
			t.Errorf("%s\n%s", a.Status, taskEvents(a))
		}
	})
	t.Run("a new round", func(t *testing.T) {
		_, _, _, a, _ := start(t)
		a.mu.Lock()
		a.Round++
		a.mu.Unlock()
		if a.reviewOnly() {
			t.Error("the review goes on in the next round")
		}
		waitWatchEnds(t, a)
	})
	t.Run("the merge instead, during a pause", func(t *testing.T) {
		_, p, h, a, sha := start(t)
		p.paused.Store(true)
		h.set(func() { h.checks = map[string]string{} })
		waitFor(t, func() bool { return strings.Count(taskEvents(a), "passed.") == 2 })
		time.Sleep(20 * time.Millisecond) // it now waits for the end of the pause
		a.mu.Lock()
		a.FinishOff, a.ReviewOnly = false, 0 // as handleTaskFinish does
		a.mu.Unlock()
		time.Sleep(20 * time.Millisecond)
		p.paused.Store(false)
		waitEvent(t, a, "The checks on dev passed after pull request #1")
		if merged, _ := h.count(); merged != 1 {
			t.Errorf("%s: %d merged", sha, merged)
		}
	})
}
