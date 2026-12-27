//go:build !windows

package main

import (
	"os"
	"os/signal"
	"runtime"
	"syscall"
	"time"
)

// endSignals ask the node to end: kill and service managers, Ctrl+C, and a terminal that was closed.
var endSignals = []os.Signal{syscall.SIGTERM, os.Interrupt, syscall.SIGHUP}

// signalEndLimit is the time to end after a signal: launchd kills a service after 20 seconds.
var signalEndLimit = func() time.Duration {
	if runtime.GOOS == "darwin" {
		return 15 * time.Second
	}
	return endLimit
}()

// endBySignal ends this process the way the signal would have without us, so that the shell, systemd (a stop, and not a
// failure) and launchd (started again after a plain kill) see what they always saw.
func endBySignal(sig os.Signal) {
	s, _ := sig.(syscall.Signal)
	signal.Reset(sig)
	_ = syscall.Kill(os.Getpid(), s)
	time.Sleep(time.Second) // process 1 of a container is not ended by its own signal
	os.Exit(128 + int(s))
}
