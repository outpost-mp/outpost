package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func findings(file, line, problem string) string {
	b, _ := json.Marshal(map[string]any{"findings": []any{map[string]string{"file": file, "line": line, "problem": problem}}})
	return string(b)
}

// A fault that is found is fixed, the fix is pushed and checked, and the change is read again before it is merged.
func TestReviewIsFixedBeforeTheMerge(t *testing.T) {
	c, p, h := finishFixture(t)
	var reads atomic.Int32
	var fix atomic.Value
	h.say = func(system, user string) string {
		switch system {
		case pullReviewSystem:
			reads.Add(1)
			if strings.Contains(user, "+new") {
				return "Let me see. {maybe}\n```json\n" + findings("a.txt", "+ new", "It says new.") + "\n```"
			}
		case remarkSystem:
			if !strings.Contains(user, "+new") {
				return `{"why":"gone","real":false}`
			}
		case pullAskSystem:
		default:
			fix.Store(user)
			return "<<<FILE a.txt>>>\nbetter\n<<<END>>>\n"
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "The checks on dev passed after pull request #1")
	if gitT(t, h.bare, "show", "dev:a.txt") != "better" || reads.Load() != 2 {
		t.Errorf("%d readings\n%s", reads.Load(), taskEvents(a))
	}
	if s, _ := fix.Load().(string); !strings.Contains(s, "a.txt, at \"new\": It says new.") {
		t.Errorf("the fixer got:\n%s", s)
	}
	if merged, opened := h.count(); merged != 1 || opened != 1 || a.Round != 1 || a.CIFixes != 0 {
		t.Errorf("%d merged, %d opened, round %d, %d CI fixes", merged, opened, a.Round, a.CIFixes)
	}
	if r := a.SelfReview; r.Fixes != 1 || len(r.Remarks) != 1 || r.Remarks[0].State != remarkFixed {
		t.Errorf("%+v", r)
	}
}

// What a weak model makes up does not reach the fixer: a line that is not in the change, words that are not in the
// request, and a remark that is wrong at the second look.
func TestReviewDropsWhatIsMadeUp(t *testing.T) {
	c, p, h := finishFixture(t)
	var fixes, looks atomic.Int32
	h.say = func(system, user string) string {
		switch system {
		case pullReviewSystem:
			return `{"findings":[{"file":"a.txt","line":"x := nil","problem":"crash"},{"file":"a.txt","line":"new","problem":"wrong word"}]}`
		case pullAskSystem:
			return `{"points":[{"asked":"add a database for it","done":false,"where":"none"},{"asked":"Change a.txt","done":true,"where":"a.txt"}]}`
		case remarkSystem:
			looks.Add(1)
			return `{"why":"It is the word that was asked for.","real":false}`
		}
		fixes.Add(1)
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "The checks on dev passed after pull request #1")
	if fixes.Load() != 0 || looks.Load() != 1 || !hasEvent(a, "found nothing to fix") {
		t.Errorf("%d fixes, %d looks\n%s", fixes.Load(), looks.Load(), taskEvents(a))
	}
}

func TestReviewStops(t *testing.T) {
	for name, x := range map[string]struct {
		say  func(n int32, system string) string
		want string
	}{
		"an answer nobody can read": {func(_ int32, system string) string {
			if system == pullReviewSystem {
				return "Looks good to me!"
			}
			return ""
		}, "could not read its own pull request"},
		"faults that quote nothing": {func(_ int32, system string) string {
			if system == pullReviewSystem {
				return findings("a.txt", "somewhere near the top", "wrong")
			}
			return ""
		}, "could not read its own pull request"},
		"a fault that no fix settles": {func(n int32, system string) string {
			switch system {
			case pullReviewSystem:
				return findings("a.txt", "always", "wrong")
			case pullAskSystem, remarkSystem:
				return ""
			}
			return fmt.Sprintf("<<<FILE a.txt>>>\nalways %d\n<<<END>>>\n", n)
		}, "still finds 1 fault after 3 rounds of fixes"},
		"a missing test that the fixer leaves out": {func(_ int32, system string) string {
			switch system {
			case pullAskSystem:
				return `{"points":[{"asked":"change A.TXT","done":false,"where":"no test"}]}`
			case pullReviewSystem, remarkSystem:
				return ""
			}
			return "I would not."
		}, "the fix for it changed nothing"},
	} {
		t.Run(name, func(t *testing.T) {
			c, p, h := finishFixture(t)
			var n atomic.Int32
			h.say = func(system, _ string) string { return x.say(n.Add(1), system) }
			a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
			writeAt(t, filepath.Join(a.repoDir(), "a.txt"), "always\n")
			c.exportRound(a, p)
			waitEvent(t, a, x.want)
			if merged, _ := h.count(); merged != 0 || a.Status != "done" || a.FinishStopped == "" || a.CIBack != nil {
				t.Errorf("%d merged, %s, stopped %q", merged, a.Status, a.FinishStopped)
			}
		})
	}
}

// The fixer changed nothing and says why; at the third look the remark is wrong.
func TestReviewRemarkTheAuthorRefutes(t *testing.T) {
	c, p, h := finishFixture(t)
	h.say = func(system, user string) string {
		switch system {
		case pullReviewSystem:
			return findings("a.txt", "new", "wrong")
		case pullAskSystem:
			return ""
		case remarkSystem:
			if strings.Contains(user, "The author of the change looked") {
				return `{"why":"right","real":false}`
			}
			return ""
		}
		return "It is right as it is."
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "The checks on dev passed after pull request #1")
}

// The base branch moving does not bring another reading, and a person's follow-up does.
func TestReviewIsKeptForTheSameChange(t *testing.T) {
	c, p, h := finishFixture(t)
	h.strict = true
	var reads atomic.Int32
	h.say = func(system, _ string) string {
		if system == pullReviewSystem {
			reads.Add(1)
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	h.set(func() { h.faults = 1 })
	c.exportRound(a, p)
	h.set(func() { h.checks[gitT(t, h.bare, "rev-parse", a.GitBranch)] = "" })
	commitTo(t, h.seed, "dev", "other.txt", "x\n")
	h.set(func() { h.checks = map[string]string{} })
	waitEvent(t, a, "The checks on dev passed after pull request #1")
	if reads.Load() != 1 {
		t.Errorf("read %d times", reads.Load())
	}
}

func TestReviewWaitsWhileThePauseLasts(t *testing.T) {
	w := &ciWatch{SHA: "abc", Round: 1, Review: true}
	tk := &Task{ID: "t1", Round: 1, CIFixes: 2, CIFixRun: 1, Status: "fixing", CIBack: w}
	if got := tk.takeBackLocked(); got != w || tk.CIFixes != 2 || tk.Status != "done" {
		t.Errorf("%+v, %d fixes, %s", got, tk.CIFixes, tk.Status)
	}
}

func TestReadingParts(t *testing.T) {
	long := "@@ -1 +1,300 @@\n" + strings.Repeat("+a line of a new file\n", 300)
	files := []pullFile{{Path: "a.go", Text: "@@ -1 +1 @@\n-x\n+y\n"}, {Path: "go.sum", Text: "@@ -1 +1 @@\n+z\n"}, {Path: "b.go", Text: long}, {Path: "c.bin"}}
	parts := readingParts(files, 2000)
	all := strings.Join(parts, "")
	if len(parts) < 4 || strings.Count(all, "+a line of a new file\n") != 300 || strings.Contains(all, "go.sum") || !strings.Contains(parts[0], "+y") {
		t.Errorf("%d parts", len(parts))
	}
	for _, p := range parts {
		if len(p) > 2000 || !strings.HasPrefix(p, "=== ") {
			t.Errorf("%d bytes: %.60q", len(p), p)
		}
	}
	if f, ok := quotedIn(files, "wrong.go", "+  a line  of a new file"); !ok || f != "b.go" {
		t.Errorf("found in %q, %v", f, ok)
	}
}

// A name that git writes in quotes, a deleted file, a binary one and one that a .gitattributes calls binary.
func TestSplitChange(t *testing.T) {
	c, p, _ := finishFixture(t)
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	odd := "q\"x.go"
	if runtime.GOOS == "windows" {
		odd = "q'x.go" // no quotation mark in a name there
	}
	a.FinishOff = true
	for name, text := range map[string]string{odd: "quoted\n", "with space.go": "spaced\n", "bin.dat": "a\x00b\n", "hidden.go": "secret\n", ".gitattributes": "*.go binary\n", "@@ odd": "-- a/x\n++ b/y\n"} {
		writeAt(t, filepath.Join(a.repoDir(), name), text)
	}
	c.exportRound(a, p)
	files, sum, err := c.pullChange(t.Context(), p, a, "HEAD")
	if err != nil || sum == "" || len(files) != 7 {
		t.Fatal(files, err)
	}
	all := strings.Join(readingParts(files, 9000), "")
	for _, want := range []string{"=== " + odd + " ===", "+quoted", "=== with space.go ===", "+spaced", "+secret", "=== @@ odd ===", "+++ b/y"} {
		if !strings.Contains(all, want) {
			t.Errorf("no %q in\n%s", want, all)
		}
	}
	for _, f := range files {
		if f.Binary != (f.Path == "bin.dat") || f.read() == f.Binary {
			t.Errorf("%q: binary %v", f.Path, f.Binary)
		}
	}
	eventually(t, "the watch on the checks ends", func() bool { _, on := ciWatching.Load(a.ID); return !on && strings.Contains(taskEvents(a), "passed") })
}

// A confirmed remark on a line that no fix changed is not settled by asking again, also not for a new request.
func TestOpenRemarkStaysUntilItsFileChanges(t *testing.T) {
	c, p, h := finishFixture(t)
	var again atomic.Bool
	h.say = func(system, user string) string {
		switch system {
		case pullReviewSystem:
			if strings.Contains(user, "=== a.txt") {
				return findings("a.txt", "new", "wrong")
			}
			return ""
		case remarkSystem:
			if again.Load() && !strings.Contains(user, "The author of the change looked") {
				return `{"why":"never mind","real":false}`
			}
			return ""
		case pullAskSystem:
			return ""
		}
		return "No."
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	waitEvent(t, a, "the fix for it changed nothing")
	again.Store(true)
	a.nextRound(2)
	writeAt(t, filepath.Join(a.repoDir(), "c.txt"), "more\n")
	said := len(a.Messages)
	c.exportRound(a, p)
	eventually(t, "it stops again", func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		for _, m := range a.Messages[said:] {
			if strings.Contains(m.Text, "Not merged") {
				return true
			}
		}
		return false
	})
	if merged, _ := h.count(); merged != 0 {
		t.Error("merged")
	}
}

func TestStopDuringTheReview(t *testing.T) {
	c, p, h := finishFixture(t)
	reading, release := make(chan struct{}), make(chan struct{})
	var once sync.Once
	h.say = func(system, _ string) string {
		if system == pullReviewSystem {
			once.Do(func() { close(reading) })
			<-release
		}
		return ""
	}
	a := finishedTask(t, c, p, "task_aaaaaa", "a.txt")
	c.exportRound(a, p)
	<-reading
	time.AfterFunc(50*time.Millisecond, func() { close(release) })
	r := httptest.NewRequest("POST", "/api/tasks/"+a.ID+"/cancel", nil)
	r.SetPathValue("id", a.ID)
	w := httptest.NewRecorder()
	c.handleCancelTask(w, r)
	waitEvent(t, a, "you stopped Outpost's own review of it")
	a.waitStopped()
	if merged, _ := h.count(); w.Code != 200 || merged != 0 || a.Status != "done" || a.CIBack != nil || a.CIFixRun != 0 || a.FinishStopped == "" {
		t.Errorf("%d, %d merged, %s, %+v", w.Code, merged, a.Status, a.CIBack)
	}
}

func TestAskedFor(t *testing.T) {
	ask := "Refuse such a model when it is added, with a message that says why. Add a test."
	for quote, want := range map[string]bool{"add a test": true, "a message that says why": true, "refuse the model when it is added": true, "write a database": false, "": false, "- ": false} {
		if askedFor(ask, quote) != want {
			t.Errorf("%q: want %v", quote, want)
		}
	}
}

func TestDocPassages(t *testing.T) {
	long := strings.Repeat("Earlier words. ", 60)
	files, _ := splitChange("diff --git a/a.md b/a.md\n--- a/a.md\n+++ b/a.md\n@@ -1,3 +1,3 @@\n # Head\n-" + long + "The check reads it. It never blocks.\n+" + long + "The check reads it. Such files are refused. It never blocks.\n last\n" +
		"@@ -20,3 +20,4 @@\n one\n+added\n \n two\n@@ -40,3 +41,2 @@\n x\n-gone\n y\ndiff --git a/a.go b/a.go\n--- a/a.go\n+++ b/a.go\n@@ -1 +1 @@\n-a\n+b\n")
	got := docPassages(files, 9000)
	for _, want := range []string{"The check reads it.\n[NEW Such files are refused. NEW]\nIt never blocks.", "one\n[NEW added NEW]\n\ntwo"} {
		if !strings.Contains(got, want) {
			t.Errorf("no %q in\n%s", want, got)
		}
	}
	if strings.Count(got, "[NEW") != 2 || strings.Contains(got, "a.go") || len(got) > 1500 {
		t.Error(got)
	}
	if docPassages(files, 600) == got || docPassages(files[1:], 9000) != "" {
		t.Error("room and other files")
	}
}

func TestTestsBeside(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"a/load.go", "a/load_test.go", "a/loader_test.go", "a/down.go", "py/calc.py", "py/tests/test_calc.py"} {
		writeAt(t, filepath.Join(dir, f), "x")
	}
	for in, want := range map[string]string{"a/load.go": "a/load_test.go", "a/down.go": "", "py/calc.py": "py/tests/test_calc.py", "a/load.go a/load_test.go": "", "gone/load.go": ""} {
		var files []pullFile
		for _, p := range strings.Fields(in) {
			files = append(files, pullFile{Path: p, Text: "+x"})
		}
		if got := testsBeside(dir, files); got != want {
			t.Errorf("%s: %q, want %q", in, got, want)
		}
	}
}

func TestWidened(t *testing.T) {
	short := []pullFile{{Path: "a.go", Text: "aaaa", Sum: "1"}, {Path: "b.go", Text: "bbbb"}, {Path: "c.md", Text: "cccc"}, {Path: "go.sum", Text: "dddd"}}
	whole := []pullFile{{Path: "a.go", Text: strings.Repeat("a", 90), Sum: "2"}, {Path: "b.go", Text: strings.Repeat("b", 40)}, {Path: "c.md", Text: strings.Repeat("c", 9)}, {Path: "go.sum", Text: "ddddddd"}}
	sizes := func(room int) (n []int) {
		for _, f := range widened(short, whole, room) {
			n = append(n, len(f.Text))
		}
		return n
	}
	if all, some, none := sizes(200), sizes(100), sizes(5); !slices.Equal(all, []int{90, 40, 4, 4}) || !slices.Equal(some, []int{4, 40, 4, 4}) || !slices.Equal(none, []int{4, 4, 4, 4}) {
		t.Error(all, some, none)
	}
	if widened(short, whole, 200)[0].Sum != "1" || short[0].Text != "aaaa" {
		t.Error("the sums and the list given stay as they are")
	}
}

func TestMissingTest(t *testing.T) {
	dir := t.TempDir()
	for _, f := range []string{"load.go", "load_test.go", "other.go"} {
		writeAt(t, filepath.Join(dir, f), "x")
	}
	for _, x := range []struct {
		ask, files string
		want       bool
	}{
		{"Refuse it with a message. Add a test.", "load.go testing/e2e/up.py", true},
		{"Refuse it, and write a unit test for it", "load.go", true},
		{"Refuse it. Add a test.", "load.go load_test.go", false},
		{"Refuse it. Add a test.", "other.go", false}, // nothing there shows where it belongs
		{"Make the test button blue", "load.go", false},
		{"Refuse it, and don't add a test", "load.go", false},
		{"Refuse it and leave the button. No tests.", "load.go", false},
		{"Add the test button to the page.", "load.go", false},
	} {
		var files []pullFile
		for _, p := range strings.Fields(x.files) {
			files = append(files, pullFile{Path: p, Text: "+x"})
		}
		if r, got := missingTest(dir, files, x.ask); got != x.want || got && !strings.Contains(r.Problem, "load_test.go") {
			t.Errorf("%q with %s: %v %+v", x.ask, x.files, got, r)
		}
	}
}
