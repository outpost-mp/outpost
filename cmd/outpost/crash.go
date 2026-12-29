package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"runtime/debug"
	"runtime/pprof"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

// What happens when the controller's own code fails (a Go panic).
//
// A panic means a fault in Outpost, and the code that failed may have stopped half way: with a lock
// still held (most of the controller's locks are given back by hand, not by defer), or with one part
// of a change made and the rest not. Going on from there is how a controller ends up looking alive
// and answering nobody, or with a chat that never moves again. Everything the controller has
// confirmed is on the disk and survives being killed (testing/crash_drill.py), and tasks pick up
// where they were, so the rule is:
//
//   - A panic ends the program at once with a report (crash-<time>.txt in the data folder), and
//     systemd starts it again. The owner is told after the restart. That covers
//     background work (Go ends the program by itself; debug.SetCrashOutput keeps what it prints)
//     and requests (crashGuard, instead of net/http's quiet recovery).
//   - Work on one item that somebody gave Outpost ends alone instead, marked as failed: a task's
//     run, a subtask's run, and the indexing of one Artifacts file. (Not every goroutine a task
//     starts: the extra best-of copies, a redo by the planner and a task's model loads still end
//     the program.) A task could start again after
//     the restart and fail again, and a file that Outpost cannot read must not end the controller.
//     They call crashSurvived, which still ends the program if a lock was left held.
//   - Reading a document somebody uploaded keeps its own recover (docextract*.go): those libraries
//     report a damaged file by panicking, and no lock is held there.
//   - A request that fails ends alone too (crashCareful) where ending the program would do more
//     harm than good: when nothing would start the controller again (it does not run as the
//     systemd service: started by hand, or on Windows or macOS), and after crashBrakeAfter crashes within crashBrakeWindow, so that one
//     page that fails every time it is asked for cannot keep the whole cluster restarting. The
//     freeze watchdog still ends a controller whose lock stays held.
//   - After a second crash within crashRepeatWindow, interrupted tasks wait for Resume instead of
//     resuming by themselves (crashRepeat), in case one of them is the cause.
//
// A clean-up step that takes a lock must not wait for ever after a panic: the lock may be the one
// the failed code still holds, and then the program neither goes on nor ends. Such a step starts
// with the lines
//
//	if p := recover(); p != nil { // running after a fault (crash.go)
//		defer crashAfterCleanup("what", p)()
//	}
//
// (only the deferred function itself can ask; a helper cannot). The clean-up then runs as before
// and the panic goes on up to whoever deals with it, but if the clean-up has not finished within
// crashProbe the program ends. TestCleanupThatLocksChecksForACrash holds that.

const (
	crashExitCode     = 2 // what Go itself ends with after a panic; anything but exitQuit is started again
	crashKeep         = 3 // reports kept
	crashBrakeAfter   = 3
	crashBrakeWindow  = 10 * time.Minute
	crashRepeatWindow = time.Hour
	crashOpenName     = "crash-now.txt" // what this run writes to; named for its time at the next start
)

var (
	crashProbe   = time.Minute             // how long a clean-up or a lock may take after a fault before it counts as stuck
	crashExit    atomic.Pointer[func(int)] // tests put their own; nil is os.Exit
	crashMu      sync.Mutex
	crashFile    *os.File    // the open report, nil before startCrashReports and in tests
	crashCareful atomic.Bool // a request that fails ends alone for this run
	crashRepeat  atomic.Bool // the run before this one crashed, and so did one shortly before it
)

// crashFault is a panic that a clean-up step caught and passed on: what was thrown, and where the
// code was when it was thrown (the stack is gone once the panic is thrown again). As an error, so
// that Go prints both if nobody else catches it.
type crashFault struct {
	p     any
	stack []byte
}

func (f *crashFault) Error() string {
	return fmt.Sprintf("%v\n\nwhere it failed, before the clean-up steps ran:\n%s", f.p, f.stack)
}

// crashMsg is what was thrown, without the stack: for a line a person reads.
func crashMsg(p any) string {
	if f, ok := p.(*crashFault); ok {
		return fmt.Sprint(f.p)
	}
	return fmt.Sprint(p)
}

// crashStack is where the code failed: the first stack taken, or the current one.
func crashStack(p any) []byte {
	if f, ok := p.(*crashFault); ok {
		return f.stack
	}
	return debug.Stack()
}

// errInternal is what a clean-up step that reads its function's error sees after a panic.
var errInternal = errors.New("internal error in Outpost; the controller log has the details")

