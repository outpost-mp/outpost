package main

// What a task does when a step goes wrong: the second opinion on a subtask, test runs and fix rounds,
// going back a round, editing a request, writing one subtask again, and models changed for a task.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

func shortCtx(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	t.Cleanup(cancel)
	return ctx
}

// reviewRig is a task whose subtask n1 has written, with a second node that answers reviews with `answer`.
func reviewRig(t *testing.T, answer string) (*bonRig, *InferenceSpec) {
	t.Helper()
	r := newBonRig(t, map[string]string{"n1": "coder-30b", "n2": "coder-32b"})
	t.Cleanup(r.task.flush)
	r.task.subtask("s1").Status = "done"
	writeAt(t, filepath.Join(r.task.repoDir(), "dice.py"), "roll = 1\n")
	writeAt(t, filepath.Join(r.task.repoDir(), "other.py"), "from dice import roll\n")
	seen := &InferenceSpec{}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if node != "n2" {
			t.Errorf("the review went to %s", node)
		}
		*seen = spec
		if answer == "error" {
			return nil, errors.New("the model fell over")
		}
		return &InferenceOutput{Text: answer, FinishReason: "stop"}, nil
	}
	return r, seen
}

func TestAReviewIsDoneByAnotherNode(t *testing.T) {
	long := strings.Repeat("roll = 1 # one\n", 40) // 600 bytes
	for name, x := range map[string]struct {
		was, answer, want string
		fix               bool
		note, log         string
	}{
		"approved":          {answer: "<<<OK>>>", want: "roll = 1\n", log: "approved by n2"},
		"fixed":             {answer: "<<<FILE ./dice.py>>>\nroll = 4\n<<<END>>>", want: "roll = 4\n", fix: true, log: "n2 fixed dice.py"},
		"the same again":    {answer: "<<<FILE dice.py>>>\nroll = 1\n<<<END>>>", want: "roll = 1\n", log: "approved by n2"},
		"no usable answer":  {answer: "Looks nice to me!", want: "roll = 1\n", note: "no usable answer", log: "no usable review"},
		"an error":          {answer: "error", want: "roll = 1\n", note: "the model fell over", log: "keeping the original"},
		"emptied":           {answer: "<<<FILE dice.py>>>\n\n<<<END>>>", want: "roll = 1\n", log: "much shorter"},
		"cut off":           {was: long, answer: "<<<FILE dice.py>>>\n" + strings.Repeat("x = 1\n", 39) + "<<<END>>>", want: long, log: "much shorter"},
		"shorter, but fine": {was: long, answer: "<<<FILE dice.py>>>\n" + strings.Repeat("x = 1\n", 41) + "<<<END>>>", want: strings.Repeat("x = 1\n", 41), fix: true, log: "fixed"},
	} {
		t.Run(name, func(t *testing.T) {
			r, seen := reviewRig(t, x.answer)
			if x.was != "" {
				writeAt(t, filepath.Join(r.task.repoDir(), "dice.py"), x.was)
			}
			r.c.reviewSubtask(shortCtx(t), r.task, r.spec, "n1")
			if got := r.written(t); got != x.want {
				t.Errorf("the file is now %q", got)
			}
			st := r.task.subtask("s1")
			if st.ReviewFix != x.fix || st.Status != "reviewing" || st.Reviewer != "n2" {
				t.Errorf("fix %v, status %s, by %s", st.ReviewFix, st.Status, st.Reviewer)
			}
			if x.note == "" && st.ReviewNote != "" || !strings.Contains(st.ReviewNote, x.note) {
				t.Errorf("note %q", st.ReviewNote)
			}
			if !strings.Contains(r.logs(), x.log) {
				t.Errorf("log:\n%s", r.logs())
			}
			if r.c.isReserved("n2") {
				t.Error("the reviewer is still kept")
			}
			if seen.Messages[0].Content != reviewSystem {
				t.Errorf("system prompt %q", seen.Messages[0].Content)
			}
			ask := seen.Messages[len(seen.Messages)-1].Content
			for _, w := range []string{"Files in this subtask:", "write roll()", "Your teammate wrote:\n<<<FILE dice.py>>>\n", "from dice import roll"} {
				if !strings.Contains(ask, w) {
					t.Errorf("the reviewer was not told %q:\n%s", w, ask)
				}
			}
			if strings.Contains(ask, "Write these files:") {
				t.Error("the reviewer was told to write the files")
			}
		})
	}
}

// A reviewer may only touch the files of the subtask it reviews.
func TestAReviewLeavesOtherFilesAlone(t *testing.T) {
	r, _ := reviewRig(t, "<<<FILE other.py>>>\nbroken\n<<<END>>>\n<<<FILE dice.py>>>\nroll = 6\n<<<END>>>")
	r.c.reviewSubtask(shortCtx(t), r.task, r.spec, "n1")
	if got := textAt(filepath.Join(r.task.repoDir(), "other.py")); got != "from dice import roll\n" {
		t.Errorf("another subtask's file is now %q", got)
	}
	if r.written(t) != "roll = 6\n" || !r.task.subtask("s1").ReviewFix {
		t.Error("the fix of its own file was lost")
	}
}

