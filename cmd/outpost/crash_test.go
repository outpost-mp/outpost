package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// The child half of TestCrashEndsTheProgram: each case is a fault that must end the process. A
// child that is still alive after crashChildWait reports that by leaving with 0.
const crashChildWait = 20 * time.Second

func TestCrashChild(t *testing.T) {
	dir := os.Getenv("OUTPOST_CRASH_DIR")
	if dir == "" {
		t.Skip("the child half of TestCrashEndsTheProgram")
	}
	startCrashReports(dir, time.Now())
	c := chatController(t)
	c.dataDir = dir
	switch os.Getenv("OUTPOST_CRASH_CASE") {
	case "load": // a background model load fails under the controller's lock; its clean-up takes that lock
		p := newPipeline(func() {})
		c.mu.Lock()
		c.pipelines["n"] = p
		c.mu.Unlock()
		go func() {
			defer c.endPipeline("n", p)
			c.mu.Lock()
			var n *NodeRec
			_ = n.Name // the fault
			c.mu.Unlock()
		}()
	case "plain": // background work with no clean-up: Go ends the program, and the report must be kept
		go func() {
			var n *NodeRec
			_ = n.Name
		}()
	case "request": // a request fails with a lock held
		srv := httptest.NewServer(c.crashGuard(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
			c.mu.Lock()
			var n *NodeRec
			_ = n.Name
		})))
		go http.Get(srv.URL + "/api/state")
	case "task": // a task's run fails with the task's lock held: ending the task alone would leave it stuck
		crashProbe = time.Second
		c.tasks = map[string]*Task{}
		task := &Task{ID: "t1", dir: t.TempDir()}
		c.startTask(task, func(_ context.Context, task *Task) {
			task.mu.Lock()
			var n *NodeRec
			_ = n.Name
		})
	}
	time.Sleep(crashChildWait)
	os.Exit(0)
}

func TestCrashEndsTheProgram(t *testing.T) {
	if testing.Short() {
		t.Skip("starts the test binary again")
	}
	for _, tc := range []struct{ name, want string }{
		{"load", "internal error in endPipeline"},
		{"plain", "panic: runtime error: invalid memory address"},
		{"request", "internal error in the request GET /api/state"},
		{"task", "internal error in task t1 (it left a lock held)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			cmd := exec.Command(os.Args[0], "-test.run=^TestCrashChild$")
			cmd.Env = append(os.Environ(), "OUTPOST_CRASH_DIR="+dir, "OUTPOST_CRASH_CASE="+tc.name)
			start := time.Now()
			out, err := cmd.CombinedOutput()
			ee, ok := err.(*exec.ExitError)
			if !ok || ee.ExitCode() != crashExitCode {
				t.Fatalf("the program did not end with code %d after the fault (%v after %s): it went on or hung\n%s", crashExitCode, err, time.Since(start).Round(time.Second), out)
			}
			if time.Since(start) > crashChildWait/2 {
				t.Errorf("ending took %s", time.Since(start))
			}
			b, _ := os.ReadFile(filepath.Join(dir, crashOpenName))
			if !strings.Contains(string(b), tc.want) || !strings.Contains(string(b), "nil pointer dereference") || !strings.Contains(string(b), "goroutine ") {
				t.Fatalf("the report lacks %q, the fault or the goroutines:\n%.2000s", tc.want, b)
			}
		})
	}
}

// stubCrashExit records instead of ending the test binary.
func stubCrashExit(t *testing.T) *int {
	t.Helper()
	code := new(int)
	*code = -1
	old, oldProbe, oldCareful := crashExit, crashProbe, crashCareful.Load()
	crashExit = func(c int) { *code = c }
	crashProbe = 200 * time.Millisecond
	t.Cleanup(func() { crashExit, crashProbe = old, oldProbe; crashCareful.Store(oldCareful) })
	return code
}

