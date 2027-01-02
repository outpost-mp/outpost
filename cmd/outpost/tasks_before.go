package main

// Tests that already failed. When a task's tests fail, the same command is run once on the files as they were before
// the task changed them. A test that failed there for the same reason is not the task's own failure: the fix rounds are
// told to leave it alone, and when nothing else fails the tests count as passed. The report always says which they were.
//
// Everything here leans one way: where it cannot be told for sure that a failure was there before, it is the task's own.

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

// beforeRun is the run of the tests on the unchanged files. It is kept while the task runs, so that further tries use it.
type beforeRun struct {
	ran    bool // there is a result
	passed bool
	failed map[string]string // test name to the reason printed, normalised
	tail   string            // the end of its output, where no failure could be read from it
}

// testRun is what one run of the tests printed about its failures. complete means every failure it reports was read,
// and nothing suggests that the run stopped before it had tried every test.
type testRun struct {
	failed   map[string]string
	complete bool
}

var (
	// askedTestsRe finds a request that is about failing tests: then every failure is the task's own.
	askedTestsRe = regexp.MustCompile(`(?i)\b(fix|repair|correct|debug|investigate)\s+((the|these|those|this|all|my|our|any|two|three|\d+|remaining|failing|broken|red|unit)\s+){0,4}(tests\b|test suite\b|suite\b|CI\b|build\b|failing\b|failures?\b)|` +
		`\b(tests|test suite|CI|build)\s+(\w+\s+){0,2}?(failing|fails?|failed|broken|red)\b|\bfailing\s+(unit\s+)?tests?\b|` +
		`\bmake\s+((the|all|these|those|my|our)\s+){0,2}(tests?|test suite|CI|build)\s+(pass|green|work)`)
	// askedFixRe finds a request to mend something. An old failing test may then be what it is about, so one fix round
	// looks before the failures are set aside.
	askedFixRe = regexp.MustCompile(`(?i)\b(fix\w*|bugs?|broken|wrong\w*|crash\w*|errors?|fail\w*|repair\w*|incorrect\w*|doesn'?t|does not|not working)\b`)

	lineNoRe    = regexp.MustCompile(`(:| line )\d+`)
	durationRe  = regexp.MustCompile(`\(?\b\d+(\.\d+)?\s?m?s\b\)?`)
	addressRe   = regexp.MustCompile(`0x[0-9a-fA-F]+`)
	tempDirRe   = regexp.MustCompile(`(?:/[\w.-]+)*/(?:tmp|T|Temp)/[^\s:"']+`)
	goCaseRe    = regexp.MustCompile(`^(\s*)--- FAIL: (\S+)`)
	goPkgRe     = regexp.MustCompile(`^(ok|FAIL)\s+(\S+)`)
	pyCaseRe    = regexp.MustCompile(`^(FAILED|ERROR) (\S+)(?: - (.*))?$`)
	unitCaseRe  = regexp.MustCompile(`^(?:FAIL|ERROR): (\S+ \([^)]*\))`)
	jestCaseRe  = regexp.MustCompile(`^\s*● (.+)$`)
	cargoCaseRe = regexp.MustCompile(`^---- (\S+) stdout ----$`)
	stopFirstRe = regexp.MustCompile(`(^|\s)(-x|-f|--failfast|-failfast|--exitfirst|--maxfail\S*|--bail\S*|--fail-fast)(\s|=|$)`)
)

func sameReason(s string) string {
	s = tempDirRe.ReplaceAllString(s, "TMP")
	s = addressRe.ReplaceAllString(s, "ADDR")
	s = durationRe.ReplaceAllString(s, "")
	s = lineNoRe.ReplaceAllString(s, "${1}N")
	return strings.Join(strings.Fields(s), " ")
}

