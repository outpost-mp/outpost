package main

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// agentTestRuns times the test limit is what an agent's test commands may take in all
// outside its working time, so it cannot run long tests without end.
const agentTestRuns = 3

func (t *Task) agentTestBudget() time.Duration {
	return agentTestRuns * t.testLimit()
}

// commandLimit is how long the agent's next command may run. apart says that its time
// is not working time.
func (a *agentRun) commandLimit(isTest bool) (limit time.Duration, apart bool) {
	if isTest {
		full := a.t.testLimit()
		if left := a.t.agentTestBudget() - a.testTime; left >= min(full, agentRunLimit) {
			return min(full, left), true
		}
	}
	return max(min(agentRunLimit, a.limit-a.active), 10*time.Second), false
}

func (t *Task) runLimitsNote() string {
	return "A command of yours is stopped after " + countOf(int(agentRunLimit/time.Minute), "minute") + ". One that runs the project's tests, all of them or some, may take up to " + countOf(int(t.testLimit()/time.Minute), "minute") + ", and its time does not count towards your time limit. Your test commands have " + countOf(int(t.agentTestBudget()/time.Minute), "minute") + " in all; after that they are stopped after " + countOf(int(agentRunLimit/time.Minute), "minute") + " like any other command, and their time counts.\n"
}

// testCommandFor is the command that tests the plan's work, without the format check: the project's own, else the
// plan's, else for a fallback plan the usual one of such a project.
func (c *Controller) testCommandFor(t *Task, plan *Plan) string {
	cmd := firstNonEmpty(c.ownTestCommand(t, plan), strings.TrimSpace(plan.TestCommand))
	if cmd == "" && plan.Fallback && !plan.TestEdited {
		cmd = usualTestCommand(t.repoDir())
	}
	return cmd
}

// agentTestCommand is testCommandFor the task's plan as it is now, "" without one.
func (c *Controller) agentTestCommand(t *Task) string {
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil {
		return ""
	}
	return c.testCommandFor(t, plan)
}

// testArgRe matches an argument that tells a script to test.
var testArgRe = regexp.MustCompile(`(?i)^(tests?|check)([:_-].*)?$`)

// hasTestArg says whether an argument of the segment, other than the script itself, tells it to test.
func hasTestArg(segment string) bool {
	words, target := segmentWords(segment), getSegmentTarget(segment)
	return len(words) > 1 && slices.ContainsFunc(words[1:], func(w string) bool { return w != target && testArgRe.MatchString(w) })
}

// isTestSegment says whether a part of the test command is itself a test, not a step before it such as a build.
func isTestSegment(segment string) bool {
	target := getSegmentTarget(segment)
	return isTestRunner(segment) || hasTestArg(segment) ||
		target != "" && (isTestFilePath(target) || testScriptRe.MatchString(path.Base(target)))
}

// testScriptRe matches the file name of a script that runs tests or checks.
var testScriptRe = regexp.MustCompile(`(?i)(^|[_.-])(tests?|check)($|[_.-])`)

// commandRunsTests says whether command runs the project's tests, all of them or some.
func commandRunsTests(command, testCmd string) bool {
	if testCmd == "" {
		return false
	}
	run := testRunSegments(command)
	own := testRunSegments(testCmd)

	// The whole test command, as it is.
	for i := 0; len(own) > 0 && i+len(own) <= len(run); i++ {
		if slices.Equal(run[i:i+len(own)], own) {
			return true
		}
	}

	// The parts of it that test; all of them where none can be told apart.
	tests := slices.DeleteFunc(slices.Clone(own), func(s string) bool { return !isTestSegment(s) })
	if len(tests) == 0 {
		tests = own
	}

	for _, segment := range run {
		if isTestRunner(segment) {
			return true
		}
		target := getSegmentTarget(segment)
		if target == "" {
			continue
		}
		// A script the test command runs too, or one named as a test.
		// "manage.py test" does not make "manage.py runserver" a test.
		if slices.ContainsFunc(tests, func(s string) bool {
			return getSegmentTarget(s) == target && (!hasTestArg(s) || hasTestArg(segment))
		}) ||
			isTestFilePath(target) || testNameRe.MatchString(target) || testScriptRe.MatchString(path.Base(target)) {
			return true
		}
	}
	return false
}

// testRunSegments are the commands of a command line without their prefixes; what
// sh -c is given is taken apart too.
func testRunSegments(cmd string) []string {
	var out []string
	for _, segment := range shellSegments(cmd) {
		words := segmentWords(segment)
		if len(words) >= 3 && (words[0] == "sh" || words[0] == "bash") && words[1] == "-c" {
			out = append(out, testRunSegments(words[2])...)
			continue
		}
		out = append(out, stripPrefixes(segment))
	}
	return out
}

