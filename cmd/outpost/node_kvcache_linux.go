package main

import (
	"fmt"
	"os"
	"syscall"
)

const tmpfsMagic = 0x01021994

// kvRAMDirOverride lets tests use a folder of their own.
var kvRAMDirOverride string

// kvRAMBase is the folder in RAM where llama-server may write a plain chat
// cache for the moment it takes the node to seal it. It must be a real tmpfs
// this process can write to, so a plain cache never lands on a disk, and it
// must be out of reach of the commands this node runs for tasks and chats:
// the exec sandbox lets every command read and write /dev/shm
// (internal/sandbox/policy.go), so /dev/shm is never used. /run is (a node
// installed as a service runs as root), or the account's own runtime folder.
// Neither is on the sandbox's lists. (A tmpfs page can still be moved to swap
// under memory pressure; docs/known-limits.md says so.)
func kvRAMBase() (string, bool) {
	if kvRAMDirOverride != "" {
		return kvRAMDirOverride, true
	}
	for _, dir := range []string{"/run", fmt.Sprintf("/run/user/%d", os.Getuid())} {
		var fs syscall.Statfs_t
		if syscall.Statfs(dir, &fs) != nil || int64(fs.Type) != tmpfsMagic {
			continue
		}
		if st, err := os.Stat(dir); err != nil || !st.IsDir() || syscall.Access(dir, 0x2|0x1) != nil {
			continue
		}
		return dir, true
	}
	return "", false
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
