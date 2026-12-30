package main

import (
	"context"
	"strings"
	"testing"
	"time"
)

// A fixer that is stopped before it wrote anything gets a last turn in which it can write its fix.
func TestStoppedFixerGetsALastTry(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.go": "old\n"})
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix round 1", "s", "u", "", []agentTool{toolReadFile, toolWriteFile, toolRun})
	a.mustWrite = true
	same := &llmResponse{Calls: []toolCall{call("r", "read_file", `{"path":"a.go"}`)}}
	step, seen := scripted(same, same, same,
		&llmResponse{Calls: []toolCall{call("x", "run", `{"command":"true"}`)}},
		&llmResponse{Calls: []toolCall{call("w", "write_file", `{"path":"a.go","content":"new\n"}`)}},
		&llmResponse{Text: "Fixed a.go."})
	a.step = step
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(a.Written) != 1 || a.Summary != "Fixed a.go." {
		t.Fatalf("written %v, summary %q\n%+v", a.Written, a.Summary, *seen)
	}
	asked := (*seen)[3].Msgs
	if m := asked[len(asked)-1]; !strings.Contains(m.Text, "last chance") || !strings.Contains(m.Text, "same tool call") {
		t.Errorf("last-try note: %+v", m)
	}
	ran := (*seen)[4].Msgs
	if m := ran[len(ran)-1]; !strings.HasPrefix(m.Text, "error: not run") {
		t.Errorf("a command in the last try: %+v", m)
	}
}

// The last try ends with what the model says when it does not write, and an investigator gets none.
func TestLastTryThatOnlyTalks(t *testing.T) {
	for _, mustWrite := range []bool{true, false} {
		tk := agentTask(t, map[string]string{"a.go": "old\n"})
		a := (&Controller{}).newAgent(tk, "", "Fix round 1", "s", "u", "", []agentTool{toolReadFile})
		a.mustWrite, a.limit = mustWrite, time.Duration(0)
		step, seen := scripted(&llmResponse{Text: "The bug is the y flag."})
		a.step = step
		if err := a.loop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if a.Summary != "The bug is the y flag." || len(*seen) != 1 {
			t.Errorf("mustWrite %v: %q after %d calls", mustWrite, a.Summary, len(*seen))
		}
	}
}

// Half way through its calls a fixer that has written nothing is told to write.
func TestFixerIsToldToWriteHalfWay(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.go": "old\n"})
	a := (&Controller{}).newAgent(tk, "", "Fix round 1", "s", "u", "", []agentTool{toolListFiles, toolWriteFile})
	a.mustWrite, a.calls = true, 4
	step, seen := scripted(
		&llmResponse{Calls: []toolCall{call("1", "list_files", `{}`)}},
		&llmResponse{Calls: []toolCall{call("2", "list_files", `{"dir":"a"}`)}},
		&llmResponse{Calls: []toolCall{call("3", "write_file", `{"path":"a.go","content":"new\n"}`)}},
		&llmResponse{Text: "Done."})
	a.step = step
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	for i, want := range []bool{false, false, true} {
		msgs := (*seen)[i].Msgs
		if got := strings.Contains(msgs[len(msgs)-1].Text, "changed no file"); got != want {
			t.Errorf("request %d told: %v", i+1, got)
		}
	}
}

