//go:build windows

package main

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"

	"outpost/internal/platform"
)

func isInstalledProgram() bool {
	self, err := os.Executable()
	if err != nil {
		return false
	}
	for _, d := range installedNodeDirs() {
		if strings.EqualFold(filepath.Clean(self), windowsExe(d)) {
			return true
		}
	}
	return false
}

func installedNodeDirs() []string {
	usual := defaultDataDir("node")
	if _, dir := installedNode(); dir != "" && !strings.EqualFold(dir, usual) {
		return []string{dir, usual}
	}
	return []string{usual}
}

func installedControllerDir() string { return "" } // a controller is never installed on Windows

// passOn runs a typed command with the newer copy at path and ends with its result. Windows cannot replace a running
// process, so this one waits. Also for an administrator: outpost.exe lies in the same locked folder as the copy, which
// only the service (SYSTEM) and administrators can change. The owners are checked in case the lock failed, as the tray does.
func passOn(path string, args []string) {
	me, _ := platform.CurrentUserSID()
	if !platform.OwnerTrusted(filepath.Dir(path), me) || !platform.OwnerTrusted(path, me) {
		return
	}
	cmd := exec.Command(path, args...)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	cmd.Env = append(os.Environ(), passedOnEnv+"="+typedInfo)
	signal.Ignore(os.Interrupt) // Ctrl+C reaches both; the command decides what it means
	if err := cmd.Start(); err != nil {
		signal.Reset(os.Interrupt)
		fmt.Fprintf(os.Stderr, "Could not start %s (%v); going on with Outpost %s.\n", path, explainErr(err), Version)
		return
	}
	err := cmd.Wait()
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		os.Exit(ee.ExitCode())
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", explainErr(err))
		os.Exit(1)
	}
	os.Exit(0)
}
