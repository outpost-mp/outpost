package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// ciStub serves a GitHub check-runs and status API. state is "pending", "pass", "fail" or "forbidden".
func ciStub(t *testing.T, state *atomic.Value) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		st, _ := state.Load().(string)
		switch {
		case st == "forbidden":
			w.WriteHeader(403)
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			switch st {
			case "pending":
				fmt.Fprint(w, `{"check_runs":[{"id":1,"name":"build","status":"in_progress"}]}`)
			case "pass":
				fmt.Fprint(w, `{"check_runs":[{"id":1,"name":"build","status":"completed","conclusion":"success"}]}`)
			case "fail":
				fmt.Fprint(w, `{"check_runs":[{"id":7,"name":"build","status":"completed","conclusion":"failure","app":{"slug":"github-actions"},"output":{"title":"build failed"}},{"id":8,"name":"lint","status":"completed","conclusion":"success"}]}`)
			default:
				fmt.Fprint(w, `{"check_runs":[]}`)
			}
		case strings.HasSuffix(r.URL.Path, "/status"):
			fmt.Fprint(w, `{"statuses":[]}`)
		case strings.HasSuffix(r.URL.Path, "/actions/jobs/7/logs"):
			fmt.Fprint(w, "step 3\nundefined: Foo\nexit status 2\n")
		default:
			w.WriteHeader(404)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
}

func TestCIChecks(t *testing.T) {
	var state atomic.Value
	ciStub(t, &state)
	ctx := context.Background()
	for _, tc := range []struct {
		state string
		check func(ciResult, error) bool
	}{
		{"pending", func(r ciResult, e error) bool { return e == nil && r.Pending && len(r.Failed) == 0 }},
		{"pass", func(r ciResult, e error) bool { return e == nil && !r.Pending && !r.None && len(r.Failed) == 0 }},
		{"none", func(r ciResult, e error) bool { return e == nil && r.None }},
		{"forbidden", func(r ciResult, e error) bool { return e == errCIUnreadable }},
		{"fail", func(r ciResult, e error) bool {
			return e == nil && len(r.Failed) == 1 && r.Failed[0].Name == "build" && strings.Contains(r.Failed[0].Text, "undefined: Foo")
		}},
	} {
		state.Store(tc.state)
		r, err := ciChecks(ctx, "o/r", "tok", "abc")
		if !tc.check(r, err) {
			t.Errorf("%s: got %+v, %v", tc.state, r, err)
		}
	}
}

func TestCIOutputClips(t *testing.T) {
	names, text := ciOutput([]ciFailure{{Name: "a", Text: strings.Repeat("x", 9000)}, {Name: "b", Text: "boom"}})
	if names != "a, b" || !strings.Contains(text, "=== Failing check: b ===") || len(text) > 12100 {
		t.Fatalf("names=%q len=%d", names, len(text))
	}
}

func ciProject(t *testing.T) (*Controller, *Project, *Task) {
	c := chatController(t)
	c.projects = map[string]*Project{}
	enc, err := c.encrypt("tok")
	if err != nil {
		t.Fatal(err)
	}
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitTokenEnc: enc, slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	task := &Task{ID: "t1", dir: t.TempDir(), ProjectID: p.ID, Round: 1, Status: "done"}
	return c, p, task
}

func hasEvent(task *Task, sub string) bool {
	task.mu.Lock()
	defer task.mu.Unlock()
	for _, m := range task.Messages {
		if m.Kind == "event" && strings.Contains(m.Text, sub) {
			return true
		}
	}
	return false
}

func TestWatchCIPassesAndUnreadable(t *testing.T) {
	ciPoll = 10 * time.Millisecond
	t.Cleanup(func() { ciPoll = 30 * time.Second })
	var state atomic.Value
	ciStub(t, &state)
	c, p, task := ciProject(t)
	state.Store("pending")
	go func() { // the checks pass once the watch has said that it waits: a fixed 60 ms was too short on a slow race run
		for i := 0; i < 1000 && !hasEvent(task, "watching the checks"); i++ {
			time.Sleep(5 * time.Millisecond)
		}
		state.Store("pass")
	}()
	c.watchCI(task, p, "abcdef123456", 1)
	if !hasEvent(task, "watching the checks") || !hasEvent(task, "passed") {
		t.Fatalf("events: %+v", task.Messages)
	}
	task2 := &Task{ID: "t2", dir: t.TempDir(), ProjectID: p.ID, Round: 1, Status: "done"}
	state.Store("forbidden")
	c.watchCI(task2, p, "abcdef123456", 1)
	if !hasEvent(task2, "Not watching") {
		t.Fatalf("events: %+v", task2.Messages)
	}
}

