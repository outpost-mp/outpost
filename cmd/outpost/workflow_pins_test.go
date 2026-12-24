package main

import (
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"
)

var pinnedUses = regexp.MustCompile(`^[\w.-]+/[\w./-]+@[0-9a-f]{40}$`)

// workflowTexts reads every workflow in a folder under the repository root, by file name. GitHub and
// Gitea run both *.yml and *.yaml, so both are read (GE-3).
func workflowTexts(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	for _, ext := range []string{"*.yml", "*.yaml"} {
		files, _ := filepath.Glob(filepath.Join("..", "..", filepath.FromSlash(dir), ext))
		for _, f := range files {
			b, err := os.ReadFile(f)
			if err != nil {
				t.Fatal(err)
			}
			out[filepath.Base(f)] = string(b)
		}
	}
	return out
}

func sortedNames(m map[string]string) []string {
	var names []string
	for n := range m {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

// unpinnedUses returns "line: ref" for every action in a workflow that is not pinned to a full commit SHA.
func unpinnedUses(text string) []string {
	var out []string
	for i, line := range strings.Split(text, "\n") {
		t2 := strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
		if !strings.HasPrefix(t2, "uses:") {
			continue
		}
		ref := strings.TrimSpace(strings.TrimPrefix(t2, "uses:"))
		if j := strings.Index(ref, " #"); j >= 0 {
			ref = ref[:j]
		}
		ref = strings.Trim(strings.TrimSpace(ref), `"'`)
		if strings.HasPrefix(ref, "./") {
			continue
		}
		if !pinnedUses.MatchString(ref) {
			out = append(out, strconv.Itoa(i+1)+": "+ref)
		}
	}
	return out
}

// readsSecret says whether a workflow text reads the named secret, as secrets.NAME or secrets['NAME'].
func readsSecret(text, name string) bool {
	return regexp.MustCompile(`(?i)secrets\s*(\.|\[\s*['"])\s*` + regexp.QuoteMeta(name) + `\b`).MatchString(text)
}

// readsEverySecret says whether a workflow text takes all secrets at once, which includes the signing key and the
// promote token without naming them: toJSON(secrets), `secrets: inherit` on a reusable workflow, or an index that
// is not a plain name (secrets[matrix.x], secrets[format(...)]).
var everySecret = regexp.MustCompile(`(?i)toJSON\(\s*secrets\s*\)|(?m:^\s*secrets:\s*inherit\b)|secrets\s*\[\s*[^'"\s]`)

func readsEverySecret(text string) bool { return everySecret.MatchString(text) }

// workflowJobs splits a workflow into its jobs: the names, and for each its text up to the next job. A job id may
// hold letters, digits, - and _ (a split on lower-case letters only joined `sign_arm:` to the job before it).
func workflowJobs(text string) (names, blocks []string) {
	text = "\n" + strings.ReplaceAll(text, "\r\n", "\n")
	ji := strings.Index(text, "\njobs:")
	if ji < 0 {
		return nil, nil
	}
	rest := text[ji+1:]
	rest = rest[strings.Index(rest, "\n")+1:]
	if end := regexp.MustCompile(`(?m)^[A-Za-z]`).FindStringIndex(rest); end != nil {
		rest = rest[:end[0]] // a top-level key after the jobs
	}
	head := regexp.MustCompile(`(?m)^  ([A-Za-z0-9_-]+):[ \t]*(?:#.*)?\n`)
	idx := head.FindAllStringSubmatchIndex(rest, -1)
	for i, m := range idx {
		end := len(rest)
		if i+1 < len(idx) {
			end = idx[i+1][0]
		}
		names = append(names, rest[m[2]:m[3]])
		blocks = append(blocks, rest[m[1]:end])
	}
	return names, blocks
}

// jobNamesEnvironment says whether a job has the line `environment: <env>` (a comment that mentions it does not count).
func jobNamesEnvironment(job, env string) bool {
	return regexp.MustCompile(`(?m)^    environment:[ \t]*["']?` + regexp.QuoteMeta(env) + `["']?[ \t]*(?:#.*)?$`).MatchString(job)
}

// Every action a workflow uses must be pinned to a full commit SHA: a tag can be moved to other code.
func TestWorkflowActionsArePinned(t *testing.T) {
	gh := workflowTexts(t, ".github/workflows")
	if len(gh) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, dir := range []string{".github/workflows", ".gitea/workflows"} {
		texts := workflowTexts(t, dir)
		for _, name := range sortedNames(texts) {
			for _, bad := range unpinnedUses(texts[name]) {
				t.Errorf("%s/%s:%s is not pinned to a 40-character commit SHA", dir, name, bad)
			}
		}
	}
}

// signingJobProblems checks one job that reads the signing key.
func signingJobProblems(j string) []string {
	var out []string
	if !jobNamesEnvironment(j, "release") || !strings.Contains(j, "github.ref == 'refs/heads/main'") {
		out = append(out, "a job reads the signing key without `environment: release` and a main-only `if`")
	}
	// The job that holds the key runs no repository code: a sparse checkout of the signing files only, and
	// no Go, build script or test run (those stay in the build job, which has no environment and no key).
	if strings.Contains(j, "ref:") || !strings.Contains(j, "persist-credentials: false") {
		out = append(out, "the signing job must check out the triggering commit without credentials")
	}
	sp := regexp.MustCompile(`(?s)sparse-checkout: \|\n(.*?)\n\s+sparse-checkout-cone-mode`).FindStringSubmatch(j)
	if sp == nil {
		out = append(out, "the signing job needs a sparse checkout of the signing scripts only")
	} else {
		for _, line := range strings.Fields(sp[1]) {
			if line != "cmd/outpost/release_sign.go" && !regexp.MustCompile(`^\.github/sign-[a-z-]+\.sh$`).MatchString(line) {
				out = append(out, "sparse checkout of "+line+" in the signing job")
			}
		}
	}
	for _, bad := range []string{"setup-go", "go build", "go test", "go vet", "go run", "build.sh", "run_all.sh", "make ", "python", "npm ", "testing/"} {
		if strings.Contains(j, bad) {
			out = append(out, "a job that reads the signing key must not run repository code ("+bad+")")
		}
	}
	return out
}

// secretProblems checks one workflow for a secret that only some jobs of some workflows may read: the files
// allowed to, and what each job that reads it must look like.
func secretProblems(name, text, secret string, allowed map[string]bool, job func(string) []string) []string {
	var out []string
	if readsEverySecret(text) {
		out = append(out, "takes every secret at once (toJSON(secrets), `secrets: inherit` or a computed name), which includes "+secret)
	}
	has := readsSecret(text, secret)
	if !allowed[name] {
		if has {
			out = append(out, "reads "+secret+", which this workflow may not")
		}
		return out
	}
	if !has {
		return append(out, "no longer reads "+secret)
	}
	_, blocks := workflowJobs(text)
	inJobs := false
	for _, j := range blocks {
		if readsSecret(j, secret) {
			inJobs = true
			out = append(out, job(j)...)
		}
	}
	if !inJobs {
		out = append(out, "reads "+secret+" outside its jobs (a workflow-level env gives it to every job)")
	}
	return out
}

var signingWorkflows = map[string]bool{"build.yml": true, "llama-compat.yml": true}

// The signing key lives in the `release` environment (limited to main in the repository settings), so the only
// workflows that sign (build.yml and llama-compat.yml) must name that environment on every job that reads the
// key and run it on main only; nothing else may touch the secret.
func TestSigningKeyOnlyInReleaseJob(t *testing.T) {
	texts := workflowTexts(t, ".github/workflows")
	if len(texts) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, name := range sortedNames(texts) {
		for _, p := range secretProblems(name, texts[name], "OUTPOST_SIGNING_KEY", signingWorkflows, signingJobProblems) {
			t.Errorf("%s: %s", name, p)
		}
	}
}

func promoteJobProblems(j string) []string {
	if !jobNamesEnvironment(j, "promote") {
		return []string{"a job reads the promote token without `environment: promote`"}
	}
	return nil
}

// The promote token can push workflow files to main, so it may be read only by promote.yml, in a job that names the
// `promote` environment (limited to main in the repository settings).
func TestPromoteTokenOnlyInPromoteJob(t *testing.T) {
	texts := workflowTexts(t, ".github/workflows")
	if len(texts) == 0 {
		t.Skip("no workflows next to the tests")
	}
	for _, name := range sortedNames(texts) {
		for _, p := range secretProblems(name, texts[name], "OUTPOST_PROMOTE_TOKEN", map[string]bool{"promote.yml": true}, promoteJobProblems) {
			t.Errorf("%s: %s", name, p)
		}
	}
}

// GE-3: each hole the guards had, as a small workflow that must be reported.
func TestWorkflowGuardsSeeEveryForm(t *testing.T) {
	const signJob = `  sign:
    if: github.ref == 'refs/heads/main'
    environment: release
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1
        with:
          persist-credentials: false
          sparse-checkout: |
            .github/sign-release.sh
            cmd/outpost/release_sign.go
          sparse-checkout-cone-mode: false
      - run: sh .github/sign-release.sh
        env:
          OUTPOST_SIGNING_KEY: ${{ secrets.OUTPOST_SIGNING_KEY }}
`
	good := "on: push\njobs:\n" + signJob
	sign := func(name, text string) []string {
		return secretProblems(name, text, "OUTPOST_SIGNING_KEY", signingWorkflows, signingJobProblems)
	}
	if p := sign("build.yml", good); len(p) != 0 {
		t.Fatalf("test set-up: a correct signing job is reported: %v", p)
	}
	for what, text := range map[string]string{
		"a job with a digit and underscore in its name, after the signing job": good + "  sign_arm64:\n    steps:\n      - run: echo ${{ secrets.OUTPOST_SIGNING_KEY }}\n",
		"the key read with brackets in a second job":                           good + "  other:\n    steps:\n      - run: echo ${{ secrets['OUTPOST_SIGNING_KEY'] }}\n",
		"every secret as JSON":                  good + "  other:\n    steps:\n      - run: echo '${{ toJSON(secrets) }}'\n",
		"secrets handed to a reusable workflow": good + "  other:\n    uses: ./.github/workflows/x.yml\n    secrets: inherit\n",
		"a computed secret name":                good + "  other:\n    steps:\n      - run: echo ${{ secrets[matrix.key] }}\n",
		"the environment only in a comment":     strings.Replace(good, "    environment: release\n", "    # environment: release\n", 1),
		"the key in a workflow-level env":       "on: push\nenv:\n  K: ${{ secrets.OUTPOST_SIGNING_KEY }}\njobs:\n  build:\n    steps:\n      - run: go test ./...\n",
	} {
		if len(sign("build.yml", text)) == 0 {
			t.Errorf("not reported: %s", what)
		}
	}
	// A workflow that may not sign, also when its file ends in .yaml or spells the secret another way.
	for _, text := range []string{"${{ secrets.OUTPOST_SIGNING_KEY }}", "${{ secrets['OUTPOST_SIGNING_KEY'] }}", `${{ secrets[ "outpost_signing_key" ] }}`, "${{ toJSON(secrets) }}"} {
		if len(sign("x.yaml", "on: push\njobs:\n  a:\n    steps:\n      - run: echo "+text+"\n")) == 0 {
			t.Errorf("not reported in another workflow: %s", text)
		}
	}
	if p := sign("ci.yml", "on: push\njobs:\n  a:\n    steps:\n      - run: echo ${{ secrets.OTHER }}\n"); len(p) != 0 {
		t.Errorf("a workflow with another secret is reported: %v", p)
	}
	// The promote token: the environment must be on the job that reads it, not just somewhere in the file.
	promote := func(text string) []string {
		return secretProblems("promote.yml", text, "OUTPOST_PROMOTE_TOKEN", map[string]bool{"promote.yml": true}, promoteJobProblems)
	}
	ok := "on: push\njobs:\n  promote:\n    environment: promote\n    steps:\n      - run: echo ${{ secrets.OUTPOST_PROMOTE_TOKEN }}\n"
	if p := promote(ok); len(p) != 0 {
		t.Fatalf("test set-up: a correct promote job is reported: %v", p)
	}
	if len(promote(ok+"  second:\n    steps:\n      - run: echo ${{ secrets.OUTPOST_PROMOTE_TOKEN }}\n")) == 0 {
		t.Error("not reported: a second job in promote.yml reads the token without the environment")
	}
	// Pinning: both file endings are read, and a quoted or tagged reference is seen.
	if got := unpinnedUses("    - uses: actions/checkout@v7\n    - uses: \"actions/setup-go@main\"\n    - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7\n    - uses: ./local\n"); len(got) != 2 {
		t.Errorf("unpinned actions: %v, want the two that name a tag or branch", got)
	}
	dir := t.TempDir()
	os.WriteFile(filepath.Join(dir, "a.yml"), []byte("a"), 0o644)
	os.WriteFile(filepath.Join(dir, "b.yaml"), []byte("b"), 0o644)
	rel, err := filepath.Rel(filepath.Join("..", ".."), dir)
	if err != nil {
		t.Skip("the temporary folder is on another drive")
	}
	if got := workflowTexts(t, filepath.ToSlash(rel)); len(got) != 2 || got["b.yaml"] != "b" {
		t.Errorf("workflow files read: %v, want a.yml and b.yaml", got)
	}
	if names, _ := workflowJobs("jobs:\n  build2:\n    x: 1\n  sign_arm: # note\n    y: 2\n  Third-One:\n    z: 3\n"); strings.Join(names, " ") != "build2 sign_arm Third-One" {
		t.Errorf("jobs: %v", names)
	}
}

// The build job runs the commit's code, so it must have no environment and no secrets, and must only make a
// draft release; the sign job publishes it.
func TestBuildJobHasNoSecrets(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/build.yml")
	if err != nil {
		t.Skip("no workflows next to the tests")
	}
	names, jobs := workflowJobs(string(b))
	if len(names) != 2 || names[0] != "build" || names[1] != "sign" {
		t.Fatalf("build.yml should have the jobs build and sign, got %v", names)
	}
	build, sign := jobs[0], jobs[1]
	if strings.Contains(build, "environment:") || regexp.MustCompile(`(?i)\bsecrets\b\s*[.\[:)]`).MatchString(build) {
		t.Error("the build job runs the commit's code: no environment and no secrets")
	}
	if !strings.Contains(build, "--draft") || strings.Contains(build, "--draft=false") {
		t.Error("the build job may only make a draft release")
	}
	if !strings.Contains(build, "sums: ${{ steps.draft.outputs.sums }}") || !strings.Contains(sign, "needs.build.outputs.sums") {
		t.Error("the build job must pass its checksums to the sign job as an output")
	}
	if !strings.Contains(sign, "needs: build") {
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

// SC-2: a job that builds or runs somebody else's code (llama.cpp) can only read this repository, and no step of it
// holds the token: a program left running by one step can read the next one's environment.
func TestLlamaCompatBuildCannotWrite(t *testing.T) {
	text, ok := workflowTexts(t, ".github/workflows")["llama-compat.yml"]
	if !ok {
		t.Skip("no workflows next to the tests")
	}
	names, blocks := workflowJobs(text)
	found := 0
	for i, j := range blocks {
		if !strings.Contains(j, "git clone") && !strings.Contains(j, "cmake --build") && !strings.Contains(j, "llama-server --version") {
			continue
		}
		found++
		if !regexp.MustCompile(`(?m)^    permissions:\n      contents: read\n    [a-z]`).MatchString(j) {
			t.Errorf("job %s runs llama.cpp's code without `permissions: contents: read` only", names[i])
		}
		if strings.Contains(j, "github.token") || strings.Contains(j, "GITHUB_TOKEN") || strings.Contains(j, "secrets.") {
			t.Errorf("job %s runs llama.cpp's code and is given a token", names[i])
		}
	}
	if found != 1 {
		t.Errorf("%d jobs build llama.cpp, expected 1", found)
	}
}