// readFailures reads the failing tests and why from the output of go test, pytest, unittest, jest or cargo test.
// Output of anything else gives none, and is never complete.
func readFailures(output string) testRun {
	lines := strings.Split(strings.ReplaceAll(output, "\r", ""), "\n")
	r := testRun{failed: map[string]string{}}
	add := func(name string, why []string) {
		reason := sameReason(strings.Join(why, "\n"))
		if old, ok := r.failed[name]; ok {
			reason = old + " | " + reason
		}
		r.failed[name] = reason
	}
	indent := func(l string) int { return len(l) - len(strings.TrimLeft(l, " \t")) }
	var goOpen []string // go test names its package only after the package's tests
	goWhy := map[string][]string{}
	var goBad bool
	unit, jest, cargo, py := 0, 0, 0, 0
	for i := 0; i < len(lines); i++ {
		l := lines[i]
		if m := goCaseRe.FindStringSubmatch(l); m != nil {
			var why []string
			for j := i + 1; j < len(lines) && indent(lines[j]) > len(m[1]); j++ { // its subtests included
				why = append(why, lines[j])
			}
			goOpen = append(goOpen, m[2])
			goWhy[m[2]] = why
		} else if m := goPkgRe.FindStringSubmatch(l); m != nil {
			if m[1] == "FAIL" && (len(goOpen) == 0 || strings.Contains(l, "failed]")) {
				goBad = true // the package did not build, or ended without saying which test
			}
			for _, n := range goOpen {
				add(m[2]+" "+n, goWhy[n])
			}
			goOpen = nil
		} else if m := pyCaseRe.FindStringSubmatch(l); m != nil && (strings.Contains(m[2], "::") || strings.HasSuffix(m[2], ".py")) {
			py++
			var why []string
			if m[3] != "" {
				why = []string{m[3]}
			}
			add(m[2], why)
		} else if m := unitCaseRe.FindStringSubmatch(l); m != nil {
			unit++
			var why []string
			for j := i + 2; j < len(lines) && !strings.HasPrefix(lines[j], "=====") && !strings.HasPrefix(lines[j], "-----"); j++ {
				if t := lines[j]; t != "" && indent(t) == 0 && !strings.HasPrefix(t, "Traceback") {
					why = append(why, t)
				}
			}
			add(m[1], why)
		} else if m := jestCaseRe.FindStringSubmatch(l); m != nil && !strings.Contains(m[1], "Console") {
			jest++
			var why []string
			for j := i + 1; j < len(lines) && len(why) < 6 && !jestCaseRe.MatchString(lines[j]) && !strings.HasPrefix(lines[j], "Test"); j++ {
				if t := strings.TrimSpace(lines[j]); t != "" && !strings.HasPrefix(t, "at ") {
					why = append(why, t)
				}
			}
			add(m[1], why)
		} else if m := cargoCaseRe.FindStringSubmatch(l); m != nil {
			cargo++
			var why []string
			for j := i + 1; j < len(lines) && lines[j] != "" && !strings.HasPrefix(lines[j], "----"); j++ {
				why = append(why, lines[j])
			}
			add(m[1], why)
		}
	}
	for _, n := range goOpen { // the end of the output without a package line
		add(n, goWhy[n])
		goBad = true
	}
	if len(r.failed) == 0 || goBad || strings.Contains(output, "stopping after") || strings.Contains(output, "\npanic: ") ||
		strings.HasPrefix(output, "panic: ") || strings.Contains(output, "Test suite failed to run") {
		return r
	}
	// The runner's own count of what failed must be what was read: a long output loses its beginning.
	count := func(re *regexp.Regexp, s string) (n int) {
		for _, m := range re.FindAllStringSubmatch(s, -1) {
			v := 0
			for _, c := range m[1] {
				v = v*10 + int(c-'0')
			}
			n += v
		}
		return
	}
	switch {
	case unit > 0:
		n := 0
		for _, f := range unittestFailRe.FindAllStringSubmatch(output, -1) {
			n += count(unittestNumRe, f[1])
		}
		r.complete = n == unit
	case py > 0:
		ends := pytestEndRe.FindAllStringSubmatch(output, -1)
		r.complete = len(ends) == 1 && count(pyFailedRe, ends[0][1]) == py
	case jest > 0:
		m := jestEndRe.FindStringSubmatch(output)
		r.complete = m != nil && count(pyFailedRe, m[1]) == jest
	case cargo > 0:
		n := 0
		for _, m := range cargoEndRe.FindAllStringSubmatch(output, -1) {
			n += count(pyFailedRe, m[1])
		}
		r.complete = n == cargo
	default: // go test
		r.complete = true
	}
	return r
}

