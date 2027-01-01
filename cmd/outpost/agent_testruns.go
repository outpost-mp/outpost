package main

import (
	"context"
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
)

// agentTestRuns times its limit for one test command is what an agent's test commands may take in all outside its
// working time, so it cannot run long tests without end.
const agentTestRuns = 3

// agentTestLimit is how long one test command of an agent may take: as long as the project's tests, and never less than
// any other command gets.
func (t *Task) agentTestLimit() time.Duration { return max(t.testLimit(), agentRunLimit) }

func (t *Task) agentTestBudget() time.Duration { return agentTestRuns * t.agentTestLimit() }

// commandLimit is how long the agent's next command may run. apart says that its time is not working time. Where ctx ends
// at a set time (the tries after the first have one hour together), a test command leaves room for the rest of the agent's
// work and for the test run that judges it.
func (a *agentRun) commandLimit(ctx context.Context, isTest bool) (limit time.Duration, apart bool) {
	working := a.limit - a.active
	if isTest {
		limit = min(a.t.agentTestLimit(), a.t.agentTestBudget()-a.testTime)
		if end, ok := ctx.Deadline(); ok {
			limit = min(limit, time.Until(end)-working-a.t.testLimit())
		}
		if limit >= agentRunLimit {
			return limit, true
		}
	}
	return max(min(agentRunLimit, working), 10*time.Second), false
}

