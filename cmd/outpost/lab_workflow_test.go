package main

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"
)

// The lab workflows run against a real cluster, so a mirror sync (a push) or a pull request must never start one.
func TestLabWorkflowNeverRunsOnPush(t *testing.T) {
	files, err := filepath.Glob("../../.gitea/workflows/*.yml")
	if err != nil || len(files) == 0 {
		t.Fatalf("no Gitea workflows found: %v", err)
	}
	block := regexp.MustCompile(`(?m)^on:[ \t]*\n((?:[ \t]+.*\n|[ \t]*#.*\n|[ \t]*\n)+)`)
	key := regexp.MustCompile(`(?m)^  ([a-z_]+):`)
	for _, f := range files {
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		m := block.FindSubmatch(b)
		if m == nil {
			t.Errorf("%s: no block-style on: section found", f)
			continue
		}
		var got []string
		for _, k := range key.FindAllSubmatch(m[1], -1) {
			got = append(got, string(k[1]))
		}
		slices.Sort(got)
		if want := []string{"schedule", "workflow_dispatch"}; !slices.Equal(got, want) {
			t.Errorf("%s starts on %v, want only %v", f, got, want)
		}
	}
}