// A node's round that was stopped without a change does not end the fixing, and what it said is handed on.
func TestStoppedFixRoundHandsOnWhatItFound(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL"}, {ExitCode: 1, StdoutTail: "FAIL"}, {StdoutTail: "OK"}}, []string{""})
	r.c.settings.AgentOff = false
	r.task.MaxFix = 2
	use := func(name, args string) *InferenceOutput {
		var tc WireToolCall
		tc.ID, tc.Type, tc.Function.Name, tc.Function.Arguments = "c", "function", name, args
		return &InferenceOutput{ToolCalls: []WireToolCall{tc}, FinishReason: "tool_calls"}
	}
	read := use("read_file", `{"path":"dice.py"}`)
	answers := []*InferenceOutput{read, read, read, {Text: "The die is\nloaded in dice.py.", FinishReason: "stop"},
		use("write_file", `{"path":"dice.py","content":"roll = 2\n"}`), {Text: "Fixed.", FinishReason: "stop"}}
	var asked []InferenceSpec
	r.c.inferStub = func(_ context.Context, _ string, spec InferenceSpec) (*InferenceOutput, error) {
		asked = append(asked, spec)
		return answers[min(len(asked), len(answers))-1], nil
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 2 || len(asked) != 6 {
		t.Fatalf("%s, tests %s, %d rounds, asked %d times\n%s", s, tests, n, len(asked), r.logs())
	}
	if first := asked[4].Messages[1].Content; !strings.Contains(first, "It reported: The die is loaded in dice.py.") {
		t.Errorf("round 2 was not told:\n%s", first)
	}
	if r.task.FixNote != "" {
		t.Errorf("kept after passing: %q", r.task.FixNote)
	}
}

// A follow-up's planner is told what the last fix round found.
func TestFollowUpIsToldWhatTheFixRoundsFound(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{StdoutTail: "OK"}}, []string{""})
	r.task.FixNote = "The number pattern has ^ and the y flag."
	r.task.Round = 2
	if p := r.c.plannerPrompt(r.task, 50000, nil); !strings.Contains(p, "It reported") || !strings.Contains(p, r.task.FixNote) {
		t.Errorf("follow-up prompt:\n%s", p)
	}
}

// JavaScript patterns and comments in code given to node are no paths; paths next to them still are.
func TestRegexInInlineCodeIsNoPath(t *testing.T) {
	for _, ok := range []string{
		`node -e "const numRegex = /([0-9]+(\.[0-9]*)?)/iy; console.log(numRegex.exec('1.5'))"`,
		`node -e 'const re = /(a|b)/g; re.exec("a")'`,
		`node -e 'x = (a+b)/2; y = c / d; /(e)/.test("e")'`,
		`node -e "// see /(x) here
console.log(1)"`,
		`node -e "/* not a /(path) */ console.log('a'.replace(/(a)/, 'b'))"`,
		`node -p '[1].map(x => /(\d)/.test(x))'`,
		`cd src && node --eval 'if (!/(x)$/.test("x")) process.exit(1)'`,
	} {
		if w := outsideWorkspace(ok); w != "" {
			t.Errorf("refused (%q): %s", w, ok)
		}
	}
	for _, bad := range []string{
		`node -e 'require("fs").readdirSync("/")'`,
		`node -e 'x = 1; fs.readFileSync("/etc/passwd"); /(a)/.test("a")'`,
		`node -e 'a = x++ /2 + fs.readFileSync("/etc/passwd")'`,
		`node -e 'a = b! /2 + fs.readFileSync("/etc/passwd")'`,
		`node -e 's = "// not a comment"; fs.readFileSync("/etc/passwd")'`,
		`node -e 'u = "/*"; fs.readFileSync("/etc/passwd"); v = "*/"'`,
		`node -e '/(a)/.test("a"); require("child_process").execSync("find / -name x")'`,
		`node -e "a = /($HOME)/" /etc/passwd`,
		`node -e 'a = /(x)/' && cat /etc/passwd`,
		`python3 -c 'x = 1 # /(' && ls /`,
		`node -e 'const u = "^" + /https?:\/\//.source; require("fs").readFileSync("/etc/passwd")'`,
		`node -e 'if (x) /"/.test(s); get("http://a"); require("fs").readFileSync("/etc/passwd")'`,
		`node -e 'for (const f of fs.readdirSync(".")) /"/.test(f) && console.log("//"); fs.readFileSync("/etc/passwd")'`,
		`node -e 'typeof /"/; u = "//"; fs.readFileSync("/etc/passwd")'`,
		`node -c '/etc/'`,
		`node -c "/tmp/d.js"`,
	} {
		if outsideWorkspace(bad) == "" {
			t.Errorf("let through: %s", bad)
		}
	}
}
