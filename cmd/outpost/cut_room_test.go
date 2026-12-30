package main

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// An answer cut off after much thinking is asked again without thinking; one that was mostly answer is not.
func TestRoomForAnswer(t *testing.T) {
	long := strings.Repeat("x", 4096)
	cases := []struct {
		name    string
		first   InferenceOutput
		again   *InferenceOutput
		calls   int
		want    string
		noThink bool
	}{
		{"thought much", InferenceOutput{Reasoning: long, Text: "half", FinishReason: "length"}, &InferenceOutput{Text: "all"}, 2, "all", false},
		{"thought little", InferenceOutput{Reasoning: "x", Text: "half", FinishReason: "length"}, nil, 1, "half", false},
		{"not cut", InferenceOutput{Reasoning: long, Text: "all", FinishReason: "stop"}, nil, 1, "all", false},
		{"asked not to think", InferenceOutput{Reasoning: long, Text: "half", FinishReason: "length"}, nil, 1, "half", true},
		{"second try fails", InferenceOutput{Reasoning: long, Text: "half", FinishReason: "length"}, nil, 2, "half", false},
	}
	for _, tc := range cases {
		calls, note := 0, ""
		infer := withRoomForAnswer(func(_ context.Context, spec InferenceSpec) (*InferenceOutput, error) {
			calls++
			if calls == 1 {
				return &tc.first, nil
			}
			if !spec.Params.NoThink || spec.Params.ThinkBudget != 0 {
				t.Errorf("%s: second try still thinks", tc.name)
			}
			if tc.again == nil {
				return nil, errors.New("gone")
			}
			return tc.again, nil
		}, &note)
		out, err := infer(context.Background(), InferenceSpec{Params: InferenceParams{MaxTokens: 4096, ThinkBudget: 2252, NoThink: tc.noThink}})
		if err != nil || out.Text != tc.want || calls != tc.calls || (note != "") != (tc.want == "all" && tc.calls == 2) {
			t.Errorf("%s: %q after %d calls, note %q, %v", tc.name, out.Text, calls, note, err)
		}
	}
}

// A fix step cut off before it did anything is asked to go on in smaller steps, and a cut tool call says so.
func TestCutStepIsNotTheEnd(t *testing.T) {
	run := func(steps ...*llmResponse) (*agentRun, []llmRequest) {
		tk := agentTask(t, map[string]string{"a.go": "old\n"})
		a := (&Controller{}).newAgent(tk, "", "Fix round 1", "s", "u", "", []agentTool{toolWriteFile})
		a.mustWrite = true
		step, seen := scripted(steps...)
		a.step = step
		if err := a.loop(context.Background()); err != nil {
			t.Fatal(err)
		}
		return a, *seen
	}
	last := func(r llmRequest) string { return r.Msgs[len(r.Msgs)-1].Text }
	cut := &llmResponse{Cut: true}
	write := &llmResponse{Calls: []toolCall{call("x", "write_file", `{"path":"a.go","content":"new\n"}`)}}
	a, seen := run(cut, cut, write, &llmResponse{Text: "Done."})
	if len(a.Written) != 1 || len(seen) != 4 || last(seen[1]) != stepCutNote || last(seen[2]) != stepCutNote {
		t.Errorf("written %v after %d calls, %q", a.Written, len(seen), last(seen[1]))
	}
	if _, seen := run(cut, cut, cut, cut, cut); len(seen) != maxStepCutRetries+2 { // then the one reminder to change a file
		t.Errorf("never ends: %d calls", len(seen))
	}
	half := &llmResponse{Cut: true, Calls: []toolCall{call("x", "write_file", `{"path":"a.go","content":"ne`)}}
	if _, seen := run(half, write, &llmResponse{Text: "Done."}); last(seen[1]) != "error: "+stepCutNote {
		t.Errorf("cut call: %q", last(seen[1]))
	}
}

// A fix round of a node's model that was cut off before it changed a file does not stop the rounds that are left.
func TestCutFixRoundDoesNotStopFixing(t *testing.T) {
	r := newFixRig(t, []ExecOutput{{ExitCode: 1, StdoutTail: "FAIL"}, {ExitCode: 1, StdoutTail: "FAIL"}, {StdoutTail: "OK"}}, []string{""})
	asked := 0
	r.c.inferStub = func(context.Context, string, InferenceSpec) (*InferenceOutput, error) {
		if asked++; asked == 1 {
			return &InferenceOutput{Text: "Wait, actually, let me", FinishReason: "length"}, nil
		}
		return &InferenceOutput{Text: "<<<FILE dice.py>>>\nroll = 2\n<<<END>>>", FinishReason: "stop"}, nil
	}
	r.c.testAndFix(shortCtx(t), r.task)
	if s, tests, n := r.state(); s != "done" || tests != "passed" || n != 2 || asked != 2 {
		t.Errorf("%s, tests %s, %d rounds, asked %d times\n%s", s, tests, n, asked, r.logs())
	}
}
