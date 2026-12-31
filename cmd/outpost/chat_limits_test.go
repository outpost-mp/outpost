package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestChatOutCap(t *testing.T) {
	for _, c := range []struct {
		ctx  int
		tps  float64
		want int
	}{
		{8192, 0, 4096}, {4096, 0, 2048}, {32768, 0, 8192}, {131072, 0, 16384},
		{32768, 10, 6000}, {32768, 1, 1024}, {65536, 100, 16384},
	} {
		if got := chatOutCap(c.ctx, c.tps); got != c.want {
			t.Errorf("chatOutCap(%d, %v) = %d, want %d", c.ctx, c.tps, got, c.want)
		}
	}
}

func TestWithThinkBudgetAsksAgainWithoutThinking(t *testing.T) {
	var specs []InferenceSpec
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		specs = append(specs, s)
		if s.Params.NoThink {
			return &InferenceOutput{Text: "answer", FinishReason: "stop"}, nil
		}
		return &InferenceOutput{FinishReason: "think_limit"}, nil
	}
	var note string
	out, err := withThinkBudget(infer, 4096, thinkBudgetOf(4096), &note)(context.Background(), InferenceSpec{Params: InferenceParams{MaxTokens: 4096}})
	if err != nil || out.Text != "answer" || len(specs) != 2 || specs[0].Params.ThinkBudget != 2252 || !specs[1].Params.NoThink || specs[1].Params.ThinkBudget != 0 || note == "" {
		t.Fatalf("%v %+v %+v note %q", err, out, specs, note)
	}
	// A call that is not a chat answer (small limit) is left alone.
	specs, note = nil, ""
	withThinkBudget(infer, 4096, thinkBudgetOf(4096), &note)(context.Background(), InferenceSpec{Params: InferenceParams{MaxTokens: 300}})
	if len(specs) != 1 || specs[0].Params.ThinkBudget != 0 {
		t.Fatalf("%+v", specs)
	}
}

func TestChatThinkBudgetOnSlowNodes(t *testing.T) {
	for _, tc := range []struct {
		maxOut int
		tps    float64
		want   int
	}{{4096, 0, 2252}, {4096, 9, 810}, {4096, 2, 512}, {4096, 100, 2252}, {600, 2, 330}} {
		if got := chatThinkBudget(tc.maxOut, tc.tps); got != tc.want {
			t.Errorf("chatThinkBudget(%d, %v) = %d, want %d", tc.maxOut, tc.tps, got, tc.want)
		}
	}
	c := &Controller{nodes: map[string]*NodeRec{"a": {Hello: &Hello{MemBWGBs: 20}}}, lives: hbLives(map[string]*Heartbeat{"a": {LoadedModel: "m"}}),
		models: map[string]*ModelRec{"m": {Name: "m", BytesTotal: 2e9}}}
	if got := c.chatSpeed("a"); got < 5 || got > 7 { // 20 GB/s x 0.6 / 2 GB
		t.Errorf("speed expected of an unmeasured CPU node = %v", got)
	}
	c.nodes["a"].Bench = &NodeBench{GenTPS: 11}
	if got := c.chatSpeed("a"); got != 11 {
		t.Errorf("a measured speed must win, got %v", got)
	}
	c.nodes["a"].Bench, c.nodes["a"].Hello.GPUs = nil, []GPUInfo{{}}
	if got := c.chatSpeed("a"); got != 0 {
		t.Errorf("a node with a GPU is unknown until measured, got %v", got)
	}
}

func TestLlamaThinkBudgetStopsAndNoThinkIsSent(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s); w.(http.Flusher).Flush() }
		if body["chat_template_kwargs"] != nil {
			send(`{"choices":[{"delta":{"content":"direct"}}]}`)
			send(`{"choices":[{"delta":{},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1}}`)
		} else {
			for i := 0; i < 50 && r.Context().Err() == nil; i++ {
				send(`{"choices":[{"delta":{"reasoning_content":"hmm "}}]}`)
			}
		}
		send(`[DONE]`)
	}))
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	l := newLlamaMgr(nil)
	l.srv, l.ready, l.port, l.model = fakeChild(), true, port, "m"
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}, Params: InferenceParams{MaxTokens: 100, ThinkBudget: 10}}
	out, e := l.chatT(context.Background(), spec, func(bool, string) {}, nil, nil)
	if e != nil || out == nil || out.FinishReason != "think_limit" || out.Text != "" {
		t.Fatalf("%v %+v", e, out)
	}
	spec.Params.ThinkBudget, spec.Params.NoThink = 0, true
	out, e = l.chatT(context.Background(), spec, func(bool, string) {}, nil, nil)
	if e != nil || out.Text != "direct" || body["chat_template_kwargs"] == nil {
		t.Fatalf("%v %+v %v", e, out, body)
	}
}

