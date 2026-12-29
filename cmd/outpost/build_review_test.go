package main

import (
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// What a second look at one day's changes found (docs/roadmap/build-review-2026-12-29.md).

func TestPlanAsOfForgetsTheEarlierRequestsResult(t *testing.T) {
	_, tk := roundsTask(t)
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Round: 1, Plan: &Plan{Subtasks: []PlanSubtask{{ID: "first", Files: []string{"a.txt"}}}}})
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "result", Round: 1})
	writeAt(t, filepath.Join(tk.repoDir(), "old.txt"), "there before the task\n")
	tk.addMsgLocked(TaskMessage{Role: "assistant", Kind: "plan", Round: 2, Plan: &Plan{Subtasks: []PlanSubtask{
		{ID: "never", Files: []string{"old.txt"}}, {ID: "looks", Kind: "investigate"}}}})
	_, subs, _ := tk.planAsOf(2) // request 2 stopped
	for _, s := range subs {
		if s.Status != "pending" {
			t.Errorf("%s never ran, and shows as %s", s.ID, s.Status)
		}
	}
}

func TestUndoAsksBeforeItDropsADeletedTasksWork(t *testing.T) {
	c, p, a, b := sharedFiles(t)
	app := filepath.Join(p.repoDir(), "app.py")
	wrote(t, a, "app.py", "A\n")
	wrote(t, a, "a.py", "A\n")
	time.Sleep(20 * time.Millisecond) // past the step of a coarse clock
	wrote(t, b, "app.py", "from b\n")
	wrote(t, b, "own.py", "from b\n")
	c.deleteTaskNow(b)
	if _, err := c.putBack(a, 0); err == nil || !strings.Contains(err.Error(), "has been deleted since changed app.py after this one") || textAt(app) != "from b\n" {
		t.Fatalf("%v, %q", err, textAt(app))
	}
	var kept struct {
		Gone map[string]time.Time `json:"gone_work"`
	}
	if err := json.Unmarshal([]byte(textAt(filepath.Join(p.dir, "project.json"))), &kept); err != nil || len(kept.Gone) != 1 || kept.Gone["app.py"].IsZero() {
		t.Errorf("noted in the project: %v %v", kept.Gone, err)
	}
	if _, err := c.putBack(a, 0); err != nil || textAt(app) != "v0\n" { // nobody is stuck
		t.Fatalf("%v, %q", err, textAt(app))
	}
}

// A task that was undone before it was deleted leaves nothing to ask about.
func TestUndoAfterAnUndoneTaskIsDeleted(t *testing.T) {
	c, p, a, b := sharedFiles(t)
	wrote(t, a, "app.py", "A\n")
	time.Sleep(20 * time.Millisecond)
	wrote(t, b, "app.py", "from b\n")
	if _, err := c.putBack(b, 0); err != nil {
		t.Fatal(err)
	}
	c.deleteTaskNow(b)
	if _, err := c.putBack(a, 0); err != nil || textAt(filepath.Join(p.repoDir(), "app.py")) != "v0\n" {
		t.Error(err)
	}
}

func TestPickLooksAtAFileThatIsBackAtItsOldState(t *testing.T) {
	rig := func() (c *Controller, p *Project, b *Task, app string, pick func() (int, string)) {
		c, p, a, b := sharedFiles(t)
		app = filepath.Join(p.repoDir(), "app.py")
		a.Plan = &Plan{Title: "x", Subtasks: []PlanSubtask{{ID: "s1", Title: "x", Files: []string{"app.py"}}}}
		a.Subtasks = []*SubtaskState{{ID: "s1", Status: "done", BestOfN: 2, BestOfRound: 1}}
		wrote(t, a, "app.py", "A\n")
		if err := a.saveBonRecord(&bonRecord{Sub: "s1", Title: "x", Round: 1, Files: []string{"app.py"}, Winner: "A",
			Cands: []bonRecordCand{{Label: "A", Files: map[string]string{"app.py": "A\n"}}, {Label: "B", Files: map[string]string{"app.py": "B\n"}}}}); err != nil {
			t.Fatal(err)
		}
		time.Sleep(20 * time.Millisecond)
		return c, p, b, app, func() (int, string) {
			return askTask(c.handleBestOfPick, "a", "", `{"label":"B"}`, "sid", "s1")
		}
	}
	_, _, b, app, pick := rig()
	wrote(t, b, "app.py", "v0\n") // what it was before task a
	if code, msg := pick(); code != 409 || !strings.Contains(msg, "Task b") || textAt(app) != "v0\n" {
		t.Errorf("another task put it back: %d %s, %q", code, msg, textAt(app))
	}
	_, p, _, app, pick := rig()
	writeAt(t, app, "v0\n")
	p.HandSaved = map[string]time.Time{"app.py": time.Now()}
	if code, msg := pick(); code != 409 || !strings.Contains(msg, "you saved app.py") || textAt(app) != "v0\n" {
		t.Errorf("a person put it back: %d %s, %q", code, msg, textAt(app))
	}
	if code, msg := pick(); code != 200 || textAt(app) != "B\n" {
		t.Errorf("asked twice: %d %s, %q", code, msg, textAt(app))
	}
}

