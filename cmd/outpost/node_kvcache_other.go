//go:build !linux

package main

// Chat caches need a folder in RAM for the plain copy llama-server writes.
// Windows and macOS have none built in, and a plain cache must never be
// written to a disk, so those nodes do not offer the feature.

var kvRAMDirOverride string

func kvRAMBase() (string, bool) {
	if kvRAMDirOverride != "" {
		return kvRAMDirOverride, true
	}
	return "", false
}

func kvFSFree(string) int64 { return 0 }
func kvMemAvailable() int64 { return 0 }
