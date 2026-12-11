package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// kvSlotDir is what llama-server is given as its slot file folder: its own
// open files. The node creates one anonymous file in RAM (a memfd) per slot
// and hands them to llama-server when it starts (as files 3, 4, ...), so
// "save slot 0 to file 3" writes into memory the two processes share, and
// nothing ever has a name on any file system: not on a disk, and not in
// /dev/shm or /run either, where the commands a node runs for tasks, or
// another account, could look for it. It needs no rights (a node service runs
// as an ordinary account) and leaves nothing behind when a process dies.
// Another process could only reach it through /proc/<pid>/fd of the node or
// llama-server, which the kernel allows to the same account outside the exec
// sandbox and to root: both can read the model's memory anyway.
const kvSlotDir = "/proc/self/fd/"

// kvMemFile makes one anonymous file in RAM.
func kvMemFile() (*os.File, error) {
	fd, err := unix.MemfdCreate("outpost-kv", unix.MFD_CLOEXEC)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), "outpost-kv"), nil
}

// kvMemSupported: memfd files work here and /proc/self/fd is there to name them.
func kvMemSupported() bool {
	if st, err := os.Stat(kvSlotDir); err != nil || !st.IsDir() {
		return false
	}
	f, err := kvMemFile()
	if err != nil {
		return false
	}
	f.Close()
	return true
}

// kvMemAvailable is the RAM the kernel says programs can still take (0: unknown).
func kvMemAvailable() int64 {
	return int64(readMeminfo()["MemAvailable"])
}
