package main

// More than one try at a request. When a task on the owner's own models still fails its tests after its fix rounds,
// going on with the same files seldom helps: what is wrong is often the plan, and every fix is built on it. So the result
// is set aside, the files go back to how they were before the request, and one agent does the whole request another way,
// from the person's own words, told how the try before failed. Another model that is at least as strong gets one more.
//
// The tests are the referee, the same ones for every try (referee). When no try passes them, the best one is what the
// person gets, and the result says that the tests fail. Without tests that failed nothing is tried again.
//
// Only for free work: a task whose planner is a paid model gets no try beyond the first.
//
// What a try leaves is kept in tasks/<id>/tries/<n>/ until the end. Task.TryNow says that the task's folder holds the
// files of an unfinished try: whatever ends the run, backToBest puts the best finished one there again, after a crash
// when the controller starts.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	maxTries       = 3                // with the first
	laterTriesTime = time.Hour        // for all tries after the first together
	minTryTime     = 15 * time.Minute // with less of it left no further one begins
	laterFixRounds = 2                // of a try after the first: its agent has run the tests itself
	minTrySpeed    = 4                // tokens a second: a slower model gets nowhere in an agent's 20 minutes
)

// TaskTry is one try at the current request, in the task's record once there is more than one.
type TaskTry struct {
	N      int    `json:"n"`
	Model  string `json:"model,omitempty"` // of the agent that did it; empty for the first, which followed the plan
	Node   string `json:"node,omitempty"`
	Result string `json:"result,omitempty"` // "passed", "2 failing of 10", or why it ended; empty while it runs
}

// testsEnd is how the test runs and fix rounds of one try ended.
type testsEnd int

const (
	endStopped   testsEnd = iota // stopped, or held with its project: nothing more is done
	endPassed                    // also when only compiling could be checked, and it compiles
	endFailing                   // the tests ran and still fail
	endNoTests                   // the project has no test files
	endNoCommand                 // the plan has no tests
	endNotRun                    // the tests could not be run
	endBroken                    // an error that fails the task
)

// ---------- the referee ----------

// referee holds what a later try is judged by: the test files as the first try wrote them, before any fix round, and how
// many tests its last run counted, 0 when that is not known.
type referee struct {
	tests map[string]string
	total int
}

func isTestPath(p string) bool { return isTestFilePath(p) || testNameRe.MatchString(p) }

// roundTests are the test files this round has written, as they are now.
func (t *Task) roundTests() (map[string]string, error) {
	out := map[string]string{}
	for p := range t.roundManifestNow().Files {
		if !isTestPath(p) {
			continue
		}
		full, err := safeJoin(t.repoDir(), p)
		if err != nil {
			return nil, err
		}
		b, err := os.ReadFile(full)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[p] = string(b)
	}
	return out, nil
}

var (
	testCaseRe  = regexp.MustCompile(`(?m)^\s*(?:func (?:Test|Fuzz)\w+|(?:async )?def test\w*|(?:it|test)(?:\.\w+)?\s*\(|#\[(?:\w+::)?test\]|@Test\b)`)
	testClaimRe = regexp.MustCompile(`(?i)\bassert\w*|\bexpect\s*\(|\bt\.(?:Error|Fatal|Fail)\w*\(|\braises\s*\(`)
	testSkipRe  = regexp.MustCompile(`(?i)\b\w*skip\w*\b|\b(?:it|test)\.(?:todo|only)\b|\bxfail\b|#\[ignore`)
)

// weakerTests says whether a test file now checks less than it did: fewer tests or checks in them, more of them skipped,
// or, where no tests can be counted, less than half the text.
func weakerTests(was, now string) bool {
	if a, b := len(testCaseRe.FindAllString(was, -1)), len(testCaseRe.FindAllString(now, -1)); a > 0 && b < a {
		return true
	} else if a == 0 && len(now) < len(was)/2 {
		return true
	}
	if len(testClaimRe.FindAllString(now, -1)) < len(testClaimRe.FindAllString(was, -1)) {
		return true
	}
	return len(testSkipRe.FindAllString(now, -1)) > len(testSkipRe.FindAllString(was, -1))
}

