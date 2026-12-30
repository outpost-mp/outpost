package main

// The agent that works with tools: what each tool answers, what it says about a command that did not run, how much room
// it gets, and spare copies of a subtask.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// agentRig is a planner's agent on a node that runs commands; exec answers its commands.
func agentRig(t *testing.T, exec func(cmd string) (*ExecOutput, error)) (*fixRig, *agentRun) {
	t.Helper()
	r := newFixRig(t, []ExecOutput{{StdoutTail: "OK"}}, []string{""})
	if exec != nil {
		r.c.execStub = func(ctx context.Context, node string, argv []string, in []FileEntry) (*ExecOutput, error) {
			r.cmds = append(r.cmds, strings.Join(argv, " "))
			return exec(r.cmds[len(r.cmds)-1])
		}
	}
	tools := []agentTool{toolListFiles, toolReadFile, toolSearch, toolEditFile, toolWriteFile, toolAppendFile, toolRun, toolAskUser}
	return r, r.c.newAgent(r.task, "", "Agent", "sys", "do it", "", tools)
}

func (a *agentRun) do(name string, args map[string]any) string {
	b, _ := json.Marshal(args)
	return a.execute(context.Background(), toolCall{ID: "c", Name: name, Args: string(b)})
}

func TestAnAgentRunsCommands(t *testing.T) {
	r, a := agentRig(t, func(cmd string) (*ExecOutput, error) {
		switch {
		case strings.Contains(cmd, "fails"):
			return &ExecOutput{ExitCode: 3, StdoutTail: "out", StderrTail: "err\n"}, nil
		case strings.Contains(cmd, "breaks"):
			return nil, errors.New("no shell")
		case strings.Contains(cmd, "long"):
			return &ExecOutput{StdoutTail: strings.Repeat("a", 30000) + "END"}, nil
		}
		return &ExecOutput{StdoutTail: "fine"}, nil
	})
	run := func(cmd string) string { return a.do("run", map[string]any{"command": cmd}) }
	if got := run("  python3 dice.py "); got != "exit code 0\nfine" || !strings.Contains(r.cmds[0], "python3 dice.py") {
		t.Errorf("%q", got)
	}
	if got := run("fails"); !strings.HasPrefix(got, "exit code 3\nout\nerr") {
		t.Errorf("%q", got)
	}
	if got := run("breaks"); got != "error: could not run: no shell" {
		t.Errorf("%q", got)
	}
	if got := run("long"); len(got) > a.resCap+30 || !strings.HasSuffix(got, "END") || !strings.Contains(got, "…") {
		t.Errorf("%d bytes", len(got))
	}
	if got := run("npm init -y"); !strings.HasPrefix(got, "error: no node that runs commands has") {
		t.Errorf("%q", got)
	}
	r.c.nodes["n1"].Hello.Tools = append(r.c.nodes["n1"].Hello.Tools, ToolInfo{Name: "node", Path: "/usr/bin/node"}, ToolInfo{Name: "npm", Path: "/usr/bin/npm"})
	if got := run("npm init -y"); !strings.Contains(got, "files this one made are gone") {
		t.Errorf("%q", got)
	}
	n := len(r.cmds)
	for cmd, want := range map[string]string{" ": "command is required", "cat /etc/passwd": "/etc"} {
		if got := run(cmd); !strings.Contains(got, want) || len(r.cmds) != n {
			t.Errorf("%q: %q", cmd, got)
		}
	}
	if !strings.Contains(r.logs(), "skipped a command outside the project (/etc/passwd)") {
		t.Errorf("%s", r.logs())
	}
	r.c.nodes["n1"].ExecEnabled = false
	if got := run("ls"); !strings.HasPrefix(got, "error: ") || !strings.HasSuffix(got, "Reason from the code instead.") || len(r.cmds) != n {
		t.Errorf("%q", got)
	}
}

