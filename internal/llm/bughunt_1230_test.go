package llm

import (
	"context"
	"fmt"
	"math"
	"testing"
)

// Haiku costs more for a prompt over 100,000 tokens. Two calls below that are not one call above it.
func TestBrokenTriesDoNotAddUpToALongPrompt(t *testing.T) {
	const model = "claude-haiku-5-5"
	start := `data: {"type":"message_start","message":{"usage":{"input_tokens":60000,"output_tokens":5}}}` + "\n\n"
	plain := `{"content":[{"type":"text","text":"ok"}],"usage":{"input_tokens":60000,"output_tokens":5}}`
	whole := start + `data: {"type":"content_block_start","index":0,"content_block":{"type":"text","text":""}}` + "\n\n" +
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"ok"}}` + "\n\n" +
		`data: {"type":"message_delta","delta":{"stop_reason":"end_turn"},"usage":{"output_tokens":5}}` + "\n\n" + `data: {"type":"message_stop"}` + "\n\n"
	sse := "text/event-stream"
	one := UsageCost(model, 60000, 5, 0, 0)
	for name, tc := range map[string]struct {
		replies []reply
		calls   float64
	}{
		"then a plain answer": {[]reply{{code: 200, ct: sse, body: start}, {code: 200, body: plain}}, 2},
		"then a stream":       {[]reply{{code: 200, ct: sse, body: start}, {code: 200, ct: sse, body: whole}}, 2},
		"never answered":      {[]reply{{code: 200, ct: sse, body: start}}, maxBrokenTries},
	} {
		newCloud(t, tc.replies...)
		r, err := CallClaude(context.Background(), "KEY", model, Request{User: "hi", MaxTokens: 100})
		if r == nil || (err != nil) != (name == "never answered") {
			t.Fatalf("%s: %+v %v", name, r, err)
		}
		if math.Abs(r.CostUSD-tc.calls*one) > 1e-4 || r.InTokens != int(tc.calls)*60000 {
			t.Errorf("%s: %s", name, fmt.Sprintf("%d tokens in for $%.5f, want $%.5f", r.InTokens, r.CostUSD, tc.calls*one))
		}
	}
}