// supervised reports whether something starts the controller again when it ends: it runs as the
// outpost-controller systemd service (install.go: Restart=always). Outpost installs no service for
// a controller on macOS or Windows, and one started by hand is not started again anywhere.
func supervised() bool { return runsAsControllerService() }

// startCrashReports runs once at start-up, before any other goroutine. It names the report of the
// run before this one (if that run crashed), keeps the newest few, opens this run's report and has
// Go write there whatever ends the program: a panic no one recovered, or a fault of the runtime
// itself (two goroutines writing one map), which no recover can catch.
func startCrashReports(dir string, now time.Time, restarts bool) {
	crashMu.Lock()
	defer crashMu.Unlock()
	if crashFile != nil { // tests start more than once
		_ = debug.SetCrashOutput(nil, debug.CrashOptions{})
		crashFile.Close()
		crashFile = nil
	}
	open := filepath.Join(dir, crashOpenName)
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	crashed := false // the run before this one
	if st, err := os.Stat(open); err == nil && st.Size() > 0 {
		crashed = true
		if err := os.Rename(open, filepath.Join(dir, "crash-"+st.ModTime().Format("20060102-150405")+".txt")); err != nil {
			log.Printf("crash: the last run's report could not be named, so this run adds to it: %v", err)
			flag = os.O_WRONLY | os.O_APPEND // never empty a report nobody has seen
		}
	}
	old := crashReports(dir)
	for len(old) > crashKeep {
		os.Remove(old[0])
		old = old[1:]
	}
	within := func(d time.Duration) (n int) {
		for _, f := range old {
			if st, err := os.Stat(f); err == nil && now.Sub(st.ModTime()) < d && !st.ModTime().After(now) {
				n++
			}
		}
		return n
	}
	brake := within(crashBrakeWindow) >= crashBrakeAfter
	crashCareful.Store(brake || !restarts)
	crashRepeat.Store(crashed && within(crashRepeatWindow) >= 2) // a restart or an update after it is no crash
	if brake {
		log.Printf("crash: the controller ended %d times in the last %s after an internal error. For this run a request that fails ends alone instead of restarting the controller.", within(crashBrakeWindow), crashBrakeWindow)
	}
	if crashRepeat.Load() {
		log.Printf("crash: the controller ended twice within %s after an internal error. Interrupted tasks wait for Resume instead of resuming by themselves.", crashRepeatWindow)
	}
	f, err := os.OpenFile(open, flag, 0o600)
	if err != nil {
		log.Printf("crash: no report can be kept in %s: %v", dir, err)
		return
	}
	crashFile = f
	debug.SetTraceback("all") // every goroutine, not only the one that failed: the lock it waited for has an owner
	if err := debug.SetCrashOutput(f, debug.CrashOptions{}); err != nil {
		log.Printf("crash: %v", err)
	}
}

// crashReports lists the named reports, oldest first.
func crashReports(dir string) []string {
	files, _ := filepath.Glob(filepath.Join(dir, "crash-2*.txt"))
	sort.Strings(files)
	return files
}

// crashNow ends the program after a panic that was caught, with a report. It does not return
// (in tests crashExit may, and then the panic goes on up).
func crashNow(where string, p any) {
	crashEnd(where, p, crashStack(p))
	panic(p)
}

// crashEnd writes the report and ends the program. Neither a disk nor a log that takes nothing
// may stand between a fault and the restart, so both get a few seconds and no more.
func crashEnd(where string, p any, stack []byte) {
	text := fmt.Sprintf("Outpost %s controller, %s: internal error in %s: %s\nPlease attach this file to a bug report.\n\n%s\n",
		Version, time.Now().Format(time.RFC3339), where, crashMsg(p), stack)
	told := make(chan struct{})
	go func() {
		defer close(told)
		crashMu.Lock()
		if crashFile != nil {
			_, _ = crashFile.WriteString(text + "\nAll goroutines:\n\n")
			_ = pprof.Lookup("goroutine").WriteTo(crashFile, 2)
			_ = crashFile.Sync()
		}
		crashMu.Unlock()
		log.Printf("crash: internal error in %s: %s. The controller ends now; the report is in the data folder.\n%s", where, crashMsg(p), text)
	}()
	select {
	case <-told:
	case <-time.After(10 * time.Second):
	}
	if exit := crashExit.Load(); exit != nil {
		(*exit)(crashExitCode)
		return
	}
	os.Exit(crashExitCode)
}

