package main

import "testing"

func TestExecSelfIsAnAllowList(t *testing.T) {
	if !execSelfAllowed["browse-driver"] || execSelfAllowed["sh"] || execSelfAllowed[""] {
		t.Fatalf("allow list: %v", execSelfAllowed)
	}
	found := false
	for _, f := range nodeFeatures {
		found = found || f == "exec.self"
	}
	if !found {
		t.Fatal("nodes must announce exec.self")
	}
}
