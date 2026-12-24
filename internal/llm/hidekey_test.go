package llm

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// A service that repeats the request in its error must not get the key into the error Outpost keeps and shows.
func TestCloudErrorsNeverRepeatTheKey(t *testing.T) {
	for _, status := range []int{401, 400} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, _ := io.ReadAll(r.Body)
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(status)
			said := r.Header.Get("x-api-key") + " " + r.Header.Get("Authorization") + " " + strings.Repeat("x", 600) + string(body)
			if status == 400 {
				io.WriteString(w, "not json, you sent "+said) // the whole answer becomes the message
				return
			}
			io.WriteString(w, `{"error":{"message":"invalid key: `+said[:120]+`"}}`)
		}))
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL+"/")
		const key = "sk-made-up-0123456789abcdef"
		req := Request{System: "s", User: "u", MaxTokens: 10}
		_, err := CallClaude(context.Background(), key, "claude-haiku-5-5", req)
		_, err2 := CallOpenRouter(context.Background(), key, "some/model", req)
		if _, e := ListClaudeModels(context.Background(), key); e == nil || strings.Contains(e.Error(), key) {
			t.Errorf("model list %d: %v", status, e)
		}
		srv.Close()
		for name, e := range map[string]error{"Claude": err, "OpenRouter": err2} {
			if e == nil {
				t.Fatalf("%s %d: no error", name, status)
			}
			if strings.Contains(e.Error(), key) {
				t.Errorf("%s %d: the error repeats the key: %.200s", name, status, e)
			}
			if len(e.Error()) > 700 {
				t.Errorf("%s %d: the error is %d characters long", name, status, len(e.Error()))
			}
		}
		var ce *claudeError
		if !errors.As(err, &ce) || ce.Status != status {
			t.Errorf("Claude %d: the status is lost: %v", status, err)
		}
	}
}

func TestKeyHiddenKeepsOtherErrors(t *testing.T) {
	plain := errors.New("no route to host")
	if keyHidden(plain, "sk-made-up-0123456789") != plain {
		t.Error("an error without the key was changed")
	}
	wrapped := keyHidden(errors.Join(context.Canceled, errors.New("Get https://x/?k=sk-made-up-0123456789")), "sk-made-up-0123456789")
	if strings.Contains(wrapped.Error(), "sk-made-up") || !errors.Is(wrapped, context.Canceled) {
		t.Errorf("got %v", wrapped)
	}
}
