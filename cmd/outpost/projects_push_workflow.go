package main

// GitHub lets a token without the workflow scope push a workflow file only if the same content is on another branch,
// so a branch started before the base changed a workflow is refused. This file merges the newest base into the task's
// branch, runs the tests once, and pushes again.

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
)

var workflowRefused = regexp.MustCompile("refusing to allow .{0,100}?to create or update workflow [`'\"]?([^`'\"\\s]+)[`'\"]? without [`'\"]?workflows?[`'\"]? (?:scope|permission)")

type workflowRefusal struct {
	file string
	err  error
}

func (r workflowRefusal) Error() string { return r.err.Error() }

type mergedResult int

const (
	mergedNoTests mergedResult = iota
	mergedPassed
	mergedFailed
	mergedNotRun
)

var runMergedTests = (*Controller).testMergedTree

// testMergedTree runs the tests ONCE on the files in dir: no fix rounds, and it does not change the task's status.
func (c *Controller) testMergedTree(ctx context.Context, t *Task, dir string) (mergedResult, string) {
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil {
		return mergedNoTests, ""
	}
	testCmd, _ := c.effectiveTestCommand(t, plan)
	if testCmd == "" || noTestsToRun(listRepo(dir), testCmd) {
		return mergedNoTests, ""
	}
	cmd := testCmd
	if setup := c.setupCommand(t, plan); setup != "" {
		cmd = setup + " && " + cmd
	}
	execs := c.execNodesFor(t)
	if len(execs) == 0 {
		return mergedNotRun, "no node allows commands"
	}
	capable, missing := c.nodesForCommand(ctx, t, execs, cmd)
	if len(capable) == 0 {
		return mergedNotRun, fmt.Sprintf("no node has %v", missing)
	}
	node := c.leastBusyFrom(capable, 0)
	inputs, srcs, skipped := repoJobInputs(dir)
	for _, s := range skipped {
		t.logf("info", "Skipping test input %s", s)
	}
	t.logf("info", "Running tests on %s: %s", c.nodeLabel(node), cmd)
	out, res, err := c.runExecJobFiles(ctx, node, c.setupArgv(node, c.ownSetupCommand(t, plan) != "", c.setupCommand(t, plan), testCmd), inputs, srcs, nil, t.Title+" · tests", t.testLimit())
	if err != nil && res != nil && res.Status == "timed_out" {
		return mergedFailed, "they timed out"
	}
	if err != nil {
		return mergedNotRun, err.Error()
	}
	if out.ExitCode != 0 {
		output := strings.TrimSpace(out.StdoutTail) + "\n" + strings.TrimSpace(out.StderrTail)
		return mergedFailed, testSummary(output, out.ExitCode)
	}
	return mergedPassed, ""
}

