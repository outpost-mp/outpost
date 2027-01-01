package main

// Test runs and fix rounds.
// Split out of tasks.go; see that file for the task model and overview.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

const fixSystem = `You are the lead engineer integrating code written by several small models. The project's tests fail. Find the cause and fix it. Change as few files as needed; you may also add missing files. When the output starts with "First failure", fix that failure first.

The tests describe the intended behaviour: fix the code to match them, and change a test only when the test itself is clearly wrong. If the output says a module or package is missing (ModuleNotFoundError, "Cannot find module", "no required module"), add it to requirements.txt or package.json (create the file if needed) instead of rewriting code to avoid it: the setup command installs from that file before every run. Installs you run yourself do not carry into the next test run.

If earlier fix rounds are listed and the tests still fail, their approach did not work; look for a different cause instead of repeating it.

` + fileFormatHelp + `
Output only the files you change or add, each one complete.

` + editFormatHelp + `
Use edit blocks, not a complete file, to change a file of more than about 150 lines and every file that is not shown in full.`

// errFixUnfinished: a node's model was cut off or stopped before it changed a file. That is not the planner
// finding nothing to fix, so the rounds that are left still run. A paid planner's round ends the fixing as before:
// another one costs money.
var errFixUnfinished = errors.New("the fix round ended before changing a file")

// maxFixSaid is how much of a round's closing words the next one and a follow-up are given.
const maxFixSaid = 600

// testAndFix runs the task's tests, lets the planner fix what fails, has a free task tried again another way when that
// does not help (tasks_tries.go), and finishes the task.
func (c *Controller) testAndFix(ctx context.Context, t *Task) {
	if err := c.resumeBest(t); err != nil { // the run before was cut off in a further try
		c.failTask(t, err)
		return
	}
	t.mu.Lock()
	plan := t.Plan
	t.Tries, t.TryBest, t.TestsEdited, t.TestsRewritten, t.testedBefore = nil, 0, nil, nil, nil
	t.mu.Unlock()
	tests, unread := t.roundTests() // before a fix round changes them
	end, err := c.testRounds(ctx, t, plan, nil)
	if end == endFailing && unread != nil {
		t.logf("warn", "Not trying another way: %s.", explainErr(unread))
	} else if end == endFailing {
		end, err = c.moreTries(ctx, t, plan, tests)
	}
	if ctx.Err() != nil {
		return
	}
	switch end {
	case endStopped:
		return
	case endBroken:
		c.failTask(t, err)
		return
	case endNoTests:
		c.finishWithoutTests(ctx, t)
		return
	case endPassed, endNoCommand:
		if !c.runBuild(ctx, t) {
			return
		}
	}
	c.finishTask(t)
}

