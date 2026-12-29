package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime/debug"
	"strings"
	"sync"
	"sync/atomic"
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
	startCrashReports(dir, time.Now(), true)
	crashProbe = time.Second
	c := chatController(t)
	c.dataDir = dir
	switch os.Getenv("OUTPOST_CRASH_CASE") {
	case "load": // a background model load fails under the controller's lock; its clean-up takes that lock
		p := newPipeline(func() {})
		c.mu.Lock()
		c.pipelines["n"] = p
		c.mu.Unlock()
		go func() {
			growStack()
			defer c.endPipeline("n", p)
			c.mu.Lock()
			var n *NodeRec
			_ = n.Name // the fault
			c.mu.Unlock()
		}()
	case "plain": // background work with no clean-up: Go ends the program, and the report must be kept
		go func() {
			growStack()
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
		c.tasks = map[string]*Task{}
		task := &Task{ID: "t1", dir: t.TempDir()}
		c.startTask(task, func(_ context.Context, task *Task) {
			growStack()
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
		{"load", "internal error in the clean-up step endPipeline"},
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
			b, _ := os.ReadFile(filepath.Join(dir, crashOpenName))
			if !strings.Contains(string(b), tc.want) || !strings.Contains(string(b), "nil pointer dereference") || !strings.Contains(string(b), "goroutine ") {
				t.Fatalf("the report lacks %q, the fault or the goroutines:\n%.2000s", tc.want, b)
			}
		})
	}
}

// growStack gives a new goroutine room for a fault. Windows puts the processor's registers on the stack of the goroutine
// that fails, and on processors with very many of them that is more than a new goroutine has: Go then ends the program with
// code 4 ("exception dispatched below goroutine stack bottom") before any code of Outpost sees the fault.
//
//go:noinline
func growStack() {
	var room [64 << 10]byte
	for i := range room {
		room[i] = byte(i)
	}
	grown.Store(int32(room[len(room)-1]))
}

var grown atomic.Int32

// crashStub stands in for ending the program.
type crashStub struct {
	code atomic.Int32  // what the program would have ended with, -1 while it has not
	hit  chan struct{} // gets one value per end
}

func (st *crashStub) ended() int { return int(st.code.Load()) }
func (st *crashStub) reset()     { st.code.Store(-1) }

// stubCrashExit records instead of ending the test binary. Locks and clean-up steps get the real,
// long limit unless a test sets crashProbe itself (and then waits for st.hit before it ends, so
// that no timer finds the real exit put back).
func stubCrashExit(t *testing.T) *crashStub {
	t.Helper()
	st := &crashStub{hit: make(chan struct{}, 16)}
	st.reset()
	exit := func(c int) {
		st.code.Store(int32(c))
		st.hit <- struct{}{}
	}
	oldProbe, oldCareful := crashProbe, crashCareful.Load()
	crashExit.Store(&exit)
	t.Cleanup(func() {
		crashExit.Store(nil)
		crashProbe = oldProbe
		crashCareful.Store(oldCareful)
	})
	return st
}