// A risky command waits for the person; a No is remembered and nothing runs.
func TestARiskyCommandWaitsForAYes(t *testing.T) {
	r, a := agentRig(t, nil)
	r.task.ProjectID = "p1"
	r.c.projects = map[string]*Project{"p1": {ID: "p1", AgentCommands: "ask_risky"}}
	for _, yes := range []bool{false, true} {
		answer := map[bool]string{true: runOptionYes, false: runOptionNo}[yes]
		ran := len(r.cmds)
		done := make(chan string, 1)
		go func() { done <- a.do("run", map[string]any{"command": "sudo ls build"}) }()
		var id string
		for deadline := time.Now().Add(5 * time.Second); id == "" && time.Now().Before(deadline); time.Sleep(2 * time.Millisecond) {
			r.task.mu.Lock()
			for _, m := range r.task.Messages {
				if m.Pending {
					id = m.ID
					if !strings.Contains(m.Text, "sudo ls build") || !slices.Equal(m.Questions[0].Options, []string{runOptionYes, runOptionNo}) {
						t.Errorf("%+v", m)
					}
				}
			}
			r.task.mu.Unlock()
		}
		if err := r.task.deliverAnswer(id, answer); err != nil {
			t.Fatal(err)
		}
		got := <-done
		if yes && (!strings.HasPrefix(got, "exit code 0") || len(r.cmds) != ran+1) || !yes && (got != commandDeclined || len(r.cmds) != ran || !r.task.Declined) {
			t.Errorf("%s: %q, ran %v", answer, got, r.cmds)
		}
	}
}

func TestAnAgentsFileTools(t *testing.T) {
	r, a := agentRig(t, nil)
	repo := r.task.repoDir()
	writeAt(t, filepath.Join(repo, "tail.txt"), "no newline")
	writeAt(t, filepath.Join(repo, "bin"), "a\x00b")
	writeAt(t, filepath.Join(repo, "sub", "in.txt"), "needle here\n")
	writeAt(t, filepath.Join(repo, "subway.txt"), "needle there\n")
	for _, x := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"edit_file", map[string]any{"path": " "}, "error: path is required"},
		{"edit_file", map[string]any{"path": "../x"}, "error: "},
		{"edit_file", map[string]any{"path": "gone"}, "error: no such file gone (use write_file"},
		{"edit_file", map[string]any{"path": "bin", "old_text": "a", "new_text": "c"}, "error: binary file"},
		{"write_file", map[string]any{"path": "", "content": "x"}, "error: path is required"},
		{"write_file", map[string]any{"path": "../x", "content": "x"}, "error: "},
		{"write_file", map[string]any{"path": "big", "content": strings.Repeat("x", maxRepoFileSize+1)}, "error: file too large"},
		{"append_file", map[string]any{"path": "tail.txt", "content": "more"}, "wrote tail.txt (16 bytes)"},
		{"append_file", map[string]any{"path": "new.txt", "content": "first"}, "wrote new.txt (6 bytes)"},
		{"search", map[string]any{"pattern": ""}, "error: pattern is required"},
		{"search", map[string]any{"pattern": "needle", "dir": "./sub/"}, "sub/in.txt:1: needle here\n"},
		{"search", map[string]any{"pattern": "need(le"}, "no matches"},
		{"search", map[string]any{"pattern": "absent"}, "no matches"},
		{"list_files", map[string]any{"dir": "sub"}, "sub/in.txt (12 bytes)\n"},
		{"list_files", map[string]any{"dir": "nothing"}, "no files"},
		{"read_file", map[string]any{"path": "bin"}, "error: binary file"},
		{"read_file", map[string]any{"path": "sub"}, "error: no such file sub"},
		{"read_file", map[string]any{"path": "../../x"}, "error: "},
		{"ask_user", map[string]any{"question": " "}, "error: question is required"},
		{"browse", map[string]any{}, "error: no such tool browse"},
	} {
		got := a.do(x.tool, x.args)
		if exact := !strings.HasPrefix(x.want, "error"); exact && got != x.want || !strings.HasPrefix(got, x.want) {
			t.Errorf("%s %.60v: %.200q, want %q", x.tool, x.args, got, x.want)
		}
	}
	if got := textAt(filepath.Join(repo, "tail.txt")); got != "no newline\nmore\n" {
		t.Errorf("%q", got)
	}
	if !slices.Equal(a.Written, []string{"tail.txt", "new.txt"}) || !slices.Equal(r.task.Touched, []string{"tail.txt", "new.txt"}) {
		t.Errorf("written %v, touched %v", a.Written, r.task.Touched)
	}
	if a.do("append_file", map[string]any{"path": "tail.txt", "content": "x\n"}); len(a.Written) != 2 {
		t.Errorf("listed twice: %v", a.Written)
	}
	if got := a.do("write_file", map[string]any{"path": "a.txt", "content": ""}); got != "wrote a.txt (0 bytes)" || textAt(filepath.Join(repo, "a.txt")) != "" {
		t.Errorf("an empty file: %q", got)
	}
	if got := a.execute(context.Background(), toolCall{Name: "read_file", Args: "{"}); !strings.Contains(got, "not a JSON object") {
		t.Errorf("%q", got)
	}
}

