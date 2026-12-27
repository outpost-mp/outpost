//go:build !windows

package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
	"testing"
	"time"

	"outpost/internal/platform"
)

func noteNames(t *testing.T, dir string) (names []string) {
	t.Helper()
	l, err := os.ReadDir(dir)
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	for _, e := range l {
		names = append(names, e.Name())
	}
	return names
}

// A node that is killed outright leaves its servers; the next one with the same folder ends them, and nothing else.
func TestNextNodeEndsWhatAKilledOneLeft(t *testing.T) {
	notes := filepath.Join(t.TempDir(), "servers")
	e := startEndingNodeIn(t, notes, "deaf", "ready", "deaf")  // five servers, one of them does not listen to TERM
	mine := testChild(t, &Node{}, llamaStop, "exec sleep 300") // a person's own, or another node's
	if err := e.cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = e.cmd.Wait()
	names := noteNames(t, notes)
	if len(names) != 5 {
		t.Fatalf("notes %v, want one for each of the five servers", names)
	}
	pids := map[int]bool{}
	for _, name := range names {
		pid, birth, _ := parseServerNote(name)
		if platform.ProcessBirth(pid) != birth {
			t.Errorf("%s does not run any more: nothing to clean up", name)
		}
		pids[pid] = true
	}
	endLeftServers(notes)
	for pid := range pids {
		if platform.ProcessBirth(pid) != "" {
			t.Errorf("pid %d still runs", pid)
		}
	}
	if left := noteNames(t, notes); len(left) != 0 {
		t.Errorf("notes left: %v", left)
	}
	if mine.ended() {
		t.Error("a program the node did not start was ended")
	}
	endLeftServers(notes) // nothing to do
}

// A worker in the group of a server goes with it.
func TestLeftServerGoesWithItsWorkers(t *testing.T) {
	notes := filepath.Join(t.TempDir(), "servers")
	e := startEndingNodeIn(t, notes, "plain", "ready") // its vLLM has a worker
	_ = e.cmd.Process.Kill()
	endLeftServers(notes)
	e.ended(t) // nobody holds the output any more, the worker neither
}

// The number of a server that is gone can belong to any other program by now. Notes that name no program end none.
func TestLeftServersSparesOthers(t *testing.T) {
	notes := t.TempDir()
	n := &Node{}
	group := testChild(t, n, childStop{group: true}, "exec sleep 300")
	single := testChild(t, n, childStop{}, "exec sleep 300")
	pid := func(c *child) string { return strconv.Itoa(c.cmd.Process.Pid) }
	birth := platform.ProcessBirth(single.cmd.Process.Pid)
	stale := []string{pid(single) + "-1" + birth, "g" + pid(group) + "-1" + birth, "g" + pid(group) + "-" + birth[1:], "999999999-" + birth}
	odd := []string{pid(single), pid(single) + "-", "-1-" + birth, "0-" + birth, "g0-" + birth, "g1-" + platform.ProcessBirth(1), "1-" + platform.ProcessBirth(1), "g-1-x", "notes.txt"}
	for _, name := range append(stale, odd...) {
		if err := os.WriteFile(filepath.Join(notes, name), nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	endLeftServers(notes)
	if group.ended() || single.ended() {
		t.Error("a program was ended that only has the number of a server that is gone")
	}
	if left := noteNames(t, notes); len(left) != len(odd) {
		t.Errorf("left %v, want only what is not a note", left)
	}
}

func TestServerNoteLivesAsLongAsTheServer(t *testing.T) {
	n := &Node{}
	n.kids.notes = filepath.Join(t.TempDir(), "servers")
	c := testChild(t, n, sdStop, "exec sleep 300")
	want := "g" + strconv.Itoa(c.cmd.Process.Pid) + "-" + platform.ProcessBirth(c.cmd.Process.Pid)
	if got := noteNames(t, n.kids.notes); len(got) != 1 || got[0] != want {
		t.Fatalf("notes %v, want %s", got, want)
	}
	c.stop()
	waitFor(t, func() bool { return len(noteNames(t, n.kids.notes)) == 0 })

	// A folder that cannot be made does not keep a server from starting.
	n.kids.notes = filepath.Join(os.Args[0], "servers")
	testChild(t, n, sdStop, "exec sleep 300")

	// killAll removes them as well: a node that ends properly leaves no note.
	n.kids.notes = filepath.Join(t.TempDir(), "servers")
	testChild(t, n, llamaStop, "exec sleep 300")
	n.kids.killAll()
	if got := noteNames(t, n.kids.notes); len(got) != 0 {
		t.Errorf("notes after the end: %v", got)
	}
}

// After an update in place (exec) the servers of the earlier program are this one's own children, and nobody waits for
// them: one that has ended stays as a zombie, which must not hold up the start.
func TestLeftServerThatNobodyCollects(t *testing.T) {
	notes := t.TempDir()
	cmd := exec.Command("sleep", "300")
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer cmd.Wait()
	tieServer(notes, cmd.Process.Pid, true)
	from := time.Now()
	endLeftServers(notes)
	if d := time.Since(from); d > leftoverWait*3/4 {
		t.Errorf("the start was held up for %s", d)
	}
	if platform.ProcessBirth(cmd.Process.Pid) != "" || len(noteNames(t, notes)) != 0 {
		t.Error("not ended, or its note is still there")
	}
}