// testRounds runs the tests with fix rounds in between until they pass or the rounds are used up. It sets the task's
// test status and leaves the ending to its caller. ref is set for a try after the first, which it must not cheat.
func (c *Controller) testRounds(ctx context.Context, t *Task, plan *Plan, ref *referee) (testsEnd, error) {
	// choose picks the command from the files as they are now. compileOnly: it is the stand-in that only builds the code.
	choose := func() (testCmd, fmtCmd, cmd string, compileOnly bool) {
		testCmd, fmtCmd = c.effectiveTestCommand(t, plan)
		cmd = testCmd
		if setup := c.setupCommand(t, plan); setup != "" && cmd != "" {
			cmd = setup + " && " + cmd
		}
		compileOnly = plan.Fallback && strings.TrimSpace(plan.TestCommand) == "" && c.ownTestCommand(t, plan) == "" &&
			usualTestCommand(t.repoDir()) == compileCheck
		return
	}
	testCmd, fmtCmd, cmd, compileOnly := choose()
	t.mu.Lock()
	t.CompileOnly, t.TestsNotRun, t.FixNote = false, false, "" // a report of an earlier run's last round no longer holds
	t.BeforeNote, t.beforeTold = "", ""
	t.mu.Unlock()
	if cmd == "" {
		t.mu.Lock()
		t.TestStatus = "skipped"
		t.mu.Unlock()
		t.logf("info", "The plan has no automated tests.")
		return endNoCommand, nil
	}
	if noTestsToRun(listRepo(t.repoDir()), cmd) {
		return endNoTests, nil
	}
	var history []string
	nodeRetries, plannerRetries := 0, 0
	challenged := false // one fix round was told to think again about the tests it changed
	// notRun is the status when the tests cannot be run now: tests that already failed stay failing.
	failed := false
	notRun := func() {
		t.mu.Lock()
		t.TestStatus, t.TestsNotRun = "skipped", true
		if failed {
			t.TestStatus = "failing"
		}
		t.mu.Unlock()
	}
	t.actClear()
	round, stuck := 0, false // stuck: a fix round that went on after a restart changed nothing
	// fix is one fix round. over is set when it ends the rounds. back is the question it goes on from (agent_keep.go).
	fix := func(said, output string, onlyOld bool, onlyOldReport string, back *keptAsk) (end testsEnd, over bool, err error) {
		if c.holdForProject(t) {
			return endStopped, true, nil
		}
		t.logf("warn", "%s; fix round %d of %d.", said, round+1, t.fixLimit())
		if !t.statusUnlessStopped(ctx, "fixing") {
			return endStopped, true, nil
		}
		t.actBegin(fmt.Sprintf("Fix round %d of %d: the planner is reading the failures", round+1, t.fixLimit()), "")
		if gone := agentSees(t.repoDir(), t.deletedFiles()); len(gone) > 0 {
			output += "\n(This change deleted " + someOf(gone) + ". What replaces them must behave the same; read_file still shows what they had.)"
		}
		t.mu.Lock()
		t.roundSaid = ""
		t.mu.Unlock()
		var testsWere map[string]string
		request := roundRequestText(t)
		if ref == nil && !askedTestsRe.MatchString(request) { // a later try's tests are the referee's to hold
			testsWere = t.testFilesNow()
			if back != nil && back.Tests != nil {
				testsWere = back.Tests
			}
		}
		t.mu.Lock()
		t.testsWere = testsWere
		t.mu.Unlock()
		changed, err := c.fixOnce(ctx, t, plan, withFormatNote(cmd, fmtCmd), output, history, round)
		if err != nil {
			switch {
			case errors.Is(err, errCancelled) || ctx.Err() != nil:
				return endStopped, true, nil
			case isNodeProblem(err) && c.waitPlannerBack(ctx, t, err, &plannerRetries):
				round--
				return 0, false, nil
			case ctx.Err() != nil: // stopped while it waited for the planner's node
				return endStopped, true, nil
			case errors.Is(err, errFixUnfinished) && round+1 < t.fixLimit():
				t.mu.Lock()
				t.FixRounds++
				said := t.roundSaid
				t.mu.Unlock()
				history = append(history, fmt.Sprintf("round %d changed nothing: it was stopped or cut off first, so think briefly and change the file early", round+1)+roundReport(said))
				t.actEnd("warn", fmt.Sprintf("Fix round %d ended before changing a file", round+1))
				t.logf("warn", "Fix round %d ended before changing a file; going on to the next round.", round+1)
				return 0, false, nil
			case errors.Is(err, errFixUnfinished): // the last round: nothing left to try
			default:
				return endBroken, true, err
			}
		}
		if len(changed) == 0 && onlyOld { // the round looked and found nothing of this task's to fix
			t.mu.Lock()
			t.TestStatus = "passed"
			t.BeforeNote = onlyOldReport
			t.mu.Unlock()
			t.actEnd("ok", fmt.Sprintf("Fix round %d: nothing of this task's to fix", round+1))
			t.logf("warn", "%s", onlyOldReport)
			return endPassed, true, nil
		}
		if len(changed) == 0 && back != nil { // whether an old failure is all that is left, only the tests can say now
			stuck = true
			t.actEnd("bad", fmt.Sprintf("Fix round %d: no file was changed", round+1))
			return 0, false, nil
		}
		if len(changed) == 0 {
			t.mu.Lock()
			t.TestStatus = "failing"
			t.mu.Unlock()
			t.actEnd("bad", fmt.Sprintf("Fix round %d: no file was changed", round+1))
			t.logf("warn", "Fix round %d changed no file. The result is available with the failing tests.", round+1)
			return endFailing, true, nil
		}
		t.mu.Lock()
		t.FixRounds++
		said = t.roundSaid
		t.mu.Unlock()
		history = append(history, fmt.Sprintf("round %d changed %s", round+1, strings.Join(changed, ", "))+roundReport(said))
		t.actEnd("ok", fmt.Sprintf("Fix round %d changed %s", round+1, strings.Join(changed, ", ")))
		t.logf("info", "Fix round %d changed: %s", round+1, strings.Join(changed, ", "))
		if tests := changedTests(changed); len(tests) > 0 {
			t.logf("warn", "Fix round %d also changed tests (%s). Check that they still expect what you asked for.", round+1, strings.Join(tests, ", "))
		}
		rewritten, what := t.rewrittenTests(testsWere, changed, request)
		if len(rewritten) == 0 {
			return 0, false, nil
		}
		// A weak model bends the tests to fit its code. They are put back once, on a free planner only: a paid one's round
		// costs money. The same change made again stands, as a test can be wrong.
		if !challenged && !t.cloudPlanner() {
			challenged = true
			for _, f := range rewritten {
				if err := t.writeFile(f, testsWere[f]); err != nil {
					return endBroken, true, err
				}
			}
			history[len(history)-1] += fmt.Sprintf(". It also changed what the tests expect (%s). Those tests were put back. Fix the code, not the tests. Change an expected value only if what the user asked for shows that the old one is wrong", what)
			t.logf("warn", "Fix round %d changed what the tests expect (%s). They are put back, to see whether the code can be fixed instead.", round+1, someOf(rewritten))
			round-- // the round does not count; this happens once
			return 0, false, nil
		}
		t.mu.Lock()
		for _, f := range rewritten {
			if !slices.Contains(t.TestsRewritten, f) {
				t.TestsRewritten = append(t.TestsRewritten, f)
			}
		}
		t.mu.Unlock()
		return 0, false, nil
	}
	for ; ; round++ {
		if ctx.Err() != nil || c.holdForProject(t) {
			return endStopped, nil
		}
		if back := t.keptFor(keepFix); back != nil && ref == nil && c.agentEnabled() {
			// Its agent asked something, and the controller or the planner's node was away since: it goes on from there. The
			// tests would only say again what it was told, or pass on work it has not finished.
			round, failed = back.Fix, true
			t.mu.Lock()
			output := t.TestOutput
			t.mu.Unlock()
			if end, over, err := fix("Going on from the open question", output, false, "", back); over {
				return end, err
			}
			continue
		}
		if compileOnly {
			testCmd, fmtCmd, cmd, compileOnly = choose() // a fix round may have added the first tests
		}
		execs := c.execNodesFor(t)
		if len(execs) == 0 {
			notRun()
			t.logf("warn", "%s To have tests run, turn on Allow commands for a node on the Nodes page.", c.noExecNote(t, "the tests were not run"))
			return endNotRun, nil
		}
		capable, missing := c.nodesForCommand(ctx, t, execs, cmd)
		if ctx.Err() != nil {
			return endStopped, nil // stopped during the install: the task is cancelled, not done
		}
		if len(capable) == 0 {
			notRun()
			t.logf("warn", "No node that runs commands has %s, so the tests were not run. Install it on a node (Go can be installed from the Nodes page: the node's All settings, Commands).", missing)
			return endNotRun, nil
		}
		execs = capable
		node := c.leastBusyFrom(execs, round)
		if !t.statusUnlessStopped(ctx, "testing") {
			return endStopped, nil
		}
		doing, what := "Running the tests", "Running tests"
		if compileOnly {
			doing, what = "Checking that the code compiles", "Checking that the code compiles"
		}
		t.actBegin(fmt.Sprintf("%s: %s", doing, firstLine(cmd, 100)), node)
		t.logf("info", "%s on %s: %s", what, c.nodeLabel(node), cmd)
		inputs, srcs, skipped := repoJobInputs(t.repoDir())
		if len(skipped) > 0 {
			t.logf("warn", "Not sent to the test node (over the 2 GiB limit): %s", strings.Join(skipped, ", "))
		}
		began := time.Now()
		done := t.testUnderWay(t.testLimit())
		out, res, err := c.runExecJobFiles(ctx, node, c.setupArgv(node, c.ownSetupCommand(t, plan) != "", c.setupCommand(t, plan), testCmd), inputs, srcs, nil, t.Title+" · tests", t.testLimit())
		done()
		status := ""
		if res != nil {
			status = res.Status
		}
		if errors.Is(err, errCancelled) || ctx.Err() != nil {
			return endStopped, nil
		}
		if err != nil && isNodeProblem(err) && nodeRetries < 2 {
			// The node stopped (paused from its tray, went offline): run the same
			// round again, on another node if one is free, without using up a fix round.
			nodeRetries++
			t.actEnd("warn", fmt.Sprintf("%s stopped during the tests; running them again", c.nodeLabel(node)))
			t.logf("warn", "%s stopped running the tests (%v); trying again.", c.nodeLabel(node), err)
			c.coolDown(node, 15*time.Second)
			round--
			select {
			case <-ctx.Done():
				return endStopped, nil
			case <-time.After(3 * time.Second):
			}
			continue
		}
		if err == nil || status == "timed_out" {
			t.mu.Lock()
			t.testTook = time.Since(began)
			t.mu.Unlock()
			nodeRetries = 0 // the limit is for one run of the tests, not for the whole task
		}
		var output string
		passed, timedOut := false, ""
		switch {
		case err != nil && status == "timed_out":
			limit := countOf(int(t.testLimit()/time.Minute), "minute")
			output = "The test command timed out after " + limit + "." + printedBefore(out, 11000)
			timedOut = "The tests timed out after " + limit
			t.actEnd("bad", timedOut)
		case err != nil:
			t.actEnd("bad", "Could not run the tests: "+firstLine(err.Error(), 120))
			t.logf("warn", "Could not run the tests: %v", err)
			notRun()
			return endNotRun, nil
		default:
			output = strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail)
			passed = out.ExitCode == 0
			st := "ok"
			if !passed {
				st = "bad"
			}
			if compileOnly && passed {
				t.actEnd(st, fmt.Sprintf("The code compiles on %s; there are no tests", c.nodeLabel(node)))
			} else {
				t.actEnd(st, fmt.Sprintf("Ran the tests on %s: %s", c.nodeLabel(node), testSummary(output, out.ExitCode)))
			}
		}
		if len(output) > 12000 {
			output = "…" + strings.ToValidUTF8(output[len(output)-12000:], "")
		}
		if !passed && err == nil && noTestsOutput(output) && !hasTestFiles(t.repoDir()) {
			return endNoTests, nil
		}
		if !passed {
			output = withSandboxNote(output, out)
		}
		t.mu.Lock()
		down := t.appDown
		t.mu.Unlock()
		if passed && down {
			if why := c.appBroken(ctx, t, plan); why != "" {
				t.logf("warn", "The tests pass, but the app still does not start.")
				passed, output = false, why
				t.mu.Lock()
				t.TestRan = "" // the tests passed: what fails is the app's start
				t.mu.Unlock()
			}
			if ctx.Err() != nil {
				return endStopped, nil
			}
		}
		onlyOld, onlyOldReport := false, ""
		if !passed && err == nil && !compileOnly && !strings.HasPrefix(output, appBrokenSaid) {
			request := roundRequestText(t)
			t.mu.Lock()
			before := t.testedBefore
			t.mu.Unlock()
			if before == nil && ref == nil && !askedTestsRe.MatchString(request) {
				before = c.testsBefore(ctx, t, node, c.setupArgv(node, c.ownSetupCommand(t, plan) != "", c.setupCommand(t, plan), testCmd), testCmd)
				if ctx.Err() != nil {
					return endStopped, nil
				}
				t.mu.Lock()
				t.testedBefore = before
				t.mu.Unlock()
			}
			if before != nil && before.ran && !before.passed {
				now := readFailures(strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail))
				old, differ, own := againstBefore(before, now, request)
				maybeAsked := askedFixRe.MatchString(request)
				onlyOld = now.complete && len(old) > 0 && len(differ) == 0 && len(own) == 0 && !runStopsEarly(testCmd, fmtCmd)
				// A request to fix something may be about one of them: one fix round looks before they are set aside.
				passed = onlyOld && (!maybeAsked || round > 0)
				if onlyOld {
					onlyOldReport = beforeReport(before, old, differ, true, maybeAsked)
				}
				t.mu.Lock()
				t.BeforeNote = beforeReport(before, old, differ, passed, maybeAsked)
				t.beforeTold = beforeTold(before, old, differ, maybeAsked)
				t.mayChangeNothing = onlyOld && maybeAsked
				t.mu.Unlock()
			}
		} else {
			t.mu.Lock()
			t.BeforeNote, t.beforeTold, t.mayChangeNothing = "", "", false
			t.mu.Unlock()
		}
		if passed && ref != nil && !compileOnly {
			back, edited, err := t.putTestsBack(ref)
			if err != nil {
				return endBroken, err
			}
			if len(back) > 0 {
				t.logf("warn", "The tests pass only after they were changed (%s). They are put back and run again.", someOf(back))
				round-- // no fix round was used; it cannot go on for ever, as only a fix round changes them again
				continue
			}
			t.mu.Lock()
			t.TestsEdited = edited
			t.mu.Unlock()
			if n := countTests(output); ref.total > 0 && n.total < ref.total {
				passed = false
				output = fmt.Sprintf("The test command succeeded, but it ran %d tests, and there were %d before. All of them must run and pass.\n\n%s", n.total, ref.total, output)
				t.logf("warn", "The test command succeeded, but it ran %d of the %d tests there were before, so that is no pass.", n.total, ref.total)
			}
		}
		ran := fmt.Sprintf("`%s` on %s", clip(oneLine(strings.ReplaceAll(testCmd, "`", "'")), 200), c.nodeLabel(node))
		t.mu.Lock()
		t.TestOutput, t.TestRan = output, ran
		t.mu.Unlock()
		if passed {
			t.mu.Lock()
			t.TestStatus, t.FixNote = "passed", ""
			if compileOnly { // no test ran, so none passed
				t.TestStatus, t.CompileOnly = "skipped", true
			}
			t.mu.Unlock()
			if compileOnly {
				t.logf("info", "The code compiles. There are no tests, so none were run.")
			} else if note := t.beforeNote(); note != "" {
				t.logf("warn", "%s", note)
			} else {
				t.logf("info", "Tests passed.")
			}
			return endPassed, nil
		}
		failed = true
		if round >= t.fixLimit() {
			t.mu.Lock()
			t.TestStatus = "failing"
			t.mu.Unlock()
			said := "Tests still fail"
			if timedOut != "" {
				said = timedOut + " and still fail"
			}
			t.logf("warn", "%s after %d fix rounds. The result is available, with the last test output.", said, t.fixLimit())
			return endFailing, nil
		}
		said := "Tests failed"
		if timedOut != "" {
			said = timedOut
		}
		if stuck {
			t.mu.Lock()
			t.TestStatus = "failing"
			t.mu.Unlock()
			t.logf("warn", "Fix round %d changed no file. The result is available with the failing tests.", round)
			return endFailing, nil
		}
		if end, over, err := fix(said, output, onlyOld, onlyOldReport, nil); over {
			return end, err
		}
	}
}

