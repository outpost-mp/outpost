//go:build windows

package main

import (
	"log"
	"path/filepath"
	"sync"
)

// On Windows the system itself ends the server programs of a node that crashed or was ended in Task Manager: they are in
// a job object that only the node holds, and Windows ends everything in it when its holder is gone, however that went.
// So there is nothing to look for at the next start (compare node_leftovers_unix.go).

func serverNotesDir(dataDir string) string { return filepath.Join(dataDir, "servers") } // not used here

func endLeftServers(string) {}

var serverJob = sync.OnceValue(newKillOnCloseJob) // never closed by us

// tieServer puts a program that was just started into the job. Windows takes it out when it ends.
func tieServer(_ string, pid int, _ bool) (untie func()) {
	if err := serverJob().addPID(pid); err != nil {
		log.Printf("the model server with pid %d is not tied to this node: %v. Should the node crash, that server stays", pid, explainErr(err))
	}
	return func() {}
}
