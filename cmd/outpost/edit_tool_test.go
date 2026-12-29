package main

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestApplyEdit(t *testing.T) {
	src := "func a() {\n\treturn 1\n}\n\nfunc b() {\n\treturn 1\n}\n"
	out, err := applyEdit(src, "func a() {\n\treturn 1", "func a() {\n\treturn 2")
	if err != nil || !strings.Contains(out, "func a() {\n\treturn 2") || !strings.Contains(out, "func b() {\n\treturn 1") {
		t.Fatalf("single match: %q %v", out, err)
	}
	if _, err := applyEdit(src, "return 1", "return 3"); err == nil || !strings.Contains(err.Error(), "2 places (lines 2, 6)") {
		t.Fatalf("two matches should name the lines: %v", err)
	}
	_, err = applyEdit(src, "func c() {\n\treturn 1", "x")
	if err == nil || !strings.Contains(err.Error(), "not found") {
		t.Fatalf("no match: %v", err)
	}
	_, err = applyEdit(src, "func b() {\n    return 1", "x") // spaces instead of a tab
	if err == nil || !strings.Contains(err.Error(), "line 5") {
		t.Fatalf("near match should point at line 5: %v", err)
	}
	for _, bad := range [][2]string{{"", "x"}, {"  \n", "x"}, {"return 1", "return 1"}} {
		if _, err := applyEdit(src, bad[0], bad[1]); err == nil {
			t.Fatalf("%q -> %q should be refused", bad[0], bad[1])
		}
	}
	mixed := "one\r\ntwo\nthree\r\n"
	if out, err := applyEdit(mixed, "two\nthree", "2\nthree"); err != nil || out != "one\r\n2\nthree\r\n" {
		t.Fatalf("mixed endings must stay as they were: %q %v", out, err)
	}
	crlf := "one\r\ntwo\r\nthree\r\n"
	if out, err := applyEdit(crlf, "two\nthree", "2\n3"); err != nil || out != "one\r\n2\r\n3\r\n" {
		t.Fatalf("crlf: %q %v", out, err)
	}
}

func bigFile(lines int) string {
	return strings.Repeat("line of code here\n", lines)
}

func TestAgentEditFileAndShrinkGuard(t *testing.T) {
	tk := agentTask(t, map[string]string{"big.go": bigFile(60) + "target := 1\n", "tiny.txt": "a\nb\n"})
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile, toolEditFile, toolWriteFile, toolAppendFile})
	run := func(name, args string) string {
		return a.execute(context.Background(), call("x", name, args))
	}
	if got := run("edit_file", `{"path":"big.go","old_text":"target := 1","new_text":"target := 2"}`); !strings.HasPrefix(got, "edited big.go") {
		t.Fatalf("edit: %q", got)
	}
	data, _ := os.ReadFile(filepath.Join(tk.repoDir(), "big.go"))
	if !strings.Contains(string(data), "target := 2") || strings.Count(string(data), "line of code here") != 60 {
		t.Fatalf("edit damaged the file: %q", data)
	}
	if len(a.Written) != 1 || len(tk.Touched) != 1 {
		t.Fatalf("written %v touched %v", a.Written, tk.Touched)
	}
	if _, err := os.Stat(filepath.Join(tk.roundDir(1), "orig", "big.go")); err != nil {
		t.Fatalf("edit left no undo snapshot: %v", err)
	}
	if got := run("edit_file", `{"path":"big.go","old_text":"line of code here","new_text":"x"}`); !strings.Contains(got, "error:") || !strings.Contains(got, "60 places") {
		t.Fatalf("ambiguous edit: %q", got)
	}
	if got := run("edit_file", `{"path":"missing.go","old_text":"a","new_text":"b"}`); !strings.Contains(got, "no such file") {
		t.Fatalf("missing file: %q", got)
	}
	if got := run("edit_file", `{"path":"../x","old_text":"a","new_text":"b"}`); !strings.HasPrefix(got, "error") {
		t.Fatalf("escape: %q", got)
	}
	// A big file cut to a stub is refused; the same call with shrink goes through.
	if got := run("write_file", `{"path":"big.go","content":"package main"}`); !strings.Contains(got, "edit_file") || !strings.HasPrefix(got, "error") {
		t.Fatalf("shrink should be refused: %q", got)
	}
	if data, _ := os.ReadFile(filepath.Join(tk.repoDir(), "big.go")); strings.Count(string(data), "line of code here") != 60 {
		t.Fatalf("a refused write changed the file")
	}
	if got := run("write_file", `{"path":"big.go","content":"package main","shrink":true}`); !strings.Contains(got, "have not read") {
		t.Fatalf("unread: %q", got)
	}
	run("read_file", `{"path":"big.go"}`)
	if got := run("write_file", `{"path":"big.go","content":"package main","shrink":true}`); !strings.HasPrefix(got, "wrote big.go") {
		t.Fatalf("shrink:true: %q", got)
	}
	// Small files, new files, and append are never refused.
	if got := run("write_file", `{"path":"tiny.txt","content":"x"}`); !strings.HasPrefix(got, "wrote") {
		t.Fatalf("small file: %q", got)
	}
	if got := run("write_file", `{"path":"new.go","content":"package main"}`); !strings.HasPrefix(got, "wrote") {
		t.Fatalf("new file: %q", got)
	}
	if got := run("append_file", `{"path":"new.go","content":"var x = 1"}`); !strings.HasPrefix(got, "wrote") {
		t.Fatalf("append: %q", got)
	}
	// Without the tool in the list the call is refused like any other.
	b := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolWriteFile})
	if got := b.execute(context.Background(), call("y", "edit_file", `{"path":"new.go","old_text":"x","new_text":"y"}`)); !strings.Contains(got, "no such tool") {
		t.Fatalf("tool not offered: %q", got)
	}
}