// roundReport is what a fix round said at its end, for the prompt of a later one. What it found out is otherwise lost,
// and the next round looks for it again.
func roundReport(said string) string {
	if said == "" {
		return ""
	}
	return ". It reported: " + clip(oneLine(said), maxFixSaid)
}

// fixRequest is the user's request for a fix prompt. Without it a fixer has only the plan's summary to tell
// a wrong test from wrong code, and can make both agree on something nobody asked for.
func fixRequest(t *Task, budget int) string {
	req := roundRequestText(t)
	if req == "" {
		return ""
	}
	return fmt.Sprintf("\nWhat the user asked for, in their own words. The code must still do all of this after your fix, and a test that expects something else is wrong:\n%s\n",
		clipText(req, min(6000, max(1000, budget/6)))) + examplesBlock(req) + quotedBlock(t, min(6000, max(1000, budget/6)))
}

// testNameRe finds tests that isTestFilePath leaves out, such as test.sh, but not latest.py or inspector.py.
var testNameRe = regexp.MustCompile(`(?i)(^|[/_.-])tests?[_.-][^/]*$`)

// changedTests returns the test files among those a fix round changed, each once.
func changedTests(changed []string) []string {
	var tests []string
	for _, f := range changed {
		if (isTestFilePath(f) || testNameRe.MatchString(f)) && !slices.Contains(tests, f) {
			tests = append(tests, f)
		}
	}
	return tests
}

