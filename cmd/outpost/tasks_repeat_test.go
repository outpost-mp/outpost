package main

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"
)

func TestRepeatedFrom(t *testing.T) {
	var table strings.Builder
	for i := range 400 {
		fmt.Fprintf(&table, "    {%d, \"item %d\"},\n", i, i)
	}
	loop := "grep -v total out.csv | wc -l\ngrep -v total out.csv | head -5\n"
	for _, c := range []struct {
		name, text string
		at         int
		ok         bool
	}{
		{"a table is not a loop", table.String(), 0, false},
		{"a ruler is not a loop", table.String() + strings.Repeat("-", 200), 0, false},
		{"too short to tell", strings.Repeat(loop, 20), 0, false},
		{"stuck", "Start:" + strings.Repeat(loop, 100), len("Start:") + len(loop), true},
		{"stuck in the middle of a line", table.String() + ">" + strings.Repeat(loop, 100) + loop[:17], table.Len() + 1 + len(loop), true},
	} {
		at, ok := repeatedFrom([]byte(c.text))
		if ok != c.ok || at != c.at {
			t.Errorf("%s: %d %v, want %d %v", c.name, at, ok, c.at, c.ok)
		}
	}
}

// A worker that gets stuck is stopped at once, and asked again in other words.
func TestStuckAnswerIsStoppedAndAskedAgain(t *testing.T) {
	old := repeatEvery
	repeatEvery = 10 * time.Millisecond
	defer func() { repeatEvery = old }()
	tk := agentTask(t, nil)
	tk.Plan = &Plan{Subtasks: []PlanSubtask{{ID: "t1", Files: []string{"a.py", "b.py"}}}}
	tk.Subtasks = []*SubtaskState{{ID: "t1"}}
	c := &Controller{nodes: map[string]*NodeRec{}}
	n := 0
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if n++; n > 1 {
			if q := spec.Messages[1].Content; !strings.Contains(q, "stuck repeating the same lines before these files were complete: b.py.") || *spec.Params.Temperature != 0.6 {
				t.Errorf("temperature %v, second request %q", *spec.Params.Temperature, q)
			}
			return &InferenceOutput{Text: "<<<FILE b.py>>>\nb = 2\n<<<END>>>", FinishReason: "stop"}, nil
		}
		taskLive.mu.Lock()
		lt := taskLive.tasks[tk.ID]
		taskLive.addText(lt, lt.calls[lt.order[0]], "<<<FILE a.py>>>\na = 1\n<<<END>>>\n<<<FILE b.py>>>\n"+strings.Repeat("b = 1\n", 1000), 0)
		taskLive.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(10 * time.Second):
			t.Error("the call was not stopped")
			return &InferenceOutput{}, nil
		}
	}
	res, err := c.generateSubtask(context.Background(), tk, tk.Plan.Subtasks[0], "n", "", true)
	if err != nil {
		t.Fatal(err)
	}
	if res.files["a.py"] != "a = 1\n" || res.files["b.py"] != "b = 2\n" {
		t.Errorf("files %q", res.files)
	}
}

// Stuck in its thinking, a model is asked to answer directly, and the old thinking does not stop that second call.
func TestStuckThinkingIsAskedToAnswer(t *testing.T) {
	old := repeatEvery
	repeatEvery = 10 * time.Millisecond
	defer func() { repeatEvery = old }()
	tk := agentTask(t, nil)
	c := &Controller{nodes: map[string]*NodeRec{}}
	n := 0
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		if n++; n > 1 {
			select {
			case <-ctx.Done():
				t.Error("the second call was stopped too")
			case <-time.After(60 * time.Millisecond):
			}
			return &InferenceOutput{Text: fmt.Sprint("no think: ", spec.Params.NoThink), FinishReason: "stop"}, nil
		}
		taskLive.mu.Lock()
		lt := taskLive.tasks[tk.ID]
		taskLive.addTextKind(lt, lt.calls[lt.order[0]], strings.Repeat("Wait, let me check again.\n", 1000), 0, true)
		taskLive.mu.Unlock()
		<-ctx.Done()
		return nil, ctx.Err()
	}
	resp, err := c.nodeCall(context.Background(), tk, "n", llmRequest{System: "s", User: "u", MaxTokens: 4096}, false)
	if err != nil || resp.Text != "no think: true" || resp.Cut {
		t.Fatalf("%+v %v", resp, err)
	}
}
