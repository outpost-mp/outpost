//go:build !linux

package main

// loadProgress is only read on Linux: elsewhere a load simply gets its whole time.
func loadProgress(int) uint64 { return 0 }
