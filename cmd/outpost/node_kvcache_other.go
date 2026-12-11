//go:build !linux

package main

import (
	"errors"
	"os"
)

// Chat caches need a place in RAM for the plain copy llama-server writes,
// which only the node and llama-server can reach (on Linux: a memfd). Windows
// and macOS have no equivalent Outpost uses yet, and a plain cache must never
// be written to a disk, so those nodes do not offer the feature.

const kvSlotDir = ""

func kvMemFile() (*os.File, error) { return nil, errors.New("not supported on this system") }
func kvMemSupported() bool         { return false }
func kvMemAvailable() int64        { return 0 }
