package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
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

// A fix the agent made before its tool calls broke off counts, also when the single request after it adds nothing.
func TestAFixMadeBeforeTheToolCallsBrokeOffCounts(t *testing.T) {
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch n++; {
		case n == 1:
			w.Write([]byte(`{"content":[{"type":"tool_use","id":"u1","name":"write_file","input":{"path":"calc.go","content":"package calc\n"}}],"usage":{"input_tokens":1,"output_tokens":1}}`))
		case n <= 2+maxToolParseRetries:
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"Failed to parse tool call arguments as JSON"}}`))
		default:
			w.Write([]byte(`{"content":[{"type":"text","text":"calc.go is right already."}],"usage":{"input_tokens":1,"output_tokens":1}}`))
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	enc, _ := c.encrypt("sk-test")
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	tk := agentTask(t, map[string]string{"calc.go": "package clac\n"})
	changed, err := c.fixOnce(context.Background(), tk, tk.Plan, "go test ./...", "FAIL", nil, 0)
	if err != nil || !slices.Equal(changed, []string{"calc.go"}) {
		t.Errorf("after %d requests: changed %v, %v", n, changed, err)
	}
}

// The same when the single request after it fails: the changes are there and must be tested, not forgotten. A cancelled
// round still ends.
func TestAFixCountsWhenTheRequestAfterItFails(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		n := 0
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch n++; {
			case n == 1:
				w.Write([]byte(`{"content":[{"type":"tool_use","id":"u1","name":"write_file","input":{"path":"calc.go","content":"package calc\n"}}],"usage":{"input_tokens":1,"output_tokens":1}}`))
				return
			case n > 2+maxToolParseRetries && cancelled:
				cancel()
			}
			w.WriteHeader(400)
			w.Write([]byte(`{"error":{"message":"Failed to parse tool call arguments as JSON"}}`))
		}))
		defer srv.Close()
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		c := &Controller{dataDir: t.TempDir()}
		enc, _ := c.encrypt("sk-test")
		c.settings = defaultSettings()
		c.settings.AnthropicKeyEnc = enc
		tk := agentTask(t, map[string]string{"calc.go": "package clac\n"})
		changed, err := c.fixOnce(ctx, tk, tk.Plan, "go test ./...", "FAIL", nil, 0)
		if n <= 2+maxToolParseRetries {
			t.Fatalf("the single request was not made: %d requests", n)
		}
		if cancelled && err == nil || !cancelled && (err != nil || !slices.Equal(changed, []string{"calc.go"})) {
			t.Errorf("cancelled %v: changed %v, %v", cancelled, changed, err)
		}
	}
}
