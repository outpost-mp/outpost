package main

import (
	"context"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// refusedPush is a finished task whose first push the server refuses over a workflow file that the base changed since.
// Its tests are really run, by stub, on a node.
func refusedPush(t *testing.T) (c *Controller, p *Project, a *Task, bare string) {
	t.Helper()
	c = newFixRig(t, []ExecOutput{{}}, []string{""}).c
	allowLocalGit = true
	t.Cleanup(func() { allowLocalGit = false })
	c.mu.Lock()
	if c.projects == nil {
		c.projects = map[string]*Project{}
	}
	c.tasks = map[string]*Task{} // the rig's own task is running
	c.mu.Unlock()
	p, bare, seed := treeProject(t, c)
	p.mu.Lock()
	p.GitPR = false
	p.mu.Unlock()
	const ci = ".github/workflows/ci.yml"
	commitTo(t, seed, "dev", ci, "old\n")
	commitTo(t, seed, "dev", "test_dice.py", "import unittest\n")
	a = treeTask(t, c, p, "task_aaaaaa", "Paint it")
	a.Plan = &Plan{Title: "Paint", TestCommand: "python3 -m unittest"}
	prepare(t, c, a)
	commitTo(t, seed, "dev", ci, "new\n")
	writeAt(t, filepath.Join(a.repoDir(), "task.txt"), "mine\n")
	a.mu.Lock()
	a.Status = "done"
	a.mu.Unlock()
	hooks, once := filepath.Join(bare, "hooks"), filepath.ToSlash(filepath.Join(t.TempDir(), "once"))
	writeAt(t, filepath.Join(hooks, "pre-receive"), "#!/bin/sh\n[ -e '"+once+"' ] && exit 0\n: > '"+once+"'\n"+
		"echo 'refusing to allow a Personal Access Token to create or update workflow `"+ci+"` without `workflow` scope' >&2\nexit 1\n")
	if err := os.Chmod(filepath.Join(hooks, "pre-receive"), 0o755); err != nil {
		t.Fatal(err)
	}
	gitT(t, bare, "config", "core.hooksPath", filepath.ToSlash(hooks))
	old := mergedTestsWait
	mergedTestsWait = time.Millisecond
	t.Cleanup(func() { mergedTestsWait = old })
	return c, p, a, bare
}

func onServer(t *testing.T, bare string, a *Task) bool {
	return strings.TrimSpace(gitT(t, bare, "branch", "--list", a.GitBranch)) != ""
}

// The run itself: on the merged files, marked as the task's, and what its end means for the push.
func TestTheMergedResultIsReallyTested(t *testing.T) {
	gone := &ErrInfo{Code: "lost", Message: "the node went away"}
	for name, tc := range map[string]struct {
		outs   []ExecOutput
		errs   []error
		setup  func(*Controller, *Task)
		runs   int
		pushed bool
		says   string
	}{
		"pass":                 {outs: []ExecOutput{{StderrTail: "OK"}}, runs: 1, pushed: true, says: "the tests passed on it"},
		"fail":                 {outs: []ExecOutput{{ExitCode: 1, StderrTail: "FAILED (failures=1)"}}, runs: 1, says: "tests failed on the merged result"},
		"node drops out":       {outs: []ExecOutput{{}, {}}, errs: []error{gone, nil}, runs: 2, pushed: true, says: "the tests passed on it"},
		"node drops out twice": {outs: []ExecOutput{{}, {}}, errs: []error{gone, gone}, runs: 2, says: "could not be run"},
		"no test command":      {setup: func(_ *Controller, a *Task) { a.Plan.TestCommand = "" }, pushed: true, says: "no tests to run"},
		"no node": {setup: func(c *Controller, _ *Task) {
			c.mu.Lock()
			c.nodes["n1"].ExecEnabled = false
			c.mu.Unlock()
		}, says: "no node allows commands"},
	} {
		t.Run(name, func(t *testing.T) {
			c, p, a, bare := refusedPush(t)
			if tc.setup != nil {
				tc.setup(c, a)
			}
			runs := 0
			c.execStub = func(ctx context.Context, _ string, argv []string, in []FileEntry) (*ExecOutput, error) {
				runs++
				if itemOf(ctx) != a.ID || !strings.Contains(strings.Join(argv, " "), "unittest") || !c.tasksBusy() {
					t.Errorf("item %q, ran %q, holds an update: %v", itemOf(ctx), argv, c.tasksBusy())
				}
				for path, text := range map[string]string{".github/workflows/ci.yml": "new\n", "task.txt": "mine\n"} {
					if !slices.ContainsFunc(in, func(f FileEntry) bool { return f.Path == path && f.SHA256 == inlineFile(path, []byte(text)).SHA256 }) {
						t.Errorf("the tests did not get %s as merged", path)
					}
				}
				i := min(runs, len(tc.outs)) - 1
				if tc.errs != nil && tc.errs[i] != nil {
					return nil, tc.errs[i]
				}
				return &tc.outs[i], nil
			}
			c.exportRound(a, p)
			if got := onServer(t, bare, a); runs != tc.runs || got != tc.pushed || !strings.Contains(taskEvents(a), tc.says) {
				t.Errorf("%d runs, pushed %v\n%s", runs, got, taskEvents(a))
			}
			if a.Pushing || c.tasksBusy() {
				t.Error("it still counts as being pushed")
			}
		})
	}
}

// The task is done while these tests run, so nothing else ends them: a Stop, a new request and a delete do.
func TestStoppingTheTestsOfTheMergedResult(t *testing.T) {
	for name, stop := range map[string]func(c *Controller, a *Task){
		"stop": func(c *Controller, a *Task) {
			r := httptest.NewRequest("POST", "/api/tasks/"+a.ID+"/cancel", nil)
			r.SetPathValue("id", a.ID)
			w := httptest.NewRecorder()
			if c.taskAct(c.handleCancelTask)(w, r); w.Code != 200 {
				t.Errorf("stop: %d %s", w.Code, w.Body)
			}
		},
		"new request": func(c *Controller, a *Task) { c.startTask(a, func(context.Context, *Task) {}) },
		"delete":      func(c *Controller, a *Task) { c.deleteTaskNow(a) },
	} {
		t.Run(name, func(t *testing.T) {
			c, p, a, bare := refusedPush(t)
			began := make(chan struct{})
			c.execStub = func(ctx context.Context, _ string, _ []string, _ []FileEntry) (*ExecOutput, error) {
				close(began)
				select {
				case <-ctx.Done():
				case <-time.After(20 * time.Second):
					t.Error("the tests were not stopped")
				}
				return &ExecOutput{}, nil // they passed at that very moment: still no push
			}
			ended := make(chan struct{})
			go func() { c.exportRound(a, p); close(ended) }()
			<-began
			stop(c, a)
			<-ended
			a.waitStopped()
			if onServer(t, bare, a) {
				t.Error("it was pushed all the same")
			}
			if _, record := mergeCopy(p, a); textAt(filepath.Join(record, "HEAD")) != "(no such file or directory)" {
				t.Error("git's record of the temporary copy was left behind")
			}
			if name == "delete" {
				return
			}
			a.mu.Lock()
			status, retry := a.Status, a.GitRetry
			a.mu.Unlock()
			if status != "done" || retry != "push" || !strings.Contains(taskEvents(a), "was stopped") {
				t.Errorf("status %q, retry %q\n%s", status, retry, taskEvents(a))
			}
			c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) { return &ExecOutput{}, nil }
			c.exportRound(a, p) // Try again
			if !onServer(t, bare, a) || a.GitRetry != "" {
				t.Errorf("Try again did not push it\n%s", taskEvents(a))
			}
		})
	}
}

