//go:build !linux

package sandbox

import "time"

// WatchLimit is how long a cancelled command may take to end.
const WatchLimit = 5 * time.Second

// CleanShared has nothing to do: only Linux commands share a /dev/shm.
func CleanShared(p *Policy) func() { return func() {} }