func TestCrashReportsAreNamedKeptAndTold(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir}
	t.Cleanup(func() {
		crashMu.Lock()
		if crashFile != nil {
			crashFile.Close()
			crashFile = nil
		}
		crashMu.Unlock()
		crashCareful.Store(false)
	})
	now := time.Now()
	startCrashReports(dir, now)
	if c.crashToTell() != "" || crashCareful.Load() {
		t.Fatal("a first start has nothing to tell")
	}
	// A run that ended well leaves an empty file: nothing to name or tell at the next start.
	startCrashReports(dir, now)
	if got := crashReports(dir); len(got) != 0 {
		t.Fatalf("an empty report was kept: %v", got)
	}
	crash := func(at time.Time) {
		t.Helper()
		open := filepath.Join(dir, crashOpenName)
		if err := os.WriteFile(open, []byte("panic: x"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(open, at, at); err != nil {
			t.Fatal(err)
		}
		startCrashReports(dir, now)
	}
	crash(now.Add(-time.Hour))
	name := c.crashToTell()
	if !strings.HasPrefix(name, "crash-2") || c.crashToTell() != "" {
		t.Fatalf("told %q, and it must be told once", name)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != "panic: x" {
		t.Fatalf("the named report holds %q", b)
	}
	if crashCareful.Load() {
		t.Fatal("one crash an hour ago is no reason for the brake")
	}
	// Three within the window: the brake. Old reports go, the newest stay.
	crash(now.Add(-3 * time.Minute))
	crash(now.Add(-2 * time.Minute))
	if crashCareful.Load() {
		t.Fatal("two recent crashes are not three")
	}
	crash(now.Add(-1 * time.Minute))
	if !crashCareful.Load() {
		t.Fatal("three crashes in ten minutes did not put the brake on")
	}
	if got := crashReports(dir); len(got) != crashKeep || strings.HasSuffix(got[0], name) {
		t.Fatalf("kept %v", got)
	}
	// A report whose time is ahead of the clock (the clock was set back) does not count as recent for ever.
	for _, f := range crashReports(dir) {
		ahead := now.Add(48 * time.Hour)
		_ = os.Chtimes(f, ahead, ahead)
	}
	startCrashReports(dir, now)
	if crashCareful.Load() {
		t.Fatal("reports dated in the future keep the brake on")
	}
}

func TestCrashInARequest(t *testing.T) {
	code := stubCrashExit(t)
	c := &Controller{dataDir: t.TempDir()}
	fail := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/abort":
			panic(http.ErrAbortHandler)
		case "/ok":
			return
		}
		var n *NodeRec
		_ = n.Name
	})
	srv := httptest.NewServer(c.crashGuard(fail))
	defer srv.Close()
	get := func(path string) error {
		resp, err := http.Get(srv.URL + path)
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get("/ok"); err != nil || *code != -1 {
		t.Fatalf("a request that works: %v, exit %d", err, *code)
	}
	if err := get("/abort"); err == nil || *code != -1 {
		t.Fatalf("a handler that drops its connection is not a fault: %v, exit %d", err, *code)
	}
	if _ = get("/x"); *code != crashExitCode {
		t.Fatalf("a request that fails must end the program, exit %d", *code)
	}
	// With the brake on, only the request ends, and its connection is dropped so that nothing reads half an answer as whole.
	*code = -1
	crashCareful.Store(true)
	if err := get("/x"); err == nil || *code != -1 {
		t.Fatalf("under the brake: %v, exit %d", err, *code)
	}
	if err := get("/ok"); err != nil {
		t.Fatalf("the controller must go on answering under the brake: %v", err)
	}
}

func TestCrashSurvivedChecksTheLocks(t *testing.T) {
	code := stubCrashExit(t)
	c := &Controller{dataDir: t.TempDir()}
	var own sync.RWMutex
	survive := func() (again any) {
		defer func() { again = recover() }() // with the stub, crashNow goes on as the panic it was given
		c.crashSurvived("a test", "boom", &own)
		return nil
	}
	if again := survive(); again != nil || *code != -1 {
		t.Fatalf("no lock was held: exit %d, %v", *code, again)
	}
	for name, mu := range map[string]sync.Locker{"the item's own lock": &own, "the controller's lock": &c.mu, "the chat list's lock": &c.chatMu} {
		*code = -1
		mu.Lock()
		again := survive()
		mu.Unlock()
		if *code != crashExitCode || again != "boom" {
			t.Errorf("%s was left held and the program went on (exit %d)", name, *code)
		}
	}
}

// A task whose run fails without a lock held ends alone: marked failed, and whoever waits for it hears.
func TestTaskThatFailsInternallyEndsAlone(t *testing.T) {
	code := stubCrashExit(t)
	c := chatController(t)
	c.tasks = map[string]*Task{}
	task := &Task{ID: "t1", dir: t.TempDir()}
	c.startTask(task, func(context.Context, *Task) {
		var n *NodeRec
		_ = n.Name
	})
	task.mu.Lock()
	done := task.done
	task.mu.Unlock()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("nobody was told that the task's run ended")
	}
	task.mu.Lock()
	defer task.mu.Unlock()
	if task.Status != "failed" || !strings.Contains(task.Error, "nil pointer") || *code != -1 {
		t.Fatalf("status %q, error %q, exit %d", task.Status, task.Error, *code)
	}
}
