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

// mergedTestsWait is the pause before the tests run again after their node dropped out. A variable for tests.
var mergedTestsWait = 3 * time.Second

var runMergedTests = (*Controller).testMergedTree

// mergeCopy is the temporary copy pushWithBase merges in, and git's record of it.
func mergeCopy(p *Project, t *Task) (dir, record string) {
	return filepath.Join(t.dir, t.ID+"-merge"), filepath.Join(p.repoDir(), ".git", "worktrees", t.ID+"-merge")
}

// stopMergedTestsLocked ends what pushWithBase does before its push, mostly tests, and says whether there were any. The task is done by then, so
// its run's own cancel is not looked at any more: Stop, a new request and a delete come here. t.mu is held.
func (t *Task) stopMergedTestsLocked() bool {
	if t.stopMerged == nil {
		return false
	}
	t.stopMerged()
	return true
}

// setPushing notes that a round's commit is on its way to the server, for updates (tasksBusy) and restarts (endPushes).
func (t *Task) setPushing(on bool) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Pushing != on {
		t.Pushing = on
		t.saveLocked()
	}
}

// endPushes runs at the start, for the pushes a restart cut off: the tests before a second push can take half an hour,
// and a task that is done is not resumed. The thread says that the work is not on the server, with Try again.
func (c *Controller) endPushes() {
	c.mu.Lock()
	var tasks []*Task
	for _, t := range c.tasks {
		tasks = append(tasks, t)
	}
	c.mu.Unlock()
	for _, t := range tasks {
		t.mu.Lock()
		was, done := t.Pushing, t.Status == "done"
		t.mu.Unlock()
		if !was {
			continue
		}
		if p := c.getProject(t.ProjectID); p != nil {
			dir, record := mergeCopy(p, t)
			_ = os.RemoveAll(dir)
			_ = os.RemoveAll(record)
			if done {
				t.gitFailed("push", "The controller restarted before this result had reached the git server. The commit is kept here: press Try again to push it, or the next request in this task does it.")
			}
		}
		t.setPushing(false)
	}
}

// testMergedTree runs the tests ONCE on the files in dir: no fix rounds, and it does not change the task's status. A
// node that drops out in the middle is replaced once.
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
	inputs, srcs, skipped := repoJobInputs(dir)
	for _, s := range skipped {
		t.logf("warn", "Not sent to the test node (over the 2 GiB limit): %s", s)
	}
	node := c.leastBusyFrom(capable, 0)
	t.logf("info", "Running tests on %s: %s", c.nodeLabel(node), cmd)
	done := t.testUnderWay(t.testLimit())
	out, res, err := c.runExecJobFiles(ctx, node, c.setupArgv(node, c.ownSetupCommand(t, plan) != "", c.setupCommand(t, plan), testCmd), inputs, srcs, nil, t.Title+" · tests", t.testLimit())
	done()
	if err != nil && ctx.Err() == nil && isNodeProblem(err) {
		t.logf("warn", "%s stopped running the tests (%v); trying again.", c.nodeLabel(node), err)
		c.coolDown(node, 15*time.Second)
		select {
		case <-ctx.Done():
		case <-time.After(mergedTestsWait):
		}
		if again := c.execNodesFor(t); len(again) > 0 {
			capable, _ = c.nodesForCommand(ctx, t, again, cmd)
		}
		if len(capable) > 0 && ctx.Err() == nil {
			node = c.leastBusyFrom(capable, 1)
			done = t.testUnderWay(t.testLimit())
			out, res, err = c.runExecJobFiles(ctx, node, c.setupArgv(node, c.ownSetupCommand(t, plan) != "", c.setupCommand(t, plan), testCmd), inputs, srcs, nil, t.Title+" · tests", t.testLimit())
			done()
		}
	}
	if err != nil && res != nil && res.Status == "timed_out" {
		t.logf("warn", "The tests on the merged result timed out.%s", printedBefore(out, 4000))
		return mergedFailed, "they timed out"
	}
	if err != nil {
		return mergedNotRun, err.Error()
	}
	if out.ExitCode != 0 {
		output := strings.TrimSpace(out.StdoutTail) + "\n" + strings.TrimSpace(out.StderrTail)
		if noTestsOutput(output) && !hasTestFiles(dir) {
			return mergedNoTests, ""
		}
		t.logf("warn", "The tests failed on the merged result:\n%s", clipTail(strings.TrimSpace(output), 4000))
		return mergedFailed, testSummary(output, out.ExitCode)
	}
	return mergedPassed, ""
}