// runLimitsNote tells an agent how long its commands may take.
func (t *Task) runLimitsNote() string {
	mins := func(d time.Duration) string { return countOf(int(d/time.Minute), "minute") }
	other := mins(agentRunLimit)
	return "A command of yours is stopped after " + other + ". One that runs the project's tests, all of them or some, may take up to " + mins(t.agentTestLimit()) +
		", and its time does not count towards your time limit. Your test commands have " + mins(t.agentTestBudget()) + " in all; after that they are stopped after " + other + " like any other command, and their time counts.\n"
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

// ---------- which commands run tests ----------

var (
	// testScriptRe finds "test" as a word of its own in the name of a script, a make target or an npm script, so not in
	// "latest" or "contest".
	testScriptRe = regexp.MustCompile(`(?i)(^|[_.:-])tests?($|[_.:-])`)
	// testArgRe matches an argument that tells a script to test.
	testArgRe = regexp.MustCompile(`(?i)^(tests?|check)([:_-].*)?$`)
	// gradleTestRe matches the Gradle tasks that test, as in ":app:testDebugUnitTest".
	gradleTestRe = regexp.MustCompile(`(^|:)(test([A-Z]\w*)?|check|\w+Test)$`)
	// checkScriptRe matches a script that checks something: a test when the test command runs it.
	checkScriptRe = regexp.MustCompile(`(?i)(^|[_.-])check($|[_.-])`)
	redirectRe    = regexp.MustCompile(`^[0-9]*>|^<`)
	digitsRe      = regexp.MustCompile(`^[0-9]+$`)
)

// testPrograms do nothing but run tests.
var testPrograms = progSet("pytest py.test nosetests nose2 tox nox stestr behave jest vitest mocha ava jasmine ctest rspec cucumber phpunit pest gotestsum bats prove busted")

// testCommands are the programs that run tests when their first argument that is no option is one of these words.
var testCommands = map[string]map[string]bool{
	"go": progSet("test"), "dotnet": progSet("test vstest"), "deno": progSet("test"), "cargo": progSet("test t nextest"),
	"swift": progSet("test"), "mix": progSet("test"), "bazel": progSet("test"), "bazelisk": progSet("test"), "flutter": progSet("test"),
	"dart": progSet("test"), "stack": progSet("test"), "cabal": progSet("test"), "meson": progSet("test"), "hatch": progSet("test"),
	"composer": progSet("test"), "rails": progSet("test spec"), "playwright": progSet("test"), "cypress": progSet("run"), "ng": progSet("test"),
	"karma": progSet("start run"), "crystal": progSet("spec"), "gleam": progSet("test"),
}

// testTargets are the programs that run tests when any of their arguments is one of these words: their targets come in any
// number and order.
var testTargets = map[string]map[string]bool{
	"make": progSet("check"), "gmake": progSet("check"), "just": progSet("check"), "task": nil, "ninja": progSet("check"), "cmake": progSet("check"),
	"rake": progSet("spec"), "mvn": progSet("verify integration-test"), "mvnw": progSet("verify integration-test"), "sbt": progSet("testOnly testQuick"),
	"lein": nil, "zig": nil, "nx": nil, "turbo": nil, "lerna": nil,
}

var (
	scriptRunners = progSet("sh bash zsh dash python python3 py node ruby perl php pwsh powershell")
	npmPrograms   = progSet("npm yarn pnpm bun")
	// wrappers start the program named after them.
	wrappers = progSet("env time nice nohup stdbuf xvfb-run timeout sudo exec command uv poetry bundle pipenv pdm coverage npx bunx pnpx")
	// shellWordsBefore stand before a command of a shell script.
	shellWordsBefore = progSet("if then elif else while until do ! &")
	// shortPrograms end at once: one that is also a part of the test command does not make a command a test.
	shortPrograms = progSet("cd pushd popd export set unset source . mkdir rm cp mv ln touch chmod echo printf true false : sleep ls cat head tail grep find test [")
	// optionsWithValue are followed by a word that is not what the program is to do.
	optionsWithValue = progSet("-C --prefix --dir --cwd -w --workspace -F --filter --project --manifest-path -s --signal -k --kill-after -u --unset --with --group --extra --package")
)

func progSet(s string) map[string]bool {
	set := map[string]bool{}
	for _, w := range strings.Fields(s) {
		set[w] = true
	}
	return set
}

// commandRunsTests says whether command runs the project's tests, all of them or some: the test command or a part of it
// that tests, a program known to run tests, or a script, make target or npm script with "test" in its name. What it takes
// for a test may run for the project's whole test time, so a name alone must say it clearly.
func commandRunsTests(command, testCmd string) bool {
	if testCmd == "" {
		return false
	}
	run, own := commandSteps(command), commandSteps(testCmd)
	same := func(a, b []string) bool { return slices.Equal(a, b) }
	for i := 0; len(own) > 0 && i+len(own) <= len(run); i++ {
		if slices.EqualFunc(run[i:i+len(own)], own, same) {
			return true // the whole test command as it is
		}
	}
	// The parts of it that test; where none can be told apart, all that can take long.
	tests := slices.DeleteFunc(slices.Clone(own), func(s []string) bool {
		return !isTestStep(s) && !hasTestArg(s) && !checkScriptRe.MatchString(path.Base(stepTarget(s)))
	})
	if len(tests) == 0 {
		tests = slices.DeleteFunc(slices.Clone(own), func(s []string) bool { return shortPrograms[programName(s[0])] })
	}
	return slices.ContainsFunc(run, func(step []string) bool {
		return isTestStep(step) || slices.ContainsFunc(tests, func(t []string) bool {
			// "manage.py test" does not make "manage.py runserver" a test.
			target := stepTarget(t)
			return slices.Equal(t, step) || target != "" && target == stepTarget(step) && (!hasTestArg(t) || hasTestArg(step))
		})
	})
}

// commandSteps are the commands of a command line, each as its words without quotes, redirections and what stands before
// the program. What "sh -c" is given is taken apart too (commandWords).
func commandSteps(cmd string) (steps [][]string) {
	for _, words := range commandWords(cmd) {
		var step []string
		for i := 0; i < len(words); i++ {
			if at := redirectRe.FindString(words[i]); at != "" {
				if at == words[i] { // the file is the next word
					i++
				}
				continue
			}
			step = append(step, strings.Trim(words[i], `"'`))
		}
		if step = withoutWrappers(step); len(step) > 0 && !(len(step) == 1 && digitsRe.MatchString(step[0])) { // the 1 of "2>&1"
			steps = append(steps, step)
		}
	}
	return steps
}

// withoutWrappers drops what stands before the program of a step: variables, words of the shell, and programs that only
// start another one, with their options.
func withoutWrappers(words []string) []string {
	for len(words) > 0 {
		switch {
		case envAssign.MatchString(words[0]), shellWordsBefore[words[0]]:
			words = words[1:]
		case wrappers[programName(words[0])]:
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0], "-") || envAssign.MatchString(words[0]) || words[0] == "run" || words[0] == "exec" || words[0] != "" && words[0][0] >= '0' && words[0][0] <= '9') {
				if optionsWithValue[words[0]] && len(words) > 1 {
					words = words[1:]
				}
				words = words[1:]
			}
		default:
			return words
		}
	}
	return nil
}

