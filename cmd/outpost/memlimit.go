package main

// A soft memory limit for the controller. It keeps every chat and task in memory, and Go lets a program grow to about
// twice what it really holds before it cleans up. With years of data on a small machine that is the difference between
// running and being killed (docs/roadmap/smallest-machine.md), so close to the limit Go cleans up more often instead.
// It is not a hard limit: a controller that needs more still gets it, only slower.

import (
	"math"
	"os"
	"runtime"
	"runtime/debug"
)

// softMemLimit is the limit for a machine with ram bytes: 60% of it. 0 means no limit (RAM unknown).
func softMemLimit(ram uint64) int64 {
	if ram == 0 || ram > math.MaxInt64 {
		return 0
	}
	return int64(ram / 10 * 6)
}

// limitControllerMemory sets the limit, unless the person set their own with Go's GOMEMLIMIT.
func limitControllerMemory() {
	if os.Getenv("GOMEMLIMIT") != "" {
		return
	}
	var ram uint64 // unknown on a Mac, where asking takes a while; none has so little that this matters
	switch runtime.GOOS {
	case "linux":
		ram = readMeminfo()["MemTotal"]
	case "windows":
		ram = windowsRAM()
	}
	if l := softMemLimit(ram); l > 0 {
		debug.SetMemoryLimit(l)
	}
}