func TestWatchCIStopsWhenTaskMovesOn(t *testing.T) {
	ciPoll = 10 * time.Millisecond
	t.Cleanup(func() { ciPoll = 30 * time.Second })
	var state atomic.Value
	ciStub(t, &state)
	state.Store("pending")
	c, p, task := ciProject(t)
	task.Round = 2 // a follow-up started
	done := make(chan struct{})
	go func() { c.watchCI(task, p, "abc", 1); close(done) }()
	select {
	case <-done:
	case <-time.After(testPatience):
		t.Fatal("the watcher kept running after the round changed")
	}
}

func TestCIFixCap(t *testing.T) {
	c, p, task := ciProject(t)
	task.Plan = nil // ciFixRun stops at once, so no model is needed
	note := func(string, string, ...any) {}
	stop := func() {
		stopTaskAndWait(task) // it still writes into the test's folder, and the next run would replace it unwaited
		task.setStatus("done")
	}
	if p.ciLimit() != 10 {
		t.Fatalf("default limit = %d", p.ciLimit())
	}
	for range maxCIFixes {
		c.ciFailed(task, p, "abc", 1, "build", "log", nil, note)
		stop()
	}
	task.mu.Lock()
	n := task.CIFixes
	task.mu.Unlock()
	if n != maxCIFixes {
		t.Fatalf("CIFixes = %d", n)
	}
	c.ciFailed(task, p, "abc", 1, "build", "log", nil, note)
	if !hasEvent(task, "stopped") || task.CIStopped != "abc" {
		t.Fatalf("the failure after the last attempt should stop: %+v", task.Messages)
	}
	// The project can allow more, or fewer.
	more := maxCIFixes + 1
	if err := c.applyProjectReq(p, projectReq{CIFixLimit: &more}); err != nil {
		t.Fatal(err)
	}
	c.ciFailed(task, p, "abc", 1, "build", "log", nil, note)
	stop()
	task.mu.Lock()
	n = task.CIFixes
	task.mu.Unlock()
	if n != more {
		t.Fatalf("after raising the limit, CIFixes = %d", n)
	}
	// A new round starts the count again.
	task.mu.Lock()
	task.Round = 2
	task.mu.Unlock()
	c.ciFailed(task, p, "abc", 2, "build", "log", nil, note)
	stop()
	task.mu.Lock()
	n = task.CIFixes
	task.mu.Unlock()
	if n != 1 {
		t.Fatalf("new round count = %d", n)
	}
}