func TestCrashReportsAreNamedKeptAndTold(t *testing.T) {
	dir := t.TempDir()
	c := &Controller{dataDir: dir}
	t.Cleanup(func() {
		crashMu.Lock()
		if crashFile != nil {
			_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
			crashFile.Close()
			crashFile = nil
		}
		crashMu.Unlock()
		debug.SetTraceback("single")
		crashCareful.Store(false)
		crashRepeat.Store(false)
	})
	now := time.Now()
	// Nothing would start a controller again that was started by hand: a request that fails ends alone there.
	startCrashReports(dir, now, false)
	if !crashCareful.Load() {
		t.Fatal("a controller that nothing starts again must not end itself for one request")
	}
	startCrashReports(dir, now, true)
	if c.crashToTell() != "" || crashCareful.Load() {
		t.Fatal("a first start has nothing to tell")
	}
	// A run that ended well leaves an empty file: nothing to name or tell at the next start.
	startCrashReports(dir, now, true)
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
		startCrashReports(dir, now, true)
	}
	crash(now.Add(-time.Hour))
	name := c.crashToTell()
	if !strings.HasPrefix(name, "crash-2") || c.crashToTell() != "" {
		t.Fatalf("told %q, and it must be told once", name)
	}
	if b, _ := os.ReadFile(filepath.Join(dir, name)); string(b) != "panic: x" {
		t.Fatalf("the named report holds %q", b)
	}
	if crashCareful.Load() || crashRepeat.Load() {
		t.Fatal("one crash an hour ago is no reason for the brake, or for tasks to wait")
	}
	// Three within the window: the brake. Old reports go, the newest stay.
	crash(now.Add(-3 * time.Minute))
	crash(now.Add(-2 * time.Minute))
	if crashCareful.Load() {
		t.Fatal("two recent crashes are not three")
	}
	if !crashRepeat.Load() {
		t.Fatal("after a second crash within the hour, interrupted tasks must wait for Resume")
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
	startCrashReports(dir, now, true)
	if crashCareful.Load() || crashRepeat.Load() {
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
		growStack()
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
	if err := get("/ok"); err != nil || code.ended() != -1 {
		t.Fatalf("a request that works: %v, exit %d", err, code.ended())
	}
	if err := get("/abort"); err == nil || code.ended() != -1 {
		t.Fatalf("a handler that drops its connection is not a fault: %v, exit %d", err, code.ended())
	}
	if _ = get("/x"); code.ended() != crashExitCode {
		t.Fatalf("a request that fails must end the program, exit %d", code.ended())
	}
	// With the brake on, only the request ends, and its connection is dropped so that nothing reads half an answer as whole.
	code.reset()
	crashCareful.Store(true)
	if err := get("/x"); err == nil || code.ended() != -1 {
		t.Fatalf("under the brake: %v, exit %d", err, code.ended())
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
	if again := survive(); again != nil || code.ended() != -1 {
		t.Fatalf("no lock was held: exit %d, %v", code.ended(), again)
	}
	crashProbe = 300 * time.Millisecond // only the held locks below wait this long
	for name, mu := range map[string]sync.Locker{"the item's own lock": &own, "the controller's lock": &c.mu, "the chat list's lock": &c.chatMu} {
		code.reset()
		mu.Lock()
		again := survive()
		mu.Unlock()
		if code.ended() != crashExitCode || again != "boom" {
			t.Errorf("%s was left held and the program went on (exit %d)", name, code.ended())
		}
	}
}

// A task whose run fails without a lock held ends alone: marked failed, and whoever waits for it
// hears. Also when the fault passes through clean-up steps on its way up, as nearly all of a task's
// run does (a held node, a place in the line): they run, and the panic goes on to the task's own recover.
func TestTaskThatFailsInternallyEndsAlone(t *testing.T) {
	code := stubCrashExit(t)
	for _, throughCleanup := range []bool{false, true} {
		c := chatController(t)
		c.tasks = map[string]*Task{}
		c.liveLocked("n").reserved = 1
		task := &Task{ID: "t1", dir: t.TempDir()}
		c.startTask(task, func(context.Context, *Task) {
			growStack()
			if throughCleanup {
				defer c.releaseNode("n")
			}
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
		status, msg := task.Status, task.Error
		task.mu.Unlock()
		if status != "failed" || !strings.Contains(msg, "nil pointer") || strings.Contains(msg, "goroutine") || code.ended() != -1 {
			t.Fatalf("through a clean-up %v: status %q, error %q, exit %d", throughCleanup, status, msg, code.ended())
		}
		c.mu.Lock()
		held := c.peekLiveLocked("n").reserved
		c.mu.Unlock()
		if throughCleanup && held != 0 {
			t.Fatal("the clean-up step did not run: the node stays held")
		}
	}
}

// A clean-up step that runs after a fault does its work and passes the fault on; if it cannot get
// its lock, the program ends instead of waiting for ever.
func TestCleanupAfterAFault(t *testing.T) {
	code := stubCrashExit(t)
	c := chatController(t)
	run := func(holdLock bool, throw any) (got any) {
		c.mu.Lock()
		c.liveLocked("n").reserved = 1
		c.mu.Unlock()
		done := make(chan any)
		go func() {
			defer func() { done <- recover() }()
			defer c.releaseNode("n")
			if holdLock {
				c.mu.Lock() // given back by hand further down in real code; the fault comes first
			}
			panic(throw)
		}()
		if holdLock {
			<-code.hit    // the program would have ended here
			c.mu.Unlock() // the stub did not end it: let the goroutine go
		}
		return <-done
	}
	got := run(false, "boom")
	if f, ok := got.(*crashFault); !ok || f.p != "boom" || !strings.Contains(string(f.stack), "TestCleanupAfterAFault") || code.ended() != -1 {
		t.Fatalf("passed on %v, exit %d", got, code.ended())
	}
	if !strings.Contains(got.(error).Error(), "boom") || !strings.Contains(got.(error).Error(), "TestCleanupAfterAFault") {
		t.Fatalf("what Go would print lacks the fault or where it was: %v", got)
	}
	// A handler's way to drop its connection passes through unchanged, and the clean-up still runs.
	if got := run(false, http.ErrAbortHandler); got != http.ErrAbortHandler || code.ended() != -1 {
		t.Fatalf("passed on %v, exit %d", got, code.ended())
	}
	c.mu.Lock()
	held := c.peekLiveLocked("n").reserved
	c.mu.Unlock()
	if held != 0 {
		t.Fatal("the clean-up step did not run")
	}
	crashProbe = 300 * time.Millisecond // only this case waits that long
	if run(true, "boom"); code.ended() != crashExitCode {
		t.Fatalf("a clean-up step that waits for the lock the failed code holds must end the program, exit %d", code.ended())
	}
}

// After a second crash within the hour, interrupted tasks wait for Resume: one of them may be the cause.
func TestTasksWaitAfterRepeatedCrashes(t *testing.T) {
	crashRepeat.Store(true)
	t.Cleanup(func() { crashRepeat.Store(false) })
	c := &Controller{dataDir: t.TempDir(),
		lives:     withConns(hbLives(map[string]*Heartbeat{"n1": {InferenceRdy: true, LoadedModel: "m"}}), map[string]*nodeConn{"n1": {}}),
		pipelines: map[string]*pipeline{}, models: map[string]*ModelRec{}}
	dir := filepath.Join(c.tasksDir(), "t1")
	os.MkdirAll(dir, 0o755)
	tk := &Task{ID: "t1", Planner: "node:n1", Status: "interrupted", AutoResume: true, dir: dir}
	c.tasks = map[string]*Task{"t1": tk}
	c.autoResumeInterrupted(time.Second, 5*time.Millisecond)
	if tk.Status != "interrupted" || tk.AutoResume {
		t.Fatalf("the task must wait for Resume, got %s (resumes by itself: %v)", tk.Status, tk.AutoResume)
	}
}
