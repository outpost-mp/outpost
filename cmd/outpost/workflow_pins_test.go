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
// workflow that signs must run on main only and name that environment; nothing else may touch the secret.
func TestSigningKeyOnlyInReleaseJob(t *testing.T) {
	files, _ := filepath.Glob("../../.github/workflows/*.yml")
	if len(files) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, f := range files {
		b, _ := os.ReadFile(f)
		has := strings.Contains(string(b), "secrets.OUTPOST_SIGNING_KEY")
		if filepath.Base(f) != "build.yml" {
			if has {
				t.Errorf("%s reads the signing key; only build.yml may", filepath.Base(f))
			}
			continue
		}
		if !has || !strings.Contains(string(b), "environment: release") || !strings.Contains(string(b), "if: github.ref == 'refs/heads/main'") {
			t.Errorf("build.yml must run only on main (if: github.ref == 'refs/heads/main') in environment: release")
		}
	}
}