func TestAReviewIsSkippedWithoutASecondNode(t *testing.T) {
	for want, nodes := range map[string]map[string]string{
		"no second node with a model": {"n1": "coder-30b"},
		"much smaller":                {"n1": "coder-120b", "n2": "coder-1b"},
	} {
		r := newBonRig(t, nodes)
		t.Cleanup(r.task.flush)
		r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
			t.Error("a node was asked")
			return nil, errors.New("no")
		}
		start := time.Now()
		r.c.reviewSubtask(shortCtx(t), r.task, r.spec, "n1")
		if st := r.task.subtask("s1"); !strings.Contains(st.ReviewNote, want) || st.Reviewer != "" {
			t.Errorf("note %q by %q, want %q", st.ReviewNote, st.Reviewer, want)
		}
		if time.Since(start) > 10*time.Second {
			t.Error("it waited for a node that will not come")
		}
	}
}

// A busy second node is waited for, and Stop ends the wait.
func TestAReviewWaitsForABusyNode(t *testing.T) {
	r, _ := reviewRig(t, "<<<OK>>>")
	r.c.liveLocked("n2").reserved = r.c.slotsLocked("n2")
	ctx, cancel := context.WithCancel(shortCtx(t))
	done := make(chan struct{})
	go func() { r.c.reviewSubtask(ctx, r.task, r.spec, "n1"); close(done) }()
	select {
	case <-done:
		t.Fatal("it did not wait")
	case <-time.After(300 * time.Millisecond):
	}
	cancel()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("Stop did not end the wait")
	}
	if st := r.task.subtask("s1"); st.Reviewer != "" || st.ReviewNote != "" {
		t.Errorf("%+v", st)
	}
}

// fixRig is a task with one file and one test on a node that runs commands. runs answers each test run in turn (the last
// one again when they run out), fixes each planner request.
type fixRig struct {
	*bonRig
	cmds  []string
	asked []string
}

func newFixRig(t *testing.T, runs []ExecOutput, fixes []string) *fixRig {
	t.Helper()
	r := &fixRig{bonRig: newBonRig(t, map[string]string{"n1": "coder-30b"})}
	c, tk := r.c, r.task
	t.Cleanup(tk.flush)
	c.settings.AgentOff = true
	c.nodes["n1"].ExecEnabled = true
	c.nodes["n1"].Hello = &Hello{Shell: "sh", OS: "linux", Arch: "amd64", Tools: []ToolInfo{{Name: "python", Path: "/usr/bin/python3"}}}
	tk.Planner, tk.Status, tk.Round = "node:n1", "running", 1
	tk.Plan.Title, tk.Plan.TestCommand = "Dice", "python3 -m unittest"
	tk.addMsgLocked(TaskMessage{Role: "user", Kind: "text", Text: "a fair die please", Round: 1})
	writeAt(t, filepath.Join(tk.repoDir(), "dice.py"), "roll = 1\n")
	writeAt(t, filepath.Join(tk.repoDir(), "test_dice.py"), "import unittest\n")
	c.execStub = func(ctx context.Context, node string, argv []string, inputs []FileEntry) (*ExecOutput, error) {
		out := runs[min(len(r.cmds), len(runs)-1)]
		r.cmds = append(r.cmds, strings.Join(argv, " "))
		return &out, nil
	}
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		ans := fixes[min(len(r.asked), len(fixes)-1)]
		r.asked = append(r.asked, spec.Messages[len(spec.Messages)-1].Content)
		return &InferenceOutput{Text: ans, FinishReason: "stop"}, nil
	}
	return r
}

func (r *fixRig) state() (status, tests string, rounds int) {
	r.task.mu.Lock()
	defer r.task.mu.Unlock()
	return r.task.Status, r.task.TestStatus, r.task.FixRounds
}

func TestFixRoundsUntilTheTestsPass(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL one"}, {ExitCode: 1, StderrTail: "FAIL two"}, {StdoutTail: "OK"}},
		[]string{"<<<FILE ./dice.py>>>\nroll = 2\n<<<END>>>", "<<<FILE dice.py>>>\nroll = 3\n<<<END>>>\n<<<FILE test_dice.py>>>\nimport unittest # changed\n<<<END>>>\n<<<FILE ../away.py>>>\nno\n<<<END>>>"})
	r.task.Plan.SetupCommand = "pip install -r requirements.txt"
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 2 || len(r.cmds) != 3 || len(r.asked) != 2 {
		t.Fatalf("%s, tests %s, %d rounds, %d runs, asked %d times\n%s", s, tests, n, len(r.cmds), len(r.asked), r.logs())
	}
	if r.written(t) != "roll = 3\n" || r.task.TestOutput != "OK" {
		t.Errorf("file %q, output %q", r.written(t), r.task.TestOutput)
	}
	if !strings.Contains(r.cmds[0], "pip install") || !strings.Contains(r.cmds[0], "unittest") {
		t.Errorf("ran %q", r.cmds[0])
	}
	for i, want := range [][]string{
		{"Project: Dice", "a fair die please", "FAIL one", "pip install -r requirements.txt && python3 -m unittest", "roll = 1"},
		{"FAIL two", "Earlier fix rounds", "- round 1 changed dice.py", "roll = 2"},
	} {
		for _, w := range want {
			if !strings.Contains(r.asked[i], w) {
				t.Errorf("fix round %d was not told %q:\n%s", i+1, w, r.asked[i])
			}
		}
	}
	if strings.Contains(r.asked[0], "Earlier fix rounds") {
		t.Error("the first round was told of earlier ones")
	}
	if !slices.Contains(r.task.Touched, "dice.py") || slices.Contains(r.task.Touched, "../away.py") {
		t.Errorf("touched %v", r.task.Touched)
	}
	for _, w := range []string{"also changed tests (test_dice.py)", "Ignored a fix for ../away.py", "fix round 2 of"} {
		if !strings.Contains(r.logs(), w) {
			t.Errorf("the log does not say %q:\n%s", w, r.logs())
		}
	}
	if !there(filepath.Join(r.task.dir, "result.zip")) || r.task.ResultBytes == 0 {
		t.Error("there is nothing to download")
	}
	if there(filepath.Join(r.task.dir, "away.py")) {
		t.Error("a fix was written outside the project")
	}
}

