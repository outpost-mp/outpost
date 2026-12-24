//go:build !windows

package main

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// git push and git clone talk to the server through a helper program that also holds git's output. At the time limit
// only git was ended; the wait for its output went on for as long as a silent server kept the helper, and the task
// that had just finished kept its project's place, so every later task there stayed "queued".
func TestGitThatOutlivesItsLimitIsLetGo(t *testing.T) {
	bin := t.TempDir()
	pidFile := filepath.Join(bin, "helper.pid")
	// The helper ignores the polite signal, as a helper stuck in a system call does.
	script := "#!/bin/sh\n(trap '' TERM; echo $$ > " + pidFile + "; exec sleep 300) &\nsleep 300\n"
	if err := os.WriteFile(filepath.Join(bin, "git"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	old := gitWaitDelay
	gitWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { gitWaitDelay = old })

	c := testController(t)
	p := &Project{ID: "p", dir: t.TempDir()}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := c.git(ctx, p, p.dir, "push")
		done <- err
	}()
	waitUntil(t, "the helper to start", func() bool { _, err := os.Stat(pidFile); return err == nil })
	var pid int
	waitUntil(t, "the helper's number", func() bool {
		b, _ := os.ReadFile(pidFile)
		pid, _ = strconv.Atoi(strings.TrimSpace(string(b)))
		return pid > 0
	})
	cancel() // the time limit
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "timed out") {
			t.Errorf("git ended with %v, want \"timed out\"", err)
		}
	case <-time.After(20 * time.Second):
		syscall.Kill(pid, syscall.SIGKILL)
		t.Fatal("git was ended at its limit, but the wait for its output goes on while its helper lives")
	}
	waitUntil(t, "the helper to be ended", func() bool { return syscall.Kill(pid, 0) != nil })
}