var pyFailedRe = regexp.MustCompile(`(\d+) (?:failed|errors?\b)`)

// againstBefore sorts a run's failures. old failed the same way on the unchanged files, changed failed there too but
// for another reason, and own did not fail there. A test the request names is the task's own.
func againstBefore(before *beforeRun, now testRun, request string) (old, changed, own []string) {
	for name, why := range now.failed {
		was, there := before.failed[name]
		switch {
		case there && namedIn(request, name):
			own = append(own, name)
		case there && was == why && why != "":
			old = append(old, name)
		case there:
			changed = append(changed, name)
		default:
			own = append(own, name)
		}
	}
	slices.Sort(old)
	slices.Sort(changed)
	slices.Sort(own)
	return old, changed, own
}

// namedIn reports whether the request names the test or its file.
func namedIn(request, name string) bool {
	request = strings.ToLower(request)
	for _, part := range strings.FieldsFunc(strings.ToLower(name), func(r rune) bool { return strings.ContainsRune(" ():/›", r) }) {
		if len(part) >= 6 && strings.Contains(part, "test") && part != "__tests__" && strings.Contains(request, part) {
			return true
		}
	}
	return false
}

// runStopsEarly reports whether a failure can keep the command from running the rest of the tests.
func runStopsEarly(testCmd, fmtCmd string) bool {
	if fmtCmd != "" {
		testCmd = strings.TrimPrefix(testCmd, fmtCmd+" && ")
	}
	return strings.Contains(testCmd, "&&") || strings.Contains(testCmd, ";") || stopFirstRe.MatchString(testCmd)
}

// filesBefore makes a folder with the project's files as they were before the task's first request changed them. changed
// is false when the task changed none. remove must be called; after a crash dropOldPacks does it, for a folder in dataDir with
// this name, which no backup holds either.
func (t *Task) filesBefore(dataDir string) (dir string, changed bool, remove func(), err error) {
	type kept struct {
		how, orig string
		mode      os.FileMode
	}
	first := map[string]kept{}
	for _, n := range t.roundNumbers() {
		rd := t.roundDir(n)
		m := readManifest(rd)
		for p, how := range m.Files {
			if _, ok := first[p]; !ok {
				first[p] = kept{how, filepath.Join(rd, "orig", filepath.FromSlash(p)), m.Modes[p]}
			}
		}
	}
	none := func() {}
	if len(first) == 0 {
		return "", false, none, nil
	}
	if dir, err = os.MkdirTemp(dataDir, ".inputs-before-"); err != nil {
		return "", false, none, err
	}
	remove = func() { os.RemoveAll(dir) }
	put := func(from, rel string, mode os.FileMode) error {
		b, err := os.ReadFile(from)
		if err != nil {
			return err
		}
		to, err := safeJoin(dir, rel)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(to), 0o755); err != nil {
			return err
		}
		if mode == 0 {
			mode = 0o644
			if st, err := os.Stat(from); err == nil && isExec(from) {
				mode = st.Mode().Perm()
			}
		}
		return os.WriteFile(to, b, mode)
	}
	for _, f := range listRepo(t.repoDir()) {
		if _, ok := first[f.Path]; ok {
			continue
		}
		if err := put(filepath.Join(t.repoDir(), filepath.FromSlash(f.Path)), f.Path, 0); err != nil {
			remove()
			return "", false, none, err
		}
	}
	for p, k := range first {
		if k.how == "added" {
			continue
		}
		if err := put(k.orig, p, k.mode); err != nil {
			remove()
			return "", false, none, err
		}
	}
	return dir, true, remove, nil
}

