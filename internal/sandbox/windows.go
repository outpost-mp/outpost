//go:build windows

package sandbox

import (
	"log"
	"os"
	"os/exec"
	"sync"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"
)

// Windows sandbox: EXPERIMENTAL and OFF in releases. Only a Job Object so far:
// the whole process tree dies when the job ends or the node exits, at most
// winMaxProcs processes, and the tree may use at most 75% of RAM. There is no
// file or network confinement, no restricted token and no environment
// scrubbing yet (design/sandbox-exec.md, "Windows"). Untested on a real Windows
// machine. Set OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX=1 in the node's environment to try it.
const winMaxProcs = 512

func windowsSandboxOn() bool { return os.Getenv("OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX") == "1" }

func PlatformMode(mode string) string {
	if windowsSandboxOn() {
		return mode
	}
	return Off
}

func Layers(mode string) []string {
	if mode == Off {
		return nil
	}
	return []string{"job-object"}
}

// Wrap changes nothing on Windows: the limits are applied by Attach.
func Wrap(cmd *exec.Cmd, p *Policy) error { return nil }

func RunChild(args []string) {}

// jobLimits are the Job Object limits for a job on a machine with ramBytes of RAM.
func jobLimits(ramBytes uint64) windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION {
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE | windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS
	info.BasicLimitInformation.ActiveProcessLimit = winMaxProcs
	if ramBytes > 0 {
		info.BasicLimitInformation.LimitFlags |= windows.JOB_OBJECT_LIMIT_JOB_MEMORY
		info.JobMemoryLimit = uintptr(ramBytes / 4 * 3)
	}
	return info
}

var attachFailed sync.Once

// Attach puts the started command in a Job Object. There is a short gap
// between the start and the assignment in which a child could escape; closing
// it needs CREATE_SUSPENDED handling that is not built yet.
//
// With the sandbox off (every release) the job object has no limits and is only the way to stop the
// whole tree: call the returned func with stopped true when the command was cancelled or timed out.
// A command that ended by itself may leave a program running then, as on Linux with the sandbox off.
func Attach(cmd *exec.Cmd, mode string, ramBytes uint64) func(stopped bool) {
	noop := func(bool) {}
	if cmd.Process == nil {
		return noop
	}
	failed := func(what string, err error) func(bool) {
		attachFailed.Do(func() {
			log.Printf("commands run without a job object (%s: %v): programs they start can outlive a cancelled command", what, err)
		})
		return noop
	}
	job, err := windows.CreateJobObject(nil, nil)
	if err != nil {
		return failed("create", err)
	}
	var info windows.JOBOBJECT_EXTENDED_LIMIT_INFORMATION
	// A program that asks to leave the job (some browsers and build servers do) must not fail for it.
	info.BasicLimitInformation.LimitFlags = windows.JOB_OBJECT_LIMIT_BREAKAWAY_OK
	if mode != Off {
		info = jobLimits(ramBytes)
	}
	if _, err := windows.SetInformationJobObject(job, windows.JobObjectExtendedLimitInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info))); err != nil {
		windows.CloseHandle(job)
		return failed("limits", err)
	}
	h, err := windows.OpenProcess(windows.PROCESS_SET_QUOTA|windows.PROCESS_TERMINATE, false, uint32(cmd.Process.Pid))
	if err != nil {
		windows.CloseHandle(job)
		return failed("open the command", err)
	}
	defer windows.CloseHandle(h)
	if err := windows.AssignProcessToJobObject(job, h); err != nil {
		windows.CloseHandle(job)
		return failed("assign", err)
	}
	return func(stopped bool) {
		if stopped && windows.TerminateJobObject(job, 1) == nil {
			// The processes are gone a moment later; until then their open files keep the job folder.
			for i := 0; i < 100 && jobProcesses(job) > 0; i++ {
				time.Sleep(20 * time.Millisecond)
			}
		}
		windows.CloseHandle(job) // KILL_ON_JOB_CLOSE (sandbox on) ends anything left
	}
}

// jobProcesses is how many processes in the job still run; 0 when Windows does not say.
func jobProcesses(job windows.Handle) uint32 {
	var info struct { // JOBOBJECT_BASIC_ACCOUNTING_INFORMATION
		TotalUserTime, TotalKernelTime, ThisPeriodTotalUserTime, ThisPeriodTotalKernelTime int64
		TotalPageFaultCount, TotalProcesses, ActiveProcesses, TotalTerminatedProcesses     uint32
	}
	if err := windows.QueryInformationJobObject(job, windows.JobObjectBasicAccountingInformation, uintptr(unsafe.Pointer(&info)), uint32(unsafe.Sizeof(info)), nil); err != nil {
		return 0
	}
	return info.ActiveProcesses
}
