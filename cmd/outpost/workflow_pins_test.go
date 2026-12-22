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
			// The job that holds the key runs no repository code: a sparse checkout of the signing files only, and
			// no Go, build script or test run (those stay in the build job, which has no environment and no key).
			if strings.Contains(j, "ref:") || !strings.Contains(j, "persist-credentials: false") {
				t.Errorf("%s: the signing job must check out the triggering commit without credentials", name)
			}
			sp := regexp.MustCompile(`(?s)sparse-checkout: \|\n(.*?)\n\s+sparse-checkout-cone-mode`).FindStringSubmatch(j)
			if sp == nil {
				t.Errorf("%s: the signing job needs a sparse checkout of the signing scripts only", name)
			} else {
				for _, line := range strings.Fields(sp[1]) {
					if line != "cmd/outpost/release_sign.go" && !regexp.MustCompile(`^\.github/sign-[a-z-]+\.sh$`).MatchString(line) {
						t.Errorf("%s: sparse checkout of %q in the signing job", name, line)
					}
				}
			}
			if !strings.Contains(j, "sparse-checkout:") {
				t.Errorf("%s: a job reads the signing key without a sparse checkout of the signing scripts only", name)
			}
			for _, bad := range []string{"setup-go", "go build", "go test", "go vet", "go run", "build.sh", "run_all.sh", "make ", "python", "npm ", "testing/"} {
				if strings.Contains(j, bad) {
					t.Errorf("%s: a job that reads the signing key must not run repository code (%q)", name, bad)
				}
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

// The build job runs the commit's code, so it must have no environment and no secrets, and must only make a
// draft release; the sign job publishes it.
func TestBuildJobHasNoSecrets(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/build.yml")
	if err != nil {
		t.Skip("no workflows next to the tests")
	}
	all := string(b)
	ji := strings.Index(all, "\njobs:\n")
	if ji < 0 {
		t.Fatal("build.yml has no jobs section")
	}
	all = all[ji:]
	jobs := regexp.MustCompile(`(?m)^  [a-z-]+:\n`).Split(all, -1)
	names := regexp.MustCompile(`(?m)^  ([a-z-]+):\n`).FindAllStringSubmatch(all, -1)
	if len(names) != 2 || names[0][1] != "build" || names[1][1] != "sign" {
		t.Fatalf("build.yml should have the jobs build and sign, got %v", names)
	}
	build := jobs[1]
	if strings.Contains(build, "environment:") || strings.Contains(build, "secrets.") {
		t.Error("the build job runs the commit's code: no environment and no secrets")
	}
	if !strings.Contains(build, "--draft") || strings.Contains(build, "--draft=false") {
		t.Error("the build job may only make a draft release")
	}
	if !strings.Contains(build, "sums: ${{ steps.draft.outputs.sums }}") || !strings.Contains(jobs[2], "needs.build.outputs.sums") {
		t.Error("the build job must pass its checksums to the sign job as an output")
	}
	if !strings.Contains(jobs[2], "needs: build") {
		t.Error("the sign job must need the build job")
	}
}

// SC-1: every Dependabot entry opens its pull requests against dev. Without target-branch they go to the
// default branch (main), where a merge is released at once and stops the nightly promotion.
func TestDependabotTargetsDev(t *testing.T) {
	b, err := os.ReadFile("../../.github/dependabot.yml")
	if err != nil {
		t.Skip("no dependabot.yml next to the tests")
	}
	entries := strings.Split(string(b), "- package-ecosystem:")[1:]
	if len(entries) == 0 {
		t.Fatal("no update entries found in dependabot.yml")
	}
	for _, e := range entries {
		name := strings.TrimSpace(strings.SplitN(e, "\n", 2)[0])
		ok := false
		for _, line := range strings.Split(e, "\n") {
			if strings.TrimSpace(line) == "target-branch: dev" {
				ok = true
			}
		}
		if !ok {
			t.Errorf("dependabot.yml: the %s entry has no \"target-branch: dev\"", name)
		}
	}
}
