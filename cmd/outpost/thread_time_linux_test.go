package main

import (
	"runtime"
	"syscall"
	"testing"
	"time"
)

// workTime runs f and says how much processor time it took on the caller's thread. Unlike the clock it does not count
// the waiting for a processor, so a busy machine does not make quick code look slow. What f hands to other goroutines
// is not counted.
func workTime(t *testing.T, f func()) time.Duration {
	t.Helper()
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	used := func() time.Duration {
		var u syscall.Rusage
		if err := syscall.Getrusage(1 /* RUSAGE_THREAD */, &u); err != nil {
			t.Fatal(err)
		}
		return time.Duration(u.Utime.Nano() + u.Stime.Nano())
	}
	before := used()
	f()
	return used() - before
}
