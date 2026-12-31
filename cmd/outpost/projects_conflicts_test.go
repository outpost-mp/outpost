package main

import (
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

// clashFixture is a task that is done and whose pull request will conflict: dev got its own a.txt meanwhile. solve is
// what the planner answers about a conflicting place.
func clashFixture(t *testing.T, solve string) (*Controller, *Project, *finishHub, *Task) {
	c, p, h := finishFixture(t)
	none := ciNoChecks
	ciNoChecks = 40 * time.Millisecond
	t.Cleanup(func() { ciNoChecks = none })
	h.judge = true
	h.say = func(system, _ string) string {
		if system == conflictSystem {
			return solve
		}
		return ""
	}
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	commitTo(t, h.seed, "dev", "a.txt", "theirs\n")
	return c, p, h, tk
}

func solved(lines string) string { return resolvedOpen + "\n" + lines + "\n" + resolvedClose + "\n" }

func TestConflictIsSolvedTestedAndMerged(t *testing.T) {
	c, p, h, tk := clashFixture(t, solved("theirs\nnew"))
	c.exportRound(tk, p)
	waitEvent(t, tk, "Pull request #1 is in dev")
	if got := gitT(t, h.bare, "show", "dev:a.txt"); got != "theirs\nnew" {
		t.Errorf("dev has %q", got)
	}
	events := taskEvents(tk)
	if !strings.Contains(events, "solved the conflicts in a.txt") || strings.Contains(events, "has no checks") {
		t.Error(events)
	}
	if tk.CIFixes != 1 || tk.CIBack != nil || tk.Status != "done" {
		t.Errorf("fixes %d, back %+v, %s", tk.CIFixes, tk.CIBack, tk.Status)
	}
}

// Both only added lines: when the planner keeps dropping one side, both are kept.
func TestBothAddedKeepsBoth(t *testing.T) {
	c, p, h, tk := clashFixture(t, solved("new"))
	c.exportRound(tk, p)
	waitEvent(t, tk, "Pull request #1 is in dev")
	if got := gitT(t, h.bare, "show", "dev:a.txt"); got != "theirs\nnew" {
		t.Errorf("dev has %q\n%s", got, taskEvents(tk))
	}
}

func TestUnsolvedConflictIsSaid(t *testing.T) {
	c, p, h, tk := clashFixture(t, "I cannot.")
	p.Finish = nil
	c.exportRound(tk, p)
	head := gitT(t, h.bare, "rev-parse", tk.GitBranch)
	waitEvent(t, tk, "Pull request #1 conflicts with dev, and Outpost did not solve it")
	if strings.Contains(taskEvents(tk), "has no checks") {
		t.Error(taskEvents(tk))
	}
	if c.halfMerged(p, tk) || !c.unchangedSince(t.Context(), p, tk, head) || gitT(t, h.bare, "rev-parse", tk.GitBranch) != head {
		t.Error("something was left behind")
	}
	if tk.Status != "done" || tk.CIFixRun != 0 || tk.CIStopped != head {
		t.Errorf("%s, run %d, stopped %q", tk.Status, tk.CIFixRun, tk.CIStopped)
	}
}

// The attempts are the ones for failing checks.
func TestConflictAttemptsAreLimited(t *testing.T) {
	c, p, h, tk := clashFixture(t, solved("theirs\nnew"))
	p.CIFixLimit = 1
	tk.CIRound, tk.CIFixes = 1, 1
	c.exportRound(tk, p)
	waitEvent(t, tk, "its 1 fix attempts are used up")
	if m, _ := h.count(); m != 0 {
		t.Error("merged")
	}
}

// A pull request whose watch had ended is picked up by "Review it".
func TestReviewSolvesAConflictFirst(t *testing.T) {
	c, p, h := finishFixture(t)
	h.judge = true
	h.say = func(system, _ string) string {
		if system == conflictSystem {
			return solved("theirs\nnew")
		}
		return ""
	}
	p.Finish = nil
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(tk, p)
	waitEvent(t, tk, "the checks on")
	commitTo(t, h.seed, "dev", "a.txt", "theirs\n")
	rec := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/tasks/"+tk.ID+"/review", http.NoBody)
	r.SetPathValue("id", tk.ID)
	c.handleTaskReview(rec, r)
	if rec.Code != 200 {
		t.Fatal(rec.Code, rec.Body)
	}
	eventually(t, "the review", func() bool { return hasEvent(tk, "It is not merged: that is up to you.") })
	waitWatchEnds(t, tk)
	if got := gitT(t, h.bare, "show", tk.GitBranch+":a.txt"); got != "theirs\nnew" {
		t.Errorf("the branch has %q\n%s", got, taskEvents(tk))
	}
	gitT(t, h.bare, "merge-base", "--is-ancestor", "dev", tk.GitBranch)
}

func TestConflictHunks(t *testing.T) {
	lines := strings.Split("a\n<<<<<<< HEAD\nmine\n||||||| 123\nold\n=======\ntheirs\n>>>>>>> dev\nz", "\n")
	hunks, err := conflictHunks(lines)
	if err != nil || len(hunks) != 1 {
		t.Fatal(hunks, err)
	}
	h := hunks[0]
	if h.from != 1 || h.to != 8 || !slices.Equal(h.ours, []string{"mine"}) || !slices.Equal(h.base, []string{"old"}) || !slices.Equal(h.theirs, []string{"theirs"}) {
		t.Errorf("%+v", h)
	}
	for _, bad := range []string{"<<<<<<< HEAD\nx", "<<<<<<< a\nx\n>>>>>>> b", "no markers"} {
		if _, err := conflictHunks(strings.Split(bad, "\n")); err == nil {
			t.Errorf("%q was read", bad)
		}
	}
	for got, lost := range map[string]bool{"mine": true, "theirs": true, "both merged": false} {
		if (linesLost(h, []string{got}) != "") != lost {
			t.Errorf("%q: %q", got, linesLost(h, []string{got}))
		}
	}
	if got, ok := resolvedLines("Here:\n" + solved("  x\ny") + "done"); !ok || !slices.Equal(got, []string{"  x", "y"}) {
		t.Error(got, ok)
	}
	if _, ok := resolvedLines("```\nx\n```"); ok {
		t.Error("an answer without the marker lines was taken")
	}
}

// A file git does not merge line by line is left in the worktree as one side alone: that is no merge.
func TestConflictWithoutMarkersIsLeft(t *testing.T) {
	c, p, h := finishFixture(t)
	h.judge, p.Finish = true, nil
	commitTo(t, h.seed, "dev", ".gitattributes", "a.txt -merge\n")
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	commitTo(t, h.seed, "dev", "a.txt", "theirs\n")
	c.exportRound(tk, p)
	waitEvent(t, tk, "git does not merge a.txt line by line")
}

// A server that goes on saying "conflict" where there is nothing to take in is not taken for "no checks".
func TestUnconfirmedConflictIsSaid(t *testing.T) {
	c, p, h := finishFixture(t)
	none := ciNoChecks
	ciNoChecks = 40 * time.Millisecond
	t.Cleanup(func() { ciNoChecks = none })
	p.Finish, h.claim, h.running = nil, true, false
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(tk, p)
	waitEvent(t, tk, "the server says so, but Outpost could not fetch a newer dev")
	if strings.Contains(taskEvents(tk), "has no checks") || strings.Contains(taskEvents(tk), "passed") {
		t.Error(taskEvents(tk))
	}
}

// A conflict that comes after the watch ended is noticed later: a planner on a node solves it, a paid one is asked first.
func TestLaterConflictIsNoticed(t *testing.T) {
	for name, paid := range map[string]bool{"node": false, "paid": true} {
		t.Run(name, func(t *testing.T) { laterConflict(t, paid) })
	}
}

func laterConflict(t *testing.T, paid bool) {
	c, p, h := finishFixture(t)
	h.judge, p.Finish = true, nil
	h.say = func(system, _ string) string {
		if system == conflictSystem {
			return solved("theirs\nnew")
		}
		return ""
	}
	tk := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(tk, p)
	waitEvent(t, tk, "the checks on")
	head := gitT(t, h.bare, "rev-parse", tk.GitBranch)
	c.clashSweep(t.Context(), time.Now()) // nothing moved
	commitTo(t, h.seed, "dev", "a.txt", "theirs\n")
	if paid {
		tk.Planner = "claude"
	}
	c.clashSweep(t.Context(), time.Now())
	if !paid {
		eventually(t, "the push", func() bool { return gitT(t, h.bare, "rev-parse", tk.GitBranch) != head && tk.idle() })
		waitWatchEnds(t, tk)
		if got := gitT(t, h.bare, "show", tk.GitBranch+":a.txt"); got != "theirs\nnew" {
			t.Errorf("the branch has %q\n%s", got, taskEvents(tk))
		}
		return
	}
	if !hasEvent(tk, "press Try again") || tk.CIStopped != head {
		t.Fatal(tk.CIStopped, taskEvents(tk))
	}
	before := len(taskEvents(tk))
	c.clashSweep(t.Context(), time.Now())
	if _, on := ciWatching.Load(tk.ID); on || len(taskEvents(tk)) != before || gitT(t, h.bare, "rev-parse", tk.GitBranch) != head {
		t.Error("it went on unasked", taskEvents(tk))
	}
}

// What was given up on is not tried again when the base moves on, and what was left to a person is not merged.
func TestLaterConflictKeepsToWhatWasSaid(t *testing.T) {
	c, p, h, tk := clashFixture(t, "I cannot.")
	c.exportRound(tk, p)
	waitEvent(t, tk, "Outpost did not solve it")
	before := taskEvents(tk)
	commitTo(t, h.seed, "dev", "other.txt", "x\n")
	c.clashSweep(t.Context(), time.Now())
	waitWatchEnds(t, tk)
	if taskEvents(tk) != before {
		t.Error("tried again:", taskEvents(tk))
	}

	h.say = func(system, _ string) string {
		if system == conflictSystem {
			return solved("theirs\nnew")
		}
		return ""
	}
	head := gitT(t, h.bare, "rev-parse", tk.GitBranch)
	tk.mu.Lock()
	tk.CIStopped, tk.FinishStopped = "", head // left to a person for another reason
	tk.mu.Unlock()
	commitTo(t, h.seed, "dev", "more.txt", "x\n")
	c.clashSweep(t.Context(), time.Now())
	eventually(t, "the push", func() bool { return gitT(t, h.bare, "rev-parse", tk.GitBranch) != head && tk.idle() })
	waitWatchEnds(t, tk)
	if m, _ := h.count(); m != 0 || !tk.FinishOff {
		t.Error("merged, or not left to the person:", taskEvents(tk))
	}
}
