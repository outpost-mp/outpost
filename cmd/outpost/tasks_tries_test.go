package main

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

const diceTests = "import unittest\nclass T(unittest.TestCase):\n    def test_a(self): pass\n    def test_b(self): pass\n"

// tryRig is a fixRig with agents on, whose first try wrote dice.py (which was there before) and test_dice.py and fails.
// The run of the tests is judged by what is in the folder; each agent run writes the next of tries, as path and content.
type tryRig struct {
	*fixRig
	verdict func(files map[string]string) ExecOutput
	tries   []map[string]string
	models  []string
	prompts []string
}

func failing(n, of string) ExecOutput {
	return ExecOutput{ExitCode: 1, StderrTail: "Ran " + of + " tests in 0.01s\n\nFAILED (failures=" + n + ")"}
}

func passing(n string) ExecOutput {
	return ExecOutput{StderrTail: "Ran " + n + " tests in 0.01s\n\nOK"}
}

func newTryRig(t *testing.T, tries ...map[string]string) *tryRig {
	t.Helper()
	r := &tryRig{fixRig: newFixRig(t, []ExecOutput{{}}, []string{""}), tries: tries}
	c, tk := r.c, r.task
	c.settings.AgentOff = false
	tk.MaxFix = 1
	writeAt(t, filepath.Join(tk.repoDir(), "dice.py"), "before\n")
	os.Remove(filepath.Join(tk.repoDir(), "test_dice.py"))
	for p, text := range map[string]string{"dice.py": "first\n", "test_dice.py": diceTests, "extra.py": "x\n"} {
		if err := tk.writeFile(p, text); err != nil {
			t.Fatal(err)
		}
		tk.touch(p)
	}
	r.verdict = func(files map[string]string) ExecOutput {
		if files["dice.py"] == "good\n" {
			return passing("2")
		}
		return failing("1", "2")
	}
	c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) {
		out := r.verdict(r.files(t))
		return &out, nil
	}
	c.inferStub = func(_ context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		last := spec.Messages[len(spec.Messages)-1]
		if !strings.Contains(spec.Messages[0].Content, "This request was tried before") {
			return &InferenceOutput{Text: "I see no problem.", FinishReason: "stop"}, nil // the fix rounds find nothing
		}
		if len(spec.Messages) > 2 && last.Role == "tool" {
			return &InferenceOutput{Text: "Built it.", FinishReason: "stop"}, nil
		}
		r.models = append(r.models, c.loadedModelName(node))
		r.prompts = append(r.prompts, spec.Messages[1].Content)
		out := &InferenceOutput{FinishReason: "tool_calls"}
		for p, text := range r.tries[min(len(r.models), len(r.tries))-1] {
			var tc WireToolCall
			tc.ID, tc.Type, tc.Function.Name = "c"+p, "function", "write_file"
			tc.Function.Arguments = `{"shrink":true,"path":"` + p + `","content":"` + strings.ReplaceAll(text, "\n", `\n`) + `"}`
			out.ToolCalls = append(out.ToolCalls, tc)
		}
		return out, nil
	}
	return r
}

func (r *tryRig) files(t *testing.T) map[string]string {
	out := map[string]string{}
	for _, f := range listRepo(r.task.repoDir()) {
		b, err := os.ReadFile(filepath.Join(r.task.repoDir(), f.Path))
		if err != nil {
			t.Error(err)
		}
		out[f.Path] = string(b)
	}
	return out
}

func (r *tryRig) result() string { return r.task.Messages[len(r.task.Messages)-1].Text }

func (r *tryRig) node(id, model string) {
	r.c.liveLocked(id).conn = &nodeConn{}
	r.c.liveLocked(id).hb = &Heartbeat{InferenceRdy: true, LoadedModel: model}
	r.c.nodes[id] = &NodeRec{ID: id, Name: id, Bench: &NodeBench{Model: model, TokPerSec: 10}}
}