// A follow-up sent while the checks are being read goes on, and no fix starts.
func TestCIFailureLeavesAFollowUpAlone(t *testing.T) {
	c := chatController(t)
	c.projects, c.tasks = map[string]*Project{}, map[string]*Task{}
	enc, _ := c.encrypt("tok")
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitTokenEnc: enc, slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	task := &Task{ID: "t1", dir: t.TempDir(), ProjectID: p.ID, Round: 1, Status: "done", Plan: &Plan{Title: "x"}, Planner: "node:n"}
	c.tasks[task.ID] = task
	asked := make(chan struct{})
	var planner context.Context
	c.inferStub = func(ctx context.Context, _ string, _ InferenceSpec) (*InferenceOutput, error) {
		planner = ctx
		close(asked) // the follow-up is being planned
		<-ctx.Done()
		return nil, ctx.Err()
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			w.Write([]byte(`{"check_runs":[{"id":7,"name":"build","status":"completed","conclusion":"failure","app":{"slug":"github-actions"}}]}`))
		case strings.HasSuffix(r.URL.Path, "/logs"): // GitHub is still sending the log: the person sends a follow-up
			c.startFollowUp(task, "now add a dark mode", nil, false)
			select {
			case <-asked:
			case <-time.After(testPatience):
				t.Error("planning never started")
			}
			w.Write([]byte("boom"))
		default:
			w.Write([]byte(`{"statuses":[]}`))
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c.watchCI(task, p, "abc", 1)
	task.mu.Lock()
	defer func() { task.mu.Unlock(); stopTaskAndWait(task) }()
	if task.Status != "planning" || task.Round != 2 || task.CIFixes != 0 || planner.Err() != nil {
		t.Errorf("status %q, round %d, %d fixes, planner's run: %v", task.Status, task.Round, task.CIFixes, planner.Err())
	}
}

// The round had ended before the fix: what follows a round must not happen again.
func TestCIFixDoesNotRunTheChainAgain(t *testing.T) {
	c, m := headlessMux(t)
	mk := func(prompt string) Template {
		rec := send(m, "POST", "/api/templates", `{"request":{"prompt":"`+prompt+`","planner":"node:n"}}`, bearer("full"))
		var tpl Template
		json.Unmarshal(rec.Body.Bytes(), &tpl)
		return tpl
	}
	a, b := mk("build"), mk("review")
	send(m, "POST", "/api/templates/"+a.ID, `{"then":"`+b.ID+`"}`, bearer("full"))
	c.settings.AgentOff = true
	c.inferStub = func(ctx context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		if strings.Contains(spec.Messages[0].Content, "<<<FILE") && strings.Contains(spec.Messages[len(spec.Messages)-1].Content, "failing checks") {
			return &InferenceOutput{Text: "<<<FILE a.txt>>>\nfixed\n<<<END>>>\n"}, nil
		}
		return nil, errors.New("stub")
	}
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitBranch: "outpost", slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	os.MkdirAll(p.repoDir(), 0o755)
	os.WriteFile(filepath.Join(p.repoDir(), "a.txt"), []byte("old\n"), 0o644)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...)
		cmd.Dir = p.repoDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	sha := git("rev-parse", "HEAD")
	tk := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, Template: a.ID, Planner: "node:n", Plan: &Plan{Title: "x"}, Status: "running"}
	c.tasks[tk.ID] = tk
	c.finishTask(tk)
	wait := func(n int) int {
		// The chain's last work is to note the run on the saved task and save that: the task alone is there before it.
		eventually(t, "the next saved task's run is noted", func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			return len(c.templateLocked(b.ID).Runs) >= n
		})
		return len(chainTasks(c, b.ID))
	}
	if n := wait(1); n != 1 {
		t.Fatalf("after the round the next saved task ran %d times", n)
	}
	tk.CIFixRun = 1 // as ciFailed sets it
	c.ciFixRun(context.Background(), tk, p, sha, 1, "build", "log", 0, maxCIFixes, nil)
	if textAt(filepath.Join(p.repoDir(), "a.txt")) != "fixed\n" || tk.Status != "done" || tk.CIFixRun != 0 {
		t.Fatalf("the fix did not run: a.txt %q, status %s, mark %d", textAt(filepath.Join(p.repoDir(), "a.txt")), tk.Status, tk.CIFixRun)
	}
	time.Sleep(300 * time.Millisecond) // a second one would start in the background
	if n := len(chainTasks(c, b.ID)); n != 1 {
		t.Errorf("next saved task ran %d times for one run", n)
	}
	c.finishTask(tk) // a person's Retry ends the round once more
	if n := wait(2); n != 2 {
		t.Errorf("after a Retry the next saved task ran %d times", n)
	}
}

func TestCancelledChecksAreNoResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/check-runs") {
			w.Write([]byte(`{"check_runs":[{"id":7,"name":"build","status":"completed","conclusion":"cancelled"}]}`))
			return
		}
		w.Write([]byte(`{"statuses":[]}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c, p, task := ciProject(t)
	c.watchCI(task, p, "abc", 1)
	if hasEvent(task, "passed") || !hasEvent(task, "were cancelled, so there is no result for them: build") || task.CIFixes != 0 {
		t.Errorf("events: %+v", task.Messages)
	}
}

// A check that the planner finds nothing to fix in is run again, and only when every failure can be.
func TestCIRerunAndTryMore(t *testing.T) {
	if got := ciRuns([]ciFailure{{Name: "a", Run: 7}, {Name: "b", Run: 7}, {Name: "c", Run: 9}}); !slices.Equal(got, []int64{7, 9}) {
		t.Fatalf("runs = %v", got)
	}
	if got := ciRuns([]ciFailure{{Name: "a", Run: 7}, {Name: "status"}}); got != nil {
		t.Fatalf("a status cannot be run again: %v", got)
	}
	if actionsRunID("https://github.com/o/r/actions/runs/12/job/3") != 12 || actionsRunID("https://example.local/build/1") != 0 {
		t.Fatal("run of an address")
	}
	var asked atomic.Value
	asked.Store("")
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Store(r.Method + " " + r.URL.Path)
		w.WriteHeader(201)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
	c, p, task := ciProject(t)
	if err := c.ciRerun(context.Background(), p, []int64{7}); err != nil || asked.Load() != "POST /repos/o/r/actions/runs/7/rerun-failed-jobs" {
		t.Fatalf("rerun: %v, %v", err, asked.Load())
	}
	c.ciGaveUp(task, 1, "abc", "stopped")
	task.mu.Lock()
	sha := task.CIStopped
	task.mu.Unlock()
	if sha != "abc" {
		t.Fatalf("stopped on %q", sha)
	}
}

// Try again goes on only while the files are still those the checks ran on, and a restart during the wait keeps the watch.
func TestCIMoreNeedsTheCheckedFiles(t *testing.T) {
	c, p, _ := ciProject(t)
	p.dir = t.TempDir()
	os.MkdirAll(p.repoDir(), 0o755)
	os.WriteFile(filepath.Join(p.repoDir(), "a.txt"), []byte("pushed\n"), 0o644)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...)
		cmd.Dir = p.repoDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	sha := git("rev-parse", "HEAD")
	task := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, CIRound: 1, CIFixes: 10, CIStopped: sha, Status: "done"}
	if !c.unchangedSince(context.Background(), p, task, sha) {
		t.Fatal("a clean copy counts as changed")
	}
	os.WriteFile(filepath.Join(p.repoDir(), "a.txt"), []byte("undone\n"), 0o644)
	c.tasks = map[string]*Task{task.ID: task}
	r := httptest.NewRequest("POST", "/api/tasks/t1/ci-more", nil)
	r.SetPathValue("id", "t1")
	w := httptest.NewRecorder()
	c.handleCIMore(w, r)
	if w.Code != 409 || task.CIStopped != sha || task.CIFixes != 10 {
		t.Fatalf("changed files: %d %s", w.Code, w.Body)
	}
	// A follow-up that started during the wait keeps its own watch.
	ciWatching.Store(task.ID, "newer")
	t.Cleanup(func() { ciWatching.Delete(task.ID) })
	c.rewatchCI(task, p, sha, 1, 50*time.Millisecond)
	eventually(t, "the wait is noted on disk", func() bool { _, err := os.Stat(ciWatchFile(task)); return err == nil })
	time.Sleep(300 * time.Millisecond)
	if v, _ := ciWatching.Load(task.ID); v != "newer" {
		t.Fatalf("watching %v", v)
	}
}

// An attempt that changes nothing is followed by the next one, which is told about it, up to the limit.
func TestCIFixGoesOnAfterAnAttemptThatChangedNothing(t *testing.T) {
	c := chatController(t)
	c.projects, c.tasks = map[string]*Project{}, map[string]*Task{}
	enc, _ := c.encrypt("tok")
	p := &Project{ID: "p1", Name: "demo", GitURL: "https://github.com/o/r.git", GitTokenEnc: enc, CIFixLimit: 3, slot: make(chan struct{}, 1), dir: t.TempDir()}
	c.projects[p.ID] = p
	os.MkdirAll(p.repoDir(), 0o755)
	os.WriteFile(filepath.Join(p.repoDir(), "a.go"), []byte("package a\n\nfunc unused() {}\n"), 0o644)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...)
		cmd.Dir = p.repoDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	sha := git("rev-parse", "HEAD")
	var mu sync.Mutex
	var prompts []string
	c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		b, _ := json.Marshal(spec)
		mu.Lock()
		prompts = append(prompts, string(b))
		mu.Unlock()
		return &InferenceOutput{Text: "I found nothing to change."}, nil
	}
	task := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, Planner: "node:n", Plan: &Plan{Title: "x"}, Status: "done"}
	c.tasks[task.ID] = task
	c.ciFailed(task, p, sha, 1, "staticcheck", "a.go:3:6: func unused is unused (U1000)", nil, func(string, string, ...any) {})
	eventually(t, "the fixing stops", func() bool {
		task.mu.Lock()
		defer task.mu.Unlock()
		return task.CIStopped == sha
	})
	stopTaskAndWait(task)
	task.mu.Lock()
	n, tried := task.CIFixes, len(task.CITried)
	task.mu.Unlock()
	if n != 3 || tried != 3 {
		t.Fatalf("%d attempts, %d remembered", n, tried)
	}
	mu.Lock()
	defer mu.Unlock()
	last := prompts[len(prompts)-1]
	for _, want := range []string{"Earlier fix rounds", "attempt 1 changed nothing", "3\\tfunc unused() {}", "meant to be used"} {
		if !strings.Contains(last, want) {
			t.Errorf("the last prompt lacks %q:\n%s", want, last)
		}
	}
}

func TestCIPlacesAndOwnChange(t *testing.T) {
	files := []string{"cmd/app/a.go", "cmd/app/sub/a.go", "web/x.js", "t.py"}
	got := ciPlacesIn("##[error]/home/runner/work/r/r/cmd/app/a.go:90:6: unused\nweb/x.js(12,3): error\n  File \"/tmp/w/t.py\", line 7\nother.go:3\na.go:500: which one?", files)
	if want := []ciPlace{{"cmd/app/a.go", 90}, {"web/x.js", 12}, {"t.py", 7}}; !slices.Equal(got, want) {
		t.Fatalf("places = %v", got)
	}
	c, p, _ := ciProject(t)
	p.dir = t.TempDir()
	os.MkdirAll(p.repoDir(), 0o755)
	git := func(args ...string) {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local"}, args...)...)
		cmd.Dir = p.repoDir()
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("%v %s", err, out)
		}
	}
	write := func(name, text string) { os.WriteFile(filepath.Join(p.repoDir(), name), []byte(text), 0o644) }
	git("init", "-q")
	write("a.txt", "one\n")
	write(".outpostignore", "hidden.txt\n")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	git("update-ref", "refs/remotes/origin/main", "HEAD")
	write("a.txt", "two\n")
	write("hidden.txt", "private\n")
	git("add", "-A", "-f")
	git("commit", "-q", "-m", "y")
	task := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, GitBase: "main"}
	brief := c.ciBrief(context.Background(), p, task, "a.txt:1: wrong", 20000)
	if !strings.Contains(brief, "+two") || !strings.Contains(brief, "1\ttwo") || strings.Contains(brief, "private") {
		t.Fatalf("brief:\n%s", brief)
	}
}

// A task that an earlier version left without a way on gets the button.
func TestCIOffersStuckTask(t *testing.T) {
	c, p, _ := ciProject(t)
	p.dir = t.TempDir()
	os.MkdirAll(p.repoDir(), 0o755)
	os.WriteFile(filepath.Join(p.repoDir(), "a.txt"), []byte("x\n"), 0o644)
	git := func(args ...string) string {
		cmd := exec.Command("git", append([]string{"-c", "user.name=t", "-c", "user.email=t@example.local", "-c", "core.autocrlf=false"}, args...)...)
		cmd.Dir = p.repoDir()
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v %s", err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git("init", "-q")
	git("add", "-A")
	git("commit", "-q", "-m", "x")
	sha := git("rev-parse", "HEAD")
	task := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, CIRound: 1, CIFixes: 1, Status: "done", GitBranch: "outpost-x",
		Messages: []TaskMessage{{Kind: "event", Text: "CI fix failed: the fix round ended before changing a file"}}}
	// A task with a branch of its own works in a worktree named after it, and is read through that record (taskGit).
	tree := filepath.Join(t.TempDir(), "t1")
	git("worktree", "add", "-q", "-b", "outpost-x", tree)
	task.repo = tree
	c.offerStuckCI(context.Background(), task)
	if task.CIStopped != sha || task.Messages[len(task.Messages)-1].CIMore != sha {
		t.Fatalf("stopped %q: %+v", task.CIStopped, task.Messages)
	}
	// Checks that passed after a fix leave no button.
	passed := &Task{ID: "t2", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, CIRound: 1, CIFixes: 1, Status: "done", GitBranch: "outpost-y",
		Messages: []TaskMessage{{Kind: "event", Text: "CI fix failed: x"}, {Kind: "event", Text: "CI: the checks on abc passed."}}}
	c.offerStuckCI(context.Background(), passed)
	shared := &Task{ID: "t1", dir: t.TempDir(), repo: p.repoDir(), ProjectID: p.ID, Round: 1, CIRound: 1, CIFixes: 1, Status: "done",
		Messages: []TaskMessage{{Kind: "event", Text: "CI fix failed: x"}}}
	c.offerStuckCI(context.Background(), shared)
	if shared.CIStopped != "" {
		t.Fatal("a button on a shared branch, whose newest commit may be another task's")
	}
	if passed.CIStopped != "" {
		t.Fatal("a button after checks that passed")
	}
}
