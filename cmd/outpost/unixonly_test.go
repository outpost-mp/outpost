package main

import (
	"runtime"
	"testing"
)

// unixOnly skips a test of code that only runs on Linux or macOS (systemd units, fstab, launchd,
// Unix paths and file modes). go test runs on Windows too (the Lab (Windows) Gitea workflow).
func unixOnly(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Linux and macOS only: this code does not run on Windows")
	}
}

// unixModes reports whether file permission bits mean anything here. On Windows Go reports 0666 or 0444
// for every file; the node and controller folders are locked with ACLs instead (datalock_windows.go).
func unixModes() bool { return runtime.GOOS != "windows" }