func TestALaterTryThatPasses(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "good\n", "new.py": "n\n"})
	r.c.testAndFix(shortCtx(t), r.task)
	tk := r.task
	if s, tests, _ := r.state(); s != "done" || tests != "passed" || len(tk.Tries) != 2 || tk.TryNow != 0 || tk.TryBest != 2 {
		t.Fatalf("%s, tests %s, tries %+v\n%s", s, tests, tk.Tries, r.logs())
	}
	f := r.files(t)
	if f["dice.py"] != "good\n" || f["new.py"] == "" || f["test_dice.py"] != diceTests || f["extra.py"] != "" {
		t.Errorf("files %q", f)
	}
	if got := sortedCopy(tk.Touched); !slices.Equal(got, []string{"dice.py", "new.py", "test_dice.py"}) {
		t.Errorf("touched %v", got)
	}
	if !strings.Contains(r.result(), "started over, and try 2 passed (coder-30b on n1)") {
		t.Errorf("result %q", r.result())
	}
	for _, w := range []string{"a fair die please", "FAILED (failures=1)", "Try 1", "test_dice.py"} {
		if !strings.Contains(r.prompts[0], w) {
			t.Errorf("the try was not told %q:\n%s", w, r.prompts[0])
		}
	}
	if there(tk.triesDir()) {
		t.Error("the tries' files are still kept")
	}
	if n, err := tk.undoRound(1); err != nil || n != 3 { // extra.py is not in the list any more
		t.Errorf("undo: %d, %v", n, err)
	}
	if f := r.files(t); len(f) != 1 || f["dice.py"] != "before\n" {
		t.Errorf("after undo %q", f)
	}
}

// No try passes: the best one is handed over, and the result says that the tests fail.
func TestTheBestTryIsKept(t *testing.T) {
	for _, x := range []struct {
		name       string
		second     ExecOutput
		want, said string
	}{
		{"a better one", failing("1", "9"), "second\n", "try 2, 1 failing of 9"},
		{"a worse one", failing("4", "9"), "first\n", "try 1, 3 failing of 9"},
		{"one as good", failing("3", "9"), "first\n", "try 1, 3 failing of 9"},
		{"one that does not load", failing("1", "1"), "first\n", "try 1, 3 failing of 9"},
	} {
		r := newTryRig(t, map[string]string{"dice.py": "second\n", "new.py": "n\n"})
		r.verdict = func(f map[string]string) ExecOutput {
			if f["dice.py"] == "first\n" {
				return failing("3", "9")
			}
			return x.second
		}
		r.c.testAndFix(shortCtx(t), r.task)
		if s, tests, _ := r.state(); s != "done" || tests != "failing" || len(r.task.Tries) != 2 {
			t.Fatalf("%s: %s, tests %s, tries %+v\n%s", x.name, s, tests, r.task.Tries, r.logs())
		}
		f := r.files(t)
		first := x.want == "first\n"
		if f["dice.py"] != x.want || (f["extra.py"] != "") != first || (f["new.py"] != "") == first || slices.Contains(r.task.Touched, "extra.py") != first {
			t.Errorf("%s: files %q, touched %v", x.name, f, r.task.Touched)
		}
		if !strings.Contains(r.result(), "tests still fail") || !strings.Contains(r.result(), "in 2 different ways and none passed") || !strings.Contains(r.result(), x.said) {
			t.Errorf("%s: result %q", x.name, r.result())
		}
	}
}

// A try cannot pass by weakening the tests it is judged by; a test it corrects is named.
func TestALaterTryCannotWeakenTheTests(t *testing.T) {
	fewer := strings.Replace(diceTests, "    def test_b(self): pass\n", "", 1)
	skipped := strings.Replace(diceTests, "    def test_b", "    @unittest.skip\n    def test_b", 1)
	fixed := strings.Replace(diceTests, "test_b(self): pass", "test_b(self): self.x = 1", 1)
	for name, x := range map[string]struct{ code, tests, status string }{
		"fewer tests":            {"bad\n", fewer, "failing"},
		"skipped":                {"bad\n", skipped, "failing"},
		"good code, fewer tests": {"good\n", fewer, "passed"},
		"a corrected test":       {"bad\n", fixed, "passed"},
	} {
		r := newTryRig(t, map[string]string{"dice.py": x.code, "test_dice.py": x.tests})
		r.verdict = func(f map[string]string) ExecOutput {
			if f["dice.py"] != "good\n" && f["test_dice.py"] == diceTests {
				return failing("1", "2")
			}
			return passing("2")
		}
		r.c.testAndFix(shortCtx(t), r.task)
		if _, tests, _ := r.state(); tests != x.status {
			t.Errorf("%s: tests %s\n%s", name, tests, r.logs())
		}
		if f := r.files(t); f["test_dice.py"] != diceTests != (x.tests == fixed) {
			t.Errorf("%s: the tests are now %q", name, f["test_dice.py"])
		}
		if strings.Contains(r.result(), "changed tests (test_dice.py)") != (x.tests == fixed) {
			t.Errorf("%s: result %q", name, r.result())
		}
	}
}

// A command that succeeds without running the tests is no pass.
func TestALaterTryMustRunTheTests(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "second\n"})
	r.verdict = func(f map[string]string) ExecOutput {
		if f["dice.py"] == "second\n" {
			return ExecOutput{StdoutTail: "ok"}
		}
		return failing("1", "2")
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if _, tests, _ := r.state(); tests != "failing" || r.files(t)["dice.py"] != "first\n" {
		t.Errorf("tests %s, files %q", tests, r.files(t))
	}
}