// programName is the name of a program without its folder and a Windows ending.
func programName(word string) string {
	name := strings.ToLower(path.Base(strings.ReplaceAll(word, `\`, "/")))
	for _, end := range []string{".exe", ".cmd", ".bat"} {
		name = strings.TrimSuffix(name, end)
	}
	return name
}

// plainArgs are the arguments that are no options, nor the value of one.
func plainArgs(args []string) (plain []string) {
	for i := 0; i < len(args); i++ {
		switch {
		case optionsWithValue[args[i]]:
			i++
		case args[i] != "" && !strings.HasPrefix(args[i], "-") && !strings.HasPrefix(args[i], "+"): // cargo +nightly
			plain = append(plain, args[i])
		}
	}
	return plain
}

// isTestStep says whether one command runs tests, by its program or the name of what it runs.
func isTestStep(step []string) bool {
	name, args := programName(step[0]), step[1:]
	plain := plainArgs(args)
	first := ""
	if len(plain) > 0 {
		first = plain[0]
	}
	words, hasTargets := testTargets[name]
	switch {
	case testPrograms[name]:
		return true
	case testCommands[name] != nil:
		return testCommands[name][first]
	case hasTargets:
		return slices.ContainsFunc(plain, func(a string) bool { return words[a] || testScriptRe.MatchString(a) && !strings.Contains(a, "=") })
	case name == "gradle" || name == "gradlew":
		return slices.Contains(args, "--tests") || slices.ContainsFunc(plain, gradleTestRe.MatchString)
	case npmPrograms[name]:
		if first == "workspace" && len(plain) > 2 {
			plain = plain[2:]
		}
		if len(plain) > 1 && (plain[0] == "run" || plain[0] == "run-script" || plain[0] == "exec") {
			plain = plain[1:]
		}
		return len(plain) > 0 && (plain[0] == "t" || testScriptRe.MatchString(plain[0]) || testPrograms[plain[0]] ||
			plain[0] == "playwright" && slices.Contains(plain, "test"))
	case name == "node" && slices.Contains(args, "--test"):
		return true
	case scriptRunners[name]:
		if i := slices.Index(args, "-m"); i >= 0 && i+1 < len(args) {
			return args[i+1] == "unittest" || testPrograms[args[i+1]] || args[i+1] == "coverage" && slices.ContainsFunc(args[i+2:], func(a string) bool { return a == "unittest" || testPrograms[a] }) || testScriptRe.MatchString(args[i+1])
		}
	}
	target := stepTarget(step)
	if target == "" {
		return false
	}
	if isTestFilePath(target) || testScriptRe.MatchString(path.Base(target)) {
		return true
	}
	// "check" alone says little (check-links.sh), in a folder of tests it does.
	if dir := "/" + path.Dir(target) + "/"; strings.Contains(path.Base(target), "check") && (strings.Contains(dir, "/testing/") || strings.Contains(dir, "/tests/") || strings.Contains(dir, "/test/")) {
		return true
	}
	// "manage.py test", "run_all.sh test"
	at := slices.IndexFunc(step, func(w string) bool { return cleanTarget(w) == target })
	return at >= 0 && at+1 < len(step) && (step[at+1] == "test" || step[at+1] == "tests")
}

// hasTestArg says whether an argument behind what a step runs tells it to test.
func hasTestArg(step []string) bool {
	target := stepTarget(step)
	return slices.ContainsFunc(step[1:], func(w string) bool { return cleanTarget(w) != target && testArgRe.MatchString(w) })
}

func cleanTarget(w string) string { return path.Clean(strings.ReplaceAll(w, `\`, "/")) }

// stepTarget is the script a step runs, or the make target or npm script behind the name of its program. "" when it is
// neither.
func stepTarget(step []string) string {
	name, plain := programName(step[0]), plainArgs(step[1:])
	_, hasTargets := testTargets[name]
	switch {
	case scriptRunners[name]:
		if len(plain) > 0 && !slices.Contains(step, "-m") && !slices.Contains(step, "-c") && !slices.Contains(step, "-e") {
			return cleanTarget(plain[0])
		}
	case hasTargets && len(plain) > 0:
		return name + " " + plain[0]
	case npmPrograms[name] && len(plain) > 1 && plain[0] == "run":
		return name + " " + plain[1]
	case hasTargets || npmPrograms[name] || testCommands[name] != nil || name == "gradle" || name == "gradlew":
	case strings.ContainsAny(step[0], `/\`):
		return cleanTarget(step[0])
	}
	return ""
}
