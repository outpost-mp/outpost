package main

import (
	"context"
	"slices"
	"strings"
	"testing"
)

func unitFails(total string, fails ...string) ExecOutput {
	var b strings.Builder
	for _, f := range fails {
		name, why, _ := strings.Cut(f, ":")
		b.WriteString("======\nFAIL: " + name + " (test_dice.T." + name + ")\n------\nTraceback (most recent call last):\n  File \"/tmp/job1/test_dice.py\", line 4, in " + name + "\nAssertionError: " + why + "\n\n")
	}
	b.WriteString("------\nRan " + total + " tests in 0.01s\n\nFAILED (failures=" + string(rune('0'+len(fails))) + ")")
	return ExecOutput{ExitCode: 1, StderrTail: b.String()}
}

// beforeRig is a fixRig whose task changed dice.py. The unchanged files (roll = 1) give before, the changed ones after.
func beforeRig(t *testing.T, request string, before, after ExecOutput) *fixRig {
	t.Helper()
	r := newFixRig(t, []ExecOutput{{}}, []string{"<<<FILE dice.py>>>\nroll = 3\n<<<END>>>"})
	r.task.Messages[len(r.task.Messages)-1].Text = request
	if err := r.task.writeFile("dice.py", "roll = 2\n"); err != nil {
		t.Fatal(err)
	}
	r.c.execStub = func(_ context.Context, _ string, _ []string, inputs []FileEntry) (*ExecOutput, error) {
		out := after
		for _, in := range inputs {
			if in.Path == "dice.py" && in.SHA256 == inlineFile("dice.py", []byte("roll = 1\n")).SHA256 {
				out = before
				r.cmds = append(r.cmds, "before")
				return &out, nil
			}
		}
		r.cmds = append(r.cmds, "after")
		return &out, nil
	}
	return r
}

func TestOldFailuresAreNotTheTasks(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	r := beforeRig(t, "a fair die please", old, old)
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 0 || len(r.asked) != 0 || !slices.Equal(r.cmds, []string{"after", "before"}) {
		t.Fatalf("%s, tests %s, %d rounds, ran %q\n%s", s, tests, n, r.cmds, r.logs())
	}
	if note := r.task.BeforeNote; !strings.Contains(note, "already failed") || !strings.Contains(note, "test_network") {
		t.Errorf("note %q", note)
	}
	if got := resultText(r.task); !strings.Contains(got, "test_network") || strings.Contains(got, "the tests pass") {
		t.Errorf("result %q", got)
	}
}

// A request to fix something may be about the old failure, so one fix round looks.
func TestOldFailuresGetOneLookWhenTheRequestIsAFix(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	r := beforeRig(t, "fix the die, it rolls wrong", old, old)
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 1 || len(r.asked) != 1 {
		t.Fatalf("%s, tests %s, %d rounds, asked %d\n%s", s, tests, n, len(r.asked), r.logs())
	}
	if !strings.Contains(r.asked[0], "already failed") || !strings.Contains(r.task.BeforeNote, "not fixed") || !strings.Contains(r.task.BeforeNote, "Every test passes except") {
		t.Errorf("asked %q\nnote %q", r.asked[0], r.task.BeforeNote)
	}
}

func TestOldFailuresWhenTheLookChangesNothing(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	r := beforeRig(t, "fix the die, it rolls wrong", old, old)
	r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{Text: "Nothing to fix.", FinishReason: "stop"}, nil
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 0 || !strings.Contains(r.task.BeforeNote, "not fixed") {
		t.Fatalf("%s, tests %s, %d rounds, note %q\n%s", s, tests, n, r.task.BeforeNote, r.logs())
	}
}