// A change that deleted hundreds of files does not push the failure out of what the fixer reads.
func TestManyDeletedFilesDoNotHideTheFailure(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "what went wrong is here"}, {StdoutTail: "OK"}}, []string{"<<<FILE dice.py>>>\nroll = 2\n<<<END>>>"})
	for i := range 400 {
		f := fmt.Sprintf("old/%s_%03d.py", strings.Repeat("long_name_", 8), i)
		writeAt(t, filepath.Join(r.task.repoDir(), f), "x = 1\n")
		if err := r.task.removeFile(f); err != nil {
			t.Fatal(err)
		}
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if len(r.asked) != 1 || !strings.Contains(r.asked[0], "what went wrong is here") || !strings.Contains(r.asked[0], "and 380 more") {
		t.Errorf("asked %d times; the request: %s", len(r.asked), clipText(strings.Join(r.asked, ""), 1500))
	}
}

func TestFixRoundsStopAtTheLimit(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: strings.Repeat("x", 13000) + "FAIL"}},
		[]string{"<<<FILE dice.py>>>\nroll = 2\n<<<END>>>", "<<<FILE dice.py>>>\nroll = 3\n<<<END>>>"})
	r.task.MaxFix = 2
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "failing" || n != 2 || len(r.cmds) != 3 {
		t.Errorf("%s, tests %s, %d rounds, %d runs", s, tests, n, len(r.cmds))
	}
	if out := r.task.TestOutput; len(out) > 12010 || !strings.HasPrefix(out, "…") || !strings.HasSuffix(out, "FAIL") {
		t.Errorf("kept %d bytes of output", len(out))
	}
	last := r.task.Messages[len(r.task.Messages)-1]
	if last.Kind != "result" || !strings.Contains(last.Text, "still fail after 2 fix rounds") || !slices.Equal(last.Files, []string{"dice.py"}) {
		t.Errorf("the result says %q, files %v", last.Text, last.Files)
	}
}

func TestAFixThatChangesNothingEndsTheRounds(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL"}}, []string{"I see no problem."})
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "failing" || n != 0 || len(r.cmds) != 1 {
		t.Errorf("%s, tests %s, %d rounds, %d runs", s, tests, n, len(r.cmds))
	}
}

func TestAPlannerErrorDuringAFixFailsTheTask(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL"}}, []string{""})
	r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
		return nil, errors.New("out of memory")
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if s, _, _ := r.state(); s != "failed" || !strings.Contains(r.task.Error, "out of memory") {
		t.Errorf("%s: %q", s, r.task.Error)
	}
}

// Tests that never ran are not called failing, and never lead to fix rounds.
func TestTestsThatCannotRun(t *testing.T) {
	for name, x := range map[string]struct {
		set func(r *fixRig)
		log string
	}{
		"no test command":       {func(r *fixRig) { r.task.Plan.TestCommand = " "; r.task.Plan.SetupCommand = "pip install x" }, "no automated tests"},
		"no test files":         {func(r *fixRig) { os.Remove(filepath.Join(r.task.repoDir(), "test_dice.py")) }, "no test files"},
		"no node runs commands": {func(r *fixRig) { r.c.nodes["n1"].ExecEnabled = false }, "Allow commands"},
		"a missing program":     {func(r *fixRig) { r.c.nodes["n1"].Hello.Tools = nil }, "so the tests were not run"},
		"the node refused":      {func(r *fixRig) { r.failRun(errors.New("no shell here")) }, "no shell here"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newFixRig(t, []ExecOutput{{StdoutTail: "OK"}}, []string{"<<<FILE dice.py>>>\nroll = 9\n<<<END>>>"})
			x.set(r)
			r.c.testAndFix(shortCtx(t), r.task)
			if s, tests, n := r.state(); s != "done" || tests != "skipped" || n != 0 || len(r.asked) != 0 || len(r.cmds) != 0 {
				t.Errorf("%s, tests %s, %d rounds, asked %d, ran %v", s, tests, n, len(r.asked), r.cmds)
			}
			if !strings.Contains(r.logs(), x.log) {
				t.Errorf("log:\n%s", r.logs())
			}
		})
	}
}

func (r *fixRig) failRun(err error) {
	r.c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) { return nil, err }
}