// putTestsBack undoes what a later try did to the tests it is judged by: the project's own that the first try left
// alone, and tests of the first try that now check less. edited are those it changed and may keep: a test can be wrong.
func (t *Task) putTestsBack(ref *referee) (back, edited []string, err error) {
	m := t.roundManifestNow()
	for p, how := range m.Files {
		if !isTestPath(p) {
			continue
		}
		full, err := safeJoin(t.repoDir(), p)
		if err != nil {
			return nil, nil, err
		}
		b, err := os.ReadFile(full)
		if err != nil && !os.IsNotExist(err) {
			return nil, nil, err
		}
		now := string(b)
		was, ours := ref.tests[p]
		switch {
		case !ours && how == "added", !ours && how == "deleted": // a new test, or one the plan deletes
			continue
		case !ours:
			orig, err := os.ReadFile(filepath.Join(t.thisRoundDir(), "orig", filepath.FromSlash(p)))
			if err != nil {
				return nil, nil, err
			}
			was = string(orig)
		}
		if now == was {
			continue
		}
		if ours && !weakerTests(was, now) {
			edited = append(edited, p)
			continue
		}
		if err := t.writeFile(p, was); err != nil {
			return nil, nil, err
		}
		back = append(back, p)
	}
	slices.Sort(back)
	slices.Sort(edited)
	return back, edited, nil
}

// testCount is what a test run printed about its tests. counted is false when that cannot be read, or nothing passed:
// a program that does not even load fails one test, which is no better than ten.
type testCount struct {
	pass, fail int
	total      int  // 0 where the runner does not say
	counted    bool // pass and fail mean something
	appOnly    bool // the tests pass, only the app does not start
}

const appBrokenSaid = "The tests pass, but the program does not work"

var (
	unittestRanRe  = regexp.MustCompile(`(?m)^Ran (\d+) tests? in`)
	unittestFailRe = regexp.MustCompile(`(?m)^FAILED \(([^)]*)\)`)
	unittestNumRe  = regexp.MustCompile(`(?:failures|errors)=(\d+)`)
	pytestEndRe    = regexp.MustCompile(`(?m)^=*\s*((?:\d+ \w+(?:, )?)+) in [\d.]+`)
	jestEndRe      = regexp.MustCompile(`(?m)^Tests:\s+(.*\d+ total)`)
	cargoEndRe     = regexp.MustCompile(`(?m)^test result: \w+\. (\d+ passed; \d+ failed)`)
	nodeEndRe      = regexp.MustCompile(`(?m)^(?:#|ℹ) (pass|fail) (\d+)`)
	numWordRe      = regexp.MustCompile(`(\d+) (passed|failed|errors?)`)
	goFailRe       = regexp.MustCompile(`(?m)^--- FAIL: `)
)

func countTests(output string) (n testCount) {
	if strings.HasPrefix(output, appBrokenSaid) {
		return testCount{counted: true, appOnly: true}
	}
	num := func(s string) int { v, _ := strconv.Atoi(s); return v }
	words := func(s string) {
		for _, m := range numWordRe.FindAllStringSubmatch(s, -1) {
			if m[2] == "passed" {
				n.pass += num(m[1])
			} else {
				n.fail += num(m[1])
			}
		}
	}
	if ran := unittestRanRe.FindAllStringSubmatch(output, -1); len(ran) > 0 {
		for _, m := range ran {
			n.pass += num(m[1])
		}
		for _, f := range unittestFailRe.FindAllStringSubmatch(output, -1) {
			for _, m := range unittestNumRe.FindAllStringSubmatch(f[1], -1) {
				n.fail += num(m[1])
			}
		}
		n.pass = max(0, n.pass-n.fail)
	} else if m := jestEndRe.FindStringSubmatch(output); m != nil {
		words(m[1])
	} else if ms := cargoEndRe.FindAllStringSubmatch(output, -1); len(ms) > 0 {
		for _, m := range ms {
			words(m[1])
		}
	} else if ms := nodeEndRe.FindAllStringSubmatch(output, -1); len(ms) > 0 {
		for _, m := range ms {
			if m[1] == "pass" {
				n.pass += num(m[2])
			} else {
				n.fail += num(m[2])
			}
		}
	} else if ms := pytestEndRe.FindAllStringSubmatch(output, -1); len(ms) > 0 {
		words(ms[len(ms)-1][1])
	} else if k := len(goFailRe.FindAllString(output, -1)); k > 0 && !strings.Contains(output, "[build failed]") && !strings.Contains(output, "[setup failed]") {
		return testCount{fail: k, counted: true} // go test names only what fails
	}
	n.total = n.pass + n.fail
	n.counted = n.pass > 0
	return n
}

