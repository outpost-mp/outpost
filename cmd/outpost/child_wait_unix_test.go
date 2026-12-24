//go:build !windows

package main

import (
	"testing"
	"time"
)

// A tool that is ended at its time limit while a program it started still holds its output: the wait must end.
// Without cmd.WaitDelay this test does not come back for a minute.
func TestToolCmdStopsWaitingForAHelperThatHoldsTheOutput(t *testing.T) {
	old := childWaitDelay
	childWaitDelay = 200 * time.Millisecond
	t.Cleanup(func() { childWaitDelay = old })
	cmd, done := toolCmd(300*time.Millisecond, "sh", "-c", "sleep 60 & echo started; sleep 60")
	defer done()
	start := time.Now()
	out, err := cmd.CombinedOutput()
	if err == nil {
		t.Fatalf("a tool past its time limit ended without an error: %q", out)
	}
	if took := time.Since(start); took > 10*time.Second {
		t.Fatalf("the wait for the output took %s: a helper that holds the output still holds the caller", took.Round(time.Second))
	}
	if string(out) != "started\n" {
		t.Errorf("what the tool wrote before its limit was lost: %q", out)
	}
}
