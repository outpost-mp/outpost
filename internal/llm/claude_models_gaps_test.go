package llm

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// The model list decides what the Settings page offers: every model once, the newest first, each with a name.
func TestClaudeModelListKeepsOneOfEach(t *testing.T) {
	long := strings.Repeat("L", 101)
	newCloud(t, reply{code: 200, body: `{"data":[
		{"id":"claude-opus-8","display_name":"First","created_at":"2026-02-01T00:00:00Z"},
		{"id":"claude-opus-8","display_name":"Second","created_at":"2026-01-01T00:00:00Z"},
		{"id":"claude-sonnet-8-1","display_name":"` + long + `","line":"special","created_at":"2026-01-02T00:00:00Z"},
		{"id":"claude-sonnet-8-2","display_name":"` + long[1:] + `","created_at":"2026-01-03T00:00:00Z"},
		{"id":"claude-haiku-8","lifecycle":"deprecated","created_at":"2025-01-02T00:00:00Z"},
		{"id":"claude-haiku-7","lifecycle":"deprecated","retires_at":"2027-03-04","created_at":"2025-01-01T00:00:00Z"}]}`})
	list, err := ListClaudeModels(context.Background(), "K")
	want := []ClaudeModel{{"claude-opus-8", "First", "opus", ""}, {"claude-sonnet-8-2", long[1:], "sonnet", ""},
		{"claude-sonnet-8-1", "Claude Sonnet 8.1", "special", ""}, {"claude-haiku-8", "Claude Haiku 8", "haiku", "soon"}, {"claude-haiku-7", "Claude Haiku 7", "haiku", "2027-03-04"}}
	if err != nil || len(list) != len(want) {
		t.Fatalf("%+v %v", list, err)
	}
	for i := range want {
		if list[i] != want[i] {
			t.Errorf("%d: %+v, want %+v", i, list[i], want[i])
		}
	}

	var b strings.Builder
	for i := range 230 {
		fmt.Fprintf(&b, `{"id":"claude-m%d"},`, i)
	}
	newCloud(t, reply{code: 200, body: `{"data":[` + strings.TrimSuffix(b.String(), ",") + `]}`})
	if list, err = ListClaudeModels(context.Background(), "K"); err != nil || len(list) != 200 {
		t.Errorf("a list of 230 gave %d (%v)", len(list), err)
	}
}

func TestClaudeModelListSaysWhyItFailed(t *testing.T) {
	newCloud(t, reply{code: 200, body: `nonsense`})
	if _, err := ListClaudeModels(context.Background(), "K"); err == nil || !strings.Contains(err.Error(), "cannot be read") {
		t.Errorf("an unreadable list: %v", err)
	}
	// An answer cut off on the way is no list, and no crash.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "5000")
		_, _ = w.Write([]byte(`{"data":[{"id":"claude-opus-8"}]}`))
	}))
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	if l, err := ListClaudeModels(context.Background(), "K"); err == nil {
		t.Errorf("a cut answer gave %+v", l)
	}
	srv.Close()
	if err := PingClaude(context.Background(), "K", "claude-opus-8"); err == nil {
		t.Error("nobody listens, and the key was said to work")
	} else if s, m := ClaudeStatus(err); s != 0 || m != "" {
		t.Errorf("no answer, but status %d %q", s, m)
	}
	t.Setenv("OUTPOST_ANTHROPIC_URL", "http://bad host\x7f")
	if err := PingClaude(context.Background(), "K", "claude-opus-8"); err == nil {
		t.Error("an address that is none was used")
	}
}

func TestClaudeLabels(t *testing.T) {
	for id, want := range map[string]string{
		"claude-opus-4-5-20251101": "Claude Opus 4.5", "claude-opus-9": "Claude Opus 9", "claude-tiny-9-12": "Claude Tiny 9.12",
		"claude-something-else": "claude-something-else", "gpt-9": "gpt-9",
	} {
		if got := ClaudeLabel(id); got != want {
			t.Errorf("%s is shown as %q, want %q", id, got, want)
		}
	}
	// A line with no version is still a Claude model, and never free.
	if p := PriceOf("claude-something-else"); !p.Guess || p.In < PriceOf("claude-fable-5").In {
		t.Errorf("counted at %+v", p)
	}
}

// ClaudeStatus hands out the service's message by itself, not through Error(): the key must be gone there as well.
func TestKeyIsGoneFromTheMessageItself(t *testing.T) {
	const key = "sk-made-up-0123456789abcdef"
	ce := &claudeError{Status: 401, Message: "you sent " + key}
	err := keyHidden(fmt.Errorf("asking: %w", ce), key)
	if strings.Contains(ce.Message, key) || !strings.Contains(ce.Message, "you sent (hidden)") {
		t.Errorf("the message keeps the key: %q", ce.Message)
	}
	if strings.Contains(err.Error(), key) {
		t.Errorf("the whole error keeps the key: %v", err)
	}
	oe := &openRouterError{Message: "you sent " + key}
	if err := keyHidden(oe, key); strings.Contains(oe.Message, key) || err != error(oe) {
		t.Errorf("OpenRouter: %q, %v", oe.Message, err)
	}
	if keyHidden(nil, key) != nil {
		t.Error("no error became one")
	}
	// Six characters are a key; less would take ordinary words out of a message.
	if got := keyHidden(errors.New("bad: abcdef"), "abcdef").Error(); got != "bad: (hidden)" {
		t.Errorf("a short key stays: %q", got)
	}
	if got := keyHidden(errors.New("bad: abcde"), "abcde").Error(); got != "bad: abcde" {
		t.Errorf("a word was taken for a key: %q", got)
	}
	if s := shortMsg(strings.Repeat("é", 251)); s != strings.Repeat("é", 250) {
		t.Errorf("cut to %d bytes", len(s))
	}
	if s := shortMsg("a" + strings.Repeat("é", 250)); s != "a"+strings.Repeat("é", 249) {
		t.Errorf("half a letter: %d bytes", len(s))
	}
}