func TestWithAutoContinueJoinsCutAnswers(t *testing.T) {
	var specs []InferenceSpec
	infer := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		specs = append(specs, s)
		if len(specs) == 1 {
			return &InferenceOutput{Text: "one ", FinishReason: "length", OutputTokens: 10, Reasoning: "hm", ThinkSecs: 3}, nil
		}
		return &InferenceOutput{Text: "two", FinishReason: "stop", OutputTokens: 5}, nil
	}
	var note string
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "q"}}, Params: InferenceParams{MaxTokens: 4096}}
	out, err := withAutoContinue(infer, 32768, 4096, &note)(context.Background(), spec)
	if err != nil || out.Text != "one two" || out.FinishReason != "stop" || out.OutputTokens != 15 || out.ThinkSecs != 3 || note == "" {
		t.Fatalf("%v %+v note %q", err, out, note)
	}
	m := specs[1].Messages
	if len(specs) != 2 || len(m) != 3 || m[1].Role != "assistant" || m[1].Content != "one " || m[1].Reasoning != "hm" || m[2].Role != "user" {
		t.Fatalf("continuation asked wrong: %+v", specs)
	}
}

func TestWithAutoContinueLimits(t *testing.T) {
	calls := 0
	always := func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
		calls++
		return &InferenceOutput{Text: "x", FinishReason: "length", OutputTokens: 4096}, nil
	}
	var note string
	spec := InferenceSpec{Params: InferenceParams{MaxTokens: 4096}}
	// A model that never stops is asked a bounded number of times and the answer stays cut.
	out, _ := withAutoContinue(always, 1<<20, 4096, &note)(context.Background(), spec)
	if calls != 1+chatAutoContinues || out.FinishReason != "length" {
		t.Fatalf("calls %d out %+v", calls, out)
	}
	// No room left in the context: no continuation.
	calls = 0
	withAutoContinue(always, 6000, 4096, &note)(context.Background(), spec)
	if calls != 1 {
		t.Fatalf("calls %d with no room", calls)
	}
	// A smaller call (not a chat answer) is left alone, and so is a cancelled chat.
	calls = 0
	withAutoContinue(always, 1<<20, 4096, &note)(context.Background(), InferenceSpec{Params: InferenceParams{MaxTokens: 300}})
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	withAutoContinue(always, 1<<20, 4096, &note)(ctx, spec)
	if calls != 2 {
		t.Fatalf("calls %d", calls)
	}
}

// Task calls (planner, worker, review, fixer) on a node get the same thinking budget as chats: without it a thinking
// model used the whole limit and the plan came back empty (lab prompt scoring, 2026-12-22).
func TestNodeCallAsksAgainWithoutThinking(t *testing.T) {
	c := newGenTestController(t)
	var specs []InferenceSpec
	c.inferStub = func(ctx context.Context, node string, spec InferenceSpec) (*InferenceOutput, error) {
		specs = append(specs, spec)
		if spec.Params.ThinkBudget > 0 {
			return &InferenceOutput{FinishReason: "think_limit"}, nil
		}
		return &InferenceOutput{Text: "plan"}, nil
	}
	tk := &Task{ID: "t_think"}
	out, err := c.nodeCall(context.Background(), tk, "n1", llmRequest{System: "s", User: "u", MaxTokens: 8000}, false)
	if err != nil || out.Text != "plan" || len(specs) != 2 || specs[0].Params.ThinkBudget != 4400 || !specs[1].Params.NoThink {
		t.Fatalf("out %+v err %v specs %+v", out, err, specs)
	}
	specs = nil
	if _, err := c.nodeCall(context.Background(), tk, "n1", llmRequest{User: "u", MaxTokens: 8000, JSONSchema: json.RawMessage(`{}`)}, false); err != nil || len(specs) != 1 || specs[0].Params.ThinkBudget != 0 || !specs[0].Params.NoThink {
		t.Fatalf("a call held to a JSON schema has no thinking to limit: %v %+v", err, specs)
	}
}

// A model that ends its turn while still thinking is asked again, so the person gets an answer.
func TestWithAnswerAfterThinking(t *testing.T) {
	think := InferenceOutput{Reasoning: "No, node02 is free.", ThinkSecs: 3, FinishReason: "stop"}
	for name, tc := range map[string]struct {
		first, second InferenceOutput
		calls         int
		text, think   string
	}{
		"thinking only":       {think, InferenceOutput{Text: "No, it is free.", FinishReason: "stop"}, 2, "No, it is free.", think.Reasoning},
		"empty twice":         {think, InferenceOutput{FinishReason: "stop"}, 2, "", think.Reasoning},
		"an answer":           {InferenceOutput{Text: "Yes.", Reasoning: "x", FinishReason: "stop"}, InferenceOutput{}, 1, "Yes.", "x"},
		"a tool call":         {InferenceOutput{Reasoning: "x", FinishReason: "tool_calls", ToolCalls: make([]WireToolCall, 1)}, InferenceOutput{}, 1, "", "x"},
		"at the length limit": {InferenceOutput{Reasoning: "x", FinishReason: "length"}, InferenceOutput{}, 1, "", "x"},
	} {
		calls := 0
		out, err := withAnswerAfterThinking(func(_ context.Context, s InferenceSpec) (*InferenceOutput, error) {
			calls++
			o := tc.first
			if s.Params.NoThink {
				o = tc.second
			}
			return &o, nil
		})(context.Background(), InferenceSpec{})
		if err != nil || calls != tc.calls || out.Text != tc.text || out.Reasoning != tc.think {
			t.Errorf("%s: %d calls, %+v, %v", name, calls, out, err)
		}
	}
}
