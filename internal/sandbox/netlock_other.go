//go:build !linux

package sandbox

import "os/exec"

// The network lock for model programs is built for Linux only so far.
func NetLockAvailable() (bool, string) { return false, "only built for Linux so far" }

func WrapNetLock(cmd *exec.Cmd, connect []int) error {
	return &Unavailable{Message: "only built for Linux so far"}
}
