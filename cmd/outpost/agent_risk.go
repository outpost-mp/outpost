package main

// Risk flags for the agent's `run` tool (row 55b, an idea from Turnstone's
// tool-call risk check). A rule-based check, no model involved: it names the
// kind of risk in a command so the task's log shows it. By default nothing is
// blocked; the per-project policy (row 55c) decides what happens next.

import "regexp"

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
