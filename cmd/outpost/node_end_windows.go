//go:build windows

package main

import (
	"os"
	"syscall"
	"time"
)

// endSignals: Ctrl+C and Ctrl+Break, and what Go makes of a closed console window, a sign-out and a shutdown.
var endSignals = []os.Signal{os.Interrupt, syscall.SIGTERM}

// signalEndLimit: Windows ends a process 5 seconds after its console window was closed.
var signalEndLimit = 4 * time.Second

// endBySignal ends this process with the code that Go uses for a program that does not handle the signal: the launcher
// does not start the node again on it.
func endBySignal(os.Signal) { os.Exit(2) }
