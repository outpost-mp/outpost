package main

import (
	"context"
	"strings"
	"testing"
)

// A fixer that only describes its fix is asked once to make it.
func TestFixerThatOnlyTalksIsAskedOnce(t *testing.T) {
	run := func(mustWrite bool, steps ...*llmResponse) (*agentRun, []llmRequest) {
		tk := agentTask(t, map[string]string{"a.go": "old\n"})
		c := &Controller{}
		a := c.newAgent(tk, "", "Fix round 1", "s", "u", "", []agentTool{toolWriteFile})
		a.mustWrite = mustWrite
		step, seen := scripted(steps...)
		a.step = step
		if err := a.loop(context.Background()); err != nil {
			t.Fatal(err)
		}
		return a, *seen
	}
	talk := &llmResponse{Text: "The bug is in a.go; I would add a check."}
	write := &llmResponse{Calls: []toolCall{call("x", "write_file", `{"path":"a.go","content":"new\n"}`)}}

	a, seen := run(true, talk, write, &llmResponse{Text: "Added the check."})
	if len(a.Written) != 1 || a.Summary != "Added the check." || len(seen) != 3 {
		t.Fatalf("written %v, summary %q, %d calls", a.Written, a.Summary, len(seen))
	}
	if m := seen[1].Msgs[len(seen[1].Msgs)-1]; m.Role != "user" || !strings.Contains(m.Text, "have not changed any file") {
		t.Errorf("reminder: %+v", m)
	}
	if a, seen := run(true, talk, &llmResponse{Text: "Nothing can be changed."}); len(seen) != 2 || a.Summary != "Nothing can be changed." {
		t.Errorf("only one reminder: %d calls, %q", len(seen), a.Summary)
	}
	if _, seen := run(true, write, talk); len(seen) != 2 {
		t.Errorf("no reminder after a change: %d calls", len(seen))
	}
	if _, seen := run(true, &llmResponse{Text: "<<<FILE a.go>>>\nnew\n<<<END>>>"}); len(seen) != 1 {
		t.Errorf("an answer in file blocks is a change: %d calls", len(seen))
	}
	if _, seen := run(false, talk); len(seen) != 1 {
		t.Errorf("an investigator changes nothing: %d calls", len(seen))
	}
}
