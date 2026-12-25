//go:build !windows

package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// testChild starts a real program under the child type.
func testChild(t *testing.T, n *Node, how childStop, script string) *child {
	t.Helper()
	cmd := exec.Command("sh", "-c", script)
	if how.group {
		setProcGroup(cmd)
		cmd.Cancel = nil
	}
	c, err := n.startChild(cmd, how)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.kill() })
	return c
}

func TestChildStop(t *testing.T) {
	n := &Node{}
	took := func(c *child) time.Duration {
		from := time.Now()
		if !c.stop() || !c.ended() {
			t.Error("stop returned before the program ended")
		}
		return time.Since(from)
	}
	if d := took(testChild(t, n, childStop{ask: 20 * time.Second}, "exec sleep 60")); d > 10*time.Second {
		t.Errorf("a program that ends when asked took %s", d)
	}
	// One that does not listen is killed after its time.
	ready := filepath.Join(t.TempDir(), "ready")
	c := testChild(t, n, childStop{ask: 300 * time.Millisecond}, "trap '' TERM; : > '"+ready+"'; while :; do sleep 0.05; done")
	waitFor(t, func() bool { return fileExists(ready) }) // the trap is set
	if d := took(c); d < 300*time.Millisecond {
		t.Errorf("killed after %s, before its time was up", d)
	}
	if c.err == nil {
		t.Error("a killed program has no error")
	}
	// Stopping it again, or none at all, returns at once.
	if d := took(c); d > 5*time.Second {
		t.Errorf("a second stop took %s", d)
	}
	if !(*child)(nil).stop() || !fakeChild().stop() {
		t.Error("no program counts as one that did not end")
	}
}

// What a program with a group of its own left behind is ended with it, also when it ended first by itself.
func TestChildStopEndsTheGroup(t *testing.T) {
	n := &Node{}
	pidFile := filepath.Join(t.TempDir(), "pid")
	c := testChild(t, n, childStop{ask: 5 * time.Second, group: true, giveUp: 5 * time.Second},
		"sh -c 'trap \"\" TERM; echo $$ > \"$1\"; mv \"$1\" \"$1.ok\"; while :; do sleep 0.05; done' sh '"+pidFile+"' >/dev/null 2>&1 & exit 0")
	<-c.exited
	waitFor(t, func() bool { return fileExists(pidFile + ".ok") })
	b, _ := os.ReadFile(pidFile + ".ok")
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	left := func() bool { // a zombie that nobody reaps (a container's first process may not) has ended
		out, _ := exec.Command("ps", "-o", "stat=", "-p", strconv.Itoa(pid)).Output()
		st := strings.TrimSpace(string(out))
		return st != "" && st[0] != 'Z'
	}
	if pid <= 0 || !left() {
		t.Fatalf("the program's helper (pid %d) is not running", pid)
	}
	if !c.stop() {
		t.Fatal("not ended")
	}
	waitFor(t, func() bool { return !left() })
}

func TestChildWhileTheNodeLeaves(t *testing.T) {
	n := &Node{}
	c := testChild(t, n, childStop{}, "exec sleep 60")
	if err := c.keep(); err != nil {
		t.Errorf("not kept: %v", err)
	}
	n.leaving.Store(true)
	if err := c.keep(); !errors.Is(err, errLeaving) {
		t.Errorf("kept while the node leaves: %v", err)
	}
	if c, err := n.startChild(exec.Command("sleep", "60"), childStop{}); !errors.Is(err, errLeaving) || c != nil {
		t.Errorf("started while the node leaves: %v %v", c, err)
	}
	if !c.kill() || !c.ended() {
		t.Error("kill returned before the end")
	}
}
