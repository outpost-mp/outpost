//go:build !windows

package main

import "syscall"

// testPidAlive reports whether a process with this pid exists (tests only).
func testPidAlive(pid int) bool { return syscall.Kill(pid, 0) == nil }
