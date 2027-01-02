package main

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// A controller that ends while the tests run on the files as they were before a task leaves a copy of the project. The
// next start removes it, and no backup holds it.
func TestCopyOfTheFilesBeforeIsSweptAtAStart(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	r := beforeRig(t, "a fair die please", old, old)
	copies := func() (found []string) {
		_ = filepath.WalkDir(r.c.dataDir, func(p string, d fs.DirEntry, err error) error {
			if err == nil && d.Name() == "dice.py" {
				if b, _ := os.ReadFile(p); string(b) == "roll = 1\n" && !strings.Contains(filepath.ToSlash(p), "/rounds/") {
					found = append(found, p)
				}
			}
			return nil
		})
		return found
	}
	stub, looked := r.c.execStub, false
	r.c.execStub = func(ctx context.Context, node string, argv []string, inputs []FileEntry) (*ExecOutput, error) {
		out, err := stub(ctx, node, argv, inputs)
		if len(r.cmds) > 0 && r.cmds[len(r.cmds)-1] == "before" {
			looked = true
			at := copies()
			if len(at) != 1 {
				t.Errorf("the copy is at %q", at)
			}
			items, _ := backupItems(r.c.dataDir, false)
			for _, f := range at {
				rel, _ := filepath.Rel(r.c.dataDir, f)
				if top, _, _ := strings.Cut(filepath.ToSlash(rel), "/"); slices.Contains(items, top) {
					t.Errorf("a backup now would hold %s", rel)
				}
			}
			r.c.dropOldPacks() // what the next start does
			if left := copies(); len(left) != 0 {
				t.Errorf("left after a start: %q", left)
			}
		}
		return out, err
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if !looked {
		t.Fatalf("the tests did not run on the unchanged files: %q", r.cmds)
	}
}

// The clean-up removes the files as they were before the task's first requests. What is left of them is no longer "before
// this task", so a failure that the task's own earlier work caused must not be taken for an old one.
func TestNoOldFailuresAfterTheCleanUp(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	r := beforeRig(t, "a fair die please", old, old)
	r.task.MaxFix = 1
	now := time.Now()
	r.task.Cleaned = &now
	r.c.testAndFix(shortCtx(t), r.task)
	if _, tests, _ := r.state(); tests != "failing" || slices.Contains(r.cmds, "before") {
		t.Errorf("tests %s, ran %q\n%s", tests, r.cmds, r.logs())
	}
}

// Fixes pushed to the branch of a pull request that a person merged or closed on the server would reach nobody.
func TestReviewOfAPullRequestThatIsOver(t *testing.T) {
	c, p, h := finishFixture(t)
	p.mu.Lock()
	p.Finish = nil
	p.mu.Unlock()
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "CI: the checks on")
	waitWatchEnds(t, a)
	for _, merged := range []bool{true, false} {
		h.set(func() {
			h.pulls[0].merged, h.pulls[0].closed = merged, !merged
			h.pulls[0].sha = gitT(t, h.bare, "rev-parse", a.GitBranch)
		})
		w := askReview(c, a.ID)
		if w.Code != 409 || a.reviewOnly() || !a.idle() {
			t.Errorf("merged %v: %d %s", merged, w.Code, w.Body)
		}
		a.waitStopped()
	}
}

// A line that only one side took out must not come back because the answer is the other side.
func TestConflictAnswerKeepsADeletion(t *testing.T) {
	h := conflictHunk{base: []string{"a", "old check", "b"}, ours: []string{"a2", "old check", "b"}, theirs: []string{"a", "b"}}
	for _, tc := range []struct {
		got  []string
		back string
	}{
		{[]string{"a2", "old check", "b"}, "old check"},
		{[]string{"a2", "b"}, ""},
	} {
		if back := linesBack(h, tc.got); back != tc.back {
			t.Errorf("%q: %q", tc.got, back)
		}
		if back := linesBack(conflictHunk{base: h.base, ours: h.theirs, theirs: h.ours}, tc.got); back != tc.back {
			t.Errorf("the other way round, %q: %q", tc.got, back)
		}
	}
}
