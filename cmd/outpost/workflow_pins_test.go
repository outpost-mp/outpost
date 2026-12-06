package main

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

var pinnedUses = regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)

// Every action a workflow uses must be pinned to a full commit SHA: a tag can be moved to other code.
func TestWorkflowActionsArePinned(t *testing.T) {
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	if len(files) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		for i, line := range strings.Split(string(b), "\n") {
			t2 := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
			if !strings.HasPrefix(t2, "uses:") {
				continue
			}
			ref := strings.TrimSpace(strings.TrimPrefix(t2, "uses:"))
			if j := strings.Index(ref, " #"); j >= 0 {
				ref = ref[:j]
			}
			if strings.HasPrefix(ref, "./") {
				continue
			}
			if !pinnedUses.MatchString(ref) {
				t.Errorf("%s:%d: %q is not pinned to a 40-character commit SHA", filepath.Base(f), i+1, ref)
			}
		}
	}
}

// The signing key lives in the `release` environment (limited to main in the repository settings), so the only
// workflows that sign (build.yml and llama-compat.yml) must name that environment on every job that reads the
// key and run it on main only; nothing else may touch the secret.
func TestSigningKeyOnlyInReleaseJob(t *testing.T) {
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	if len(files) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		name := filepath.Base(f)
		has := strings.Contains(string(b), "secrets.OUTPOST_SIGNING_KEY")
		if name != "build.yml" && name != "llama-compat.yml" {
			if has {
				t.Errorf("%s reads the signing key; only build.yml and llama-compat.yml may", name)
			}
			continue
		}
		if !has {
			t.Errorf("%s no longer signs", name)
			continue
		}
		// Every job that reads the key: its block (up to the next job) must have `environment: release` and a main-only if.
		jobs := regexp.MustCompile(`(?m)^  [a-z-]+:\n`).Split(string(b), -1)
		for _, j := range jobs {
			if !strings.Contains(j, "secrets.OUTPOST_SIGNING_KEY") {
				continue
			}
			if !strings.Contains(j, "environment: release") || !strings.Contains(j, "github.ref == 'refs/heads/main'") {
				t.Errorf("%s: a job reads the signing key without `environment: release` and a main-only `if`", name)
			}
		}
	}
}

// The promote token can push workflow files to main, so it may be read only by promote.yml, in a job that names the
// `promote` environment (limited to main in the repository settings).
func TestPromoteTokenOnlyInPromoteJob(t *testing.T) {
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	if len(files) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		name := filepath.Base(f)
		has := strings.Contains(string(b), "secrets.OUTPOST_PROMOTE_TOKEN")
		switch {
		case name != "promote.yml" && has:
			t.Errorf("%s reads the promote token; only promote.yml may", name)
		case name == "promote.yml" && (!has || !strings.Contains(string(b), "environment: promote")):
			t.Errorf("promote.yml must read the promote token only in a job with `environment: promote`")
		}
	}
}