// better says whether a try that ended with n is a better result than one that ended with old. When that cannot be told
// it is not: the earlier one follows the plan the person approved.
func (n testCount) better(old testCount) bool {
	switch {
	case n.appOnly || old.appOnly:
		return n.appOnly && !old.appOnly
	case !n.counted || !old.counted:
		return n.counted && !old.counted
	case n.total > 0 && old.total > 0 && n.pass != old.pass:
		return n.pass > old.pass
	}
	return n.fail < old.fail
}

func (n testCount) String() string {
	switch {
	case n.appOnly:
		return "the tests pass, but the app does not start"
	case n.fail > 0 && n.total > 0:
		return fmt.Sprintf("%d failing of %d", n.fail, n.total)
	case n.fail > 0:
		return fmt.Sprintf("%d failing", n.fail)
	}
	return "tests fail"
}

// ---------- the files of a try ----------

// savedTry is what is kept of a finished try, beside its files.
type savedTry struct {
	Files       map[string]bool        `json:"files"` // every file the round changed: is it there?
	Modes       map[string]os.FileMode `json:"modes"`
	Touched     []string               `json:"touched"`
	TestOutput  string                 `json:"test_output"`
	TestRan     string                 `json:"test_ran"`
	BeforeNote  string                 `json:"before_note"`
	FixNote     string                 `json:"fix_note"`
	FixRounds   int                    `json:"fix_rounds"`
	TestsEdited []string               `json:"tests_edited"`
	Rewritten   []string               `json:"tests_rewritten"`
}

func (t *Task) triesDir() string { return filepath.Join(t.dir, "tries") }

func (t *Task) tryDir(n int) string { return filepath.Join(t.triesDir(), strconv.Itoa(n)) }

func (t *Task) thisRoundDir() string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.roundDir(max(t.Round, 1))
}

func (t *Task) roundManifestNow() roundManifest {
	dir := t.thisRoundDir()
	snapMu.Lock()
	defer snapMu.Unlock()
	return readManifest(dir)
}

// setAside keeps the files of the try that just ended.
func (t *Task) setAside(n int) error {
	dir := t.tryDir(n)
	if err := os.RemoveAll(dir); err != nil {
		return err
	}
	if t.isDeleted() {
		return errTaskDeleted
	}
	s := savedTry{Files: map[string]bool{}, Modes: map[string]os.FileMode{}}
	for p := range t.roundManifestNow().Files {
		full, err := safeJoin(t.repoDir(), p)
		if err != nil {
			return err
		}
		b, err := os.ReadFile(full)
		if os.IsNotExist(err) {
			s.Files[p] = false
			continue
		}
		if err != nil {
			return err
		}
		keep := filepath.Join(dir, "files", filepath.FromSlash(p))
		if err := os.MkdirAll(filepath.Dir(keep), 0o755); err != nil {
			return err
		}
		if err := writeFileAtomic(keep, b, 0o600); err != nil {
			return err
		}
		s.Files[p] = true
		if st, err := os.Stat(full); err == nil {
			s.Modes[p] = st.Mode().Perm()
		}
	}
	t.mu.Lock()
	s.Touched, s.TestOutput, s.TestRan, s.BeforeNote = slices.Clone(t.Touched), t.TestOutput, t.TestRan, t.BeforeNote
	s.FixNote, s.FixRounds, s.TestsEdited = t.FixNote, t.FixRounds, slices.Clone(t.TestsEdited)
	s.Rewritten = slices.Clone(t.TestsRewritten)
	t.mu.Unlock()
	b, err := json.Marshal(s)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	return writeFileAtomic(filepath.Join(dir, "try.json"), b, 0o600)
}

