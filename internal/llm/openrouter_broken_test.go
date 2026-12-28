package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A call that is stopped or breaks off is still counted: with OpenRouter's own figure, else an estimate.
func TestOpenRouterBrokenCallsAreCounted(t *testing.T) {
	OpenRouterModels.mu.Lock()
	old := OpenRouterModels.models
	OpenRouterModels.models = map[string]*ORModel{"a/m": {ID: "a/m", inTok: 1e-6, outTok: 1e-5}}
	OpenRouterModels.mu.Unlock()
	waits := openRouterLookupWaits
	openRouterLookupWaits = []time.Duration{time.Millisecond, time.Millisecond}
	t.Cleanup(func() {
		openRouterLookupWaits = waits
		OpenRouterModels.mu.Lock()
		OpenRouterModels.models = old
		OpenRouterModels.mu.Unlock()
	})

	const written = `data: {"id":"gen-1","choices":[{"delta":{"content":"123456","reasoning":"789"}}]}` + "\n\n"
	const record = `{"data":{"total_cost":0.5,"native_tokens_prompt":100,"native_tokens_completion":40,"native_tokens_cached":10}}`
	const done = `data: {"choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":5,"completion_tokens":1,"cost":0.25}}` + "\n\ndata: [DONE]\n\n"
	req := Request{User: strings.Repeat("u", 300), MaxTokens: 100}
	guess := 100*1e-6 + 3*1e-5 // 300 characters in, 9 out

	serve := func(record string, chat func(w http.ResponseWriter, r *http.Request, try int)) *atomic.Int32 {
		var tries, lookups atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/generation" {
				lookups.Add(1)
				if r.URL.Query().Get("id") != "gen-1" || r.Header.Get("Authorization") != "Bearer KEY" || record == "" {
					http.Error(w, "no", http.StatusNotFound)
					return
				}
				io.WriteString(w, record)
				return
			}
			io.Copy(io.Discard, r.Body) // or the server does not see the caller hang up
			w.Header().Set("Content-Type", "text/event-stream")
			chat(w, r, int(tries.Add(1)))
		}))
		t.Cleanup(srv.Close)
		t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL)
		return &lookups
	}
	stopped := func() (*Response, error) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		time.AfterFunc(200*time.Millisecond, cancel)
		return CallOpenRouter(ctx, "KEY", "a/m", req)
	}
	hang := func(first string) func(http.ResponseWriter, *http.Request, int) {
		return func(w http.ResponseWriter, r *http.Request, _ int) {
			io.WriteString(w, first)
			w.(http.Flusher).Flush()
			<-r.Context().Done()
		}
	}

	serve(record, hang(written))
	r, err := stopped()
	if !errors.Is(err, context.Canceled) || r == nil || r.CostUSD != 0.5 || r.InTokens != 90 || r.CacheRead != 10 || r.OutTokens != 40 {
		t.Errorf("stopped, on record: %+v %v", r, err)
	}

	serve("", hang(written))
	r, err = stopped()
	if !errors.Is(err, context.Canceled) || r == nil || !near(r.CostUSD, guess) || r.InTokens != 100 || r.OutTokens != 3 {
		t.Errorf("stopped, estimated: %+v %v", r, err)
	}

	// A try that ended early is added to the answer of the next one.
	serve(record, func(w http.ResponseWriter, _ *http.Request, try int) {
		if try == 1 {
			io.WriteString(w, written)
			return
		}
		io.WriteString(w, done)
	})
	r, err = CallOpenRouter(context.Background(), "KEY", "a/m", req)
	if err != nil || r.Text != "ok" || !near(r.CostUSD, 0.75) || r.InTokens != 95 || r.OutTokens != 41 {
		t.Errorf("retried: %+v %v", r, err)
	}

	// An error with nothing written and nothing on record costs nothing.
	n := serve("", func(w http.ResponseWriter, _ *http.Request, _ int) {
		io.WriteString(w, `data: {"id":"gen-1","error":{"code":400,"message":"no"}}`+"\n\n")
	})
	r, err = CallOpenRouter(context.Background(), "KEY", "a/m", req)
	if err == nil || r != nil || n.Load() != 2 {
		t.Errorf("refused: %+v %v, %d lookups", r, err, n.Load())
	}

	// The same with output already written is counted.
	serve("", func(w http.ResponseWriter, _ *http.Request, _ int) {
		io.WriteString(w, written+`data: {"error":{"code":400,"message":"no"}}`+"\n\n")
	})
	r, err = CallOpenRouter(context.Background(), "KEY", "a/m", req)
	if err == nil || r == nil || !near(r.CostUSD, guess) {
		t.Errorf("error part way: %+v %v", r, err)
	}

	// The answer arrived whole but the figures after it did not.
	serve(record, func(w http.ResponseWriter, _ *http.Request, _ int) {
		io.WriteString(w, `data: {"id":"gen-1","choices":[{"delta":{"content":"ok"},"finish_reason":"stop"}]}`+"\n\n")
	})
	r, err = CallOpenRouter(context.Background(), "KEY", "a/m", req)
	if err != nil || r.CostUSD != 0.5 {
		t.Errorf("no usage: %+v %v", r, err)
	}
}
