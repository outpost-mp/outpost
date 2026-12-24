package llm

import (
	"context"
	"strings"
	"testing"
)

func TestPriceOfModelsThisOutpostDoesNotKnow(t *testing.T) {
	if p := PriceOf("claude-haiku-4-5-20251001"); p.Guess || p.In != 1 || p.Label != "Claude Haiku 4.5" {
		t.Errorf("a dated id: %+v", p)
	}
	// Never cheaper than anything known of its line, so a cap errs on the early side.
	for id, line := range map[string]string{"claude-opus-9-1": "opus", "claude-haiku-9": "haiku", "claude-newline-1": ""} {
		p := PriceOf(id)
		if !p.Guess {
			t.Errorf("%s is not marked as a guess", id)
		}
		for k, q := range ClaudePrices {
			if (line == "" || claudeLine(k) == line) && (q.In > p.In || q.LongIn > p.In || q.Out > p.Out || q.LongOut > p.Out || q.CacheWrite > p.CacheWrite || q.CacheR > p.CacheR) {
				t.Errorf("%s is counted at %+v, below %s", id, p, k)
			}
		}
	}
	if p := PriceOf("claude-opus-9-1"); p.In >= PriceOf("claude-fable-5").In || p.Label != "Claude Opus 9.1" {
		t.Errorf("another line's price: %+v", p)
	}
	if UsageCost("", 1000, 1000, 0, 0) != 0 || UsageCost("gpt", 1000, 1000, 0, 0) != 0 {
		t.Error("a price for something that is no Claude model")
	}
	for _, m := range BuiltinClaudeModels {
		if p, ok := ClaudePrices[m.ID]; !ok || p.Label != m.Label || claudeLine(m.ID) != m.Line {
			t.Errorf("%+v does not match the price table", m)
		}
	}
}

func TestListClaudeModels(t *testing.T) {
	c := newCloud(t, reply{code: 200, body: `{"data":[
		{"id":"claude-opus-4-5-20251101","display_name":"Claude Opus 4.5","created_at":"2025-11-01T00:00:00Z","lifecycle":"deprecated","retires_at":"2027-01-22T00:00:00Z","line":"opus"},
		{"id":"claude-opus-9-1","display_name":"Claude Opus 9.1","created_at":"2027-02-01T00:00:00Z","lifecycle":"active","line":"opus","retires_at":null},
		{"id":"claude-sonnet-8","display_name":"","created_at":"2026-02-01T00:00:00Z"},
		{"id":"claude-opus-3","display_name":"Old","created_at":"2024-02-01T00:00:00Z","lifecycle":"retired"},
		{"id":"claude-\"><script>","display_name":"Bad","created_at":"2026-02-01T00:00:00Z"}]}`})
	list, err := ListClaudeModels(context.Background(), "K")
	if err != nil || len(list) != 3 || c.path != "/v1/models" || c.head.Get("x-api-key") != "K" || c.head.Get("anthropic-version") == "" {
		t.Fatalf("%+v %v %s", list, err, c.path)
	}
	want := []ClaudeModel{{"claude-opus-9-1", "Claude Opus 9.1", "opus", ""}, {"claude-sonnet-8", "Claude Sonnet 8", "sonnet", ""}, {"claude-opus-4-5-20251101", "Claude Opus 4.5", "opus", "2027-01-22"}}
	for i := range want {
		if list[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, list[i], want[i])
		}
	}
	for _, body := range []string{`{"data":[]}`, `nonsense`} {
		newCloud(t, reply{code: 200, body: body})
		if l, err := ListClaudeModels(context.Background(), "K"); err == nil {
			t.Errorf("%s gave %v", body, l)
		}
	}
}

func TestClaudeTestCallsAreSentOnce(t *testing.T) {
	c := newCloud(t, reply{code: 529, body: `{"error":{"message":"Overloaded"}}`})
	err := PingClaude(context.Background(), "K", "claude-opus-5-6")
	if s, m := ClaudeStatus(err); s != 529 || m != "Overloaded" || c.tries.Load() != 1 {
		t.Errorf("%v after %d tries", err, c.tries.Load())
	}
	if c.body["max_tokens"] != 1.0 || c.body["model"] != "claude-opus-5-6" {
		t.Error(js(c.body))
	}
	if s, _ := ClaudeStatus(context.Canceled); s != 0 {
		t.Error(s)
	}
}

// Current Claude models answer 400 to a temperature, which the planner sets for local models.
func TestClaudeGetsNoTemperature(t *testing.T) {
	c := newCloud(t, reply{code: 200, body: claudeOK})
	if _, err := CallClaude(context.Background(), "K", "claude-sonnet-5-5", Request{User: "u", MaxTokens: 5, Temperature: 0.2}); err != nil || strings.Contains(js(c.body), "temperature") {
		t.Errorf("%v %s", err, js(c.body))
	}
}