// fixOnce asks the planner for one fix of a failing run: as an agent with tools when agent mode is
// on and the model supports it, else with a single request that answers in file blocks. It returns
// the files it changed. shownCmd is the command text for the prompts.
func (c *Controller) fixOnce(ctx context.Context, t *Task, plan *Plan, shownCmd, output string, history []string, round int) (changed []string, err error) {
	defer func() {
		if p := recover(); p != nil {
			defer crashAfterCleanup("fixOnce", p)()
		}
		t.endKept(ctx, keepFix, err)
	}()
	aid := t.theFixAid()
	if c.agentEnabled() && !aid.plain {
		ch, err := c.agentFix(ctx, t, plan, shownCmd, output, history, round)
		switch {
		case errors.Is(err, errCancelled) || ctx.Err() != nil:
			return nil, errCancelled
		case err == nil:
			return ch, nil
		case errors.Is(err, errAgentUnsupported):
			t.logf("warn", "The planner cannot use tools here; fixing with a single request instead.")
		case errors.Is(err, errAgentToolParse):
			t.logf("warn", "The model's tool calls kept getting cut off; fixing with a single request instead.")
			changed = ch // what it wrote before that is part of this round
		default:
			return nil, err
		}
	}
	budget := c.plannerBudget(t)
	// A local planner has a small window: keep the test output to a third
	// of it so the code under test still fits.
	shown := output
	if limit := budget / 3; len(shown) > limit && limit > 0 {
		shown = "…" + strings.ToValidUTF8(shown[len(shown)-limit:], "")
	}
	old := t.beforeToldText()
	if old == "" { // else the first failure may be one that was there before
		shown = withFocus(output, shown)
	}
	var earlier strings.Builder
	if len(history) > 0 {
		earlier.WriteString("\n\nEarlier fix rounds (the tests still failed after each):\n")
		for _, h := range history {
			earlier.WriteString("- " + h + "\n")
		}
	}
	asked := fixRequest(t, budget) + old
	room := budget - len(asked) - len(shown) - earlier.Len() - 4000
	if len(aid.brief) > room/2 { // the files keep at least half: a whole-file answer is only taken for a file shown whole
		if room < 2 {
			aid.brief = ""
		} else {
			aid.brief = clipText(aid.brief, room/2)
		}
	}
	files := repoSnapshotFirst(t.repoDir(), room-len(aid.brief), output)
	user := t.instructionsBlock() + c.limitsBlock(t) + fmt.Sprintf("Project: %s\n%s\n%s\nTest command: %s\n\nTest output:\n%s%s\n\nProject files:\n%s",
		plan.Title, plan.Summary, asked, shownCmd, shown, aid.brief+earlier.String(), files) + t.steeringText()
	resp, err := c.plannerCall(ctx, t, llmRequest{System: fixSystem, User: user, MaxTokens: t.plannerOut(16000, cloudWriteOut), MinTokens: writeNeed, Temperature: 0.2, Label: fmt.Sprintf("Fix round %d", round+1)})
	if err != nil {
		if len(changed) > 0 && ctx.Err() == nil && !errors.Is(err, errCancelled) {
			t.logf("warn", "The single request failed too (%v); testing what was changed before.", err)
			t.touch(changed...)
			return changed, nil
		}
		return nil, err
	}
	switch {
	case resp.Cut:
		t.logf("warn", "Fix round %d: the answer was cut off, so only what it finished is used: %s.", round+1, cutReason(resp))
	case t.cloudPlanner() && strings.TrimSpace(resp.Text) == "":
		t.logf("warn", "Fix round %d: %s.", round+1, paidEmptyReason(resp))
	}
	changed = t.writeAnswer(resp, files, "a fix", t.askedPlan(), changed)
	t.touch(changed...)
	if len(changed) == 0 && resp.Cut && !t.cloudPlanner() {
		return nil, errFixUnfinished
	}
	return changed, nil
}