func TestWhoTriesNext(t *testing.T) {
	for name, x := range map[string]struct {
		nodes map[string]string
		set   func(tk *Task)
		want  []string
	}{
		"the planner alone":       {nil, nil, []string{"coder-30b"}},
		"another as strong":       {map[string]string{"n2": "other-32b"}, nil, []string{"coder-30b", "other-32b"}},
		"the same model again":    {map[string]string{"n2": "coder-30b"}, nil, []string{"coder-30b"}},
		"a weaker one":            {map[string]string{"n2": "small-4b"}, nil, []string{"coder-30b"}},
		"one agent did the first": {map[string]string{"n2": "other-32b"}, func(tk *Task) { tk.Plan.Fallback = true; tk.Subtasks[0].Node = "n1" }, []string{"other-32b"}},
		"a paid planner":          {nil, func(tk *Task) { tk.Planner = "claude" }, nil},
	} {
		r := newTryRig(t, map[string]string{"dice.py": "again\n"})
		for id, m := range x.nodes {
			r.node(id, m)
		}
		if x.set != nil {
			x.set(r.task)
		}
		tests, _ := r.task.roundTests()
		r.task.TestStatus, r.task.TestOutput = "failing", failing("1", "2").StderrTail
		r.c.moreTries(shortCtx(t), r.task, r.task.Plan, tests)
		if !slices.Equal(r.models, x.want) {
			t.Errorf("%s: %v tried\n%s", name, r.models, r.logs())
		}
		if f := r.files(t); f["dice.py"] != "first\n" {
			t.Errorf("%s: left %q", name, f)
		}
	}
}

// Stop in the middle of a try leaves the best finished result, and so does a restart of the controller.
func TestACutOffTryLeavesTheBest(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "half\n"})
	ctx, stop := context.WithCancel(shortCtx(t))
	r.verdict = func(f map[string]string) ExecOutput {
		if f["dice.py"] == "half\n" {
			stop()
		}
		return failing("1", "2")
	}
	r.c.testAndFix(ctx, r.task)
	if f := r.files(t); f["dice.py"] != "first\n" || f["extra.py"] == "" || r.task.TryNow != 0 || r.task.Status == "done" {
		t.Errorf("after Stop: %q, try %d, %s", f, r.task.TryNow, r.task.Status)
	}

	r = newTryRig(t, map[string]string{"dice.py": "half\n"})
	tk := r.task
	tk.Tries, tk.TryBest, tk.TryRound, tk.TestOutput = []TaskTry{{N: 1}}, 1, tk.Round, "FAIL"
	if err := tk.setAside(1); err != nil {
		t.Fatal(err)
	}
	tests, _ := tk.roundTests()
	if err := r.c.beginTry(tk, tk.Plan, 2, tryWay{}, tests); err != nil {
		t.Fatal(err)
	}
	if f := r.files(t); f["dice.py"] != "before\n" || f["extra.py"] != "" || f["test_dice.py"] != diceTests {
		t.Errorf("a try begins with %q", f)
	}
	writeAt(t, filepath.Join(tk.repoDir(), "dice.py"), "half\n")
	tk.flush()
	r.c.loadTasks()
	r.task = r.c.tasks["t1"]
	if r.task == nil {
		t.Fatal("the task was not loaded")
	}
	t.Cleanup(r.task.flush)
	if f := r.files(t); f["dice.py"] != "first\n" || f["extra.py"] == "" || r.task.TryNow != 0 || r.task.TestStatus != "failing" || r.task.TestOutput != "FAIL" {
		t.Errorf("after a restart: %q, try %d, tests %s", f, r.task.TryNow, r.task.TestStatus)
	}
}

func TestNoFurtherTryWhileAnotherTaskWaits(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "good\n"})
	p := &Project{ID: "p1", dir: t.TempDir()}
	r.c.projects = map[string]*Project{"p1": p}
	r.task.ProjectID, r.task.repo = "p1", r.task.repoDir()
	other := &Task{ID: "t2", ProjectID: "p1", Status: "queued", dir: t.TempDir()}
	r.c.tasks = map[string]*Task{"t1": r.task, "t2": other}
	if why := r.c.startOverHeld(r.task); why != "another task of the project is waiting" {
		t.Errorf("held: %q", why)
	}
	other.Status = "done"
	if why := r.c.startOverHeld(r.task); why != "" {
		t.Errorf("held: %q", why)
	}
	p.HandSaved = map[string]time.Time{"dice.py": time.Now().Add(time.Second)}
	if why := r.c.startOverHeld(r.task); !strings.Contains(why, "by hand") {
		t.Errorf("held: %q", why)
	}
}