func TestWhatStillCountsForTheTask(t *testing.T) {
	old := unitFails("3", "test_network:no route")
	for name, tc := range map[string]struct {
		request       string
		before, after ExecOutput
		ranBefore     bool
	}{
		"another reason":        {"a fair die", old, unitFails("3", "test_network:wrong answer"), true},
		"a new test":            {"a fair die", old, unitFails("4", "test_network:no route", "test_new:nope"), true},
		"passed before":         {"a fair die", passing("3"), old, true},
		"did not load before":   {"a fair die", ExecOutput{ExitCode: 2, StderrTail: "SyntaxError"}, old, true},
		"the request names it":  {"make test_network green", old, old, true},
		"about the tests":       {"fix the failing tests", old, old, false},
		"not all of them shown": {"a fair die", old, ExecOutput{ExitCode: 1, StderrTail: strings.Replace(old.StderrTail, "failures=1", "failures=9", 1)}, true},
	} {
		t.Run(name, func(t *testing.T) {
			r := beforeRig(t, tc.request, tc.before, tc.after)
			r.task.MaxFix = 1
			r.c.testAndFix(shortCtx(t), r.task)
			if _, tests, n := r.state(); tests != "failing" || n != 1 {
				t.Fatalf("tests %s, %d rounds\n%s", tests, n, r.logs())
			}
			if got := slices.Contains(r.cmds, "before"); got != tc.ranBefore {
				t.Errorf("ran %q", r.cmds)
			}
		})
	}
}

func TestReadFailures(t *testing.T) {
	for name, tc := range map[string]struct {
		output   string
		want     []string
		complete bool
	}{
		"go":            {"--- FAIL: TestA (0.00s)\n    a_test.go:12: got 1\nFAIL\nFAIL\texample/a\t0.01s\nok  \texample/b\t0.02s\nFAIL", []string{"example/a TestA"}, true},
		"go build":      {"--- FAIL: TestA (0.00s)\n    a_test.go:12: got 1\nFAIL\texample/a\t0.01s\nFAIL\texample/b [build failed]", []string{"example/a TestA"}, false},
		"go panic":      {"--- FAIL: TestA (0.00s)\n\npanic: boom\nFAIL\texample/a\t0.01s", []string{"example/a TestA"}, false},
		"pytest":        {"FAILED tests/test_a.py::test_x - assert 1 == 2\n=== 1 failed, 3 passed in 0.10s ===", []string{"tests/test_a.py::test_x"}, true},
		"pytest cut":    {"FAILED tests/test_a.py::test_x - assert 1 == 2\n=== 2 failed, 3 passed in 0.10s ===", []string{"tests/test_a.py::test_x"}, false},
		"jest":          {"  ● die › is fair\n\n    expected 1\n      at x.js:3:4\n\nTests:       1 failed, 2 passed, 3 total", []string{"die › is fair"}, true},
		"cargo":         {"---- die::fair stdout ----\nthread panicked at src/lib.rs:3:5:\nboom\n\ntest result: FAILED. 1 passed; 1 failed; 0 ignored", []string{"die::fair"}, true},
		"anything else": {"3 problems", nil, false},
	} {
		got := readFailures(tc.output)
		var names []string
		for n := range got.failed {
			names = append(names, n)
		}
		slices.Sort(names)
		if !slices.Equal(names, tc.want) || got.complete != tc.complete {
			t.Errorf("%s: %q, complete %v", name, names, got.complete)
		}
	}
	a, b := readFailures("--- FAIL: TestA (0.01s)\n    a_test.go:12: got 1\nFAIL\ta\t1s"), readFailures("--- FAIL: TestA (0.20s)\n    a_test.go:40: got 1\nFAIL\ta\t2s")
	if a.failed["a TestA"] != b.failed["a TestA"] {
		t.Errorf("moved lines are another reason: %q, %q", a.failed, b.failed)
	}
	sub := "--- FAIL: TestS (0.00s)\n    --- FAIL: TestS/x (0.00s)\n        a_test.go:4: no\nFAIL\ta\t1s"
	if got := readFailures(sub); got.failed["a TestS"] == "" || got.failed["a TestS/x"] == "" {
		t.Errorf("a test with subtests has no reason: %q", got.failed)
	}
	for request, want := range map[string]bool{
		"fix the failing tests": true, "Fix these tests": true, "the tests are still failing": true, "CI is red": true,
		"make the tests pass": true, "fix the build": true,
		"fix the dice roll and add a test": false, "fix it and make sure the tests pass": false,
		"add a test for the case where it fails": false, "fix parsing, add tests": false,
	} {
		if askedTestsRe.MatchString(request) != want {
			t.Errorf("%q: %v", request, !want)
		}
	}
	for cmd, want := range map[string]bool{"go test ./...": false, "pytest -x": true, "go test ./a && go test ./b": true, "npm test -- --bail": true} {
		if runStopsEarly(cmd, "") != want {
			t.Errorf("%s: %v", cmd, !want)
		}
	}
}
