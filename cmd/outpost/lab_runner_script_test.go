package main

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// SC-3: the macOS lab runner setup runs as root and is run again on a machine where jobs have already written to
// the runner account's home. Whatever lies in there may only be touched and run as that account.
func TestMacRunnerSetupLeavesTheRunnersHomeToTheRunner(t *testing.T) {
	b, err := os.ReadFile("../../scripts/lab-runner-setup-macos.sh")
	if err != nil {
		t.Fatal(err)
	}
	inHome := regexp.MustCompile(`\$(TOOLS|RDIR|CONF)\b`)
	fine := regexp.MustCompile(`^(#|(RHOME|RDIR|TOOLS|CONF)=|echo |die |\|\| die |<|\(cd "\$RDIR" && sudo -u "\$RUSER" )`)
	runs := regexp.MustCompile(`(^|as_runner |\$\()"\$TOOLS/`)
	checked := 0
	for i, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if !inHome.MatchString(line) {
			continue
		}
		if runs.MatchString(line) {
			t.Errorf("line %d runs a program a job may have replaced, on the admin's terminal: %s", i+1, line)
		}
		if strings.HasPrefix(line, "echo ") && strings.Contains(line, `> "$`) {
			t.Errorf("line %d writes there as root: %s", i+1, line)
		}
		checked++
		if strings.Contains(line, "as_runner ") || strings.HasPrefix(line, "launchctl ") || fine.MatchString(line) {
			continue
		}
		t.Errorf("line %d touches the runner's home as root: %s", i+1, line)
	}
	if checked < 20 {
		t.Errorf("only %d lines looked at: were the variables renamed?", checked)
	}
	if strings.Contains(string(b), "chown -R") {
		t.Error("a recursive chown follows what a job put there (a hard link to a root-owned file)")
	}
}
