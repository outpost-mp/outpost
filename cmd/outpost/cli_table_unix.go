//go:build !windows

package main

import (
	"os"

	"golang.org/x/sys/unix"
)

// termColumns is the width of the terminal f is, or 0.
func termColumns(f *os.File) int {
	ws, err := unix.IoctlGetWinsize(int(f.Fd()), unix.TIOCGWINSZ)
	if err != nil {
		return 0
	}
	return int(ws.Col)
}
