package llm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
)

// The estimate that a spending cap is checked against is not below what the input can cost, long prompts included.
func TestEstimateIsAnUpperBoundForEveryModel(t *testing.T) {
	for model := range ClaudePrices {
		for _, n := range []int{50_000, 150_000} {
			if est, real := EstimateCost(model, 2*n, 1000), UsageCost(model, n, 1000, 0, 0); est < real {
				t.Errorf("%s, %d tokens in: estimated %.4f, can cost %.4f", model, n, est, real)
			}
		}
	}
}

// A Claude model through OpenRouter is asked to cache the prompt, which costs a quarter more than reading it.
func TestOpenRouterEstimateCountsTheCacheWrite(t *testing.T) {
	set := func(m map[string]*ORModel) (was map[string]*ORModel) {
		OpenRouterModels.mu.Lock()
		defer OpenRouterModels.mu.Unlock()
		was, OpenRouterModels.models = OpenRouterModels.models, m
		return was
	}
	was := set(map[string]*ORModel{"anthropic/x": {inTok: 2e-6}, "other/x": {inTok: 2e-6}})
	t.Cleanup(func() { set(was) })
	if got := OpenRouterEstimate("anthropic/x", 200_000, 0); !near(got, 0.25) {
		t.Errorf("$%f", got)
	}
	if got := OpenRouterEstimate("other/x", 200_000, 0); !near(got, 0.2) {
		t.Errorf("$%f", got)
	}
}

// An OpenRouter answer that keeps breaking off is paid for each time, so it is not asked for over and over.
func TestOpenRouterStopsAfterThreeBrokenAnswers(t *testing.T) {
	var tries atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/v1/generation" {
			http.Error(w, "no", http.StatusNotFound)
			return
		}
		tries.Add(1)
		io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, `data: {"choices":[{"delta":{"content":"half"}}]}`+"\n\n")
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL)
	waits := openRouterLookupWaits
	openRouterLookupWaits = nil
	defer func() { openRouterLookupWaits = waits }()
	r, err := CallOpenRouter(context.Background(), "KEY", "a/m", Request{User: "hi", MaxTokens: 100})
	if err == nil || r == nil || tries.Load() != maxBrokenTries {
		t.Errorf("%d tries, %+v %v", tries.Load(), r, err)
	}
}

// What a broken answer used is counted also when the next one is not a stream, or cannot be read.
func TestClaudeCountsBrokenTriesBeforeAPlainAnswer(t *testing.T) {
	for _, second := range []string{`{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":1,"output_tokens":1}}`, `not json`} {
		var tries atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.Copy(io.Discard, r.Body)
			if tries.Add(1) == 1 {
				w.Header().Set("Content-Type", "text/event-stream")
				io.WriteString(w, `data: {"type":"message_start","message":{"usage":{"input_tokens":100,"output_tokens":5}}}`+"\n\n")
				return
			}
			io.WriteString(w, second)
		}))
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		r, _ := CallClaude(context.Background(), "KEY", "claude-sonnet-5-5", Request{User: "hi", MaxTokens: 100})
		if r == nil || r.InTokens < 100 || r.CostUSD <= 0 {
			t.Errorf("second answer %q: %+v", second, r)
		}
		srv.Close()
	}
}