// crashAfterCleanup is for a clean-up step that runs because of a panic (see the lines above). It
// returns what the step must defer: a function that throws the panic again once the step is done,
// so that it reaches whoever deals with it. If the step is not done within crashProbe, it is
// waiting for something the failed code still holds, and the program ends with a report.
func crashAfterCleanup(where string, p any) func() {
	again := p
	if _, ok := p.(*crashFault); !ok && p != http.ErrAbortHandler { // that one is a handler's way to drop its connection
		again = &crashFault{p: p, stack: debug.Stack()}
	}
	stuck := time.AfterFunc(crashProbe, func() {
		crashEnd("the clean-up step "+where+", which then waited for something the failed code still holds", again, crashStack(again))
	})
	return func() {
		stuck.Stop()
		panic(again)
	}
}

// crashSurvived is for work that ends alone after a panic (see the rule above). It keeps the report
// in the log and makes sure the fault left no lock held: the controller's two big locks and the
// ones given, which are the locks of the item that failed. If one does not answer, the program ends
// as in crashNow. Otherwise it returns and the caller marks its item as failed.
//
// The caller must hold none of these locks, and must call it from the deferred function that
// recovered. Other locks (a project's, a chat's) are not asked.
func (c *Controller) crashSurvived(where string, p any, locks ...sync.Locker) {
	if p == http.ErrAbortHandler {
		panic(p)
	}
	log.Printf("crash: internal error in %s: %s. Only that work ends.\n%s", where, crashMsg(p), crashStack(p))
	if left := firstLockLeftHeld(crashProbe, append([]sync.Locker{&c.mu, &c.chatMu}, locks...)); left >= 0 {
		crashNow(where+" (it left a lock held)", p)
	}
}

// firstLockLeftHeld asks every lock at once and returns the index of one that did not answer
// within limit, or -1.
func firstLockLeftHeld(limit time.Duration, locks []sync.Locker) int {
	res := make(chan int, len(locks))
	for i, mu := range locks {
		go func() {
			if lockAnswers(mu, limit) {
				res <- -1
			} else {
				res <- i
			}
		}()
	}
	for range locks {
		if i := <-res; i >= 0 {
			return i
		}
	}
	return -1
}

// crashGuard is the outermost handler that can fail: a panic in a request ends the program with a
// report, where net/http would log it and go on with whatever the request left behind.
func (c *Controller) crashGuard(h http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			p := recover()
			if p == nil {
				return
			}
			if p == http.ErrAbortHandler { // a handler's way to drop its connection, not a fault
				panic(p)
			}
			where := "the request " + r.Method + " " + loggedPath(r.URL.Path)
			if !crashCareful.Load() {
				crashNow(where, p)
				return // tests only
			}
			// This request ends alone (see crashCareful). Nothing is asked of the locks here, because a
			// request that fails every time would then end the controller every time; the freeze
			// watchdog ends a controller whose lock stays held.
			log.Printf("crash: internal error in %s: %s. Only this request ends.\n%s", where, crashMsg(p), crashStack(p))
			panic(http.ErrAbortHandler) // drop the connection: half an answer must not look whole
		}()
		h.ServeHTTP(w, r)
	})
}

// crashToTell is the newest crash report the owner was not told about yet, or "". It counts as
// told from then on.
func (c *Controller) crashToTell() string {
	files := crashReports(c.dataDir)
	if len(files) == 0 {
		return ""
	}
	newest := files[len(files)-1]
	st, err := os.Stat(newest)
	if err != nil || time.Since(st.ModTime()) > 24*time.Hour {
		return ""
	}
	name, told := filepath.Base(newest), filepath.Join(c.dataDir, "last-crash-told")
	if b, _ := os.ReadFile(told); string(b) == name {
		return ""
	}
	_ = os.WriteFile(told, []byte(name), 0o600)
	return name
}

// noteCrashReports says in the log, and as a notification, that the run before this one ended
// with an internal error, so a crash that the service manager papered over does not pass unnoticed.
func (c *Controller) noteCrashReports() {
	name := c.crashToTell()
	if name == "" {
		return
	}
	msg := "The controller ended after an internal error and started again. A report was saved as " + name +
		" in the data folder; Settings, Download diagnostics includes it."
	if crashRepeat.Load() {
		msg += " It was the second time within an hour, so interrupted tasks wait for Resume instead of resuming by themselves."
	}
	log.Printf("crash: %s", msg)
	time.Sleep(5 * time.Second) // let settings load and the listener start
	c.deliverNotification("update_failed", "Controller restarted after an internal error", msg, "")
}
