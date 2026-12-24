//go:build !linux

package platform

// EndFirstWhenOutOfMemory does nothing here: only Linux lets a program say who goes first.
func EndFirstWhenOutOfMemory(pid int) {}
