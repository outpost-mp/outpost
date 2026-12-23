package main

import (
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime/pprof"
	"sort"
	"sync"
	"time"
)

// The freeze watchdog. The controller's big locks are held for moments only
// (see the lock rules above TestLockOrder). If one cannot be taken for
// minutes, some request took it and will never give it back: a lock taken
// twice, two locks taken in opposite orders, or a crash recovered by the HTTP
// server while the lock was held. The process then looks alive (so the
// service manager does nothing) but answers nobody.
//
// The watchdog turns that into a restart with evidence: it writes what every
// goroutine was doing to freeze-<time>.txt in the data folder and exits, and
// systemd, launchd or the Windows service starts the controller again.
// Tasks pick up where they were (tasks_autoresume.go).

var (
	watchdogEvery = 30 * time.Second
	watchdogLimit = 3 * time.Minute // far beyond any honest hold; a slow disk is not a freeze
	watchdogKeep  = 3               // freeze reports kept
)

// lockAnswers reports whether mu can be taken within limit. It queues with a
// real Lock, so a busy but healthy lock is always reached in its turn.
func lockAnswers(mu *sync.Mutex, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		mu.Lock()
		//lint:ignore SA2001 taking the lock is the whole check
		mu.Unlock()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// writeFreezeReport saves every goroutine's stack and returns the file's path.
func writeFreezeReport(dir, which string, now time.Time) string {
	old, _ := filepath.Glob(filepath.Join(dir, "freeze-*.txt"))
	sort.Strings(old)
	for len(old) >= watchdogKeep {
		os.Remove(old[0])
		old = old[1:]
	}
	path := filepath.Join(dir, "freeze-"+now.Format("20060102-150405")+".txt")
	f, err := os.OpenFile(path, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, 0o600)
	if err != nil {
		return ""
	}
	defer f.Close()
	fmt.Fprintf(f, "Outpost %s controller froze at %s: %s could not be taken for %s.\nThe controller restarted itself. Please attach this file to a bug report.\n\n",
		Version, now.Format(time.RFC3339), which, watchdogLimit)
	_ = pprof.Lookup("goroutine").WriteTo(f, 2)
	return path
}

// freezeWatchdog runs for the life of the controller. exit is os.Exit in
// production; tests pass their own.
func (c *Controller) freezeWatchdog(exit func(int)) {
	if os.Getenv("OUTPOST_NO_WATCHDOG") == "1" {
		return
	}
	locks := []struct {
		name string
		mu   *sync.Mutex
	}{{"the controller lock (c.mu)", &c.mu}, {"the chat list lock (c.chatMu)", &c.chatMu}}
	for {
		time.Sleep(watchdogEvery)
		for _, l := range locks {
			if lockAnswers(l.mu, watchdogLimit) {
				continue
			}
			path := writeFreezeReport(c.dataDir, l.name, time.Now())
			log.Printf("watchdog: %s has been held for over %s, so no request can be answered. Report saved to %s; restarting.", l.name, watchdogLimit, path)
			exit(3)
			return
		}
	}
}

// freezeToTell is the newest freeze report the owner was not told about yet, or "". It counts as told from then on,
// so an ordinary restart soon after a freeze does not say it again.
func (c *Controller) freezeToTell() string {
	files, _ := filepath.Glob(filepath.Join(c.dataDir, "freeze-*.txt"))
	sort.Strings(files)
	if len(files) == 0 {
		return ""
	}
	newest := files[len(files)-1]
	st, err := os.Stat(newest)
	if err != nil || time.Since(st.ModTime()) > 24*time.Hour { // from before a long time off: no news any more
		return ""
	}
	name, told := filepath.Base(newest), filepath.Join(c.dataDir, "last-freeze-told")
	if b, _ := os.ReadFile(told); string(b) == name {
		return ""
	}
	_ = os.WriteFile(told, []byte(name), 0o600)
	return name
}

// noteFreezeReports says in the log, and as a notification, that the last
// restart was the watchdog's doing, so a freeze does not pass unnoticed.
func (c *Controller) noteFreezeReports() {
	name := c.freezeToTell()
	if name == "" {
		return
	}
	msg := "The controller stopped answering and restarted itself. A report was saved as " + name +
		" in the data folder; Settings, Download diagnostics includes it."
	log.Printf("watchdog: %s", msg)
	time.Sleep(5 * time.Second) // let settings load and the listener start
	c.deliverNotification("update_failed", "Controller restarted after a freeze", msg, "")
}
