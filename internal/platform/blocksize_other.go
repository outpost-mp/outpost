//go:build !linux && !windows

package platform

import "syscall"

// blockSize is the unit the kernel counts blocks in.
func blockSize(st *syscall.Statfs_t) uint64 { return uint64(st.Bsize) }
