//go:build !windows

package main

// The Windows node's folder lock (datalock_windows.go) has nothing to do elsewhere.
func grantTrayControlFile(data string)            {}
func ensureProgramFolderLockedByNode(data string) {}
