package platform

import (
	"os"
	"strconv"
	"strings"
	"time"
)

// MachineUptime is how long ago the machine (in a container: the container, where the host says so) started. 0 = unknown.
func MachineUptime() time.Duration {
	b, err := os.ReadFile("/proc/uptime")
	if err != nil {
		return 0
	}
	first, _, _ := strings.Cut(string(b), " ")
	s, err := strconv.ParseFloat(first, 64)
	if err != nil || s <= 0 {
		return 0
	}
	return time.Duration(s * float64(time.Second))
}