func TestCountTests(t *testing.T) {
	for out, want := range map[string]testCount{
		"Ran 10 tests in 0.1s\n\nFAILED (failures=2, errors=1)": {pass: 7, fail: 3, total: 10, counted: true},
		"Ran 1 test in 0.1s\n\nFAILED (errors=1)":               {fail: 1, total: 1},
		"==== 2 failed, 5 passed, 1 skipped in 0.12s ====":      {pass: 5, fail: 2, total: 7, counted: true},
		"5 passed in 0.12s":                                                        {pass: 5, total: 5, counted: true},
		"# tests 4\n# pass 3\n# fail 1\n":                                          {pass: 3, fail: 1, total: 4, counted: true},
		"ℹ pass 3\nℹ fail 0\n":                                                     {pass: 3, total: 3, counted: true},
		"Tests:       1 failed, 4 passed, 5 total":                                 {pass: 4, fail: 1, total: 5, counted: true},
		"test result: FAILED. 3 passed; 1 failed; 0 ignored":                       {pass: 3, fail: 1, total: 4, counted: true},
		"--- FAIL: TestA (0.00s)\n    --- FAIL: TestA/x\n--- FAIL: TestB\nFAIL\tm": {fail: 2, counted: true},
		"--- FAIL: TestA\nFAIL\tm/b [build failed]":                                {},
		"segmentation fault":                                                       {},
		appBrokenSaid + ": started with x":                                         {counted: true, appOnly: true},
	} {
		if got := countTests(out); got != want {
			t.Errorf("%q: %+v, want %+v", out, got, want)
		}
	}
}

// A fix round of the first try added a test. The next try is given the tests from before it, so it is not asked for more.
func TestALaterTryIsNotHeldToAddedTests(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "good\n"})
	r.verdict = func(f map[string]string) ExecOutput {
		if f["dice.py"] == "good\n" {
			return passing("2")
		}
		return failing("1", "3")
	}
	tests, err := r.task.roundTests()
	if err != nil {
		t.Fatal(err)
	}
	if err := r.task.writeFile("test_dice.py", diceTests+"    def test_c(self): pass\n"); err != nil {
		t.Fatal(err)
	}
	r.task.TestStatus, r.task.TestOutput = "failing", failing("1", "3").StderrTail
	if end, err := r.c.moreTries(shortCtx(t), r.task, r.task.Plan, tests); end != endPassed || err != nil {
		t.Errorf("ended %d, %v\n%s", end, err, r.logs())
	}
}

func TestWeakerTests(t *testing.T) {
	was := "def test_a():\n    assert f(1) == 2\n    assert f(2) == 3\n"
	for now, want := range map[string]bool{
		"def test_a():\n    assert f(1) == 2\n    assert f(2) == 4\n":                                 false,
		"def test_a():\n    assert f(1) == 2\n":                                                       true,
		"def test_a():\n    pass\n":                                                                   true,
		"def test_a():\n    assert f(1) == 2\n    assert f(2) == 3\ndef test_b():\n    assert f(3)\n": false,
	} {
		if got := weakerTests(was, now); got != want {
			t.Errorf("%q: %v", now, got)
		}
	}
}

// The best result could not be put back when the try was cut off, and the project was free since then.
func TestAnOldBestResultDoesNotOverwriteLaterWork(t *testing.T) {
	r := newTryRig(t, map[string]string{"dice.py": "half\n"})
	tk := r.task
	p := &Project{ID: "p1", dir: t.TempDir()}
	r.c.projects = map[string]*Project{"p1": p}
	tk.ProjectID, tk.repo = "p1", tk.repoDir()
	if err := tk.setAside(1); err != nil {
		t.Fatal(err)
	}
	tk.TryNow, tk.TryBest, tk.TryRound = 2, 1, tk.Round
	writeAt(t, filepath.Join(tk.repoDir(), "dice.py"), "by hand\n")
	p.HandSaved = map[string]time.Time{"dice.py": time.Now().Add(time.Second)}
	if err := r.c.resumeBest(tk); err != nil || tk.TryNow != 0 || r.files(t)["dice.py"] != "by hand\n" {
		t.Errorf("%v, try %d, %q", err, tk.TryNow, r.files(t))
	}
}

// What follows a Stop waits until the stopped try has put the best result back.
func TestAStoppedTryIsWaitedFor(t *testing.T) {
	tk := &Task{ID: "t1", TryNow: 2, done: make(chan struct{})}
	var ended atomic.Bool
	go func() {
		time.Sleep(50 * time.Millisecond)
		ended.Store(true)
		close(tk.done)
	}()
	if tk.endTry(); !ended.Load() {
		t.Error("it did not wait")
	}
}