// pushWithBase merges the newest base branch into the task's branch, runs the tests once, and pushes once without force.
// The caller already holds the task's slot, and HEAD is the task's commit. Do NOT take the slot.
func (c *Controller) pushWithBase(t *Task, p *Project, branch, base string, refused workflowRefusal) (pushed string, err error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
	defer cancel()

	// 1. Fetch base
	p.gitMu.Lock()
	if err := c.fetchBranch(ctx, p, base); err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. The newest base could not be fetched; press Try again later.", refused.err)
	}

	// 2. Check if task changed workflow files
	ref := "refs/remotes/origin/" + base
	files, err := c.taskGit(ctx, p, t, "diff", "--name-only", "--no-renames", ref+"...HEAD", "--", ".github/workflows")
	if err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}
	files = strings.TrimSpace(files)
	if files != "" {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. This task changed a workflow file itself: %s. The token may not change workflow files. Ways out: download the result (or its .patch) and push it with your own sign-in; or start a new task that leaves workflow files alone; only last, if Outpost is meant to change workflows, the token would need that right.", refused.err, files)
	}

	// 3. Count commits to merge
	head, _ := c.taskGit(ctx, p, t, "rev-parse", "HEAD")
	countOut, err := c.taskGit(ctx, p, t, "rev-list", "--count", head+".."+ref)
	p.gitMu.Unlock()
	if err != nil {
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}
	count, _ := strconv.Atoi(strings.TrimSpace(countOut))
	if count == 0 {
		return "", fmt.Errorf("%v. Base has nothing new to merge, so merging cannot help; push by hand.", refused.err)
	}

	// 4. Temporary copy
	tmp := filepath.Join(t.dir, t.ID+"-merge")
	record := filepath.Join(p.repoDir(), ".git", "worktrees", t.ID+"-merge")
	cleanup := func() {
		p.gitMu.Lock()
		defer p.gitMu.Unlock()
		os.RemoveAll(tmp)
		os.RemoveAll(record)
	}
	cleanup()
	defer cleanup()

	p.gitMu.Lock()
	if _, err := c.git(ctx, p, p.repoDir(), "worktree", "add", "--quiet", "--lock", "--detach", "--no-checkout", tmp, head); err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}
	os.Remove(filepath.Join(tmp, ".git"))
	in := func(ctx context.Context, args ...string) (string, error) {
		return c.git(ctx, p, tmp, append([]string{"--git-dir=" + record, "--work-tree=" + tmp}, args...)...)
	}
	if _, err := in(ctx, "reset", "--quiet", "--hard"); err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}
	flattenRepoLinks(tmp)

	// 5. Merge
	args := append(append([]string{}, gitWho...), "merge", "--quiet", "--no-edit", "-m", "Merge "+base+" into "+branch, ref)
	if _, err := in(ctx, args...); err != nil {
		conflicts, _ := in(ctx, "diff", "--name-only", "--diff-filter=U")
		conflicts = strings.TrimSpace(conflicts)
		p.gitMu.Unlock()
		if conflicts != "" {
			return "", fmt.Errorf("%v. Merging %s conflicts in %s. Ways out: start the request again as a new task, which begins at the newest base; or download the result and merge and push it yourself.", refused.err, base, conflicts)
		}
		return "", fmt.Errorf("%v. The merge failed with: %s. Ways out: start the request again as a new task, which begins at the newest base; or download the result and merge and push it yourself.", refused.err, firstLine(err.Error(), 300))
	}
	flattenRepoLinks(tmp)
	merged, _ := in(ctx, "rev-parse", "HEAD")

	// 6. Git note
	t.gitNote("info", "The server refused the push because the branch has an older copy of %s. Merged %s from %s into a copy of the branch, to test it and push again.", refused.file, countOf(count, "commit"), base)

	p.gitMu.Unlock()

	// 7. Run tests
	testCtx, testCancel := context.WithTimeout(context.Background(), t.testLimit()+5*time.Minute)
	defer testCancel()
	res, why := runMergedTests(c, testCtx, t, tmp)
	wayOut := "Merge " + base + " and push the result yourself."
	if t.GitBranch != "" {
		wayOut = "Ask for a follow-up in this task (it merges " + base + " in first and can fix what fails), or merge and push the result yourself."
	}
	switch res {
	case mergedFailed:
		return "", fmt.Errorf("%v. The tests failed on the merged result: %s. %s", refused.err, why, wayOut)
	case mergedNotRun:
		return "", fmt.Errorf("%v. The tests could not be run on the merged result: %s. Make sure a node allows commands and has what the tests need, then press Try again. %s", refused.err, why, wayOut)
	}

	// 8. Push once
	pushCtx, pushCancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer pushCancel()
	p.gitMu.Lock()
	if _, err := in(pushCtx, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch); err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. The second push was refused too: %s. Download the result and push it with your own sign-in, or press Try again later.", refused.err, firstLine(err.Error(), 300))
	}

	// 9. Success: move branch
	if _, err := c.taskGit(pushCtx, p, t, "merge", "--ff-only", "--quiet", merged); err != nil { // ctx may have run out during the tests
		t.gitNote("warn", "The merged result was pushed but is not in Outpost's copy of the branch.")
	}
	flattenRepoLinks(t.repoDir())
	t.zipMu.Lock()
	os.Remove(filepath.Join(t.dir, "result.zip"))
	t.zipMu.Unlock()

	// 10. Update status
	if res == mergedPassed {
		t.mu.Lock()
		t.TestStatus = "passed"
		t.saveLocked()
		t.mu.Unlock()
	}
	tested := "the tests passed on it"
	if res == mergedNoTests {
		tested = "there were no tests to run on it"
	}
	t.gitNote("info", "Pushed the merged result (with the newest %s) to branch %s; %s.", base, branch, tested)
	p.gitMu.Unlock()

	return merged, nil
}