// shownWhole reports whether writing rel replaces nothing unread: it is a new file, or snapshot holds all of it.
func shownWhole(repo, snapshot, rel string) bool {
	rel = shortRel(rel)
	full, err := safeJoin(repo, rel)
	if err != nil {
		return true // writeFile refuses it and says why
	}
	cur, err := os.ReadFile(full)
	if os.IsNotExist(err) {
		return true
	}
	return err == nil && strings.Contains(snapshot, fmt.Sprintf("<<<FILE %s>>>\n%s<<<END>>>\n", rel, cur))
}

// ownTestCommand is the project's own test command where it decides what this plan's test run executes, "" where the
// plan does: the person changed the command in the plan, or the plan writes no code (mockups, questions about the project).
func (c *Controller) ownTestCommand(t *Task, plan *Plan) string {
	if plan.TestEdited || plan.Mockup || plan.onlyReads() {
		return ""
	}
	return strings.TrimSpace(c.projectTestCommand(t))
}

// ownSetupCommand is the project's own setup command where it decides what runs, "" where the plan does: the person
// changed it in the plan, or the plan is for mockups.
func (c *Controller) ownSetupCommand(t *Task, plan *Plan) string {
	if plan != nil && (plan.SetupEdited || plan.Mockup) {
		return ""
	}
	return strings.TrimSpace(c.projectSetupCommand(t))
}

