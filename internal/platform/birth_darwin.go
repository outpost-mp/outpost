package platform

import (
	"fmt"

	"golang.org/x/sys/unix"
)

const procZombie = 5 // SZOMB in sys/proc.h

// ProcessBirth names the running program with this number: when it started, to the microsecond. A number is given out
// again once its program is gone, but not with the same birth. It stays the same when the program replaces itself
// (exec). "" when no program with this number runs (one that has ended and was not collected by its parent does not
// run), or when that cannot be told.
func ProcessBirth(pid int) string {
	k, err := unix.SysctlKinfoProc("kern.proc.pid", pid)
	if err != nil || int(k.Proc.P_pid) != pid || k.Proc.P_stat == procZombie || k.Proc.P_starttime.Sec == 0 {
		return ""
	}
	return fmt.Sprintf("%d.%06d", k.Proc.P_starttime.Sec, k.Proc.P_starttime.Usec)
}
