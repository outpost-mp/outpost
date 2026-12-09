//go:build !windows

package main

import (
	"os"
	"syscall"
	"testing"
)

func fileUID(t *testing.T, p string) int {
	fi, err := os.Stat(p)
	if err != nil {
		t.Fatal(err)
	}
	return int(fi.Sys().(*syscall.Stat_t).Uid)
}