// putFiles makes the files that this round changed what they were at the end of try n, or before the request with n = 0.
// The round's kept originals stay, so Undo still leads back to before the request.
func (t *Task) putFiles(n int) (*savedTry, error) {
	dir, m := t.thisRoundDir(), t.roundManifestNow()
	s := &savedTry{}
	if n > 0 {
		b, err := os.ReadFile(filepath.Join(t.tryDir(n), "try.json"))
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, s); err != nil {
			return nil, err
		}
	}
	type file struct {
		from string // "" for a file that is not there
		mode os.FileMode
	}
	want := map[string]file{}
	for p, how := range m.Files {
		if how == "added" {
			want[p] = file{}
		} else {
			want[p] = file{filepath.Join(dir, "orig", filepath.FromSlash(p)), m.Modes[p]}
		}
	}
	for p, there := range s.Files {
		if there {
			want[p] = file{filepath.Join(t.tryDir(n), "files", filepath.FromSlash(p)), s.Modes[p]}
		} else {
			want[p] = file{}
		}
	}
	for p, f := range want { // first what has to go: a file may stand where a folder is needed, or the other way round
		if f.from != "" {
			continue
		}
		full, err := safeJoin(t.repoDir(), p)
		if err != nil {
			if t.underAddedFile(p, m) {
				continue
			}
			return nil, err
		}
		if _, err := os.Lstat(full); err != nil {
			continue // it is gone, or the folder it was in is a file now
		}
		if err := t.snapshot(p); err != nil {
			return nil, err
		}
		if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
			return nil, err
		}
		pruneEmptyDirs(filepath.Dir(full), t.repoDir())
	}
	for p, f := range want {
		if f.from == "" {
			continue
		}
		b, err := os.ReadFile(f.from)
		if err != nil {
			return nil, err
		}
		full, err := safeJoin(t.repoDir(), p)
		if err != nil {
			return nil, err
		}
		if cur, err := os.ReadFile(full); err != nil || string(cur) != string(b) {
			if err := t.writeFile(p, string(b)); err != nil {
				return nil, err
			}
		}
		if f.mode != 0 {
			if err := os.Chmod(full, f.mode); err != nil {
				return nil, err
			}
		}
	}
	return s, nil
}