// testsBefore runs the tests once on the unchanged files. It returns a run without a result when there is nothing to
// compare with: the task changed no file, a clean-up removed what they were before, there were no tests, or the run could not be made.
func (c *Controller) testsBefore(ctx context.Context, t *Task, node string, argv []string, cmd string) *beforeRun {
	none := &beforeRun{}
	t.mu.Lock()
	cleaned := t.Cleaned != nil
	t.mu.Unlock()
	if cleaned { // the files from before its first requests are gone, and what those broke would pass for an old failure
		return none
	}
	dir, changed, remove, err := t.filesBefore(c.dataDir)
	defer remove()
	if err != nil {
		t.logf("warn", "Could not put together the files as they were before, so every failure counts as this task's: %v", explainErr(err))
		return none
	}
	if !changed || noTestsToRun(listRepo(dir), cmd) || !slices.ContainsFunc(listRepo(dir), func(f repoFile) bool { return isTestPath(f.Path) }) {
		return none
	}
	t.actBegin("Running the tests on the files as they were before, to see what already failed", node)
	t.logf("info", "Running the tests once on the unchanged files, on %s.", c.nodeLabel(node))
	inputs, srcs, _ := repoJobInputs(dir)
	done := t.testUnderWay(t.testLimit())
	out, _, err := c.runExecJobFiles(ctx, node, argv, inputs, srcs, nil, t.Title+" · tests before the change", t.testLimit())
	done()
	if err != nil {
		if !errors.Is(err, errCancelled) && ctx.Err() == nil {
			t.actEnd("warn", "Could not run the tests on the unchanged files")
			t.logf("warn", "Could not run the tests on the unchanged files, so every failure counts as this task's: %v", explainErr(err))
		}
		return none
	}
	output := strings.TrimSpace(out.StdoutTail + "\n" + out.StderrTail)
	b := &beforeRun{ran: true, passed: out.ExitCode == 0, failed: map[string]string{}}
	if b.passed {
		t.actEnd("ok", "The tests passed before this change")
		return b
	}
	b.failed = readFailures(output).failed
	if len(output) > 2000 {
		output = "…" + strings.ToValidUTF8(output[len(output)-2000:], "")
	}
	b.tail = output
	t.actEnd("warn", "The tests already failed before this change: "+testSummary(output, out.ExitCode))
	return b
}

// beforeTold is what a model is told about the failures that were there before.
func beforeTold(b *beforeRun, old, changed []string, maybeAsked bool) string {
	var s strings.Builder
	if len(old) > 0 {
		s.WriteString("\n\nThese tests already failed, the same way, before this task changed anything: " + someOf(old) + ".")
		if maybeAsked {
			s.WriteString(" Fix one of them only if it is what the request asks to have fixed. Otherwise leave it and its code alone, and change nothing if nothing else fails.")
		} else {
			s.WriteString(" They are not yours: leave them and the code they test alone.")
		}
	}
	if len(changed) > 0 {
		s.WriteString("\n\nThese also failed before this task, but for another reason than now, so look at them: " + someOf(changed) + ".")
	}
	if len(b.failed) == 0 {
		s.WriteString("\n\nThe test command also failed on the files as they were before this task. It ended like this then; do not spend the round on what is the same now:\n" + b.tail)
	}
	return s.String()
}

// beforeReport is what the task's result says about them, "" when there is nothing to say.
func beforeReport(b *beforeRun, old, changed []string, only, maybeAsked bool) string {
	var s []string
	switch {
	case only:
		s = append(s, "Every test passes except "+countOf(len(old), "test")+" that already failed the same way before this task: "+someOf(old)+".")
		if maybeAsked {
			s = append(s, "If one of these is what you asked to have fixed, it is not fixed: say so in a follow-up.")
		}
	case len(old) > 0:
		s = append(s, "Already failing the same way before this task: "+someOf(old)+".")
	case len(b.failed) == 0:
		s = append(s, "The test command also failed before this task changed anything, in a way Outpost cannot compare test by test.")
	}
	if len(changed) > 0 {
		s = append(s, "Failed before this task too, but for another reason now: "+someOf(changed)+".")
	}
	return strings.Join(s, " ")
}

func (t *Task) beforeNote() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.BeforeNote
}

func (t *Task) beforeToldText() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.beforeTold
}
