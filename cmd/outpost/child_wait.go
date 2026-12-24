package main

import (
	"context"
	"os/exec"
	"time"
)

// childWaitDelay is how long the wait for a program's output goes on after the program was ended at its time limit.
// Without it the wait lasts for as long as anything the program started keeps its output open: ending apt-get, a
// shell or an AppImage at the limit left the caller waiting on a helper for good (the same fault as git's in
// projects_git.go). TestEveryProgramStartHasAWaitLimit fails for a start that has neither.
var childWaitDelay = 5 * time.Second // a variable for the tests

// quickTool is the time limit for a small system tool that answers at once (ldd, apt-cache, dpkg-query, ps).
const quickTool = time.Minute

// toolCmd is exec.CommandContext for such a tool, with the wait limit set. The caller cancels.
func toolCmd(limit time.Duration, name string, args ...string) (*exec.Cmd, context.CancelFunc) {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = childWaitDelay
	return cmd, cancel
}
