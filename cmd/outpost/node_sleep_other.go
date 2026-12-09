//go:build !linux

package main

import "errors"

// Sleep when idle is built for Linux nodes only so far (node_sleep_linux.go).
// Elsewhere the node says so in its Hello and never asks to sleep.

func osSleepSupport() (bool, string) {
	return false, "Sleep when idle is only available on Linux nodes so far."
}

func osSleepCheck() string { return "sleep is not available on this system" }

func osSuspend() error { return errors.New("sleep is not available on this system") }
