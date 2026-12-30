package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestAddGoMod(t *testing.T) {
	plan := func(files ...[]string) *Plan {
		p := &Plan{}
		for i, f := range files {
			p.Subtasks = append(p.Subtasks, PlanSubtask{ID: string(rune('a' + i)), Files: f, Instructions: "Write it."})
		}
		return p
	}
	repo := t.TempDir()
	p := plan([]string{"README.md"}, []string{"cache/cache.go"}, []string{"cache/cache_test.go"})
	if id := addGoMod(p, repo); id != "b" || !slices.Contains(p.Subtasks[1].Files, "go.mod") || !strings.Contains(p.Subtasks[1].Instructions, "go.mod") {
		t.Errorf("the first Go subtask should get go.mod: %q %+v", id, p.Subtasks)
	}
	if id := addGoMod(p, repo); id != "" {
		t.Errorf("a second go.mod was added to %q", id)
	}
	if id := addGoMod(plan([]string{"cache_test.go"}, []string{"cache.go"}), repo); id != "b" {
		t.Errorf("a tests-only subtask must stay that: %q", id)
	}
	if id := addGoMod(plan([]string{"main.go"}, []string{"./go.mod"}), repo); id != "" {
		t.Errorf("the plan had one: %q", id)
	}
	if id := addGoMod(plan([]string{"main.py"}), repo); id != "" {
		t.Errorf("not a Go project: %q", id)
	}
	if err := os.WriteFile(filepath.Join(repo, "old.go"), []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if id := addGoMod(plan([]string{"main.go"}), repo); id != "" {
		t.Errorf("an existing project is left as it is: %q", id)
	}
	if got := usualTestCommand(repo); got != "go vet ./..." {
		t.Errorf("Go files without go.mod must still be checked, got %q", got)
	}
}

// After two calls whose thinking was thrown away, a node's model answers directly for the rest of that task only.
func TestThinkingIsTurnedOffAfterWaste(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{}}
	thinking, direct := 0, 0
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if spec.Params.NoThink {
			direct++
			return &InferenceOutput{Text: "ok", FinishReason: "stop"}, nil
		}
		thinking++
		return &InferenceOutput{FinishReason: "think_limit"}, nil
	}
	tk := agentTask(t, nil)
	call := func(tk *Task, node string) {
		t.Helper()
		if r, err := c.nodeCall(context.Background(), tk, node, llmRequest{User: "hi", MaxTokens: 1000}, false); err != nil || r.Text != "ok" {
			t.Fatalf("%+v %v", r, err)
		}
	}
	for range 5 {
		call(tk, "n1")
	}
	if thinking != maxThinkCuts || direct != 5 {
		t.Errorf("%d thinking calls and %d direct ones, want %d and 5", thinking, direct, maxThinkCuts)
	}
	call(tk, "n2")
	if thinking != maxThinkCuts+1 {
		t.Error("another node's model may still think")
	}
	call(agentTask(t, nil), "n1")
	if thinking != maxThinkCuts+2 {
		t.Error("another task may still think")
	}
}

func TestMakesProjectFile(t *testing.T) {
	for cmd, want := range map[string]bool{"go mod init cache && go test ./...": true, "npm init -y": true, "go test ./...": false, "cat go.mod": false} {
		if got := makesProjectFile.MatchString(cmd); got != want {
			t.Errorf("%q: %v", cmd, got)
		}
	}
}