// A node that goes away during the tests costs no fix round: the same round runs again.
func TestTestsRunAgainWhenTheNodeGoesAway(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{StdoutTail: "OK"}}, []string{""})
	good, n := r.c.execStub, 0
	r.c.execStub = func(ctx context.Context, node string, argv []string, in []FileEntry) (*ExecOutput, error) {
		if n++; n == 1 {
			return nil, &ErrInfo{Code: "lost", Message: "the node went away"}
		}
		return good(ctx, node, argv, in)
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, rounds := r.state(); s != "done" || tests != "passed" || rounds != 0 || n != 2 || len(r.asked) != 0 {
		t.Errorf("%s, tests %s, %d rounds, %d runs\n%s", s, tests, rounds, n, r.logs())
	}
}

// Stop during a test run leaves the task as Stop set it.
func TestStopDuringTheTests(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1}}, []string{""})
	ctx, cancel := context.WithCancel(shortCtx(t))
	r.c.execStub = func(context.Context, string, []string, []FileEntry) (*ExecOutput, error) {
		cancel()
		return nil, errCancelled
	}
	r.c.testAndFix(ctx, r.task)
	if s, tests, _ := r.state(); s != "testing" || tests != "" || len(r.asked) != 0 || there(filepath.Join(r.task.dir, "result.zip")) {
		t.Errorf("%s, tests %q", s, tests)
	}
}

func TestUsualTestCommand(t *testing.T) {
	for _, x := range []struct {
		files map[string]string
		want  string
	}{
		{map[string]string{"README.md": "x"}, ""},
		{map[string]string{"main.py": "import unittest"}, ""},
		{map[string]string{"test_a.py": "import unittest"}, "python3 -m unittest discover"},
		{map[string]string{"test_a.py": "import pytest"}, ""},
		{map[string]string{"tests/test_a.py": "import unittest", "test_b.py": "import unittest"}, "python3 -m unittest discover -s tests"},
		{map[string]string{"go.mod": "module x", "main.go": "package main"}, "go vet ./..."},
		{map[string]string{"go.mod": "module x", "main_test.go": "package main"}, "go vet ./... && go test ./..."},
		{map[string]string{"main.go": "package main"}, "go vet ./..."},
		{map[string]string{"sub/main.go": "package main"}, ""},
		{map[string]string{"Cargo.toml": "[package]"}, "cargo test"},
		{map[string]string{"package.json": `{"scripts": {"test": "node --test"}}`}, "npm test"},
		{map[string]string{"package.json": `{"scripts": {"test": "jest"}, "devDependencies": {"jest": "^30"}}`}, ""},
		{map[string]string{"package.json": `{"scripts": {"test": "echo \"Error: no test specified\" && exit 1"}}`}, ""},
		{map[string]string{"package.json": `{"name": "x"}`}, ""},
		{map[string]string{"package.json": "{"}, ""},
	} {
		dir := t.TempDir()
		for f, s := range x.files {
			writeAt(t, filepath.Join(dir, f), s)
		}
		if got := usualTestCommand(dir); got != x.want {
			t.Errorf("%v: %q, want %q", x.files, got, x.want)
		}
	}
}

// A planner node that restarts in the middle of a fix is waited for; a cloud planner, or too many tries, is not.
func TestWaitingForThePlannerNode(t *testing.T) {
	r := newFixRig(t, nil, nil)
	tries, cause := 0, errors.New("the node is offline")
	if !r.c.waitPlannerBack(shortCtx(t), r.task, cause, &tries) || tries != 1 || !strings.Contains(r.logs(), "n1 is back") {
		t.Errorf("not waited for (%d):\n%s", tries, r.logs())
	}
	tries = 3
	if r.c.waitPlannerBack(shortCtx(t), r.task, cause, &tries) {
		t.Error("a fourth try")
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if tries = 0; r.c.waitPlannerBack(ctx, r.task, cause, &tries) {
		t.Error("waited after Stop")
	}
	r.task.Planner = "claude"
	if tries = 0; r.c.waitPlannerBack(shortCtx(t), r.task, cause, &tries) || tries != 0 {
		t.Error("waited for a cloud planner")
	}
}

// roundsTask has two finished rounds: the first added a.txt, the second changed it, added sub/b.txt and deleted run.sh.
func roundsTask(t *testing.T) (*Controller, *Task) {
	t.Helper()
	tk := editFixture("done")
	tk.ID, tk.Subtasks, tk.Touched, tk.ResultBytes = "t1", []*SubtaskState{}, []string{"a.txt"}, 5
	c := rerunController(t, tk)
	t.Cleanup(tk.flush)
	writeAt(t, filepath.Join(tk.repoDir(), "run.sh"), "echo hi\n")
	if err := os.Chmod(filepath.Join(tk.repoDir(), "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		if err != nil {
			t.Fatal(err)
		}
	}
	tk.Round = 1
	must(tk.writeFile("a.txt", "one\n"))
	tk.Round = 2
	must(tk.writeFile("a.txt", "two\n"))
	must(tk.writeFile("sub/b.txt", "b\n"))
	must(tk.writeFile("run.sh", "echo changed\n"))
	return c, tk
}

func askRound(c *Controller, h http.HandlerFunc, id, query string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/?"+query, nil)
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, r)
	return w
}

