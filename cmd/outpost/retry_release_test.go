package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// A failed release build is run again once, only while main has not moved, and the workflow asks only for a first attempt.
func TestRetryReleaseScript(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the script runs on the Linux runners only")
	}
	script, err := filepath.Abs("../../.github/retry-release.sh")
	if err != nil {
		t.Fatal(err)
	}
	// A gh that answers from the environment and writes down every call that changes something.
	gh := `#!/bin/sh
case "$*" in
*"/commits/main"*) echo "$MAIN" ;;
*"--method"*|"workflow run"*) echo "$*" | head -n1 >> "$LOG" ;;
*"--jq .run_attempt"*) echo "$ATTEMPT" ;;
*"/actions/runs/"*) echo "$AFTER" ;;
*"/issues?"*) echo 7 ;;
esac
`
	for _, c := range []struct {
		name, main, attempt, after string
		fails                      bool
		calls                      []string
	}{
		{name: "passes the second time", main: "abc", attempt: "1", after: "2 completed success",
			calls: []string{"rerun-failed-jobs", "release-check.yml", "container.yml", "issues/7/comments", "state=closed"}},
		{name: "fails again", main: "abc", attempt: "1", after: "2 completed failure", fails: true, calls: []string{"rerun-failed-jobs"}},
		{name: "never ends", main: "abc", attempt: "1", after: "2 in_progress null", fails: true, calls: []string{"rerun-failed-jobs"}},
		{name: "main moved", main: "def", attempt: "1"},
		{name: "run again by hand meanwhile", main: "abc", attempt: "2"},
	} {
		dir := t.TempDir()
		log := filepath.Join(dir, "calls")
		if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(gh), 0o755); err != nil {
			t.Fatal(err)
		}
		cmd := exec.Command("sh", script, "42", "abc")
		cmd.Env = append(os.Environ(), "PATH="+dir+string(os.PathListSeparator)+os.Getenv("PATH"), "LOG="+log, "GITHUB_REPOSITORY=o/r",
			"GITHUB_STEP_SUMMARY=", "RETRY_WAIT=0", "MAIN="+c.main, "ATTEMPT="+c.attempt, "AFTER="+c.after)
		out, err := cmd.CombinedOutput()
		if (err != nil) != c.fails {
			t.Errorf("%s: %v\n%s", c.name, err, out)
		}
		b, _ := os.ReadFile(log)
		got := strings.Split(strings.TrimSpace(string(b)), "\n")
		if len(b) == 0 {
			got = nil
		}
		if len(got) != len(c.calls) {
			t.Errorf("%s: calls %q\n%s", c.name, got, out)
			continue
		}
		for i, want := range c.calls {
			if !strings.Contains(got[i], want) {
				t.Errorf("%s: call %d is %q, want %s", c.name, i, got[i], want)
			}
		}
	}
	wf, err := os.ReadFile("../../.github/workflows/retry-release.yml")
	if err != nil || !strings.Contains(string(wf), "github.event.workflow_run.run_attempt == 1") {
		t.Errorf("the retry workflow must act on a first attempt only: %v", err)
	}
}