func TestToolsInQuotedText(t *testing.T) {
	for cmd, want := range map[string][]string{
		`python3 -c "print(list(zip([1],[2])))"`:                     {"python"},
		`python3 -c 'import os; go = 1; node=2'`:                     {"python"},
		"python3 -c \"\nimport os\ngit = 1\n\" && go vet":            {"python", "go"},
		`sh -c "npm test && go vet ./..."`:                           {"node", "go"},
		`bash -e -c 'cd web; npm test'`:                              {"node"},
		`echo "$(go env GOPATH)/bin; zip"`:                           {"go"},
		`X="$(go env "GO PATH"; git x)" npm test`:                    {"go", "git"},
		`FOO="a b" go test`:                                          {"go"},
		`"C:\Program Files\Go\bin\go.exe" test`:                      {"go"},
		`echo it's; go vet`:                                          {"go"},
		`cd web # don't look (git)` + "\n" + `node 'a b.js'`:         {"git", "node"},
		`echo "a \" ; zip" ; git status`:                             {"git"},
		`find . -name '*.go' -exec gofmt -l {} \; && uv sync`:        {"uv"},
		`(cd a && go test ./...) || echo "none; python missing"`:     {"go"},
		"cat > f <<EOF\ndon't\nEOF\nzip -r out .\necho 'done'":       {"zip"},
		"cat <<-'A' <<B\nit's\n\tA\nisn't\nB\ngit x; echo 'go; zip'": {"git"},
		"cat <<EOF\nEOF\n# don't\nzip a\necho 'x'":                   {"zip"},
		"python3 - <<EOF\nimport os; git = 1\nEOF\nzip a":            {"python", "zip"},
		"bash -s <<EOF\ngo vet; git x\nEOF":                          {"go", "git"},
		"cat <<EOF":                                                  nil,
		"cat <<EOF\nEOF":                                             nil,
		"cat <<<'a; zip'; x=$((1<<B)); git\necho 'a; go'":            {"git"},
	} {
		if got := toolsInCommand(cmd); !reflect.DeepEqual(got, want) {
			t.Errorf("%s: %v, want %v", cmd, got, want)
		}
	}
	if goNeedsCC(`echo "a; go test -race"`) || !goNeedsCC(`sh -c 'go test -race ./...'`) {
		t.Error("goNeedsCC")
	}
	// No text of a project may take long.
	for _, s := range []string{`"$(`, `"`, `'a" `, `"$("`, `"\"`, `sh -c "`, `$(")`, `"$('`, "<<A\n", "<<A ", "<<A\nA\n", "\\\""} {
		start := time.Now()
		toolsInCommand(strings.Repeat(s, 20000))
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("%q repeated took %s", s, d)
		}
	}
}

func TestFailedSetupIsNoPassedTest(t *testing.T) {
	c := testController(t)
	line := func(setup, cmd string) string { return c.setupArgv("none", false, setup, cmd)[2] }
	if got := line("make deps", "go vet ./... && go test 2>&1 | cat"); got != "make deps && go vet ./... && go test 2>&1 | cat" {
		t.Errorf("a plain chain changed: %q", got)
	}
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, x := range []struct {
		setup, cmd string
		ok         bool
		out        string
	}{
		{"false", `cat no.such || echo "no tests"`, false, ""},
		{"false", "echo a; echo b", false, ""},
		{"false", "echo a\necho b", false, ""},
		{"false # comment", "echo a", false, ""},
		{"cd sub; X=1", `echo "$X${PWD##*/}" || echo no`, true, "1sub"},
		{"true", `false || echo "no tests"`, true, "no tests"},
		{"# nothing to install", "echo a; false", false, "a"},
		{"# nothing to install", "echo a", true, "a"},
		{"set -e\nfalse\necho built", "echo a", false, ""},
		{"set -e; cd sub", "echo ${PWD##*/}", true, "sub"},
		{"cat <<E >f\nx\nE", "cat f; true", true, "x"},
	} {
		cmd := exec.Command(sh, "-c", line(x.setup, x.cmd))
		cmd.Dir = dir
		out, err := cmd.Output()
		if got := strings.TrimSpace(string(out)); (err == nil) != x.ok || got != x.out {
			t.Errorf("%q then %q: %v, printed %q", x.setup, x.cmd, err, got)
		}
		argv := c.setupArgv("none", true, "set -e\nfalse\ntrue", x.cmd) // the project's own setup
		if err := exec.Command(sh, argv[1:]...).Run(); err == nil {
			t.Errorf("a failed setup, then %q: passed", x.cmd)
		}
	}
}

