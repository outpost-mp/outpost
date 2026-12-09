package main

import "testing"

func TestLocalOnlyNetKeepsDeny(t *testing.T) {
	if got := localOnlyNet("deny"); got != "deny" {
		t.Errorf("localOnlyNet(deny) = %q", got)
	}
}