func TestReadingPartOfAFile(t *testing.T) {
	repo := t.TempDir()
	var lines []string
	for i := 1; i <= 100; i++ {
		lines = append(lines, fmt.Sprintf("line %03d", i))
	}
	writeAt(t, filepath.Join(repo, "f"), strings.Join(lines, "\n"))
	writeAt(t, filepath.Join(repo, "huge"), strings.Repeat("x", 4*maxRepoFileSize+1))
	for _, x := range []struct {
		from, to, room int
		want           string
	}{
		{2, 3, 5000, "(lines 2-3 of 100)\nline 002\nline 003"},
		{100, 0, 5000, "(lines 100-100 of 100)\nline 100"},
		{0, 1, 5000, "(lines 1-1 of 100)\nline 001"},
		{99, 5, 5000, "(lines 99-100 of 100)\nline 099\nline 100"},
		{99, 500, 5000, "(lines 99-100 of 100)\nline 099\nline 100"},
		{101, 0, 5000, "error: the file has 100 lines"},
		{10, 40, 30, "(lines 10-12 of 100)\nline 010\nline 011\nline 012\n[Cut: showing lines 10-12 of 40 (26 of 278 characters); ask for lines 13 onward with start_line=13.]"},
	} {
		if got := readFileText(repo, "f", x.from, x.to, x.room); got != x.want {
			t.Errorf("%+v: got\n%s", x, got)
		}
	}
	whole := readFileText(repo, "f", 0, 0, 30)
	if !strings.HasPrefix(whole, "line 001\nline 002\nline 003\n[Cut: showing lines 1-3 of 100 (26 of 899 characters); ask for the rest with start_line=4.]") {
		t.Errorf("%s", whole)
	}
	if got := readFileText(repo, "huge", 0, 0, 100); got != "error: file is too large to read" {
		t.Errorf("%.80q", got)
	}
	for n, want := range map[int]string{0: "0", 999: "999", 1000: "1,000", 1234567: "1,234,567"} {
		if got := commaInt(n); got != want {
			t.Errorf("%d: %s", n, got)
		}
	}
}

func TestLongListsAndSearchesEnd(t *testing.T) {
	repo := t.TempDir()
	for i := range 401 {
		writeAt(t, filepath.Join(repo, fmt.Sprintf("f%03d.txt", i)), "hit "+strings.Repeat("z", 300)+"\n")
	}
	if got := listFilesText(repo, ""); strings.Count(got, "bytes)") != 400 || !strings.HasSuffix(got, "narrow)\n") || !strings.HasPrefix(got, "f000.txt") {
		t.Errorf("%d listed", strings.Count(got, "bytes)"))
	}
	got := searchText(repo, "hit", "")
	if strings.Count(got, "hit ") != 60 || !strings.HasSuffix(got, "narrow the pattern or dir)\n") || !strings.HasPrefix(got, "f000.txt:1: hit zz") || len(got) > 60*280 {
		t.Errorf("%d hits in %d bytes", strings.Count(got, "hit "), len(got))
	}
}

// How much a local model's agent may read and write depends on its context.
func TestTheRoomAnAgentGets(t *testing.T) {
	r, _ := agentRig(t, nil)
	get := func(ctx int, node string) *agentRun {
		r.c.nodes["n1"].LoadPrefs = &ModelLoad{Ctx: ctx}
		return r.c.newAgent(r.task, node, "x", "sys", "", "", nil)
	}
	for _, node := range []string{"", "n1"} {
		small, mid, big := get(4096, node), get(16384, node), get(131072, node)
		if small.maxOut != 1365 || small.resCap != 1500 || small.budget != (4096-1365)*3-3-3000 {
			t.Errorf("%q small: %d out, %d a result, %d in all", node, small.maxOut, small.resCap, small.budget)
		}
		if mid.maxOut != 4096 || mid.budget != (16384-4096)*3-3003 || mid.resCap != mid.budget/4 {
			t.Errorf("%q middle: %d out, %d a result, %d in all", node, mid.maxOut, mid.resCap, mid.budget)
		}
		if big.resCap != agentResultCap || big.calls != maxAgentCalls || big.limit != maxAgentTime {
			t.Errorf("%q big: %d a result", node, big.resCap)
		}
	}
	r.task.Planner = "claude"
	if a := get(4096, ""); a.maxOut != cloudWriteOut || a.budget != 600000 || a.resCap != agentResultCap {
		t.Errorf("cloud: %d out, %d a result, %d in all", a.maxOut, a.resCap, a.budget)
	}
}

