//go:build !windows

package main

import (
	"errors"
	"log"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"outpost/internal/platform"
)

// What a node that crashed or was killed outright leaves behind. Its server programs run on, with their memory and the
// graphics card's, and nobody knows their ports and keys any more. So the node keeps a note of each one while it runs, and
// the next node with this data folder ends what is still there. (Windows does it by itself: node_leftovers_windows.go.)
//
// A note is an empty file in <data>/servers. Its name is all it says: the program's number, with a "g" in front when it
// has a process group of its own, and its birth (platform.ProcessBirth). A program is ended only when number and birth
// are both those of the note. That is the very program this folder's node started, never a llama-server somebody
// started by hand, another node's, or a program that was given the number later. A note needs no room on a full disk
// and cannot be half written.

func serverNotesDir(dataDir string) string { return filepath.Join(dataDir, "servers") }

// tieServer writes the note of a program that was just started and returns what removes it once the program has ended.
func tieServer(dir string, pid int, group bool) (untie func()) {
	birth := platform.ProcessBirth(pid)
	if dir == "" || birth == "" { // no folder: tests. No birth: it has ended already
		return func() {}
	}
	name := strconv.Itoa(pid) + "-" + birth
	if group {
		name = "g" + name
	}
	note := filepath.Join(dir, name)
	err := os.MkdirAll(dir, 0o700)
	if err == nil {
		err = os.WriteFile(note, nil, 0o600)
	}
	if err != nil {
		log.Printf("no note of the model server with pid %d: %v. Should this node crash, that server stays", pid, explainErr(err))
		return func() {}
	}
	return func() { _ = os.Remove(note) }
}

// leftoverWait is how long a killed leftover may take to be gone. The next model is loaded into the memory it frees.
const leftoverWait = 10 * time.Second

// endLeftServers ends the server programs that an earlier node with this data folder left running. Call it with the
// node's lock held (that node is gone then) and before anything is started.
func endLeftServers(dir string) {
	notes, err := os.ReadDir(dir)
	if err != nil {
		if !errors.Is(err, os.ErrNotExist) {
			log.Printf("looking for model servers an earlier run left: %v", explainErr(err))
		}
		return
	}
	type left struct {
		pid   int
		birth string
		group bool
		note  string
	}
	var killed []left
	for _, e := range notes {
		l := left{note: filepath.Join(dir, e.Name())}
		if l.pid, l.birth, l.group = parseServerNote(e.Name()); l.pid == 0 {
			continue
		}
		if !killBorn(l.pid, l.birth, l.group) {
			_ = os.Remove(l.note)
			continue
		}
		log.Printf("ending a model server (pid %d) that this node left running when it crashed or was killed", l.pid)
		killed = append(killed, l)
	}
	end := time.Now().Add(leftoverWait)
	for _, l := range killed {
		for platform.ProcessBirth(l.pid) == l.birth && time.Now().Before(end) {
			time.Sleep(20 * time.Millisecond)
		}
		if platform.ProcessBirth(l.pid) == l.birth { // its note stays, for the next start
			log.Printf("the model server with pid %d could not be ended; it still uses memory. End it by hand, or restart this machine", l.pid)
			continue
		}
		for l.group && time.Now().Before(end) { // its workers hold memory too
			// After an update in place it is this process's own child. Uncollected, it would count as a member for good.
			_, _ = syscall.Wait4(l.pid, nil, syscall.WNOHANG, nil)
			if syscall.Kill(-l.pid, 0) != nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		_ = os.Remove(l.note)
	}
}

// parseServerNote reads the name of a note. pid is 0 when it is not one: to kill, 0 and -1 would mean this node's own
// group and everything there is, and 1 is the system.
func parseServerNote(name string) (pid int, birth string, group bool) {
	num, birth, _ := strings.Cut(name, "-")
	num, group = strings.CutPrefix(num, "g")
	pid, err := strconv.Atoi(num)
	if err != nil || pid <= 1 || birth == "" {
		return 0, "", false
	}
	return pid, birth, group
}

// killBorn kills the program with this number if it is the one with this birth. False: that one no longer runs.
func killBorn(pid int, birth string, group bool) bool {
	p, err := os.FindProcess(pid) // on Linux a hold on one program: the Kill below ends the one that is looked at next, or none
	if err != nil {
		return false
	}
	defer p.Release()
	if platform.ProcessBirth(pid) != birth {
		return false
	}
	if group { // first: while the program is there, its group's number is its own
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	if err := p.Kill(); err != nil && !errors.Is(err, os.ErrProcessDone) {
		log.Printf("ending pid %d: %v", pid, err)
	}
	return true
}