func TestShrinkRefusalThresholds(t *testing.T) {
	if shrinkRefusal(bigFile(39), "") != "" {
		t.Fatal("a file under 40 lines is never guarded")
	}
	if shrinkRefusal(bigFile(100), bigFile(60)) != "" {
		t.Fatal("cutting to 60% is allowed")
	}
	if shrinkRefusal(bigFile(100), bigFile(40)) == "" {
		t.Fatal("cutting to 40% must be refused")
	}
	if shrinkRefusal("", "x") != "" {
		t.Fatal("a new file is never guarded")
	}
}

func TestFixerOffersEditFile(t *testing.T) {
	for _, want := range []string{"edit_file"} {
		if !strings.Contains(agentFixSystem, want) || !strings.Contains(agentSoloSystem, want) {
			t.Fatalf("prompts must mention %s", want)
		}
	}
	if !strings.Contains(toolParseNote, "edit_file") {
		t.Fatal("the cut-off note should steer to edit_file")
	}
}

func TestSingleAgentFallbackPlan(t *testing.T) {
	tk := &Task{ID: "t1", Round: 2, Prompt: "first ask", Title: "",
		Messages: []TaskMessage{
			{Round: 1, Role: "user", Kind: "text", Text: "old round"},
			{Round: 2, Role: "user", Kind: "text", Text: "add a counter"},
			{Round: 2, Role: "user", Kind: "text", Text: "gone", Superseded: true},
			{Round: 2, Role: "user", Kind: "answers", Text: "in Go"},
		}}
	p := singleAgentPlan(tk, errors.New("not valid JSON"))
	if !p.Fallback || len(p.Subtasks) != 1 {
		t.Fatalf("plan: %+v", p)
	}
	s := p.Subtasks[0]
	if s.Kind != "investigate" || !s.Edits || s.Instructions != "add a counter\n\nin Go" {
		t.Fatalf("subtask: %+v", s)
	}
	if !strings.Contains(p.Note, "Run the request as a single agent task") {
		t.Fatalf("note: %q", p.Note)
	}
	// A plan the planner writes can be validated; the controller's own passes too.
	if err := validatePlan(p); err != nil {
		t.Fatalf("fallback plan must validate: %v", err)
	}
	// It always waits for the person, except a scheduled run, which has nobody to ask.
	if autoApproveHold(tk, p) == "" {
		t.Fatal("a chat-started fallback must wait for approval")
	}
	tk.Unattended = true
	if autoApproveHold(tk, p) != "" {
		t.Fatal("a scheduled run has nobody to ask")
	}
	tk2 := &Task{Prompt: "only the prompt"}
	if got := singleAgentPlan(tk2, errors.New("x")).Subtasks[0].Instructions; got != "only the prompt" {
		t.Fatalf("prompt fallback: %q", got)
	}
}

// A single agent with edit tools changes files through the investigate path.
func TestSoloAgentWritesFiles(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.go": "package main\n"})
	c := &Controller{}
	step, _ := scripted(
		&llmResponse{Calls: []toolCall{call("1", "write_file", `{"path":"b.go","content":"package main"}`), call("2", "edit_file", `{"path":"a.go","old_text":"package main","new_text":"package app"}`)}},
		&llmResponse{Text: "done"},
	)
	a := c.newAgent(tk, "", "Solo", agentSoloSystem, "do it", "t1", []agentTool{toolListFiles, toolReadFile, toolSearch, toolEditFile, toolWriteFile, toolAppendFile, toolRun, toolAskUser})
	a.step = step
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(a.Written) != 2 {
		t.Fatalf("written %v", a.Written)
	}
}