// A request that came while the first push was tried, before there was anything to stop: no second run, no push.
func TestNewRequestBeforeTheMergedResultIsTested(t *testing.T) {
	c, p, a, bare := refusedPush(t)
	c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) {
		t.Error("the tests ran")
		return &ExecOutput{}, nil
	}
	a.mu.Lock()
	a.Status = "planning"
	a.mu.Unlock()
	c.exportRound(a, p)
	if onServer(t, bare, a) || a.GitRetry != "push" || a.stopMerged != nil || !strings.Contains(taskEvents(a), "was stopped") {
		t.Errorf("retry %q\n%s", a.GitRetry, taskEvents(a))
	}
}

// A controller that ends during these tests says at its next start that the work is not on the server.
func TestRestartDuringTheTestsOfTheMergedResult(t *testing.T) {
	c, p, a, bare := refusedPush(t)
	began, end := make(chan struct{}), make(chan struct{})
	c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) {
		close(began)
		<-end
		return nil, context.Canceled
	}
	ended := make(chan struct{})
	go func() { c.exportRound(a, p); close(ended) }()
	<-began
	saved := readAt(t, filepath.Join(a.dir, "task.json")) // what the next start finds
	tmp, record := mergeCopy(p, a)
	if textAt(filepath.Join(tmp, "task.txt")) != "mine\n" {
		t.Error("no temporary copy")
	}
	close(end)
	<-ended
	writeAt(t, filepath.Join(a.dir, "task.json"), saved)
	writeAt(t, filepath.Join(tmp, "task.txt"), "mine\n")
	writeAt(t, filepath.Join(record, "HEAD"), "x")

	c.loadTasks()
	c.endPushes()
	b := c.getTask(a.ID)
	if b == a || b.Status != "done" || b.GitRetry != "push" || b.Pushing || !b.Messages[len(b.Messages)-1].GitRetry {
		t.Fatalf("status %q, retry %q, pushing %v\n%s", b.Status, b.GitRetry, b.Pushing, taskEvents(b))
	}
	for _, left := range []string{tmp, record} {
		if _, err := os.Stat(left); err == nil {
			t.Errorf("%s was left behind", left)
		}
	}
	c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) { return &ExecOutput{}, nil }
	c.exportRound(b, p)
	if !onServer(t, bare, b) || b.GitRetry != "" {
		t.Errorf("Try again did not push it\n%s", taskEvents(b))
	}
	b.flush()
}
