package platform

import (
	"time"

	"golang.org/x/sys/unix"
)

// MachineUptime is how long ago the machine started. 0 = unknown.
func MachineUptime() time.Duration {
	tv, err := unix.SysctlTimeval("kern.boottime")
	if err != nil || tv.Sec <= 0 {
		return 0
	}
	return max(0, time.Since(time.Unix(tv.Unix())))
}