// setupCommand is what runs before the tests and the build: the project's own setup command, else the plan's.
func (c *Controller) setupCommand(t *Task, plan *Plan) string {
	return firstNonEmpty(c.ownSetupCommand(t, plan), strings.TrimSpace(plan.SetupCommand))
}

// agentSetupCommand goes in front of each command an agent runs, since every one gets a fresh copy of the project. It
// is "" in a project without a setup command of its own: there the agent chains the steps it needs itself. A plan's
// edited setup command takes the project's place here too.
func (c *Controller) agentSetupCommand(t *Task) string {
	if strings.TrimSpace(c.projectSetupCommand(t)) == "" {
		return ""
	}
	t.mu.Lock()
	plan := t.Plan
	t.mu.Unlock()
	if plan == nil {
		return strings.TrimSpace(c.projectSetupCommand(t))
	}
	if plan.Mockup {
		return ""
	}
	return c.setupCommand(t, plan)
}

// onlyReads reports whether the plan changes no file: every step looks at the project and reports.
func (p *Plan) onlyReads() bool {
	return len(p.Subtasks) > 0 && len(p.Delete)+len(p.Rename) == 0 &&
		!slices.ContainsFunc(p.Subtasks, func(s PlanSubtask) bool { return s.Kind != "investigate" || s.Edits })
}

// useOwnSetupCommand is useOwnTestCommand for the setup command.
func (c *Controller) useOwnSetupCommand(t *Task, plan *Plan) {
	plan.SetupEdited = false
	own := c.ownSetupCommand(t, plan)
	if own == "" {
		return
	}
	if was := strings.TrimSpace(plan.SetupCommand); was != "" && was != own {
		t.logf("info", "Setup runs with the project's own command, %s, not the planner's (%s).", own, firstLine(was, 200))
	}
	plan.SetupCommand = own
}

// useOwnTestCommand puts the project's own test command into a plan just made, so that everything that shows or
// follows the plan names the command that will run.
func (c *Controller) useOwnTestCommand(t *Task, plan *Plan) {
	plan.TestEdited = false // only a person can say so
	own := c.ownTestCommand(t, plan)
	if own == "" {
		return
	}
	if was := strings.TrimSpace(plan.TestCommand); was != "" && was != own {
		t.logf("info", "Tests run with the project's own command, %s, not the planner's (%s).", own, firstLine(was, 200))
	}
	plan.TestCommand = own
}

// keepTestCommand gives a follow-up's plan the test command of the plan before it when its planner left that out, with its
// setup if the new plan has none: a local planner often forgets both, and the work was then handed over untested though
// the task has tests. Not when a person took the command out of the earlier plan.
func (t *Task) keepTestCommand(plan *Plan) {
	if strings.TrimSpace(plan.TestCommand) != "" || plan.Mockup || plan.onlyReads() {
		return
	}
	t.mu.Lock()
	var was *Plan
	for _, m := range slices.Backward(t.Messages) {
		if m.Kind != "plan" || m.Plan == nil || m.Superseded || m.Round >= t.Round || m.Plan.Mockup || m.Plan.onlyReads() {
			continue
		}
		if strings.TrimSpace(m.Plan.TestCommand) != "" || m.Plan.TestEdited {
			was = m.Plan
			break
		}
	}
	t.mu.Unlock()
	if was == nil || strings.TrimSpace(was.TestCommand) == "" {
		return
	}
	plan.TestCommand = was.TestCommand
	if strings.TrimSpace(plan.SetupCommand) == "" {
		plan.SetupCommand = was.SetupCommand
	}
	t.logf("info", "The planner named no test command, so the tests run as in the request before: %s", firstLine(was.TestCommand, 200))
}

