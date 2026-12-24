package platform

import (
	"os"
	"strconv"
)

// EndFirstWhenOutOfMemory asks the kernel to pick this process before others when the machine runs out of memory:
// it counts as if it used half of the RAM more than it does. Outpost itself, which can start it again, then lives on.
// Best effort: a system that refuses keeps its own order.
func EndFirstWhenOutOfMemory(pid int) {
	_ = os.WriteFile("/proc/"+strconv.Itoa(pid)+"/oom_score_adj", []byte("500"), 0o644)
}
