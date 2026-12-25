package platform

import (
	"syscall"
	"testing"
)

// F-9: a shared folder can report a large preferred size for reads beside the size its blocks are counted in; free space
// came out 256 times too large.
func TestDiskSpaceIsCountedInFragments(t *testing.T) {
	for _, c := range []struct{ bsize, frsize, want int64 }{{1 << 20, 4096, 4096}, {4096, 4096, 4096}, {4096, 0, 4096}} {
		st := syscall.Statfs_t{}
		st.Bsize, st.Frsize = c.bsize, c.frsize
		if got := blockSize(&st); got != uint64(c.want) {
			t.Errorf("Bsize %d, Frsize %d: %d, want %d", c.bsize, c.frsize, got, c.want)
		}
	}
	if free, total := DiskFree(t.TempDir()), DiskTotal(t.TempDir()); free == 0 || total < free {
		t.Errorf("free %d of %d", free, total)
	}
}