// shellSegments splits a shell command into segments at &&, ||, ;, | and newline,
// but not inside '...' or "...".
func shellSegments(cmd string) []string {
	var segments []string
	var current strings.Builder

	inSingleQuote := false
	inDoubleQuote := false

	for _, r := range cmd {
		switch {
		case !inSingleQuote && !inDoubleQuote && (r == '&' || r == '|' || r == ';' || r == '\n'):
			if current.Len() > 0 {
				segments = append(segments, strings.TrimSpace(current.String()))
				current.Reset()
			}
		case r == '\'' && !inDoubleQuote:
			inSingleQuote = !inSingleQuote
			current.WriteRune(r)
		case r == '"' && !inSingleQuote:
			inDoubleQuote = !inDoubleQuote
			current.WriteRune(r)
		default:
			current.WriteRune(r)
		}
	}

	if current.Len() > 0 {
		segments = append(segments, strings.TrimSpace(current.String()))
	}

	return segments
}

// segmentWords splits a command segment into words, respecting and removing quotes.
func segmentWords(segment string) []string {
	var words []string
	var current strings.Builder

	inSingleQuote := false
	inDoubleQuote := false

	for _, r := range segment {
		switch {
		case !inSingleQuote && !inDoubleQuote && (r == ' ' || r == '\t'):
			if current.Len() > 0 {
				words = append(words, current.String())
				current.Reset()
			}
		case r == '\'' && !inDoubleQuote:
			inSingleQuote = !inSingleQuote
		case r == '"' && !inSingleQuote:
			inDoubleQuote = !inDoubleQuote
		default:
			current.WriteRune(r)
		}
	}

	if current.Len() > 0 {
		words = append(words, current.String())
	}

	return words
}

// isTestRunner returns true if the command segment is a known test runner.
func isTestRunner(segment string) bool {
	words := segmentWords(segment)
	if len(words) == 0 {
		return false
	}
	args := words[1:]
	has := func(names ...string) bool {
		return slices.ContainsFunc(args, func(a string) bool { return slices.Contains(names, a) })
	}

	switch path.Base(words[0]) {
	case "pytest", "py.test", "jest", "vitest", "mocha", "ctest", "rspec", "phpunit":
		return true
	case "go", "dotnet", "deno", "bun":
		return has("test")
	case "cargo":
		return has("test", "nextest")
	case "make", "just":
		return has("test", "tests", "check")
	case "mvn":
		return has("test", "verify")
	case "gradle", "gradlew":
		return has("test", "check")
	case "node":
		return has("--test")
	case "python", "python3":
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "-m" && (args[i+1] == "pytest" || args[i+1] == "unittest") {
				return true
			}
		}
	case "npm", "yarn", "pnpm":
		if has("test", "t") {
			return true
		}
		for i := 0; i+1 < len(args); i++ {
			if args[i] == "run" && strings.Contains(args[i+1], "test") {
				return true
			}
		}
	}

	return false
}

// getSegmentTarget returns the script or make target a command segment runs, or "".
func getSegmentTarget(segment string) string {
	words := segmentWords(segment)
	if len(words) == 0 {
		return ""
	}

	switch path.Base(words[0]) {
	case "sh", "bash", "zsh", "python", "python3", "node", "ruby", "perl", "pwsh":
		// the first argument that is not an option and looks like a file
		for _, arg := range words[1:] {
			if !strings.HasPrefix(arg, "-") && strings.ContainsAny(arg, "/.") {
				return path.Clean(arg)
			}
		}
		return ""
	case "make", "just":
		for _, arg := range words[1:] {
			if !strings.HasPrefix(arg, "-") && arg != "" {
				return arg
			}
		}
	case "npm", "yarn", "pnpm":
		for i := 1; i+1 < len(words); i++ {
			if words[i] == "run" {
				return words[i+1]
			}
		}
	}

	if strings.Contains(words[0], "/") {
		return path.Clean(words[0])
	}
	return ""
}

// stripPrefixes removes common prefixes from a command segment.
func stripPrefixes(segment string) string {
	words := segmentWords(segment)

	// Leading '(' and '{', and environment variable assignments
	for len(words) > 0 && (words[0] == "(" || words[0] == "{" || strings.Contains(words[0], "=")) {
		words = words[1:]
	}

	// Common wrappers, with their options, time limits and "run" or "exec"
	wrappers := []string{"env", "time", "nice", "nohup", "stdbuf", "xvfb-run", "timeout", "uv", "poetry", "bundle", "npx"}
	for len(words) > 0 && slices.Contains(wrappers, words[0]) {
		words = words[1:]
		for len(words) > 0 && (words[0] == "run" || words[0] == "exec" || strings.Contains(words[0], "=") ||
			strings.HasPrefix(words[0], "-") || strings.IndexAny(words[0], "0123456789") == 0) {
			words = words[1:]
		}
	}

	return strings.Join(words, " ")
}