// backToBest ends an unfinished try: the files and the test result of the best finished one come back. It does nothing
// when no try is under way.
func (t *Task) backToBest() error {
	t.mu.Lock()
	now, best, same := t.TryNow, t.TryBest, t.TryRound == t.Round
	t.mu.Unlock()
	if now == 0 {
		return nil
	}
	s := (*savedTry)(nil)
	if same && best > 0 {
		var err error
		if s, err = t.putFiles(best); err != nil {
			return fmt.Errorf("the best result so far could not be put back: %w", err)
		}
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if s != nil {
		t.Touched, t.TestOutput, t.TestRan, t.FixNote, t.FixRounds, t.TestsEdited = s.Touched, s.TestOutput, s.TestRan, s.FixNote, s.FixRounds, s.TestsEdited
		t.BeforeNote, t.TestsRewritten = s.BeforeNote, s.Rewritten
		t.TestStatus, t.CompileOnly, t.TestsNotRun = "failing", false, false
		for i := range t.Tries {
			if t.Tries[i].Result == "" {
				t.Tries[i].Result = "not finished"
			}
		}
	}
	t.TryNow = 0
	return t.saveErrLocked()
}

// resumeBest is backToBest for a run that starts: the one before could not put the best result back itself. The project
// was free since then, so files that somebody else has changed stay as they are.
func (c *Controller) resumeBest(t *Task) error {
	t.mu.Lock()
	unfinished, round, pid, own := t.TryNow > 0, max(t.Round, 1), t.ProjectID, t.GitBranch != ""
	t.mu.Unlock()
	if p := c.getProject(pid); unfinished && p != nil {
		if why := c.changedMeanwhile(t, p, keptAfter(t, round-1), own); why != "" {
			t.logf("warn", "The best result of the tries before was not put back: %s.", why)
			t.mu.Lock()
			defer t.mu.Unlock()
			t.TryNow = 0
			return t.saveErrLocked()
		}
	}
	return t.backToBest()
}

// endTry waits for a run that was stopped in a further try: it is still putting the best result back.
func (t *Task) endTry() {
	t.mu.Lock()
	unfinished := t.TryNow > 0
	t.mu.Unlock()
	if unfinished {
		t.waitStopped()
	}
}

// dropUnused takes files out of the round's list that are as they were before the request: only a try that was given up
// had changed them.
func (t *Task) dropUnused() {
	dir := t.thisRoundDir()
	snapMu.Lock()
	defer snapMu.Unlock()
	m, n := readManifest(dir), 0
	for p, how := range m.Files {
		full, err := safeJoinLexical(t.repoDir(), p)
		if err != nil {
			continue
		}
		b, err := os.ReadFile(full)
		if how == "added" {
			if _, err := os.Lstat(full); !os.IsNotExist(err) {
				continue
			}
		} else if orig, oerr := os.ReadFile(filepath.Join(dir, "orig", filepath.FromSlash(p))); err != nil || oerr != nil || string(orig) != string(b) {
			continue
		}
		delete(m.Files, p)
		delete(m.Modes, p)
		delete(m.Times, p)
		delete(m.Last, p)
		n++
	}
	if n > 0 {
		delete(lastManifests, dir)
		if err := saveManifest(dir, m); err != nil {
			log.Printf("task %s: %v", t.ID, explainErr(err))
		}
	}
}

// ---------- who tries, and when ----------

// tryWay is who does a further try: a node, "" for the task's planner, and its model.
type tryWay struct{ node, name, model string }

// nextWay picks who tries next: a model that has not done the whole request by itself yet. The planner's model comes
// first, unless another is of a higher size class; one of a lower class gets no try, as it would seldom do better.
func (c *Controller) nextWay(t *Task, plan *Plan) (tryWay, bool) {
	t.mu.Lock()
	planner := strings.TrimPrefix(t.Planner, "node:")
	used := map[string]bool{}
	for _, tr := range t.Tries {
		used[tr.Model] = tr.Model != ""
	}
	var alone []string // who did the first try, where that was one agent already
	if plan.Fallback {
		for _, s := range t.Subtasks {
			alone = append(alone, s.Node)
		}
	}
	t.mu.Unlock()
	for _, id := range alone {
		used[c.loadedModelName(id)] = true
	}
	mine := scoreOf(c.scoreNodes([]string{planner}), planner)
	mine.Model = c.loadedModelName(planner)
	others := slices.DeleteFunc(withoutTiny(c.scoreNodes(c.taskWorkers(t))), func(n nodeScore) bool {
		return n.ID == planner || n.Model == "" || n.Model == mine.Model || used[n.Model] || n.Tiny || n.NoGPU || n.Tier < mine.Tier || n.Speed > 0 && n.Speed < minTrySpeed
	})
	slices.SortStableFunc(others, func(a, b nodeScore) int {
		if betterNode(a, b) {
			return -1
		}
		return 1
	})
	if mine.Model != "" && !used[mine.Model] && !mine.Tiny && (len(others) == 0 || others[0].Tier <= mine.Tier) {
		return tryWay{"", c.nodeLabel(planner), mine.Model}, true
	}
	if len(others) == 0 {
		return tryWay{}, false
	}
	return tryWay{others[0].ID, c.nodeLabel(others[0].ID), others[0].Model}, true
}

// triesAllowed says whether the task's kind of work is tried again at all.
func (c *Controller) triesAllowed(t *Task, plan *Plan) bool {
	if t.cloudPlanner() || !c.agentEnabled() || plan.Mockup || plan.onlyReads() {
		return false
	}
	t.mu.Lock()
	ci := t.CIFixRun > 0 && t.CIFixRun == t.Round // its work is on the branch already: the fix is for that
	t.mu.Unlock()
	return !ci
}

// startOverHeld says why the files cannot go back to before the request, "" when they can: somebody else's work is in
// them, or another task waits for them.
func (c *Controller) startOverHeld(t *Task) string {
	t.mu.Lock()
	round, pid, own := max(t.Round, 1), t.ProjectID, t.GitBranch != ""
	t.mu.Unlock()
	kept := keptAfter(t, round-1)
	if len(kept) == 0 {
		return "it changed no files"
	}
	if err := c.canSave("the task's files"); err != nil {
		return err.Error()
	}
	p := c.getProject(pid)
	if p == nil {
		return ""
	}
	c.mu.Lock()
	var mates []*Task
	for _, o := range c.tasks {
		if o != t && o.ProjectID == pid {
			mates = append(mates, o)
		}
	}
	c.mu.Unlock()
	for _, o := range mates {
		o.mu.Lock()
		waits := o.FileWait != nil || o.projectWaits > 0 || o.Status == "queued" && o.GitBranch == "" && !own
		o.mu.Unlock()
		if waits {
			return "another task of the project is waiting"
		}
	}
	return c.changedMeanwhile(t, p, kept, own)
}

// changedMeanwhile says who changed files of these rounds after the task did, "" when nobody has. own: the task works in
// a copy of the project of its own.
func (c *Controller) changedMeanwhile(t *Task, p *Project, kept []keptRound, own bool) string {
	if path, by := laterWork(kept, c.matesRounds(t), false); by.t != nil {
		return "another task changed " + path + " meanwhile"
	}
	if !own {
		p.mu.Lock()
		defer p.mu.Unlock()
		for _, k := range kept {
			for path := range k.m.Files {
				if at := p.HandSaved[path]; !at.IsZero() && at.After(k.m.Times[path]) && !k.m.Last[path].After(at) {
					return path + " was edited by hand meanwhile"
				}
			}
		}
	}
	return ""
}

// ---------- the tries ----------

// moreTries follows a first try whose tests still fail. It returns how the last word on the task's files ended:
// endPassed with the files of the try that passed, or endFailing with those of the best one.
func (c *Controller) moreTries(ctx context.Context, t *Task, plan *Plan, tests map[string]string) (end testsEnd, err error) {
	if !c.triesAllowed(t, plan) {
		return endFailing, nil
	}
	defer func() {
		if p := recover(); p != nil { // running after a fault (crash.go)
			defer crashAfterCleanup("moreTries", p)()
		}
		if back := t.backToBest(); back != nil {
			t.logf("error", "%v", explainErr(back))
			if end != endStopped {
				end, err = endBroken, back
			}
			return // the kept files stay for the next run, or the next start of the controller
		}
		t.dropUnused()
		if rm := os.RemoveAll(t.triesDir()); rm != nil {
			log.Printf("task %s: %v", t.ID, explainErr(rm))
		}
	}()
	tctx, cancel := context.WithTimeout(ctx, laterTriesTime)
	defer cancel()
	began := time.Now()
	t.mu.Lock()
	best := countTests(t.TestOutput)
	t.mu.Unlock()
	ref := &referee{tests: tests}
	if now, err := t.roundTests(); err == nil && maps.Equal(now, tests) {
		ref.total = best.total // else a fix round changed the tests, and that count is not of the ones a try is given
	}
	for n := 2; n <= maxTries; n++ {
		if ctx.Err() != nil {
			return endStopped, nil
		}
		way, ok := c.nextWay(t, plan)
		if !ok {
			if n == 2 {
				t.logf("info", "Not trying another way: no model that could do better is ready.")
			}
			break
		}
		if laterTriesTime-time.Since(began) < minTryTime {
			t.logf("info", "No further try: the hour for trying again is nearly over.")
			break
		}
		why := c.startOverHeld(t)
		if why == "" {
			if err := c.othersChanged(t, keptAfter(t, t.roundNow()-1), false, "put back"); err != nil {
				why = "others changed the same files, or that could not be checked"
			}
		}
		if why == "" && n == 2 {
			if err := t.setAside(1); err != nil {
				why = explainErr(err)
			}
		}
		if why != "" {
			t.logf("info", "Not trying another way: %s.", why)
			break
		}
		if n == 2 {
			t.mu.Lock()
			t.Tries, t.TryBest, t.TryRound = []TaskTry{{N: 1, Result: best.String()}}, 1, t.Round
			t.mu.Unlock()
		}
		said := c.howTriesFailed(t)
		if err := c.beginTry(t, plan, n, way, tests); err != nil {
			t.logf("warn", "Not trying another way: %s.", explainErr(err))
			break
		}
		end, terr := c.oneTry(tctx, t, plan, way, n, said, ref)
		if ctx.Err() != nil {
			return endStopped, nil
		}
		t.mu.Lock()
		got := countTests(t.TestOutput)
		t.mu.Unlock()
		result := got.String()
		switch {
		case end == endPassed:
			result = "passed"
		case tctx.Err() != nil:
			result = "stopped at the time limit"
		case terr != nil:
			result = "ended with an error"
			t.logf("warn", "Try %d ended: %s.", n, explainErr(terr))
		case end != endFailing:
			result = "no result"
		}
		keep := end == endPassed
		if end == endFailing && tctx.Err() == nil && got.better(best) {
			if err := t.setAside(n); err != nil {
				t.logf("warn", "Try %d was better, but could not be kept: %s.", n, explainErr(err))
			} else {
				keep, best = true, got
			}
		}
		t.mu.Lock()
		t.Tries[len(t.Tries)-1].Result = result
		if keep {
			t.TryBest, t.TryNow = n, 0
		}
		err := t.saveErrLocked()
		t.mu.Unlock()
		if err != nil {
			return endBroken, err
		}
		if end == endPassed {
			t.logf("info", "Try %d passed the tests.", n)
			if len(previewTargets(t, plan)) > 0 { // the pictures in the thread are of the first try
				t.setLooked() // no review: its changes would come after the tests
				c.visualCheck(ctx, t)
			}
			return endPassed, nil
		}
		if err := t.backToBest(); err != nil {
			return endBroken, err
		}
		t.logf("info", "Try %d: %s. The best so far is try %d.", n, result, t.bestTry())
		if tctx.Err() != nil {
			break
		}
	}
	return endFailing, nil
}

func (t *Task) roundNow() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return max(t.Round, 1)
}

