//go:build windows

package sandbox

import (
	"os/exec"
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

func TestWindowsSandboxIsOffByDefault(t *testing.T) {
	t.Setenv("OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX", "")
	if got := PlatformMode(Strict); got != Off {
		t.Fatalf("Windows sandbox must be off unless the experimental switch is set, got %q", got)
	}
	t.Setenv("OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX", "1")
	if got := PlatformMode(Basic); got != Basic {
		t.Fatalf("switch ignored: %q", got)
	}
}

func TestJobLimits(t *testing.T) {
	info := jobLimits(16 << 30)
	f := info.BasicLimitInformation.LimitFlags
	if f&windows.JOB_OBJECT_LIMIT_KILL_ON_JOB_CLOSE == 0 || f&windows.JOB_OBJECT_LIMIT_ACTIVE_PROCESS == 0 || f&windows.JOB_OBJECT_LIMIT_JOB_MEMORY == 0 {
		t.Fatalf("flags %#x", f)
	}
	if info.JobMemoryLimit != uintptr(12<<30) || info.BasicLimitInformation.ActiveProcessLimit != winMaxProcs {
		t.Errorf("limits: %+v", info)
	}
	if jobLimits(0).BasicLimitInformation.LimitFlags&windows.JOB_OBJECT_LIMIT_JOB_MEMORY != 0 {
		t.Error("no memory limit when RAM is unknown")
	}
}

// Needs a real Windows machine: the job must die with its job object.
func TestJobObjectKillsLeftovers(t *testing.T) {
	t.Setenv("OUTPOST_EXPERIMENTAL_WINDOWS_SANDBOX", "1")
	cmd := exec.Command("cmd", "/c", "ping -n 30 127.0.0.1 > nul")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	start := time.Now()
	release := Attach(cmd, Basic, 0)
	release(false) // closing the job kills the process
	// A process ended by closing its job may still report exit code 0, so judge by time: ping -n 30 runs ~29 s.
	_ = cmd.Wait()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("process should have been killed by the job object, but ran %s", d)
	}
}

// Needs a real Windows machine. SB-8: a cancelled command must take the programs it started with it, with
// the sandbox off as in every release; one that ended by itself may leave them running.
func TestStoppedCommandTakesItsTreeAlong(t *testing.T) {
	cmd := exec.Command("cmd", "/c", "ping -n 30 127.0.0.1")
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	release := Attach(cmd, Off, 0)
	buf := make([]byte, 64)
	if _, err := out.Read(buf); err != nil { // ping is running now
		t.Fatal(err)
	}
	_ = cmd.Process.Kill() // what a cancelled job does: only cmd.exe ends
	start := time.Now()
	release(true)
	for err == nil { // the pipe closes when ping is gone too
		_, err = out.Read(buf)
	}
	_ = cmd.Wait()
	if d := time.Since(start); d > 10*time.Second {
		t.Errorf("ping ran on for %s", d)
	}
}
