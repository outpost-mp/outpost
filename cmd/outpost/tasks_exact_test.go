package main

import (
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const reportAsk = "Now add a command line: `python3 worklog.py start PROJECT` and `python3 worklog.py report`. Report prints a line per project like `outpost 2h 05m`, longest first, and the file is `worklog.py`."

func TestRequestExamples(t *testing.T) {
	got := requestExamples(reportAsk + "\nOutput:\n```\nx 0h 00m\n```\nCall it `uniqueSlug`.")
	want := []string{"```\nx 0h 00m\n```",
		"Now add a command line: `python3 worklog.py start PROJECT` and `python3 worklog.py report`.",
		"Report prints a line per project like `outpost 2h 05m`, longest first, and the file is `worklog.py`."}
	if !slices.Equal(got, want) {
		t.Errorf("got %q", got)
	}
	if examplesBlock("write a die called `roll`") != "" {
		t.Error("a name is no example")
	}
	long := strings.Repeat("é ", 300) + "like `a b` " + strings.Repeat("ü ", 300)
	if got := requestExamples(long); len(got) != 1 || len(got[0]) > maxExampleLine+8 || !strings.Contains(got[0], "`a b`") || !strings.HasPrefix(got[0], "é") {
		t.Errorf("long line: %q", got)
	}
}

func TestExpectChange(t *testing.T) {
	const was = "import unittest\nfrom w import f\nclass T(unittest.TestCase):\n    def test_a(self):\n        self.assertEqual(f(125), \"2h 05m\")\n"
	for name, c := range map[string]struct {
		now, request string
		weaker       bool
	}{
		"bent to the code":        {strings.Replace(was, "2h 05m", "2h 5m", 1), reportAsk, true},
		"to what the person said": {was, reportAsk, false},
		"only adds":               {was + "    def test_b(self):\n        self.assertEqual(f(1), \"0h 01m\")\n", "", false},
		"an import changed":       {strings.Replace(was, "from w import f", "from worklog import f", 1), "", false},
		"a test dropped":          {strings.SplitAfter(was, "TestCase):\n")[0], "", true},
		"a test skipped":          {strings.Replace(was, "    def test_a", "    @unittest.skip(\"later\")\n    def test_a", 1), "", true},
	} {
		if _, _, got := expectChange(was, c.now, c.request); got != c.weaker {
			t.Errorf("%s: weaker %v", name, got)
		}
	}
	bent := strings.Replace(was, "2h 05m", "2h 5m", 1)
	if _, _, weaker := expectChange(bent, was, reportAsk); weaker {
		t.Error("a test put right by the request is not weaker")
	}
}

func TestFixRoundThatRewritesTestsIsAskedAgain(t *testing.T) {
	const right = "assert fmt(125) == \"2h 05m\"\n"
	bent := "<<<FILE test_dice.py>>>\nassert fmt(125) == \"2h 5m\"\n<<<END>>>"
	fail := ExecOutput{ExitCode: 1, StderrTail: "AssertionError"}
	rig := func(t *testing.T, runs []ExecOutput, fixes ...string) *fixRig {
		r := newFixRig(t, runs, fixes)
		r.task.Messages[len(r.task.Messages)-1].Text = "print the time like `2h 05m`"
		writeAt(t, filepath.Join(r.task.repoDir(), "test_dice.py"), right)
		return r
	}
	t.Run("the code is fixed instead", func(t *testing.T) {
		r := rig(t, []ExecOutput{fail, {StdoutTail: "OK"}}, bent, "<<<FILE dice.py>>>\nroll = 3\n<<<END>>>")
		r.c.testAndFix(t.Context(), r.task)
		if got := r.task.testFilesNow()["test_dice.py"]; got != right || len(r.task.TestsRewritten) != 0 {
			t.Errorf("test file %q, rewritten %v\n%s", got, r.task.TestsRewritten, r.logs())
		}
	})
	t.Run("asked again, then it stands and is said", func(t *testing.T) {
		r := rig(t, []ExecOutput{fail, fail, {StdoutTail: "OK"}}, bent, bent)
		r.c.testAndFix(t.Context(), r.task)
		_, tests, rounds := r.state()
		if len(r.asked) != 2 || !strings.Contains(r.asked[1], "Those tests were put back") || !strings.Contains(r.asked[1], "down to spaces") {
			t.Fatalf("asked %d times: %q", len(r.asked), r.asked)
		}
		if tests != "passed" || rounds != 2 || !slices.Equal(r.task.TestsRewritten, []string{"test_dice.py"}) {
			t.Errorf("tests %s, %d rounds, rewritten %v\n%s", tests, rounds, r.task.TestsRewritten, r.logs())
		}
		r.task.mu.Lock()
		said := resultText(r.task)
		r.task.mu.Unlock()
		if !strings.Contains(said, "changed what the tests expect (test_dice.py)") {
			t.Error(said)
		}
	})
}
