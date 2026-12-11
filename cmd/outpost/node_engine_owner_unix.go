//go:build !windows

package main

import (
	"os"
	"syscall"
)

// fileOwner is the account a file belongs to. `outpost engine attach` is run with sudo, but a node
// installed with --user runs as that user and must be able to read engine.json.
func fileOwner(st os.FileInfo) (uid, gid int, ok bool) {
	if sys, isStat := st.Sys().(*syscall.Stat_t); isStat {
		return int(sys.Uid), int(sys.Gid), true
	}
	return 0, 0, false
}
