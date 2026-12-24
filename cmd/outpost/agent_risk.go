package main

// Risk flags for the agent's `run` tool (row 55b, an idea from Turnstone's
// tool-call risk check). A rule-based check, no model involved: it names the
// kind of risk in a command so the task's log shows it. By default nothing is
// blocked; the per-project policy (row 55c) decides what happens next.

import (
	"context"
	"fmt"
	"regexp"
	"strings"
	"unicode"
)

type riskRule struct {
	re  *regexp.Regexp
	why string
}

var riskRules = []riskRule{
	{regexp.MustCompile(`(?i)\b(curl|wget)\b[^|;&\n]*\|\s*(sudo\s+)?(ba|z|da)?sh\b`), "runs a download as a script"},
	{regexp.MustCompile(`(?i)\bcurl\b[^;&|\n]*(\s-d\b|\s--data\S*|\s-F\b|\s--form\b|\s-T\b|\s--upload-file\b)`), "sends data out (curl)"},
	{regexp.MustCompile(`(?i)\b(scp|sftp|rsync\s[^;&|\n]*\S+:|ssh|nc|ncat|netcat|telnet)\b`), "connects to another machine"},
	{regexp.MustCompile(`(?i)\bgit\s+push\b`), "pushes code out (git push)"},
	{regexp.MustCompile(`(?i)\bsudo\b`), "runs as an administrator (sudo)"},
	{regexp.MustCompile(`(?i)\b(printenv|env)\b\s*($|[;&|>])|\becho\s+["']?\$\{?[A-Za-z_]*(KEY|TOKEN|SECRET|PASSWORD)\b|/\.ssh\b|\.aws/credentials|\.netrc`), "reads secrets"},
	{regexp.MustCompile(`(?i)\brm\s+-[a-z]*r[a-z]*f?[a-z]*\s+(/|~|\.\.)(\s|$)`), "deletes outside the project"},
}

// commandRisks returns what is risky about a command, one phrase for each
// rule that matches; nil when it looks ordinary.
func commandRisks(command string) []string {
	var out []string
	for _, r := range riskRules {
		if r.re.MatchString(command) {
			out = append(out, r.why)
		}
	}
	return out
}

// commandDeclined is the tool result for a command the person (or an unattended run) did not approve.
const commandDeclined = "skipped: this command was not run because it was not approved. Do not repeat it; find another way, or say in your answer what you could not check."

const (
	runOptionYes = "Run it"
	runOptionNo  = "Skip it"
)

// normAgentCommands keeps only the known project settings.
func normAgentCommands(v string) string {
	switch v = strings.TrimSpace(v); v {
	case "ask_risky", "ask_all":
		return v
	}
	return ""
}

// agentCommandPolicy is the project's Agent commands setting ("" for no project or the default).
func (c *Controller) agentCommandPolicy(t *Task) string {
	p := c.getProject(t.ProjectID)
	if p == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.AgentCommands
}

// needsApproval says whether the project's policy wants a person to approve this command first.
func needsApproval(policy string, risks []string) bool {
	return policy == "ask_all" || (policy == "ask_risky" && len(risks) > 0)
}

// commandToApprove is a command as the person sees it before saying yes: all of it, or for a very long one
// its start and end with how much is between them.
func commandToApprove(command string) string {
	const head, tail = 6000, 2000
	var seen strings.Builder
	for _, r := range strings.TrimSpace(command) {
		if r != '\n' && r != '\t' && !unicode.IsPrint(r) { // a carriage return or a text-direction mark can make it read as another command
			fmt.Fprintf(&seen, "[U+%04X]", r)
			continue
		}
		seen.WriteRune(r)
	}
	command = seen.String()
	if len(command) <= head+tail {
		return command
	}
	a, b := cutRune(command, head), cutRune(command, len(command)-tail)
	return command[:a] + fmt.Sprintf("\n\n[%s characters in the middle are not shown here]\n\n", commaInt(b-a)) + command[b:]
}

// commandLine is a command for the log: its first line, and how many lines follow.
func commandLine(command string, max int) string {
	s := firstLine(command, max)
	if n := strings.Count(strings.TrimSpace(command), "\n"); n > 0 {
		s += fmt.Sprintf(" (and %s)", countOf(n, "more line"))
	}
	return s
}

// mayRun applies the project's Agent commands policy: it asks in the task thread
// when the policy says so and reports whether the command may run. A scheduled
// run nobody watches gets the unattended answer, which counts as no.
func (a *agentRun) mayRun(ctx context.Context, command string, risks []string) bool {
	if !needsApproval(a.c.agentCommandPolicy(a.t), risks) {
		return true
	}
	q := "Run this command on a build node?\n\n" + commandToApprove(command)
	if len(risks) > 0 {
		q = "Risky command (" + strings.Join(risks, "; ") + "). Run it on a build node?\n\n" + commandToApprove(command)
	}
	ans, err := a.ask(ctx, q, []string{runOptionYes, runOptionNo})
	return err == nil && ans == runOptionYes
}