// effectiveTestCommand is the command a test run executes: the project's own test command, else the plan's, with the
// project's format or lint check in front when the project has one (a non-zero exit from the check
// stops the chain, so its output is what the fix round sees). A project with no tests still gets
// the check. fmtCmd is the check, "" when there is none.
func (c *Controller) effectiveTestCommand(t *Task, plan *Plan) (cmd, fmtCmd string) {
	cmd = firstNonEmpty(c.ownTestCommand(t, plan), strings.TrimSpace(plan.TestCommand))
	if cmd == "" && plan.Fallback && !plan.TestEdited {
		cmd = usualTestCommand(t.repoDir())
	}
	fmtCmd = strings.TrimSpace(c.projectFormatCommand(t))
	if fmtCmd == "" {
		return cmd, ""
	}
	if cmd == "" || noTestsToRun(listRepo(t.repoDir()), cmd) {
		return fmtCmd, fmtCmd
	}
	return fmtCmd + " && " + cmd, fmtCmd
}

// compileCheck stands in for tests where a Go project has none: it only shows that the code builds.
const compileCheck = "go vet ./..."

// usualTestCommand is how a project of this kind is normally tested, "" when that is not clear. It is for the plan the
// controller makes itself after the planner failed: nobody wrote a test command there, and without one a program that
// does not even compile was handed over as done.
func usualTestCommand(repo string) string {
	has := map[string]bool{}
	py, looseGo := "", false
	for _, f := range listRepo(repo) {
		has[f.Path] = true
		looseGo = looseGo || path.Ext(f.Path) == ".go" && path.Dir(f.Path) == "."
		if !strings.HasSuffix(f.Path, ".py") || !isTestFilePath(f.Path) {
			continue
		}
		// pytest is not everywhere, and unittest finds nothing in tests written for it
		if b, err := os.ReadFile(filepath.Join(repo, filepath.FromSlash(f.Path))); err != nil || !bytes.Contains(b, []byte("unittest")) {
			continue
		}
		if strings.HasPrefix(f.Path, "tests/") {
			py = "python3 -m unittest discover -s tests"
		} else if py == "" {
			py = "python3 -m unittest discover"
		}
	}
	switch {
	case has["go.mod"] && !hasTestFiles(repo):
		return compileCheck // at least it compiles
	case has["go.mod"]:
		return "go vet ./... && go test ./..."
	case has["Cargo.toml"]:
		return "cargo test"
	case has["package.json"] && py == "":
		return npmTestCommand(filepath.Join(repo, "package.json"))
	case py == "" && looseGo:
		return compileCheck // without go.mod it fails and says so, and the fix round adds the file
	}
	return py
}

// npmTestCommand is "npm test" when package.json has a test script of its own. With dependencies the tests need
// an install step, which only a plan can name: it is "" then.
func npmTestCommand(file string) string {
	if tests, deps := npmTests(file); !tests || deps {
		return ""
	}
	return "npm test"
}

// npmTests reads package.json: whether it has a test script of its own, and whether it has dependencies.
func npmTests(file string) (tests, deps bool) {
	var pkg struct {
		Scripts         map[string]string `json:"scripts"`
		Dependencies    map[string]any    `json:"dependencies"`
		DevDependencies map[string]any    `json:"devDependencies"`
	}
	b, err := os.ReadFile(file)
	if err != nil || json.Unmarshal(b, &pkg) != nil {
		return false, false
	}
	s := strings.TrimSpace(pkg.Scripts["test"])
	tests = s != "" && !strings.Contains(s, "no test specified") // what npm init writes
	return tests, len(pkg.Dependencies)+len(pkg.DevDependencies) > 0
}

// withFormatNote adds a line to the test command shown to the fix prompts that says what the check is.
func withFormatNote(cmd, fmtCmd string) string {
	if fmtCmd == "" {
		return cmd
	}
	return cmd + "\n(The part before the first && is the project's format/lint check, `" + fmtCmd + "`. If its output is the failure, fix what it reports.)"
}

func hasTestFiles(repo string) bool {
	for _, f := range listRepo(repo) {
		if isTestFilePath(f.Path) {
			return true
		}
	}
	return false
}

// finishWithoutTests ends the test stage when the project has no tests: a
// missing suite is not a failure, so no fix rounds run against it.
func (c *Controller) finishWithoutTests(ctx context.Context, t *Task) {
	t.mu.Lock()
	t.TestStatus = "skipped"
	t.TestOutput = ""
	if t.Plan != nil {
		t.Plan.TestCommand = "" // resultText then says the project has no automated tests
	}
	t.mu.Unlock()
	t.actEnd("warn", "No tests to run: the project has no test files")
	t.logf("info", "The project has no test files, so the tests and fix rounds were skipped.")
	if !c.runBuild(ctx, t) {
		return
	}
	c.finishTask(t)
}