func TestSeeingAndUndoingARound(t *testing.T) {
	c, tk := roundsTask(t)
	repo := tk.repoDir()
	var rounds struct{ Rounds []roundInfo }
	json.Unmarshal(askRound(c, c.handleTaskRounds, "t1", "").Body.Bytes(), &rounds)
	if want := []roundInfo{{Round: 1, Files: 1}, {Round: 2, Files: 3, Undoable: true}}; !slices.Equal(rounds.Rounds, want) {
		t.Errorf("rounds %+v", rounds.Rounds)
	}
	var ch struct {
		Files                []fileChange
		Undoable, Rewindable bool
	}
	os.Remove(filepath.Join(repo, "run.sh"))
	json.Unmarshal(askRound(c, c.handleTaskChanges, "t1", "round=2").Body.Bytes(), &ch)
	want := []fileChange{{Path: "a.txt", Status: "modified", Before: "one\n", After: "two\n"},
		{Path: "run.sh", Status: "modified", Before: "echo hi\n", Gone: true}, {Path: "sub/b.txt", Status: "added", After: "b\n"}}
	if !slices.Equal(ch.Files, want) || !ch.Undoable || ch.Rewindable {
		t.Errorf("%+v", ch)
	}
	json.Unmarshal(askRound(c, c.handleTaskChanges, "t1", "round=1").Body.Bytes(), &ch)
	if ch.Undoable || !ch.Rewindable {
		t.Errorf("round 1: %+v", ch)
	}

	for q, code := range map[string]int{"round=0": 400, "round=x": 400, "": 400, "round=1": 409, "round=3": 409} {
		if w := askRound(c, c.handleUndoRound, "t1", q); w.Code != code {
			t.Errorf("undo %q: %d %s", q, w.Code, w.Body)
		}
	}
	for q, code := range map[string]int{"round=0": 400, "": 400, "round=3": 404} {
		if w := askRound(c, c.handleTaskChanges, "t1", q); w.Code != code {
			t.Errorf("changes %q: %d %s", q, w.Code, w.Body)
		}
	}
	tk.Status = "running"
	if w := askRound(c, c.handleUndoRound, "t1", "round=2"); w.Code != 409 {
		t.Errorf("undone while it works: %d", w.Code)
	}
	json.Unmarshal(askRound(c, c.handleTaskRounds, "t1", "").Body.Bytes(), &rounds)
	if rounds.Rounds[1].Undoable {
		t.Error("offered while it works")
	}
	tk.Status = "done"
	for _, h := range []http.HandlerFunc{c.handleUndoRound, c.handleTaskChanges, c.handleTaskRounds} {
		if w := askRound(c, h, "nope", "round=2"); w.Code != 404 {
			t.Errorf("a task that is not there: %d", w.Code)
		}
	}

	if w := askRound(c, c.handleUndoRound, "t1", "round=2"); w.Code != 200 || !strings.Contains(w.Body.String(), `"files":3`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := treeOf(t, repo); got != "a.txt=one\n run.sh=echo hi\n" {
		t.Errorf("after the undo: %v", got)
	}
	if there(filepath.Join(repo, "sub")) {
		t.Error("an empty folder is left")
	}
	if st, err := os.Stat(filepath.Join(repo, "run.sh")); err != nil || unixModes() && st.Mode().Perm() != 0o755 {
		t.Errorf("run.sh can no longer be run: %v %v", st, err)
	}
	if tk.Touched != nil || tk.ResultBytes != 0 || !slices.Equal(tk.roundNumbers(), []int{1}) {
		t.Errorf("touched %v, zip %d, rounds %v", tk.Touched, tk.ResultBytes, tk.roundNumbers())
	}
	if w := askRound(c, c.handleUndoRound, "t1", "round=1"); w.Code != 200 {
		t.Errorf("then round 1: %d %s", w.Code, w.Body)
	}
	if there(filepath.Join(repo, "a.txt")) {
		t.Error("a.txt was added in round 1")
	}
}

// When a kept original is gone the undo fails and keeps what is left of the round.
func TestAnUndoThatCannotFinish(t *testing.T) {
	c, tk := roundsTask(t)
	orig := filepath.Join(tk.roundDir(2), "orig")
	os.Remove(filepath.Join(orig, "a.txt"))
	if w := askRound(c, c.handleUndoRound, "t1", "round=2"); w.Code != 500 {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if textAt(filepath.Join(tk.repoDir(), "a.txt")) != "two\n" || !there(filepath.Join(orig, "run.sh")) {
		t.Error("the round was thrown away")
	}
}

func editMsg(c *Controller, id, msg, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue("id", id)
	r.SetPathValue("msg", msg)
	w := httptest.NewRecorder()
	c.handleEditMessage(w, r)
	return w
}

func TestEditingAnEarlierRequest(t *testing.T) {
	c, tk := roundsTask(t)
	now := time.Now()
	tk.Prompt, tk.Plan, tk.Approved, tk.Ended = "Build a greeter", &Plan{Title: "Greeter"}, &now, &now
	tk.TestStatus, tk.TestOutput, tk.FixRounds, tk.Error, tk.BuildStatus, tk.Declined, tk.Asked = "failing", "x", 3, "bad", "failed", true, true
	tk.Steering = []string{"old note"}
	tk.Subtasks = []*SubtaskState{{ID: "s1"}}
	tk.Messages[0].Images = []string{"a.png"}
	for _, x := range []struct {
		id, msg, body string
		code          int
	}{
		{"nope", "m1", `{"text":"x"}`, 404}, {"t1", "m1", `{"text":"  "}`, 400}, {"t1", "m1", `{`, 400}, {"t1", "m3", `{"text":"x"}`, 409},
	} {
		if w := editMsg(c, x.id, x.msg, x.body); w.Code != x.code {
			t.Errorf("%+v: %d %s", x, w.Code, w.Body)
		}
	}
	if textAt(filepath.Join(tk.repoDir(), "a.txt")) != "two\n" {
		t.Fatal("a refused edit put files back")
	}
	if w := editMsg(c, "t1", "m1", `{"text":" Build a louder greeter "}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := treeOf(t, tk.repoDir()); got != "run.sh=echo hi\n" {
		t.Errorf("files are not as before the request: %v", got)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Prompt != "Build a louder greeter" || tk.Round != 3 || tk.Plan != nil || tk.Approved != nil || len(tk.Subtasks) != 0 ||
		tk.TestStatus != "" || tk.TestOutput != "" || tk.FixRounds != 0 || tk.BuildStatus != "" || tk.Declined || tk.Asked || tk.Steering != nil || tk.Touched != nil {
		t.Errorf("left over from the old round: %+v", tk)
	}
	for _, m := range tk.Messages[:5] {
		if !m.Superseded {
			t.Errorf("%s is not dimmed", m.ID)
		}
	}
	if e := tk.Messages[5]; e.Kind != "event" || !strings.Contains(e.Text, "4 files put back") || e.Superseded {
		t.Errorf("%+v", e)
	}
	if m := tk.Messages[6]; m.Role != "user" || m.Text != "Build a louder greeter" || !m.Edited || m.Round != 3 || !slices.Equal(m.Images, []string{"a.png"}) {
		t.Errorf("%+v", m)
	}
}

// Editing the last request puts back only what that request changed, and leaves the task's prompt.
func TestEditingTheLastRequest(t *testing.T) {
	c, tk := roundsTask(t)
	tk.Prompt = "Build a greeter"
	if w := editMsg(c, "t1", "m4", `{"text":"Add --loud"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := treeOf(t, tk.repoDir()); got != "a.txt=one\n run.sh=echo hi\n" {
		t.Errorf("%v", got)
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Prompt != "Build a greeter" || tk.Messages[0].Superseded || tk.Messages[2].Superseded || !tk.Messages[3].Superseded {
		t.Errorf("prompt %q, %+v", tk.Prompt, tk.Messages)
	}
}

// Before the work starts an edit replaces the request in the same round and touches no files.
func TestEditingBeforeTheWorkStarts(t *testing.T) {
	c, tk := roundsTask(t)
	tk.Status, tk.Plan = "awaiting_approval", &Plan{Title: "Name"}
	if w := editMsg(c, "t1", "m4", `{"text":"Add --loud"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if textAt(filepath.Join(tk.repoDir(), "a.txt")) != "two\n" {
		t.Error("files were put back")
	}
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if tk.Round != 2 || tk.Plan != nil {
		t.Errorf("round %d, plan %v", tk.Round, tk.Plan)
	}
	if m := tk.Messages[5]; m.Text != "Add --loud" || m.Round != 2 || !m.Edited {
		t.Errorf("%+v", m)
	}
}

func redoRig(t *testing.T) (*Controller, *Task, func(sid, body string) *httptest.ResponseRecorder) {
	t.Helper()
	now := time.Now()
	tk := &Task{ID: "t1", Status: "failed", Planner: "claude", Approved: &now, Ended: &now, Error: "bad", TestStatus: "failing", TestOutput: "x",
		FixRounds: 2, BuildStatus: "failed", BuildOutput: "y", CapUSD: 1, ProjectID: "p1",
		Plan: &Plan{Subtasks: []PlanSubtask{{ID: "s1", Title: "Write it", Files: []string{"a.txt"}}, {ID: "s2", Title: "Look", Kind: "investigate"}}},
		Subtasks: []*SubtaskState{{ID: "s1", Status: "failed", Node: "n9", NodeName: "n9", Error: "bad", Attempts: 3, ByPlanner: true, Reviewer: "n2",
			ReviewFix: true, ReviewNote: "x", BestOf: "y", BestOfN: 3, BestOfRound: 1, Started: &now, Ended: &now}, {ID: "s2", Status: "done"}}}
	c := rerunController(t, tk)
	t.Cleanup(tk.flush)
	c.nodes["n1"].Name = "Desk"
	p := &Project{ID: "p1", slot: make(chan struct{}, 1)}
	p.slot <- struct{}{} // another task of the project works, so this one waits instead of running
	c.projects = map[string]*Project{"p1": p}
	return c, tk, func(sid, body string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "/", strings.NewReader(body))
		r.SetPathValue("id", "t1")
		r.SetPathValue("sid", sid)
		w := httptest.NewRecorder()
		c.handleRedoSubtask(w, r)
		return w
	}
}

func TestRedoingOneSubtask(t *testing.T) {
	c, tk, redo := redoRig(t)
	if w := redo("s1", `{"node":" n1 ","note":" use tabs ","cap_usd":5}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	tk.mu.Lock()
	if got := *tk.Subtasks[0]; !reflect.DeepEqual(got, SubtaskState{ID: "s1", Status: "pending", Prefer: "n1", RedoNote: "use tabs"}) {
		t.Errorf("%+v", got)
	}
	if tk.Subtasks[1].Status != "done" {
		t.Error("the other subtask starts again too")
	}
	if tk.CapUSD != 5 || tk.Ended != nil || tk.Error != "" || tk.TestStatus != "" || tk.TestOutput != "" || tk.FixRounds != 0 || tk.BuildStatus != "" || tk.BuildOutput != "" {
		t.Errorf("%+v", tk)
	}
	if m := tk.Messages[0]; m.Text != "Redoing Write it on Desk, then running the tests again. Your note: use tabs" {
		t.Errorf("%q", m.Text)
	}
	tk.mu.Unlock()
	if w := redo("s1", `{}`); w.Code != 409 {
		t.Errorf("again while it runs: %d", w.Code)
	}
	_ = c
}

func TestRedoThatIsRefused(t *testing.T) {
	for name, x := range map[string]struct {
		sid, body string
		code      int
		set       func(*Task)
	}{
		"no such subtask":             {"s9", `{}`, 404, nil},
		"an investigate step":         {"s2", `{}`, 409, nil},
		"a node that is gone":         {"s1", `{"node":"n7"}`, 400, nil},
		"the planner without a key":   {"s1", `{"node":"planner"}`, 409, nil},
		"no plan was approved":        {"s1", `{}`, 404, func(t *Task) { t.Approved = nil }},
		"not JSON":                    {"s1", `nope`, 400, nil},
		"a task that waits for a yes": {"s1", `{}`, 409, func(t *Task) { t.Status = "awaiting_approval" }},
	} {
		_, tk, redo := redoRig(t)
		if x.set != nil {
			x.set(tk)
		}
		was := tk.Status
		if w := redo(x.sid, x.body); w.Code != x.code {
			t.Errorf("%s: %d %s", name, w.Code, w.Body)
		}
		if tk.Status != was || tk.Subtasks[0].Status != "failed" || tk.CapUSD != 1 {
			t.Errorf("%s changed the task", name)
		}
	}
	for _, status := range []string{"done", "cancelled"} {
		_, tk, redo := redoRig(t)
		tk.Status = status
		if w := redo("s1", `{}`); w.Code != 200 {
			t.Errorf("a %s task: %d %s", status, w.Code, w.Body)
		}
		tk.mu.Lock()
		if tk.Subtasks[0].Prefer != "strongest" || tk.CapUSD != 1 || !strings.Contains(tk.Messages[0].Text, "the strongest free node") {
			t.Errorf("%+v", tk.Subtasks[0])
		}
		tk.mu.Unlock()
	}
}

func TestARedoWaitsForTheChosenNode(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "a", "n2": "b"})
	st := r.task.subtask("s1")
	st.Prefer = "n2"
	if got := r.c.preferredNode(r.task, st, []nodeScore{{ID: "n1"}, {ID: "n2"}}, 0); got != "n2" {
		t.Errorf("%q", got)
	}
	if got := r.c.preferredNode(r.task, st, []nodeScore{{ID: "n1"}}, preferWait); got != "" || st.Prefer != "n2" {
		t.Errorf("%q", got)
	}
	if got := r.c.preferredNode(r.task, st, nil, 2*preferWait); got != "" {
		t.Errorf("%q", got)
	}
	if got := r.c.preferredNode(r.task, st, []nodeScore{{ID: "n1"}}, preferWait+time.Second); got != "n1" || st.Prefer != "" {
		t.Errorf("%q, prefers %q", got, st.Prefer)
	}
}

func TestThePlannerWritesASubtaskAgain(t *testing.T) {
	r := newFixRig(t, nil, []string{"<<<FILE dice.py>>>\nroll = 6\n<<<END>>>"})
	st := r.task.subtask("s1")
	st.Error = "old"
	run := func() error {
		done := make(chan error, 1)
		r.c.redoByPlanner(shortCtx(t), r.task, r.spec, st, func(err error) { done <- err })
		select {
		case err := <-done:
			return err
		case <-time.After(25 * time.Second):
			t.Fatal("no answer")
			return nil
		}
	}
	if err := run(); err != nil || st.Status != "done" || !st.ByPlanner || st.Error != "" || st.Ended == nil || st.NodeName != "the planner" || r.written(t) != "roll = 6\n" {
		t.Errorf("%v: %+v", err, st)
	}
	r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
		return nil, errors.New("too big")
	}
	st.ByPlanner = false
	if err := run(); err != nil || st.Status != "failed" || !strings.Contains(st.Error, "too big") || st.ByPlanner {
		t.Errorf("%v: %+v", err, st)
	}
	r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) { return nil, errCancelled }
	if err := run(); !errors.Is(err, errCancelled) || st.Status != "running" {
		t.Errorf("%v: %+v", err, st)
	}
}

// Which nodes may change model for a task: never one that is busy, paused, pooled or serving somebody else's program.
func TestNodesThatKeepTheirModelForATask(t *testing.T) {
	r := newBonRig(t, map[string]string{"own": "", "paused": "", "vllm": "", "pool": "", "helper": "", "setup": "", "off": "", "label": ""})
	c := r.c
	for id, n := range c.nodes {
		n.TaskModels = ptrTo(id != "off")
		n.Labels = []string{"gpu"}
		n.Hello = &Hello{OS: "linux", Arch: "amd64"}
	}
	c.nodes["label"].Labels = nil
	c.liveLocked("paused").hb.Paused, c.liveLocked("vllm").hb.Engine = true, "vllm"
	c.nodes["pool"].Pool = []string{"helper"}
	c.pipelines["setup"] = &pipeline{}
	r.task.NodeLabel = "gpu"
	w := askRound(c, func(w http.ResponseWriter, q *http.Request) {
		c.tasks = map[string]*Task{"t1": r.task}
		c.handleTaskModelPlan(w, q)
	}, "t1", "")
	var got struct {
		Swaps, Kept []ModelSwap
		Cap         float64 `json:"default_cap_gb"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.Cap != defaultModelCapGB || got.Swaps == nil {
		t.Fatalf("%v %s", err, w.Body)
	}
	why := map[string]string{}
	for _, k := range got.Kept {
		why[k.Node] = k.Skip
		if k.NodeName != k.Node {
			t.Errorf("no name: %+v", k)
		}
	}
	for _, id := range []string{"paused", "vllm", "pool", "helper", "setup"} {
		if !strings.HasPrefix(why[id], "busy") {
			t.Errorf("%s: %q", id, why[id])
		}
	}
	if why["off"] != "not allowed to change model" || strings.HasPrefix(why["own"], "busy") {
		t.Errorf("%v", why)
	}
	if _, listed := why["label"]; listed {
		t.Error("a node without the task's label is listed")
	}
	if w := askRound(c, c.handleTaskModelPlan, "nope", ""); w.Code != 404 {
		t.Errorf("%d", w.Code)
	}
}

func ptrTo[T any](v T) *T { return &v }

// Loading a model for a task: every reason not to says so, and leaves the node's own settings alone.
func TestLoadingForATaskThatCannot(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "old"})
	c, ctx := r.c, shortCtx(t)
	c.models["m"] = &ModelRec{Name: "m", Status: "ready"}
	c.models["half"] = &ModelRec{Name: "half", Status: "downloading"}
	load := func(id, name string) error { return c.loadWithPrefs(ctx, id, ModelLoad{Name: name}, 0) }
	if err := load("gone", "m"); err == nil || err.Error() != msgNodeOffline {
		t.Errorf("%v", err)
	}
	for _, name := range []string{"half", "none"} {
		if err := load("n1", name); err == nil || !strings.Contains(err.Error(), name+" is not ready") {
			t.Errorf("%v", err)
		}
	}
	c.liveLocked("n1").reserved = 1
	if err := load("n1", "m"); !errors.Is(err, errNodeStayedBusy) {
		t.Errorf("%v", err)
	}
	c.liveLocked("n1").reserved = 0
	c.pipelines["n1"] = &pipeline{}
	if err := load("n1", "m"); !errors.Is(err, errNodeSettingUp) {
		t.Errorf("%v", err)
	}
	if c.nodes["n1"].LoadPrefs != nil {
		t.Error("the node's settings changed")
	}
	if err := c.loadForTask(ctx, "n1", "no-such-model", ""); err == nil || !strings.Contains(err.Error(), "neither in the library nor in the catalog") {
		t.Errorf("%v", err)
	}
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	if err := c.loadWithPrefs(stopped, "n1", ModelLoad{Name: "m"}, time.Minute); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
	if err := c.ensureInLibrary(stopped, "half"); !errors.Is(err, context.Canceled) {
		t.Errorf("%v", err)
	}
}

// A task does not work out its models again after a restart, but does when it runs again after they were put back.
func TestModelsAreChosenOncePerRun(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "m"})
	tk := r.task
	t.Cleanup(tk.flush)
	r.c.prepareTaskModels(shortCtx(t), tk)
	if tk.ModelSwaps != nil {
		t.Error("chosen without being asked")
	}
	tk.AutoModels = true
	r.c.prepareTaskModels(shortCtx(t), tk)
	if tk.ModelSwaps == nil || !strings.Contains(r.logs(), "every node keeps its model") {
		t.Errorf("%v\n%s", tk.ModelSwaps, r.logs())
	}
	tk.ModelSwaps = []ModelSwap{{Node: "n1", State: "loaded"}}
	r.c.prepareTaskModels(shortCtx(t), tk)
	if len(tk.ModelSwaps) != 1 {
		t.Error("chosen again on a resume")
	}
	tk.SwapsOver = true
	r.c.prepareTaskModels(shortCtx(t), tk)
	if len(tk.ModelSwaps) != 0 || tk.SwapsOver {
		t.Error("not chosen again for a new run")
	}
}

// Rust keeps its unit tests in the source files, so cargo test runs without a file that is named like a test.
func TestCargoTestRunsWithTestsInTheSource(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 0, StdoutTail: "test tests::adds ... ok"}}, []string{""})
	os.Remove(filepath.Join(r.task.repoDir(), "test_dice.py"))
	r.c.nodes["n1"].Hello.Tools = append(r.c.nodes["n1"].Hello.Tools, ToolInfo{Name: "cargo", Path: "/usr/bin/cargo"})
	writeAt(t, filepath.Join(r.task.repoDir(), "Cargo.toml"), "[package]\nname=\"dice\"\n")
	writeAt(t, filepath.Join(r.task.repoDir(), "src/lib.rs"), "#[cfg(test)]\nmod tests{\n #[test]\n fn adds(){}\n}\n")
	r.task.Plan.TestCommand = "cargo test"
	r.c.testAndFix(shortCtx(t), r.task)
	if status, tests, _ := r.state(); len(r.cmds) != 1 || status != "done" || tests != "passed" {
		t.Errorf("%d commands, %s, tests %s", len(r.cmds), status, tests)
	}
}
