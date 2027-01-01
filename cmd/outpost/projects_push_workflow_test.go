package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestPushWithBase(t *testing.T) {
	const refusal = "refusing to allow a Personal Access Token to create or update workflow .github/workflows/ci.yml without workflow scope"
	const ci = ".github/workflows/ci.yml"
	for _, tc := range []struct {
		name      string
		refusals  int    // how many pushes the server refuses
		text      string // what it says
		file      string // what the task writes
		devShared string // what dev writes to shared.txt after the task started
		result    mergedResult
		pushed    bool
		pushes    int
		tests     int
		says      string
	}{
		{"retry works", 1, refusal, "task.txt", "", mergedPassed, true, 2, 1, "the tests passed on it"},
		{"no tests", 1, refusal, "task.txt", "", mergedNoTests, true, 2, 1, "there were no tests"},
		{"conflict", 1, refusal, "shared.txt", "theirs\n", mergedPassed, false, 1, 0, "conflicts in shared.txt"},
		{"failing tests", 1, refusal, "task.txt", "", mergedFailed, false, 1, 1, "tests failed on the merged result"},
		{"tests cannot run", 1, refusal, "task.txt", "", mergedNotRun, false, 1, 1, "could not be run"},
		{"second refusal", 2, refusal, "task.txt", "", mergedPassed, false, 2, 1, "second push was refused too"},
		{"task changed a workflow", 1, refusal, ci, "", mergedPassed, false, 1, 0, "This task changed a workflow file itself"},
		{"another refusal", 1, "protected branch", "task.txt", "", mergedPassed, false, 1, 0, "push failed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := testController(t)
			p, bare, seed := treeProject(t, c)
			p.mu.Lock()
			p.GitPR = false
			p.mu.Unlock()
			commitTo(t, seed, "dev", ci, "old\n")
			commitTo(t, seed, "dev", "shared.txt", "base\n")
			a := treeTask(t, c, p, "task_aaaaaa", "Paint it")
			prepare(t, c, a)
			commitTo(t, seed, "dev", ci, "new\n")
			if tc.devShared != "" {
				commitTo(t, seed, "dev", "shared.txt", tc.devShared)
			}
			writeAt(t, filepath.Join(a.repoDir(), filepath.FromSlash(tc.file)), "mine\n")
			a.mu.Lock()
			a.Status = "done"
			a.mu.Unlock()

			// Installed only now: commitTo pushes to the same server.
			count := filepath.Join(t.TempDir(), "count")
			hook := "#!/bin/sh\necho x >> '" + filepath.ToSlash(count) + "'\n" +
				"if [ $(wc -l < '" + filepath.ToSlash(count) + "') -le " + strconv.Itoa(tc.refusals) + " ]; then\n" +
				"  echo '" + tc.text + "' >&2\n  exit 1\nfi\n"
			hooks := filepath.Join(bare, "hooks")
			writeAt(t, filepath.Join(hooks, "pre-receive"), hook)
			if err := os.Chmod(filepath.Join(hooks, "pre-receive"), 0o755); err != nil {
				t.Fatal(err)
			}
			gitT(t, bare, "config", "core.hooksPath", filepath.ToSlash(hooks))

			old := runMergedTests
			t.Cleanup(func() { runMergedTests = old })
			tests := 0
			runMergedTests = func(_ *Controller, _ context.Context, _ *Task, dir string) (mergedResult, string) {
				tests++
				if got := readAt(t, filepath.Join(dir, filepath.FromSlash(ci))); got != "new\n" {
					t.Errorf("tests ran with ci.yml = %q, want the base's", got)
				}
				return tc.result, "why"
			}

			c.exportRound(a, p)

			pushes := strings.Count(readAt(t, count), "x")
			if pushes != tc.pushes || tests != tc.tests {
				t.Errorf("pushes = %d, test runs = %d, want %d and %d", pushes, tests, tc.pushes, tc.tests)
			}
			a.mu.Lock()
			var thread strings.Builder
			for _, m := range a.Messages {
				thread.WriteString(m.Text + "\n")
			}
			status, retry := a.Status, a.GitRetry
			a.mu.Unlock()
			if !strings.Contains(thread.String(), tc.says) {
				t.Errorf("thread %q does not say %q", thread.String(), tc.says)
			}
			if status != "done" {
				t.Errorf("status = %q, want done", status)
			}
			parents := len(strings.Fields(gitT(t, p.repoDir(), "--git-dir="+treeRecord(p, a), "rev-list", "--parents", "-n", "1", "HEAD"))) - 1
			onServer := strings.TrimSpace(gitT(t, bare, "branch", "--list", a.GitBranch)) != ""
			wantRetry, wantParents := "push", 1
			if tc.pushed {
				wantRetry, wantParents = "", 2
			}
			if retry != wantRetry || parents != wantParents || onServer != tc.pushed {
				t.Errorf("GitRetry = %q, parents of HEAD = %d, on server = %v; want %q, %d, %v", retry, parents, onServer, wantRetry, wantParents, tc.pushed)
			}
			for _, left := range []string{filepath.Join(a.dir, a.ID+"-merge"), filepath.Join(p.repoDir(), ".git", "worktrees", a.ID+"-merge")} {
				if _, err := os.Stat(left); err == nil {
					t.Errorf("%s was left behind", left)
				}
			}
		})
	}
}
