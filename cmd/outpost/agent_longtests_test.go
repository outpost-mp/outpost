package main

import (
	"strings"
	"testing"
	"time"
)

// A test run that does not fit into one command of an agent is not for the agent to repeat.
func TestAgentIsToldNotToRunLongTests(t *testing.T) {
	tk := &Task{}
	for _, took := range []time.Duration{0, time.Minute, agentRunLimit * 4 / 5} {
		if tk.testTook = took; tk.longTestNote() != "" {
			t.Errorf("after a run of %s: %q", took, tk.longTestNote())
		}
	}
	tk.testTook = 7 * time.Minute
	for _, want := range []string{"7m0s", "5m0s", runsTestsItself} {
		if !strings.Contains(tk.longTestNote(), want) {
			t.Errorf("no %q in %q", want, tk.longTestNote())
		}
	}
}
