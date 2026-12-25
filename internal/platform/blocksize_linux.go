package platform

import "syscall"

// blockSize is the unit the kernel counts blocks in. That is Frsize; Bsize is the size it likes to read and write
// in, which on a FUSE or network folder can be many times larger.
func blockSize(st *syscall.Statfs_t) uint64 {
	if st.Frsize > 0 {
		return uint64(st.Frsize)
	}
	return uint64(st.Bsize)
}
