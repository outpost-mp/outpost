package main

import (
	"os"
	"syscall"
)

const tmpfsMagic = 0x01021994

// kvRAMDirOverride lets tests use a folder of their own.
var kvRAMDirOverride string

// kvRAMBase is the folder in RAM where llama-server may write a plain chat
// cache for the moment it takes the node to seal it: /dev/shm, when it is a
// real tmpfs this process can write to. Nothing else is accepted, so a plain
// cache never lands on a disk. (A tmpfs page can still be moved to swap by the
// kernel under memory pressure; docs/known-limits.md says so.)
func kvRAMBase() (string, bool) {
	if kvRAMDirOverride != "" {
		return kvRAMDirOverride, true
	}
	const dir = "/dev/shm"
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) != nil || int64(fs.Type) != tmpfsMagic {
		return "", false
	}
	if st, err := os.Stat(dir); err != nil || !st.IsDir() || syscall.Access(dir, 0x2|0x1) != nil {
		return "", false
	}
	return dir, true
}

// kvFSFree is the free space of the file system dir is on (0: unknown).
func kvFSFree(dir string) int64 {
	var fs syscall.Statfs_t
	if syscall.Statfs(dir, &fs) != nil {
		return 0
	}
	return int64(fs.Bavail) * int64(fs.Bsize)
}

// kvMemAvailable is the RAM the kernel says programs can still take (0: unknown).
func kvMemAvailable() int64 {
	return int64(readMeminfo()["MemAvailable"])
}