func TestOldToolAnswersAreDroppedFirst(t *testing.T) {
	long := strings.Repeat("x", 1000)
	msgs := []agentMsg{{Role: "user", Text: long}}
	for range 6 {
		msgs = append(msgs, agentMsg{Role: "assistant", Calls: []toolCall{{Args: strings.Repeat("y", 100)}}}, agentMsg{Role: "tool", Text: long})
	}
	if same := slices.Clone(msgs); compactMsgs(same, 7600) || !reflect.DeepEqual(same, msgs) {
		t.Error("shortened although it fits exactly")
	}
	if !compactMsgs(msgs, 7599) {
		t.Fatal("not shortened")
	}
	var got []int
	for _, m := range msgs {
		got = append(got, len(m.Text))
	}
	const gone = len("(earlier output dropped to save room)")
	if want := []int{1000, 0, gone, 0, gone, 0, gone, 0, 1000, 0, 1000, 0, 1000}; !slices.Equal(got, want) {
		t.Errorf("%v, want %v", got, want)
	}
}

func TestAnInvestigation(t *testing.T) {
	spec := PlanSubtask{ID: "s1", Title: "Look around", Kind: "investigate", Instructions: "find the bug"}
	rig := func(answers ...InferenceOutput) (*workRig, *[]InferenceSpec) {
		r := newWorkRig(t, map[string]string{"n1": "coder-30b"}, spec)
		r.task.Plan.TestCommand = "make test"
		var seen []InferenceSpec
		r.c.inferStub = func(ctx context.Context, node string, s InferenceSpec) (*InferenceOutput, error) {
			seen = append(seen, s)
			out := answers[min(len(seen), len(answers))-1]
			if out.Text == "error" {
				return nil, errors.New("this model does not support tools")
			}
			return &out, nil
		}
		return r, &seen
	}
	r, seen := rig(InferenceOutput{ToolCalls: []WireToolCall{wireCalls([]toolCall{call("1", "list_files", "{}")})[0]}}, InferenceOutput{Text: " It is in dice.py. ", FinishReason: "stop"})
	writeAt(t, filepath.Join(r.task.repoDir(), "dice.py"), "x\n")
	if err := r.c.investigate(shortCtx(t), r.task, spec, "n1"); err != nil {
		t.Fatal(err)
	}
	st := r.task.subtask("s1")
	if st.Report != "It is in dice.py." || st.Attempts != 1 || st.AgentCalls != 1 || st.Status != "written" || st.Ended == nil {
		t.Errorf("%+v", st)
	}
	if m := r.task.Messages[len(r.task.Messages)-1]; m.Text != "Findings from Look around:\nIt is in dice.py." || m.Subtask != "s1" {
		t.Errorf("%+v", m)
	}
	ask := (*seen)[0].Messages[1].Content
	for _, w := range []string{"Project: Dice", "Tests run with: make test", "Your investigation s1: Look around\nfind the bug", "dice.py (2 bytes)"} {
		if !strings.Contains(ask, w) {
			t.Errorf("not told %q", w)
		}
	}
	for _, x := range (*seen)[0].Tools {
		if b, _ := json.Marshal(x); strings.Contains(string(b), "write_file\"") {
			t.Error("an investigation may write files")
		}
	}
	if msgs := (*seen)[1].Messages; msgs[len(msgs)-1].Role != "tool" || msgs[len(msgs)-2].Role != "assistant" || len(msgs[len(msgs)-2].ToolCalls) != 1 {
		t.Errorf("%+v", msgs)
	}

	r, _ = rig(InferenceOutput{Text: "error"})
	if err := r.c.investigate(shortCtx(t), r.task, spec, "n1"); err == nil || !strings.Contains(err.Error(), "n1 cannot use tools") {
		t.Errorf("%v", err)
	}
	r, _ = rig(InferenceOutput{Text: " ", FinishReason: "stop"})
	if err := r.c.investigate(shortCtx(t), r.task, spec, "n1"); err == nil || !strings.Contains(err.Error(), "no report") {
		t.Errorf("%v", err)
	}
	// The whole request by one agent: it may write, and its files are the report when it says nothing.
	solo := spec
	solo.Edits = true
	r, seen = rig(InferenceOutput{ToolCalls: wireCalls([]toolCall{call("1", "write_file", `{"path":"a.py","content":"x"}`)})}, InferenceOutput{Text: " ", FinishReason: "stop"})
	if err := r.c.investigate(shortCtx(t), r.task, solo, "n1"); err != nil || r.task.subtask("s1").Report != "Changed a.py." || r.file("a.py") != "x\n" {
		t.Errorf("%v, %+v", err, r.task.subtask("s1"))
	}
	if b, _ := json.Marshal((*seen)[0].Tools); !strings.Contains(string(b), `"write_file"`) {
		t.Error("it was not offered write_file")
	}
	if m := r.task.Messages[len(r.task.Messages)-1]; !strings.HasPrefix(m.Text, "Finished: Look around") {
		t.Errorf("%+v", m)
	}
}

