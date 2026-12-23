package main

import (
	"fmt"
	"path/filepath"
	"time"
)

// diskKeep is what downloads, uploads and model copies leave free on a disk, so that the accounts, chats and tasks
// (or a node's jobs) that live on the same disk can still be written: 2 % of it, at most 512 MB. Tests replace it.
var diskKeep = func(path string) uint64 { return min(diskTotal(path)/50, 512<<20) }

// diskLeft is diskFree for a check that takes 0 as "unknown": a disk that is known to be completely full has 1 byte
// left, not 0. Taking a full disk for an unknown one started copies that could not fit and skipped the clean-up.
func diskLeft(path string) uint64 {
	free := diskFree(path)
	if free == 0 && diskTotal(path) > 0 {
		return 1
	}
	return free
}

// roomFor says why need more bytes do not fit in dir, or nil when they do or the free space is unknown.
func roomFor(dir string, need int64) error { return roomLeaving(dir, need, diskKeep(dir)) }

// roomForUpdate is roomFor for Outpost's own binaries: they are small, and a machine that is low on space must still get a fix.
func roomForUpdate(dir string, need int64) error {
	return roomLeaving(dir, need, min(diskKeep(dir), 16<<20))
}

func roomLeaving(dir string, need int64, keep uint64) error {
	free := diskLeft(dir)
	if free == 0 || need <= 0 || uint64(need)+keep <= free {
		return nil
	}
	return fmt.Errorf("not enough disk space: need %s and %s to spare, have %s", humanBytes(need), humanBytes(int64(keep)), humanBytes(int64(diskFree(dir))))
}

// roomWatch stops a long write before it takes the last space on a disk. The room is checked before a download
// starts, but another one, or anything else on the machine, can use it meanwhile.
type roomWatch struct {
	dir  string
	last time.Time
}

func watchRoom(file string) *roomWatch { return &roomWatch{dir: filepath.Dir(file)} }

// check looks at the disk at most 50 times a second: often enough for a fast network. A nil watch never stops a write.
func (w *roomWatch) check() error {
	if w == nil || time.Since(w.last) < 20*time.Millisecond {
		return nil
	}
	w.last = time.Now()
	if free, keep := diskLeft(w.dir), diskKeep(w.dir); free > 0 && free < keep {
		return fmt.Errorf("stopped before the disk was full: %s is left and Outpost keeps %s free. What arrived is kept, so free some space and try again to continue", humanBytes(int64(diskFree(w.dir))), humanBytes(int64(keep)))
	}
	return nil
}
