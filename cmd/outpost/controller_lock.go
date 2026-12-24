package main

// One controller per data folder.
//
// A second controller started by mistake on a folder that is in use (another port, a second terminal, a service next
// to a hand-started copy) used to run beside the first: its clean-ups at the start (leftover temporary files, old job
// packs, half finished swaps) removed files the first one was using, and both then saved their own state over the
// other's. Now the controller holds a lock on controller.lock in its data folder, as a node holds node.lock, and a
// second one ends before it reads, writes or removes anything else.
//
// It is a lock of the operating system on the open file (internal/platform, LockFile), so a crash, a kill or a
// power cut leaves nothing behind that blocks the next start; the file itself stays and means nothing. Other
// commands that open the folder (reset-password, install controller --restore, doctor) do not take it: they work
// beside a running controller as before, or stop the service themselves.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"runtime"
	"time"
)

// controllerLockWait is how long a start waits for another controller to let go of the data folder. A restart or
// an update can start the new program a moment before the old one has ended.
var controllerLockWait = 20 * time.Second

// lockControllerData takes the data folder's lock and returns the function that lets go of it. It refuses when
// another controller keeps the lock. Where the lock cannot be tried at all (some network folders have no file
// locks) it says so in the log and goes on: no protection is better than a controller that does not start.
func lockControllerData(dir string) (func(), error) {
	path := filepath.Join(dir, "controller.lock")
	unlock, err := lockFile(path, 0)
	if errors.Is(err, errFileLocked) {
		log.Printf("another Outpost controller is using the data folder %s: waiting up to %s for it to end", dir, controllerLockWait)
		unlock, err = lockFile(path, controllerLockWait)
	}
	if errors.Is(err, errFileLocked) {
		return nil, fmt.Errorf("another Outpost controller is already running with the data folder %s: stop it first, or give this one its own folder with --data", dir)
	}
	if err != nil {
		log.Printf("warning: the data folder %s could not be locked (%v), so nothing keeps a second controller from using it at the same time: make sure only one does", dir, explainErr(err))
		return func() {}, nil
	}
	return unlock, nil
}

// controllerLock is the lock of one start. It is taken in two places, and only the first that applies does anything.
//
// On Windows the first process may only be the launcher that runs the newest installed copy as its child
// (relaunch_windows.go), and the lock is the child's: so there a process takes it at once when it is the child, and
// otherwise only after launchNewest came back, which means that it is the controller itself. Everywhere else it is
// taken at once: a switch to another copy replaces the process (exec), which drops the lock, and the new program
// takes it again.
type controllerLock struct {
	dir  string
	drop func()
}

// take takes the lock unless this start has it already. launched says that launchNewest has come back.
func (l *controllerLock) take(launched bool) error {
	if l.drop != nil || !launched && runtime.GOOS == "windows" && os.Getenv("OUTPOST_CHILD") != "1" {
		return nil
	}
	drop, err := lockControllerData(l.dir)
	l.drop = drop
	return err
}

// release lets go of the lock when the controller stops in the ordinary way. A process that ends any other way
// needs nothing: the lock goes with it.
func (l *controllerLock) release() {
	if l.drop != nil {
		l.drop()
		l.drop = nil
	}
}