// What the person sees while a fixer works.
func TestTheActivityLineOfAnAgent(t *testing.T) {
	r, a := agentRig(t, nil)
	for _, x := range []struct{ tool, args, out, doing, did, status string }{
		{"read_file", `{"path":"a.py"}`, "x", "reading a.py", "Read a.py", "ok"},
		{"run", `{"command":"make"}`, "exit code 0\nOK", "running make", "Ran make: ", "ok"},
		{"run", `{"command":"make"}`, "exit code 2\nno", "running make", "Ran make: ", "bad"},
		{"run", `{"command":"rm x"}`, commandDeclined, "running rm x", "Skipped rm x (not approved)", "warn"},
		{"run", `{"command":"cat /etc/x"}`, scopeRefusal("cat /etc/x", "/etc/x"), "running cat /etc/x", "Skipped cat /etc/x (outside the project)", "warn"},
		{"edit_file", `{"path":"a.py"}`, "error: no match", "editing a.py", "Edited a.py (error: no match)", "bad"},
		{"browse", `{"target":"index.html"}`, "fine", "opening index.html in a browser", "Opened index.html in a browser", "ok"},
		{"ask_user", `{}`, "x", "waiting for your answer", "Asked you a question", "ok"},
	} {
		r.task.actClear()
		a.noteCall(toolCall{Name: x.tool, Args: x.args}, "")
		if n := len(r.task.act); n != 1 || r.task.act[0].Text != "Agent: "+x.doing {
			t.Errorf("%s: %+v", x.tool, r.task.act)
			continue
		}
		a.noteCall(toolCall{Name: x.tool, Args: x.args}, x.out)
		if s := r.task.act[0]; !strings.HasPrefix(s.Text, x.did) || s.Status != x.status {
			t.Errorf("%s: %+v, want %q %s", x.tool, s, x.did, x.status)
		}
	}
}