func TestAddForgottenFiles(t *testing.T) {
	repo := t.TempDir()
	for _, f := range []string{"main.go", "store.go", "README.md"} {
		if err := os.WriteFile(filepath.Join(repo, f), []byte("x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "t1", Files: []string{"export.go"}, Instructions: "Use `formatCents` from `store.go`.\n2. Update `main.go`'s `run` function to handle the `export` command.\nUpdate `other.go` too.\nDo not change store.go."},
		{ID: "t2", Files: []string{"README.md"}, Instructions: "Update `README.md`. It says how to change main.go."},
	}}
	if got := addForgottenFiles(p, repo); len(got) != 1 {
		t.Errorf("added %v", got)
	}
	for text, want := range map[string]bool{"Add the command to main.go.": true, "Modify the `run` function in `main.go`": true, "Edit the file main.go": true,
		"Add examples that use main.go": false, "Update the text to match main.go": false, "See main.go": false,
		"Add an exporter that formats cents with the helper in `store.go`": false, "Add a parser similar to main.go": false,
		"In main.go's run function, add a case for 'export' that calls runExport.": true, "In `main.go`, add the case.": true,
		"Write the exporter. Then, in main.go, register the command.": true, "2. Inside main.go's `run` function add a case": true,
		"In main.go, in the switch, add a case": true, "In main.go add a case. Do not change the tests.": true,
		"Do not change store.go; update main.go to call it.": true, "Write new.go and in main.go call runExport.": true,
		"In store.go there is a helper, call it from new.go": false, "Read the list the way it is done in main.go and add a header": false,
		"For example, in main.go, add a case": false, "E.g. in main.go add a case": false, "In main.go, do not add anything": false,
		"Never edit main.go": false, "You don't need to add it to main.go": false, "In main.go the cases are listed": false,
		"main.go already exists, no need to change main.go": false} {
		p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"new.go"}, Instructions: text}}}
		if got := len(addForgottenFiles(p, repo)) == 1; got != want {
			t.Errorf("%q: added %v", text, got)
		}
	}
	if want := []string{"export.go", "main.go"}; !slices.Equal(p.Subtasks[0].Files, want) || len(p.Subtasks[1].Files) != 1 {
		t.Errorf("files %v and %v, want %v and only the README", p.Subtasks[0].Files, p.Subtasks[1].Files, want)
	}
}

func TestGoPackageClash(t *testing.T) {
	repo := t.TempDir()
	os.MkdirAll(filepath.Join(repo, "cache"), 0o755)
	if err := os.WriteFile(filepath.Join(repo, "cache", "cache.go"), []byte("package cache\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, "cache", "a_gen.go"), []byte("//go:build ignore\n\npackage main\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		file, text string
		refused    bool
	}{
		{"cache/debug.go", "package main\n", true},
		{"cache/more.go", "package cache\n", false},
		{"cache/x_test.go", "package cache_test\n", false},
		{"cache/gen.go", "//go:build ignore\n\npackage main\n", false},
		{"cmd/try/main.go", "package main\n", false},
		{"cache/notes.md", "package main\n", false},
	} {
		if got := goPackageClash(repo, c.file, c.text); (got != "") != c.refused {
			t.Errorf("%s: %q", c.file, got)
		}
	}
}

func TestSubtaskGoesWhereItsFilesFit(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "tiny": "mid-14b"})
	r.c.nodes["big"].LoadPrefs, r.c.nodes["tiny"].LoadPrefs = &ModelLoad{Ctx: 65536}, &ModelLoad{Ctx: 4096}
	os.MkdirAll(r.task.repoDir(), 0o755)
	if err := os.WriteFile(filepath.Join(r.task.repoDir(), "dice.py"), []byte(strings.Repeat("x = 1\n", 1000)), 0o644); err != nil {
		t.Fatal(err)
	}
	all := []nodeScore{{ID: "big"}, {ID: "tiny"}}
	tiny := all[1:]
	if got := r.c.roomyNodes(r.task, r.spec, tiny, all, 0, nil); len(got) != 0 {
		t.Errorf("6 KB do not fit in 4096 tokens beside the answer: %v", got)
	}
	if got := r.c.roomyNodes(r.task, r.spec, all, all, 0, nil); len(got) != 1 || got[0].ID != "big" {
		t.Errorf("want only the roomy node: %v", got)
	}
	if got := r.c.roomyNodes(r.task, r.spec, tiny, tiny, 0, nil); len(got) != 1 {
		t.Error("with no roomy node ready there is nothing to wait for")
	}
	if got := r.c.roomyNodes(r.task, r.spec, tiny, all, weakWait, nil); len(got) != 1 {
		t.Error("the wait must end")
	}
	strong := []nodeScore{{ID: "big", Tier: tierSmall}, {ID: "tiny", Tier: tierLarge}}
	if got := r.c.roomyNodes(r.task, r.spec, strong, strong, 0, nil); len(got) != 2 {
		t.Errorf("room does not make a small model the better choice: %v", got)
	}
	if got := r.c.roomyNodes(r.task, PlanSubtask{ID: "n", Files: []string{"new.py"}}, tiny, all, 0, nil); len(got) != 1 {
		t.Error("a new file needs no room for old text")
	}
	// In a large project the worker sees only the declarations of what it builds on.
	if err := os.WriteFile(filepath.Join(r.task.repoDir(), "large.py"), []byte("def roll():\n"+strings.Repeat("    x = 1\n", 8000)), 0o644); err != nil {
		t.Fatal(err)
	}
	r.task.Plan.Subtasks = append(r.task.Plan.Subtasks, PlanSubtask{ID: "l", Files: []string{"large.py"}})
	if got := r.c.roomyNodes(r.task, PlanSubtask{ID: "n", Files: []string{"new.py"}, DependsOn: []string{"l"}}, tiny, all, 0, nil); len(got) != 1 {
		t.Error("declarations of a large file fit anywhere")
	}
}