// pushWithBase merges the newest base branch into the task's branch, runs the tests once, and pushes once without force.
// The caller already holds the task's slot, and HEAD is the task's commit. Do NOT take the slot.
func (c *Controller) pushWithBase(t *Task, p *Project, round int, branch, base string, refused workflowRefusal) (pushed string, err error) {
	// life ends with a Stop, a new request or a delete, from here until the second push.
	life, end := context.WithCancel(context.Background())
	defer end()
	t.mu.Lock()
	t.stopMerged = end
	if t.deleted || t.Status != "done" || t.Round != round { // it came while the first push was tried
		end()
	}
	life = asUser(withCacheScope(life, t.ID), t.Owner) // the test job goes when the task is deleted, like any other of its jobs
	t.mu.Unlock()
	// goesOn closes that door. Someone who came before expects no push any more, also when the tests had just passed.
	goesOn := func() bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.stopMerged = nil
		return life.Err() == nil
	}
	defer func() {
		if p := recover(); p != nil {
			defer crashAfterCleanup("pushWithBase", p)()
		}
		if !goesOn() && pushed == "" {
			err = fmt.Errorf("%v. Merging the newest %s and testing the result was stopped, so it was not pushed again. Press Try again to do it once more, or send the next request: its push takes this work along.", refused.err, base)
		}
	}()
	ctx, cancel := context.WithTimeout(life, 10*time.Minute)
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
	tmp, record := mergeCopy(p, t)
	cleanup := func() {
		p.gitMu.Lock()
		defer p.gitMu.Unlock()
		os.RemoveAll(tmp)
		os.RemoveAll(record)
	}
	cleanup()
	defer func() {
		if p := recover(); p != nil { // gitMu may still be held
			defer crashAfterCleanup("pushWithBase", p)()
		}
		cleanup()
	}()

	p.gitMu.Lock()
	if err := ctx.Err(); err != nil { // a deleted task's folder must not come back
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}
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
	merged, err := in(ctx, "rev-parse", "HEAD")
	if err != nil {
		p.gitMu.Unlock()
		return "", fmt.Errorf("%v. %s", refused.err, err)
	}

	// 6. Git note
	t.gitNote("info", "The server refused the push because the branch has an older copy of %s. Merged %s from %s into a copy of the branch, to test it and push again.", refused.file, countOf(count, "commit"), base)

	p.gitMu.Unlock()

	// 7. Run tests
	testCtx, testCancel := context.WithTimeout(life, 2*t.testLimit()+5*time.Minute)
	defer testCancel()
	res, why := runMergedTests(c, testCtx, t, tmp)
	c.closeCacheScope(t.ID)
	if !goesOn() {
		return "", life.Err()
	}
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
	if _, err := in(pushCtx, "push", "--quiet", "origin", "HEAD:refs/heads/"+branch); err != nil { // without gitMu, like every push: a slow server must not hold up other tasks
		return "", fmt.Errorf("%v. The second push was refused too: %s. Download the result and push it with your own sign-in, or press Try again later.", refused.err, firstLine(err.Error(), 300))
	}

	// 9. Success: move branch
	p.gitMu.Lock()
	if _, err := c.taskGit(pushCtx, p, t, "merge", "--ff-only", "--quiet", merged); err != nil { // ctx may have run out during the tests
		t.gitNote("warn", "The merged result was pushed but is not in Outpost's copy of the branch.")
	}
	flattenRepoLinks(t.repoDir())
	p.gitMu.Unlock() // a download that is being zipped holds zipMu for long
	t.zipMu.Lock()
	os.Remove(filepath.Join(t.dir, "result.zip"))
	t.zipMu.Unlock()

	// 10. Update status
	if res == mergedPassed {
		t.mu.Lock()
		if t.Round == round {
			t.TestStatus, t.TestsNotRun = "passed", false
			t.saveLocked()
		}
		t.mu.Unlock()
	}
	tested := "the tests passed on it"
	if res == mergedNoTests {
		tested = "there were no tests to run on it"
	}
	t.gitNote("info", "Pushed the merged result (with the newest %s) to branch %s; %s.", base, branch, tested)

	return merged, nil
}
