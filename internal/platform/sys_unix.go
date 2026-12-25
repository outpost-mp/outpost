//go:build !windows

package platform

import (
	"os"
	"os/exec"
	"syscall"
	"time"
)

func DiskFree(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return uint64(st.Bavail) * blockSize(&st)
}

// DiskTotal is the size of the file system holding path.
func DiskTotal(path string) uint64 {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return 0
	}
	return uint64(st.Blocks) * blockSize(&st)
}

// SetProcGroup runs the command in its own process group so cancelling a job
// also stops anything it spawned (for example the children of sh -c).
func SetProcGroup(cmd *exec.Cmd) {
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error {
		if cmd.Process == nil {
			return nil
		}
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
		return nil
	}
}

func WindowsRAM() uint64 { return 0 }

func OSInterrupt() os.Signal { return syscall.SIGTERM }

// KillProcGroup kills whatever is left of the command's process group.
func KillProcGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
	}
}

// EndProcGroup waits up to grace for what is left of the command's process group, which was asked to stop, and then
// kills it. Call it after the command itself was waited for: while the group has a member its number stays taken, so
// it cannot be another program's.
func EndProcGroup(cmd *exec.Cmd, grace time.Duration) {
	if cmd.Process == nil {
		return
	}
	for end := time.Now().Add(grace); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		if syscall.Kill(-cmd.Process.Pid, 0) != nil {
			return // nobody is left, or nobody this account may signal
		}
	}
	KillProcGroup(cmd)
}

// TermProcGroup asks the command's whole process group to stop (SIGTERM).
func TermProcGroup(cmd *exec.Cmd) {
	if cmd.Process != nil {
		_ = syscall.Kill(-cmd.Process.Pid, syscall.SIGTERM)
	}
}
