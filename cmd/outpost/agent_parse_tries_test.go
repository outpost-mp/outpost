package main

import (
	"context"
	"fmt"
	"testing"
)

// The tries for a cut-off tool call are per step. They were counted over the whole run, so the third cut-off call of a
// long piece of work ended it, however many good steps lay between (docs/roadmap/repeated-mistakes.md).
func TestAgentCutOffTriesStartAgainAfterAGoodStep(t *testing.T) {
	tk := agentTask(t, nil)
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolWriteFile, toolAppendFile})
	n := 0
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		n++
		switch {
		case n > 12:
			return &llmResponse{Text: "done"}, nil
		case n%3 != 0: // two cut-off calls, then a good one, four times over
			return nil, fmt.Errorf("%s", parseErrText)
		case n == 3:
			return &llmResponse{Calls: []toolCall{call("a", "write_file", `{"path":"x.py","content":"a = 1\n"}`)}}, nil
		}
		return &llmResponse{Calls: []toolCall{call(fmt.Sprint("c", n), "append_file", `{"path":"x.py","content":"b = 2\n"}`)}}, nil
	}
	if err := a.loop(context.Background()); err != nil {
		t.Fatalf("eight cut-off calls, never more than two in a row, ended the work: %v", err)
	}
	if n != 13 || a.Calls != 4 {
		t.Errorf("steps=%d calls=%d, want 13 and 4", n, a.Calls)
	}
}
