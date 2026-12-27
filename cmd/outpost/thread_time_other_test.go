//go:build !linux

package main

import (
	"testing"
	"time"
)

// workTime runs f and says how long it took (thread_time_linux_test.go counts processor time only).
func workTime(t *testing.T, f func()) time.Duration {
	start := time.Now()
	f()
	return time.Since(start)
}