// Spare copies: how they end when one is the only one left, or all fail, or the task is stopped.
func TestSpareCopiesThatDoNotFinish(t *testing.T) {
	rig := func(answer func(node string) (*InferenceOutput, error)) (*bonRig, *bonGroup) {
		r := newBonRig(t, map[string]string{"n1": "a-30b", "n2": "b-30b"})
		g := &bonGroup{}
		t.Cleanup(func() { // a stopped task does not wait for its copies, which still write to its log
			for _, e := range g.seal() {
				<-e.done
			}
			r.task.flush()
		})
		r.c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
			return answer(node)
		}
		r.c.tryReserve("n1")
		r.c.tryReserve("n2")
		return r, g
	}
	good := func(node string) (*InferenceOutput, error) {
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nfrom " + node + "\n<<<END>>>", FinishReason: "stop"}, nil
	}
	run := func(ctx context.Context, r *bonRig, g *bonGroup) (string, error) {
		r.c.launchExtras(ctx, r.task, g, r.spec, []string{"n2"})
		return r.c.runBestOf(ctx, r.task, r.spec, "n1", g, func() { r.c.releaseNode("n1") })
	}
	for bad, winner := range map[string]string{"n1": "n2", "n2": "n1"} {
		r, g := rig(func(node string) (*InferenceOutput, error) {
			if node == bad {
				return nil, errors.New("no memory")
			}
			return good(node)
		})
		win, err := run(shortCtx(t), r, g)
		if err != nil || win != winner || r.written(t) != "from "+winner+"\n" || !strings.Contains(r.task.subtask("s1").BestOf, "the only copy that finished") {
			t.Errorf("%s failed: %s won, %v, %+v", bad, win, err, r.task.subtask("s1"))
		}
		if r.c.isReserved("n1") || r.c.isReserved("n2") {
			t.Error("a node is still kept")
		}
	}
	r, g := rig(func(string) (*InferenceOutput, error) { return nil, errors.New("no memory") })
	if _, err := run(shortCtx(t), r, g); err == nil || !strings.Contains(err.Error(), "no memory") {
		t.Errorf("both failed: %v", err)
	}
	ctx, cancel := context.WithCancel(shortCtx(t))
	r, g = rig(func(node string) (*InferenceOutput, error) { cancel(); return good(node) })
	if _, err := run(ctx, r, g); !errors.Is(err, errCancelled) || there(filepath.Join(r.task.repoDir(), "dice.py")) {
		t.Errorf("stopped: %v", err)
	}
	// Once the copies are counted, a late one gives its node back at once.
	r, g = rig(good)
	g.seal()
	r.c.launchExtras(shortCtx(t), r.task, g, r.spec, []string{"n2"})
	if r.c.isReserved("n2") || len(g.extras) != 0 {
		t.Error("a copy joined after the end")
	}
}

func TestTheProjectIndex(t *testing.T) {
	repo := t.TempDir()
	for f, s := range map[string]string{
		".outpostignore": "# comment\n\nsecret/\n*.log\n!keep.log\n/top.txt\nlib/**/\n", "secret/a.py": "def a(): pass\n", "sub/secret": "a plain file\n", "x.log": "x\n", "keep.log": "k\n",
		"top.txt": "x\n", "sub/top.txt": "kept\n", "node_modules/m/i.js": "function i() {}\n", ".git/x": "x\n",
		"b.py": "# Rolls dice\ndef roll(n):\n    pass\n", "a.go": "//go:build linux\n\n// Package a counts.\npackage a\n\ntype Sum = int\nfunc Add(x int) int { return x }\n",
	} {
		writeAt(t, filepath.Join(repo, f), s)
	}
	var paths []string
	for _, f := range promptFiles(repo) {
		paths = append(paths, f.Path)
	}
	slices.Sort(paths)
	if want := []string{".outpostignore", "a.go", "b.py", "keep.log", "sub/secret", "sub/top.txt"}; !slices.Equal(paths, want) {
		t.Errorf("%v", paths)
	}
	idx := buildIndex(repo)
	all := renderIndex(idx, 5000)
	for _, w := range []string{"b.py (35 bytes): Rolls dice\n    def roll(n)", "): Package a counts.\n    type Sum int\n    func Add(x int) int\n"} {
		if !strings.Contains(all, w) {
			t.Errorf("no %q in\n%s", w, all)
		}
	}
	if renderIndex(idx, len(all)) != all {
		t.Error("cut although it fits exactly")
	}
	short := renderIndex(idx, len(all)-1)
	if strings.Contains(short, "def roll") || !strings.Contains(short, "b.py (") || strings.Contains(short, "not listed") {
		t.Errorf("without the declarations:\n%s", short)
	}
	if got := renderIndex(idx, len(".outpostignore (99 bytes): comment\n")+1); !strings.HasSuffix(got, fmt.Sprintf("…%d more files not listed\n", len(idx)-1)) {
		t.Errorf("%s", got)
	}
	got := wantedFiles(repo, []string{"./b.py", "secret/a.py", "../x", "gone", "sub/top.txt"}, 45, "")
	if !strings.Contains(got, "<<<FILE b.py>>>\n# Rolls dice") || strings.Contains(got, "secret") || !strings.Contains(got, "<<<FILE sub/top.txt>>>\n(omitted: too large") {
		t.Errorf("%s", got)
	}
	if n := strings.Count(wantedFiles(repo, slices.Repeat([]string{"keep.log"}, 14), 5000, ""), "FILE"); n != 12 {
		t.Errorf("%d files", n)
	}
}

