package store

import (
	"os"

	"golang.org/x/sys/unix"
)

// SyncTree returns once everything written below dir is on disk. For a folder of many files (an unpacked archive) that
// is one call for the whole file system instead of one per file.
func SyncTree(dir string) error {
	f, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer f.Close()
	return unix.Syncfs(int(f.Fd()))
}
