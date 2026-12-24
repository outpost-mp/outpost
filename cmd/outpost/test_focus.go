package main

// Test output for the fixer: a small model fixes one failure well and five badly. When the output is
// long, failureFocus picks out the first failing test's block and the runner's summary line so the
// fix round can name "this one first". Runners it knows: pytest, unittest, go test, jest, cargo test.
// Output it does not recognise gets no focus (the full output is shown as before).

import "strings"

const (
	focusMaxLines = 60
	focusMaxChars = 4000
)

// failureFocus returns the first failure's block (at most focusMaxLines lines) plus the summary line,
// or "" when the output is short or the runner is not recognised.
func failureFocus(output string) string {
	lines := strings.Split(strings.TrimSpace(output), "\n")
	if len(lines) <= focusMaxLines {
		return ""
	}
	start, summary := -1, ""
	isStart := func(l string) bool {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "--- FAIL:"): // go test
			return true
		case strings.HasPrefix(t, "FAIL: ") || strings.HasPrefix(t, "ERROR: "): // unittest
			return true
		case strings.HasPrefix(t, "___") && strings.HasSuffix(t, "___") && len(t) > 6: // pytest
			return true
		case strings.HasPrefix(t, "● ") && !strings.Contains(t, "Console"): // jest
			return true
		case strings.HasPrefix(t, "---- ") && strings.HasSuffix(t, " stdout ----"): // cargo
			return true
		}
		return false
	}
	isSummary := func(l string) bool {
		t := strings.TrimSpace(l)
		switch {
		case strings.HasPrefix(t, "FAIL\t") || t == "FAIL": // go test
			return true
		case strings.HasPrefix(t, "FAILED ("): // unittest
			return true
		case strings.HasPrefix(t, "=") && strings.Contains(t, " failed") && strings.HasSuffix(t, "="): // pytest
			return true
		case strings.HasPrefix(t, "Tests:") && strings.Contains(t, "failed"): // jest
			return true
		case strings.HasPrefix(t, "test result: FAILED"): // cargo
			return true
		}
		return false
	}
	for i, l := range lines {
		if start < 0 && isStart(l) {
			start = i
		}
		if isSummary(l) {
			summary = strings.TrimSpace(l)
		}
	}
	if start < 0 {
		return ""
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	end := start + 1
	for end < len(lines) && end-start < focusMaxLines {
		// the next failure begins; a nested one ("    --- FAIL: TestA/sub") belongs to this block
		if isStart(lines[end]) && indent(lines[end]) <= indent(lines[start]) {
			break
		}
		end++
	}
	out := strings.TrimRight(strings.Join(lines[start:end], "\n"), "\n")
	if len(out) > focusMaxChars {
		out = clipBytes(out, focusMaxChars) + "…"
	}
	if summary != "" {
		out += "\n…\n" + summary
	}
	return out
}

// withFocus puts the first failure above the (clipped) test output, when there is one to show.
func withFocus(full, shown string) string {
	f := failureFocus(full)
	if f == "" {
		return shown
	}
	return "First failure (fix this one first; the rest of the output follows):\n" + f + "\n\nFull test output:\n" + shown
}