func (t *Task) bestTry() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.TryBest
}

// howTriesFailed tells the next try how the last one ended. The files in the folder are still that one's or the best's.
func (c *Controller) howTriesFailed(t *Task) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	for _, tr := range t.Tries {
		how := "one agent did the whole request"
		if tr.N == 1 {
			how = "it was split into " + countOf(len(t.Subtasks), "subtask")
		}
		fmt.Fprintf(&b, "- Try %d (%s): %s.\n", tr.N, how, tr.Result)
	}
	out := t.TestOutput
	if len(out) > 4000 {
		out = "…" + strings.ToValidUTF8(out[len(out)-4000:], "")
	}
	fmt.Fprintf(&b, "\nThe last test output of the best of them:\n%s\n", withFocus(t.TestOutput, out))
	b.WriteString(t.beforeTold)
	if t.FixNote != "" {
		b.WriteString("\nWhat its last fix round reported: " + clip(oneLine(t.FixNote), maxFixSaid) + "\n")
	}
	return b.String()
}

// beginTry puts the files back to before the request, with the plan's renames and deletes done and the tests in place.
func (c *Controller) beginTry(t *Task, plan *Plan, n int, way tryWay, tests map[string]string) error {
	t.mu.Lock()
	t.TryNow = n
	t.Tries = append(t.Tries, TaskTry{N: n, Model: way.model, Node: way.name})
	t.FixRounds, t.FixNote, t.roundSaid, t.Touched, t.TestsEdited, t.TestsRewritten = 0, "", "", nil, nil, nil
	t.TestStatus, t.TestOutput, t.TestRan, t.CompileOnly, t.TestsNotRun = "", "", "", false, false
	t.FileOpsFor = nil
	err := t.saveErrLocked() // from here on a restart puts the best try back
	t.mu.Unlock()
	if err != nil {
		return err
	}
	if _, err := t.putFiles(0); err != nil {
		return err
	}
	if err := c.applyFileOps(t, plan); err != nil {
		return err
	}
	for p, text := range tests {
		if err := t.writeFile(p, text); err != nil {
			return err
		}
		t.touch(p)
	}
	return nil
}

