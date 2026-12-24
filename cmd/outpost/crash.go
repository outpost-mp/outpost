package main

import (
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
//   - A panic anywhere ends the program at once with a report (crash-<time>.txt in the data folder),
//     and systemd, launchd or the Windows service starts it again. The owner is told after the
//     restart. That covers background work (Go ends the program by itself; debug.SetCrashOutput
//     keeps what it prints) and requests (crashGuard, instead of net/http's quiet recovery).
//   - Work that would start again by itself after a restart ends alone instead, so a fault in one
//     item cannot restart the controller for ever: a task's run and the indexing of one Artifacts
//     file. They call crashSurvived, which still saves the report and still ends the program if a
//     lock was left held.
//   - Reading a document somebody uploaded keeps its own recover (docextract*.go): those libraries
//     report a damaged file by panicking, and no lock is held there.
//   - The brake: after crashBrakeAfter crashes within crashBrakeWindow, a request that fails ends
//     alone too (the freeze watchdog still restarts a controller whose lock stays held), so one
//     page that fails every time it is asked for cannot keep the whole cluster restarting.
//
// A clean-up step that takes a lock must not run after a panic: the lock may be the one the failed
// code still holds, and then the clean-up waits for ever and the program neither goes on nor ends.
// Such a step starts with the line
//
//	if p := recover(); p != nil { crashNow("what", p) }
//
// (only the deferred function itself can ask; a helper cannot). TestCleanupThatLocksChecksForACrash
// holds that.

const (
	crashExitCode    = 2 // what Go itself ends with after a panic; anything but exitQuit is started again
	crashKeep        = 3 // reports kept
	crashBrakeAfter  = 3
	crashBrakeWindow = 10 * time.Minute
	crashOpenName    = "crash-now.txt" // what this run writes to; named for its time at the next start
)

var (
	crashProbe   = 30 * time.Second // how long a lock may take to answer after a fault before it counts as left held
	crashExit    = os.Exit          // tests put their own
	crashMu      sync.Mutex
	crashFile    *os.File    // the open report, nil before startCrashReports and in tests
	crashCareful atomic.Bool // the brake is on for this run
)

// startCrashReports runs once at start-up, before any other goroutine. It names the report of the
// run before this one (if that run crashed), keeps the newest few, opens this run's report and has
// Go write there whatever ends the program: a panic no one recovered, or a fault of the runtime
// itself (two goroutines writing one map), which no recover can catch.
func startCrashReports(dir string, now time.Time) {
	open := filepath.Join(dir, crashOpenName)
	if st, err := os.Stat(open); err == nil && st.Size() > 0 {
		_ = os.Rename(open, filepath.Join(dir, "crash-"+st.ModTime().Format("20060102-150405")+".txt"))
	}
	old := crashReports(dir)
	for len(old) > crashKeep {
		os.Remove(old[0])
		old = old[1:]
	}
	recent := 0
	for _, f := range old {
		if st, err := os.Stat(f); err == nil && now.Sub(st.ModTime()) < crashBrakeWindow && !st.ModTime().After(now) {
			recent++
		}
	}
	crashCareful.Store(recent >= crashBrakeAfter)
	if crashCareful.Load() {
		log.Printf("crash: the controller ended %d times in the last %s after an internal error. For this run a request that fails ends alone instead of restarting the controller.", recent, crashBrakeWindow)
	}
	f, err := os.OpenFile(open, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		log.Printf("crash: no report can be kept in %s: %v", dir, err)
		return
	}
	crashMu.Lock()
	crashFile = f
	crashMu.Unlock()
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

// crashText is the report of a panic that was caught: what failed, where, and every goroutine.
func crashText(where string, p any, stack []byte) string {
	return fmt.Sprintf("Outpost %s controller, %s: internal error in %s: %v\nPlease attach this file to a bug report.\n\n%s\n",
		Version, time.Now().Format(time.RFC3339), where, p, stack)
}

// crashNow ends the program after a panic that was caught, with a report. It does not return
// (in tests crashExit may, and then the panic goes on up).
func crashNow(where string, p any) {
	if p == http.ErrAbortHandler { // a handler's way to drop its connection, not a fault
		panic(p)
	}
	text := crashText(where, p, debug.Stack())
	log.Printf("crash: internal error in %s: %v. The controller ends now and its service starts it again; the report is in the data folder.\n%s", where, p, text)
	crashMu.Lock()
	if crashFile != nil {
		_, _ = crashFile.WriteString(text + "\nAll goroutines:\n\n")
		_ = pprof.Lookup("goroutine").WriteTo(crashFile, 2)
		_ = crashFile.Sync()
	}
	crashMu.Unlock()
	crashExit(crashExitCode)
	panic(p)
}

// crashSurvived is for work that ends alone after a panic (see the rule above). It keeps the report
// in the log and makes sure the fault left no lock held: the controller's two big locks and the
// ones given, which are the locks of the item that failed. If one does not answer, the program ends
// as in crashNow. Otherwise it returns and the caller marks its item as failed.
//
// The caller must hold none of these locks, and must call it from the deferred function that
// recovered.
func (c *Controller) crashSurvived(where string, p any, locks ...sync.Locker) {
	if p == http.ErrAbortHandler {
		panic(p)
	}
	log.Printf("crash: internal error in %s: %v. Only that work ends.\n%s", where, p, debug.Stack())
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
			where := "the request " + r.Method + " " + loggedPath(r.URL.Path)
			if !crashCareful.Load() {
				crashNow(where, p)
				return // tests only
			}
			if p == http.ErrAbortHandler {
				panic(p)
			}
			// The brake is on: this request ends alone. Nothing is asked of the locks here, because a
			// request that fails every time would then restart the controller every time; the freeze
			// watchdog ends a controller whose lock stays held.
			log.Printf("crash: internal error in %s: %v. Only this request ends (the controller restarted too often lately).\n%s", where, p, debug.Stack())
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
	if crashCareful.Load() {
		msg += " This happened several times within a few minutes."
	}
	log.Printf("crash: %s", msg)
	time.Sleep(5 * time.Second) // let settings load and the listener start
	c.deliverNotification("update_failed", "Controller restarted after an internal error", msg, "")
}
