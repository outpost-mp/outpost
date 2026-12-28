package main

// What the controller does when its disk takes no more: it goes on with what it has in memory, saves that as soon as
// there is room (internal/store/unsaved.go), says so at the top of the web UI and in a notification, and refuses new
// things that would be worth nothing if they were lost, such as an account or a task.

import (
	"errors"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"strings"
	"time"

	"outpost/internal/store"
)

// unsavedRetryEvery is how often files that could not be saved are tried again.
const unsavedRetryEvery = 5 * time.Second

// How keepFile writes a file.
var (
	keepPlain    = store.Kept{}
	keepBackup   = store.Kept{Backup: true}
	keepNoOld    = store.Kept{Backup: true, Twice: true}
	keepInFolder = store.Kept{Backup: true, Folder: true} // one thing that has a folder or file of its own: a chat, a model
)

// keepFile saves state that stays in effect whether or not the save works: contents the disk does not take are kept
// and saved later. It logs the first failure of a file, not each one: a running task saves several times a second.
func keepFile(what, path string, b []byte, mode os.FileMode, how store.Kept) error {
	again, err := store.WriteFileKept(path, b, mode, how)
	if err != nil {
		noteUnsaved(what, err, again)
	}
	return err
}

func noteUnsaved(what string, err error, again bool) {
	if !again {
		log.Printf("not saved yet, kept in memory until the disk takes it: %s: %v", what, explainErr(err))
	}
}

// retryUnsaved saves what is waiting. It returns the names of the files that still are.
func (c *Controller) retryUnsaved() []string {
	c.flushAudit()
	saved, left := store.RetryUnsaved()
	if saved > 0 {
		log.Printf("disk: %s saved now that there is room again", countOf(saved, "waiting file"))
	}
	for i, p := range left {
		if r, err := filepath.Rel(c.dataDir, p); err == nil {
			left[i] = r
		}
	}
	return left
}

func (c *Controller) unsavedLoop() {
	told := false
	for {
		time.Sleep(unsavedRetryEvery)
		c.retryUnsaved()
		why := store.SaveFailing()
		if why != "" && !told {
			go c.deliverNotification("disk_low", "Controller cannot save", c.diskWarning(), "")
		}
		if (why != "") != told {
			c.checkDisk() // the plain "disk is low" state follows at once, not up to 10 minutes later
		}
		told = why != ""
	}
}

// logUnsaved names what is lost when the controller stops now.
func (c *Controller) logUnsaved() {
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("logUnsaved", p)()
		}

		c.auditMu.Lock()
		defer c.auditMu.Unlock()
		if len(c.auditHeld) > 0 {
			log.Printf("disk: stopping with audit log entries that could not be saved, so they are lost")
		}
	}()
	if left := c.retryUnsaved(); len(left) > 0 {
		log.Printf("disk: stopping with %s that could not be saved, so the latest changes in them are lost: %s", countOf(len(left), "file"), strings.Join(left, ", "))
	}
}

// canSave says why something new would be lost at the next restart, or nil when the disk takes files.
func (c *Controller) canSave(what string) error {
	if c.dataDir == "" {
		return nil
	}
	if err := probeSave(c.dataDir); err != nil {
		return errors.New(what + " cannot be saved now: " + explainErr(err))
	}
	return nil
}

// sweepTemps removes the temporary files that a crash or a power cut left in a data folder.
func sweepTemps(dir string, skip ...string) {
	if n, size := store.SweepTemps(dir, skip...); n > 0 {
		log.Printf("removed %s that an earlier run left when it was cut off (%s)", countOf(n, "temporary file"), humanBytes(size))
	}
}

// unsavedLoop saves what a full disk kept a node from saving, such as which model to load after a restart.
func (n *Node) unsavedLoop() {
	for range time.Tick(unsavedRetryEvery) {
		if saved, _ := store.RetryUnsaved(); saved > 0 {
			log.Printf("disk: %s saved now that there is room again", countOf(saved, "waiting file"))
		}
	}
}

// failDiskFull ends a task whose files the controller cannot save, with that as the reason, and reports whether it did.
func (c *Controller) failDiskFull(t *Task) bool {
	err := c.canSave("the task's files")
	if err != nil {
		c.failTask(t, fmt.Errorf("%w Then use Resume: finished parts are kept", err))
	}
	return err != nil
}
