package main

import (
	"testing"

	"outpost/internal/netguard"
)

// GA-1: the rule only decides anything with local-only mode on, so the test turns it on.
func TestLocalOnlyNetKeepsDeny(t *testing.T) {
	was := netguard.On()
	defer netguard.SetOn(was)
	netguard.SetOn(true)
	if got := localOnlyNet("deny"); got != "deny" {
		t.Errorf("local-only mode on: localOnlyNet(deny) = %q, closing the network was undone", got)
	}
	if got := localOnlyNet("allow"); got != "" {
		t.Errorf("local-only mode on: localOnlyNet(allow) = %q, want the mode's default", got)
	}
	netguard.SetOn(false)
	for _, n := range []string{"deny", "allow", ""} {
		if got := localOnlyNet(n); got != n {
			t.Errorf("local-only mode off: localOnlyNet(%q) = %q", n, got)
		}
	}
}
