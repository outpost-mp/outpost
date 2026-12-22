//go:build !linux

package sandbox

// CleanShared has nothing to do: only Linux commands share a /dev/shm.
func CleanShared(p *Policy) func() { return func() {} }
