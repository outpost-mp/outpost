//go:build !windows

package main

import (
	"os"
	"syscall"
)

// chownLike gives path the owner of like. `outpost engine attach` is run with sudo, but a node
// installed with --user runs as that user and must be able to read engine.json.
func chownLike(path, like string) {
	st, err := os.Stat(like)
	if err != nil {
		return
	}
	if sys, ok := st.Sys().(*syscall.Stat_t); ok {
		_ = os.Chown(path, int(sys.Uid), int(sys.Gid))
	}
}