const laterTrySystem = `

This request was tried before and the tests still failed, so the files were put back to how they were before it. Do not repeat that way: read the request again, decide yourself how to build it, and keep it simple. Do not ask the person anything.

The test files are the ones of the first try, and your work is judged by them, run with the test command. Do not remove, skip or weaken tests. Only where a test contradicts what the user asked for, correct that test. Write your files early, then run the test command and fix what fails.`

// oneTry has one agent do the whole request, then runs the tests with fix rounds as after a plan.
func (c *Controller) oneTry(ctx context.Context, t *Task, plan *Plan, way tryWay, n int, said string, ref *referee) (testsEnd, error) {
	if !t.statusUnlessStopped(ctx, "fixing") {
		return endStopped, nil
	}
	t.addMsg(TaskMessage{Role: "event", Kind: "event", Text: fmt.Sprintf("The tests still fail, so Outpost keeps this result aside and starts over: %s on %s does the whole request in another way (try %d of at most %d).", way.model, way.name, n, maxTries)})
	t.logf("info", "Try %d: starting over with one agent, %s on %s.", n, way.model, way.name)
	t.actClear()
	var b strings.Builder
	b.WriteString(t.instructionsBlock() + c.limitsBlock(t))
	budget := c.plannerBudget(t)
	fmt.Fprintf(&b, "Project: %s\n\nWhat the user asked for, in their own words:\n%s\n%s", plan.Title, clipText(roundRequestText(t), max(4000, budget/4)), quotedBlock(t, 6000))
	if len(plan.Assumptions) > 0 {
		// Nobody asked the user about these: a wrong one came back in every later try.
		b.WriteString("\nChoices the plan made where it found the request open. Where the user's own words above say otherwise, the user's words are right:\n")
		for _, a := range plan.Assumptions {
			fmt.Fprintf(&b, "- %s: %s\n", a.Topic, a.Choice)
		}
	}
	b.WriteString(differsBlock(plan))
	cmd, fmtCmd := c.effectiveTestCommand(t, plan)
	if setup := c.setupCommand(t, plan); setup != "" && cmd != "" {
		cmd = setup + " && " + cmd
	}
	fmt.Fprintf(&b, "\nTest command: %s\n\nThe tries so far:\n%s", withFormatNote(cmd, fmtCmd), said)
	b.WriteString("\nProject files:\n" + clipText(listFilesText(t.repoDir(), ""), 6000) + t.steeringText())
	tools := c.withBrowseTool(t, c.withDocsTool(t, way.node, []agentTool{toolListFiles, toolReadFile, toolSearch, toolEditFile, toolWriteFile, toolAppendFile, toolDeleteFile, toolRun}))
	a := c.newAgent(t, way.node, fmt.Sprintf("Try %d", n), agentSoloSystem+laterTrySystem+c.toolsPrompt(), b.String(), "", tools)
	if way.node != "" { // it waits its turn for every answer, as calls to the planner do
		a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			return c.nodeCall(ctx, t, way.node, req, true)
		}
	}
	a.mustWrite, a.keepTests = true, true
	if err := a.loop(ctx); err != nil && len(a.Written) == 0 {
		if errors.Is(err, errCancelled) || ctx.Err() != nil {
			return endStopped, nil
		}
		return endNotRun, err
	}
	if ctx.Err() != nil {
		return endStopped, nil
	}
	if len(a.Written) == 0 {
		return endNotRun, errors.New("the agent wrote no file")
	}
	t.actEnd("ok", fmt.Sprintf("Try %d wrote %s", n, someOf(a.Written)))
	t.logf("info", "Try %d: %s written after %d tool call(s). %s", n, countOf(len(a.Written), "file"), a.Calls, firstLine(a.Summary, 300))
	t.mu.Lock()
	t.appDown = len(plan.PreviewURL) > 0 // the app of another try says nothing about this one's: it is started once the tests pass
	t.mu.Unlock()
	return c.testRounds(ctx, t, plan, ref)
}

// triesText is what the result says about the tries, "" when there was only one. t.mu is held.
func (t *Task) triesTextLocked() string {
	if len(t.Tries) < 2 || t.TryRound != t.Round {
		return ""
	}
	last := t.Tries[len(t.Tries)-1]
	if t.TestStatus == "passed" || t.CompileOnly {
		s := fmt.Sprintf(" The first solution still failed, so Outpost started over, and try %d passed (%s on %s).", last.N, last.Model, last.Node)
		if len(t.TestsEdited) > 0 {
			s += " It also changed tests (" + someOf(t.TestsEdited) + "): check that they still expect what you asked for."
		}
		return s
	}
	for _, tr := range t.Tries {
		if tr.N == t.TryBest {
			return fmt.Sprintf(" Outpost tried it in %d different ways and none passed. This is the best one: try %d, %s.", len(t.Tries), tr.N, tr.Result)
		}
	}
	return ""
}