// waitPlannerBack handles a local planner node that stopped mid-fix (restarted,
// updated, paused). It waits for the node to be ready again and says so on the
// activity card, so the caller can run the same round again without using one
// up. It returns false when the planner is a cloud one, retries ran out, the
// node did not return within 10 minutes, or the task was stopped.
func (c *Controller) waitPlannerBack(ctx context.Context, t *Task, cause error, retries *int) bool {
	t.mu.Lock()
	planner := t.Planner
	t.mu.Unlock()
	if !strings.HasPrefix(planner, "node:") || *retries >= 3 {
		return false
	}
	*retries++
	node := strings.TrimPrefix(planner, "node:")
	if !c.nodeKnown(node) {
		return true // removed from the cluster in the middle of the round: the next call finds another planner (plannerNode)
	}
	name := c.nodeLabel(node)
	t.actEnd("warn", fmt.Sprintf("%s stopped while fixing (%s)", name, firstLine(cause.Error(), 80)))
	t.actBegin(fmt.Sprintf("Waiting for %s to come back with its model loaded, then repeating this fix round", name), node)
	t.logf("warn", "%s stopped while fixing (%v). Waiting for it to come back, then trying the round again.", name, cause)
	if !c.waitNodeBack(ctx, node) {
		return false
	}
	t.actEnd("ok", name+" is back")
	t.logf("info", "%s is back; repeating the fix round.", name)
	return true
}

// waitNodeBack waits up to 10 minutes for a node that just failed a call to be ready for work again.
func (c *Controller) waitNodeBack(ctx context.Context, node string) bool {
	c.coolDown(node, 5*time.Second)
	deadline := time.Now().Add(10 * time.Minute)
	for time.Now().Before(deadline) {
		select {
		case <-ctx.Done():
			return false
		case <-time.After(2 * time.Second):
		}
		if slices.Contains(c.workerNodes(), node) {
			return true
		}
		if c.nothingComing(node) {
			return false
		}
	}
	return false
}

// nothingComing reports whether waiting for the node's model is pointless: the node is connected, has reported since
// it connected, runs no model, and none is on its way (no load settings to come back to after a restart, no load or
// setup under way). Somebody unloaded it, and a task that waited for it stayed on "planning" for ten minutes.
func (c *Controller) nothingComing(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes[id] == nil {
		return true
	}
	nc, hb := c.peekLiveLocked(id).conn, c.peekLiveLocked(id).hb
	if nc == nil || hb == nil || !hb.recv.After(nc.since) || hb.LoadedModel != "" {
		return false
	}
	if c.modelComingBackLocked(id, time.Now()) != "" || c.pipelines[id] != nil || c.peekLiveLocked(id).placing != nil {
		return false
	}
	if op := c.peekLiveLocked(id).op; op != nil && op.Op != "model.unload" && c.opUnderWayLocked(id, op.Target) {
		return false
	}
	return true
}

// firstEnd is asked when a run has ended. It is false for the end of a CI fix (projects_ci.go): that round had ended
// before, so its chat was told, its chain went on and its triggers fired then.
func (t *Task) firstEnd() bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	again := t.CIFixRun > 0 && t.CIFixRun == t.Round
	if t.CIFixRun != 0 {
		t.CIFixRun = 0
		t.saveLocked()
	}
	return !again
}

func (c *Controller) finishTask(t *Task) {
	t.actClear()
	zp := filepath.Join(t.dir, "result.zip")
	t.zipMu.Lock()
	os.Remove(zp)
	err := zipDir(t.repoDir(), zp)
	t.zipMu.Unlock()
	if err != nil {
		// Windows keeps the zip of an earlier round for as long as somebody downloads it. The next download makes the new
		// one (taskResultZip), so that is no reason to fail the task.
		if _, old := os.Stat(zp); old != nil {
			c.failTask(t, fmt.Errorf("packaging the result: %w", err))
			return
		}
		log.Printf("task %s: %v; the zip is made at the next download", t.ID, explainErr(err))
	}
	st, _ := os.Stat(zp)
	t.mu.Lock()
	if st != nil {
		t.ResultBytes = st.Size()
	}
	t.mu.Unlock()
	c.noteLosses(t)
	t.setStatus("done")
	c.recordScorecard(t)
	stats := c.roundStats(t)
	t.mu.Lock()
	cost := t.CostUSD
	t.addMsgLocked(TaskMessage{Role: "assistant", Kind: "result", Text: resultText(t), Files: sortedCopy(t.Touched), Stats: stats})
	t.mu.Unlock()
	t.mu.Lock()
	said := "Finished. Download the result from the task page."
	if len(t.Losses) > 0 {
		said = "Finished, but look at it first: " + lossText(t.Losses) + "."
	}
	t.mu.Unlock()
	c.notifyTask(t, "done", said)
	if t.firstEnd() {
		go c.taskFinishedToChat(t)
		go c.chainNext(t)
	} else {
		go c.chainAfterFix(t)
	}
	t.mu.Lock()
	learn := t.ProjectID != "" && t.TestStatus == "failing"
	pid := t.ProjectID
	t.mu.Unlock()
	if learn && !c.projectPaused(pid) { // a model call of its own: not in a paused project
		go c.suggestFromFailure(t)
	}
	t.logf("info", "Finished. Cloud model cost: %s. Download the result from this page.", fmtUSD(cost))
}