// answerPending answers the question a task shows, after a while.
func answerPending(t *testing.T, tk *Task, answer string, after time.Duration) {
	t.Helper()
	id := ""
	waitFor(t, func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		for _, m := range tk.Messages {
			if m.Pending {
				id = m.ID
			}
		}
		return id != ""
	})
	time.Sleep(after)
	if err := tk.deliverAnswer(id, answer); err != nil {
		t.Error(err)
	}
}

// askAllRig is agentRig in a project that asks before every command.
func askAllRig(t *testing.T) (*fixRig, *agentRun) {
	r, a := agentRig(t, nil)
	r.task.ProjectID = "p1"
	r.c.projects = map[string]*Project{"p1": {ID: "p1", AgentCommands: "ask_all"}}
	return r, a
}

// oneToolCall sends one tool call through the loop and returns what the model is shown for it.
func oneToolCall(t *testing.T, a *agentRun, name, args string) string {
	t.Helper()
	n, seen := 0, ""
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		if n++; n == 1 {
			return &llmResponse{Calls: []toolCall{{ID: "a", Name: name, Args: args}}}, nil
		}
		seen = req.Msgs[len(req.Msgs)-1].Text
		return &llmResponse{Text: "done"}, nil
	}
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	return seen
}

func TestWaitingForAYesToACommandIsNotTheAgentsTime(t *testing.T) {
	r, a := askAllRig(t)
	answered := make(chan struct{})
	go func() { defer close(answered); answerPending(t, r.task, runOptionYes, 1500*time.Millisecond) }()
	got := oneToolCall(t, a, "run", `{"command":"ls"}`)
	<-answered
	if !strings.HasPrefix(got, "exit code 0") {
		t.Fatalf("%q", got)
	}
	if a.waited < 1400*time.Millisecond || // the answer's clock starts a moment before the wait
		a.active >= a.waited {
		t.Errorf("counted %v of work for a run that waited %v for the person", a.active, a.waited)
	}
}

func TestATypedAnswerToACommandReachesTheAgent(t *testing.T) {
	r, a := askAllRig(t)
	answered := make(chan struct{})
	go func() { defer close(answered); answerPending(t, r.task, "use make check instead", 0) }()
	got := a.do("run", map[string]any{"command": "ls"})
	<-answered
	if !strings.HasPrefix(got, commandDeclined) || !strings.Contains(got, "The person said: use make check instead") || len(r.cmds) != 0 {
		t.Errorf("the agent sees %q, ran %v", got, r.cmds)
	}
	r.task.actClear()
	a.noteCall(toolCall{Name: "run", Args: `{"command":"ls"}`}, "")
	a.noteCall(toolCall{Name: "run", Args: `{"command":"ls"}`}, got)
	if x := r.task.act[0]; x.Text != "Skipped ls (not approved)" {
		t.Errorf("the activity line says %q", x.Text)
	}
}

// What a tool cut itself is not cut again on its way to the model: the line that says how to read on, and the end of
// a command's output, came at the end and were lost.
func TestTheModelSeesTheWholeOfACutResult(t *testing.T) {
	out := strings.Repeat("some test output line\n", 1000) + "FAIL: TestX got 1 want 2\nFAILED (failures=1)"
	r, a := agentRig(t, func(string) (*ExecOutput, error) { return &ExecOutput{ExitCode: 1, StdoutTail: out}, nil })
	a.resCap = 6000
	var b strings.Builder
	for i := 1; i <= 1000; i++ {
		fmt.Fprintf(&b, "line %d of the file, some code here\n", i)
	}
	writeAt(t, filepath.Join(r.task.repoDir(), "big.txt"), b.String())
	if got := oneToolCall(t, a, "read_file", `{"path":"big.txt"}`); !strings.Contains(got, "of 1,001") || !strings.Contains(got, "start_line=") {
		t.Errorf("a big file ends with %q", got[len(got)-160:])
	}
	if got := oneToolCall(t, a, "read_file", `{"path":"big.txt","start_line":500}`); !strings.Contains(got, "start_line=") {
		t.Errorf("part of a big file ends with %q", got[len(got)-160:])
	}
	if got := oneToolCall(t, a, "run", `{"command":"ls"}`); !strings.HasPrefix(got, "exit code 1") || !strings.HasSuffix(got, "FAILED (failures=1)") {
		t.Errorf("a long output ends with %q", got[len(got)-160:])
	}
	a.resCap = 300
	if got := oneToolCall(t, a, "list_files", `{}`); len(got) > 500 {
		t.Errorf("other results are still cut: %d characters", len(got))
	}
}