// A model that twice leaves the file out hands the subtask to a stronger one instead of trying a third time.
func TestWeakModelHandsOver(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "small": "small-4b"})
	r.spec.Difficulty = "easy"
	r.task.Plan.Subtasks[0].Difficulty = "easy"
	r.task.Subtasks[0].Status = "pending"
	r.c.nodes["small"].Bench.TokPerSec = 90
	var asked []string
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		asked = append(asked, node)
		if node == "small" {
			return &InferenceOutput{Text: "Sure, here is how.", FinishReason: "stop"}, nil
		}
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nroll = 4\n<<<END>>>", FinishReason: "stop"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	r.c.executeTask(ctx, r.task)
	if len(asked) < 3 || !slices.Equal(asked[:3], []string{"small", "small", "big"}) {
		t.Errorf("asked %v\n%s", asked, r.logs())
	}
	if got := r.written(t); got != "roll = 4\n" {
		t.Errorf("wrote %q", got)
	}
}

// A mockup plan may only have its mockup files, so nothing is added to it: it would be refused for a file it never listed.
func TestMockupPlanGetsNoExtraFiles(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "big-32b"})
	tk := r.task
	tk.Planner, tk.Status, tk.Round, tk.Plan, tk.Subtasks, tk.Mockup = "node:n1", "planning", 1, nil, nil, true
	tk.Messages = []TaskMessage{{ID: "m1", Round: 1, Role: "user", Kind: "text", Text: "show me a sticky header"}}
	r.c.tasks = map[string]*Task{tk.ID: tk}
	os.MkdirAll(tk.repoDir(), 0o755)
	if err := os.WriteFile(filepath.Join(tk.repoDir(), "index.html"), []byte("<h1>x</h1>\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		return &InferenceOutput{Text: `{"title":"Header","summary":"s","language":"html","subtasks":[
			{"id":"t1","title":"a","files":["mockups/a.html"],"instructions":"Change the header in index.html to a sticky bar."},
			{"id":"t2","title":"b","files":["mockups/b.html"],"instructions":"Change the header in index.html to a side bar."}]}`}, nil
	}
	r.c.startTask(tk, r.c.planTask)
	t.Cleanup(func() { stopTaskAndWait(tk) })
	for range 300 {
		tk.mu.Lock()
		status, plan := tk.Status, tk.Plan
		tk.mu.Unlock()
		if status == "awaiting_approval" {
			if got := plan.Subtasks[0].Files; len(got) != 1 {
				t.Errorf("files %v", got)
			}
			return
		}
		if status == "failed" {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("the plan was not accepted: %s", r.logs())
}

func TestTinyModelsGetNoProjectWork(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "coder-30b", "four": "chat-4b", "tiny": "coder-0.5b", "set": "coder-1.5b"})
	r.c.models["coder-1.5b"] = &ModelRec{Name: "coder-1.5b", Tier: "small"}
	ids := func(ns []nodeScore) (out []string) {
		for _, n := range ns {
			out = append(out, n.ID)
		}
		slices.Sort(out)
		return out
	}
	if got := ids(withoutTiny(r.c.scoreNodes([]string{"big", "four", "tiny", "set"}))); !slices.Equal(got, []string{"big", "four", "set"}) {
		t.Errorf("only the tiny model without a tier set by hand is left out: %v", got)
	}
	if got := ids(withoutTiny(r.c.scoreNodes([]string{"four", "tiny"}))); len(got) != 2 {
		t.Errorf("with nothing bigger ready it has to do: %v", got)
	}
}

// What the lab run showed: nearly no subtask is clean with local models, so the one model with data lost to those without.
func TestScorecardLowRatesDoNotLoseToNoData(t *testing.T) {
	all := []nodeScore{scored("big", tierLarge, 9, 0.04, 23), {ID: "small", Tier: tierSmall, Speed: 30}}
	for _, d := range []string{"normal", "hard"} {
		if got := chooseNodeSteered(d, all, all, 0, true); got != "big" {
			t.Errorf("%s work went to %q", d, got)
		}
	}
}

func TestDeletedFilesStayReadable(t *testing.T) {
	tk := agentTask(t, map[string]string{"utils.py": "SMALL = {'of', 'the'}\n", "app.py": "import utils\n"})
	if deletedText(tk, 9000) != "" {
		t.Error("nothing is deleted yet")
	}
	if err := tk.removeFile("utils.py"); err != nil {
		t.Fatal(err)
	}
	if got := deletedText(tk, 9000); !strings.Contains(got, "=== utils.py ===\nSMALL = {'of', 'the'}") {
		t.Errorf("a worker should see what the file had: %q", got)
	}
	if got := deletedText(tk, 30); got != "" {
		t.Errorf("no room: %q", got)
	}
	a := &agentRun{c: &Controller{}, t: tk, tools: []agentTool{toolReadFile}, resCap: 4000}
	if got := a.execute(context.Background(), toolCall{Name: "read_file", Args: `{"path":"utils.py"}`}); !strings.Contains(got, "deleted the file") || !strings.Contains(got, "'of'") {
		t.Errorf("read_file: %q", got)
	}
	if err := tk.writeFile("utils.py", "NEW = 1\n"); err != nil {
		t.Fatal(err)
	}
	if got := a.execute(context.Background(), toolCall{Name: "read_file", Args: `{"path":"utils.py"}`}); strings.Contains(got, "deleted") || !strings.Contains(got, "NEW") || deletedText(tk, 9000) != "" {
		t.Errorf("written again, it is a normal file: %q", got)
	}
}

// Tests that pass beside a server that never answers: the task gets a fix round instead of counting as done.
func TestAppThatDoesNotStartIsFixed(t *testing.T) {
	r := newBonRig(t, map[string]string{"n1": "coder-30b"})
	c, tk := r.c, r.task
	c.nodes["n1"].ExecEnabled = true
	c.nodes["n1"].Hello = &Hello{Shell: "sh", OS: "linux", Arch: "amd64", Tools: []ToolInfo{{Name: "chromium", Path: "/usr/bin/chromium"}, {Name: "python", Path: "/usr/bin/python3"}}}
	tk.Planner = "node:n1"
	tk.Plan.TestCommand, tk.Plan.PreviewCommand, tk.Plan.PreviewURL = "python3 -m unittest", "python3 server.py", "http://127.0.0.1:8080"
	for f, text := range map[string]string{"dice.py": "broken\n", "test_dice.py": "import unittest\n"} {
		if err := tk.writeFile(f, text); err != nil {
			t.Fatal(err)
		}
	}
	c.execStub = func(ctx context.Context, node string, argv []string, inputs []FileEntry) (*ExecOutput, error) {
		if strings.Contains(strings.Join(argv, " "), "preview.log") && r.written(t) == "broken\n" {
			return &ExecOutput{ExitCode: 97, StderrTail: "nothing answers at http://127.0.0.1:8080\nTypeError: 'NotesHandler' object is not callable"}, nil
		}
		return &ExecOutput{StdoutTail: "Ran 3 tests\nOK"}, nil
	}
	var asked string
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		asked = spec.Messages[len(spec.Messages)-1].Content
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nmended\n<<<END>>>", FinishReason: "stop"}, nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	c.visualCheck(ctx, tk)
	c.testAndFix(ctx, tk)
	if tk.FixRounds != 1 || tk.TestStatus != "passed" || !strings.Contains(asked, "not callable") {
		t.Errorf("rounds %d, tests %s, asked %q\n%s", tk.FixRounds, tk.TestStatus, asked, r.logs())
	}
	long := "nothing answers\nTraceback\n" + strings.Repeat("  File \"x.py\", line 1\n", 40)
	for _, c := range []struct {
		tail, cmd string
		fault     bool
	}{
		{long + "TypeError: 'NotesHandler' object is not callable", "python3 server.py", true},
		{long + "ModuleNotFoundError: No module named 'flask'", "python3 server.py", false},
		{"nothing answers at http://127.0.0.1:8080", "python3 server.py", true},
		{"nothing answers at http://127.0.0.1:8080", "go run .", false},
	} {
		if got := appFault(appNoStart{c.tail}, c.cmd) != ""; got != c.fault {
			t.Errorf("%s: %q counts as the code's fault: %v", c.cmd, c.tail[max(0, len(c.tail)-60):], got)
		}
	}
}

// Thinking that was cut off goes into the second try as notes, when the question came from the user and there is room.
func TestCutThinkingBecomesNotes(t *testing.T) {
	var last InferenceSpec
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		last = s
		if s.Params.NoThink {
			return &InferenceOutput{Text: "plan", FinishReason: "stop"}, nil
		}
		return &InferenceOutput{FinishReason: "think_limit", Reasoning: strings.Repeat("early. ", 5000) + "So main.go needs the export command."}, nil
	}
	ask := func(ctx int, role string) (bool, string) {
		var note string
		var used bool
		msgs := []ChatMessage{{Role: "user", Content: "Plan it."}}
		if role == "tool" {
			msgs = append(msgs, ChatMessage{Role: "tool", Content: "ok"})
		}
		_, err := withThinkBudget(thinkingAsNotes(infer, ctx, &used), 4096, 2000, &note)(context.Background(), InferenceSpec{Messages: msgs, Params: InferenceParams{MaxTokens: 4096}})
		if err != nil || note == "" || msgs[0].Content != "Plan it." {
			t.Fatalf("%v, note %q, the caller's messages: %+v", err, note, msgs)
		}
		return used, last.Messages[len(last.Messages)-1].Content
	}
	if used, q := ask(16384, "user"); !used || !strings.HasPrefix(q, "Plan it.") || !strings.Contains(q, "needs the export command.\n</notes>") || len(q) > maxThinkNotes+600 {
		t.Errorf("used %v, %d characters", used, len(q))
	}
	if used, q := ask(16384, "tool"); used || q != "ok" {
		t.Errorf("a step after a tool result stays as it is: %v %q", used, q)
	}
	if used, _ := ask(4400, "user"); used {
		t.Error("no room, no notes")
	}
}

func TestChangedTests(t *testing.T) {
	got := changedTests([]string{"backup.sh", "test.sh", "app.py", "latest.py", "inspector.py", "run-tests.sh", "tests/test_app.py", "test.sh"})
	if !slices.Equal(got, []string{"test.sh", "run-tests.sh", "tests/test_app.py"}) {
		t.Fatalf("got %v", got)
	}
}

func TestRenamedFileIsNotDeleted(t *testing.T) {
	now := time.Now()
	tk := agentTask(t, map[string]string{"old.py": "A = 1\n", "gone.py": "B = 2\n"})
	tk.Approved = &now
	tk.Plan.Rename, tk.Plan.Delete = []PlanRename{{From: "old.py", To: "new.py"}}, []string{"gone.py"}
	if err := (&Controller{}).applyFileOps(tk, tk.Plan); err != nil {
		t.Fatal(err)
	}
	if got := tk.deletedFiles(); !slices.Equal(got, []string{"gone.py"}) {
		t.Errorf("deleted: %v", got)
	}
	if err := tk.removeFile("new.py"); err != nil {
		t.Fatal(err)
	}
	if got := tk.deletedFiles(); !slices.Equal(got, []string{"gone.py", "old.py"}) {
		t.Errorf("with the new name gone too: %v", got)
	}
}

// A first request on an existing project gets the same index as a later one, and the files the planner asks for.
func TestFirstPlanOnALargeProjectUsesTheIndex(t *testing.T) {
	files := map[string]string{"want.go": "package p\n\n// wanted\nfunc Want() {}\n"}
	for i := range 300 {
		files[fmt.Sprintf("f%03d.go", i)] = fmt.Sprintf("package p\n\nfunc F%d() {}\n%s", i, strings.Repeat("// text\n", 40))
	}
	tk := agentTask(t, files)
	tk.Seeded = true
	c := &Controller{}
	const budget = 6144
	p := c.plannerPrompt(tk, budget)
	if !strings.Contains(p, "Project index") || len(p) > budget {
		t.Errorf("%d characters: %.200s", len(p), p)
	}
	if p, _ := moreFiles(tk.repoDir(), p, "", []string{"want.go"}, budget/3, budget/3, 1); !strings.Contains(p, "// wanted") {
		t.Error("the file the planner asked for is missing")
	}
}

func TestRepoSnapshotStaysInBudget(t *testing.T) {
	files := map[string]string{"aa.go": "package p\n"}
	for i := range 300 {
		files[fmt.Sprintf("f%03d.go", i)] = fmt.Sprintf("package p\n\nfunc F%d() {}\n%s", i, strings.Repeat("// text\n", 40))
	}
	repo := agentTask(t, files).repoDir()
	for _, budget := range []int{-100, 50, 3000, 20000} {
		s := repoSnapshotFirst(repo, budget, "f299.go:3: broken")
		if len(s) > max(budget, 60) {
			t.Errorf("budget %d: %d characters", budget, len(s))
		}
		if !strings.Contains(s, "more files not shown") {
			t.Errorf("budget %d: does not say that files are left out", budget)
		}
		if budget >= 3000 && (!strings.HasPrefix(s, "<<<FILE f299.go>>>\npackage p") || !strings.Contains(s, "declarations follow)\npackage") && !strings.Contains(s, "declarations follow)\nfunc")) {
			t.Errorf("budget %d: %.300s", budget, s)
		}
	}
	if s := repoSnapshotFirst(repo, 1<<20, ""); strings.Contains(s, "omitted") || strings.Contains(s, "not shown") || strings.Count(s, "<<<FILE") != 301 {
		t.Error("a project that fits is shown whole")
	}
}

// The prompt holds more than the files: with a long request, files that look small enough are still cut.
func TestRoomCountsTheWholePrompt(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "small": "mid-14b"})
	r.c.nodes["big"].LoadPrefs, r.c.nodes["small"].LoadPrefs = &ModelLoad{Ctx: 65536}, &ModelLoad{Ctx: 16384}
	writeAt(t, filepath.Join(r.task.repoDir(), "dice.py"), strings.Repeat("x = 1\n", (workerRoom(16384)-200)/6))
	spec := r.spec
	spec.Instructions = strings.Repeat("Keep every option as it is. ", 200)
	all := []nodeScore{{ID: "big"}, {ID: "small"}}
	if got := r.c.roomyNodes(r.task, spec, all, all, 0, fileNeeds{}); len(got) != 1 || got[0].ID != "big" {
		t.Errorf("want only the node that is shown the whole file: %v", got)
	}
}

func TestPlanFitGoesByTheBiggestContext(t *testing.T) {
	r := newBonRig(t, map[string]string{"big": "big-32b", "small": "mid-14b"})
	r.c.nodes["big"].LoadPrefs, r.c.nodes["small"].LoadPrefs = &ModelLoad{Ctx: 65536}, &ModelLoad{Ctx: 8192}
	writeAt(t, filepath.Join(r.task.repoDir(), "dice.py"), strings.Repeat("x = 1\n", 3000))
	r.c.warnPlanFit(r.task, r.task.Plan)
	if strings.Contains(r.logs(), "shown the places that matter") {
		t.Errorf("18 KB fit on the big node:\n%s", r.logs())
	}
	r.c.nodes["big"].LoadPrefs = &ModelLoad{Ctx: 8192}
	r.c.warnPlanFit(r.task, r.task.Plan)
	if !strings.Contains(r.logs(), "shown the places that matter") {
		t.Errorf("no warning:\n%s", r.logs())
	}
}

func TestAddForgottenFilesByName(t *testing.T) {
	repo := t.TempDir()
	for f, size := range map[string]int{"cmd/app/main.go": 40000, "a/util.go": 2, "b/util.go": 2} {
		os.MkdirAll(filepath.Join(repo, filepath.Dir(f)), 0o755)
		if err := os.WriteFile(filepath.Join(repo, f), []byte(strings.Repeat("x", size)), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	p := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"new.go"}, Instructions: "In main.go, add the case. Update util.go."}}}
	addForgottenFiles(p, repo)
	if want := []string{"new.go", "cmd/app/main.go"}; !slices.Equal(p.Subtasks[0].Files, want) {
		t.Errorf("files %v, want %v", p.Subtasks[0].Files, want)
	}
}