func TestBareNameIsNotTheFileOfThatNameInAFolder(t *testing.T) {
	for _, x := range []struct {
		request string
		files   []string
		want    string
	}{
		{"Rewrite README.md", []string{"README.md", "docs/README.md"}, "README.md"},
		{"Rewrite the README", []string{"README.md", "docs/README.md"}, "README.md"},
		{"Rewrite docs/README.md", []string{"README.md", "docs/README.md"}, "docs/README.md"},
		{"Rewrite README.md", []string{"web/README.md", "docs/README.md"}, ""},
		{"Rewrite README.md", []string{"docs/README.md"}, "docs/README.md"},
		{"Rewrite README.md", []string{"docs/README.md", "web/node_modules/a/README.md"}, "docs/README.md"},
	} {
		tk := agentTask(t, map[string]string{})
		for _, f := range x.files {
			writeAt(t, filepath.Join(tk.repoDir(), filepath.FromSlash(f)), "text\n")
		}
		tk.Prompt = x.request
		tk.Plan = &Plan{Rewrite: slices.DeleteFunc(slices.Clone(x.files), func(f string) bool { return strings.Contains(f, "node_modules") })}
		if got := strings.Join(tk.askedPlan().Rewrite, " "); got != x.want {
			t.Errorf("%q with %v allows %q, want %q", x.request, x.files, got, x.want)
		}
	}
}

func TestAFailedCommitKeepsWhatAPersonWanted(t *testing.T) {
	short := codeLines(0, 100)
	g := newGitRounds(t, false, short)
	g.round(1, "other.txt", "x")
	g.round(2, "guide.md", short+bigDoc())
	if w := g.post("/undo?round=2", ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	lock := filepath.Join(g.p.repoDir(), ".git", "index.lock")
	writeAt(t, filepath.Join(lock, "x"), "") // a folder: git cannot commit, and no clean-up takes it away
	g.round(3, "other.txt", "y")
	if !strings.Contains(taskEvents(g.tk), "Git export:") {
		t.Fatalf("the commit was to fail\n%s", taskEvents(g.tk))
	}
	if err := os.RemoveAll(lock); err != nil {
		t.Fatal(err)
	}
	g.round(4, "guide.md", short+"one more\n")
	if g.held() || !strings.HasSuffix(g.pushed("guide.md"), "one more") {
		t.Errorf("held back\n%s", taskEvents(g.tk))
	}
	if len(g.tk.Wanted) != 0 {
		t.Errorf("committed, and still noted: %v", g.tk.Wanted)
	}
}

func TestWorkflowNumbersAreSentAsWritten(t *testing.T) {
	c, p, ch, s := workflowFixture(t)
	pp := c.newProjectPulls(context.Background(), p, "u1", ch.ID)
	done := make(chan string, 1)
	go func() {
		done <- workflowCall(pp, toolStartWorkflow, `{"workflow":"lab.yml","branch":"main","inputs":{"id":12345678901234567,"python":3.10,"big":1e3}}`)
	}()
	<-answerCardWith(t, c, ch, "yes", nil)
	if got := <-done; len(s.started) != 1 {
		t.Fatal(got)
	}
	in := s.started[0]["inputs"].(map[string]any)
	if in["id"] != "12345678901234567" || in["python"] != "3.10" || in["big"] != "1000" {
		t.Errorf("sent %v", in)
	}
	for _, bad := range []string{`{} {}`, `{"workflow":`, `[]`} {
		if got := workflowCall(pp, toolListWorkflows, bad); !strings.Contains(got, "not a JSON object") {
			t.Errorf("%s: %s", bad, got)
		}
	}
}
