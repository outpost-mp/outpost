package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// claudeStub is Anthropic for the key test: "good" works, "poor" has no credit, anything else is refused.
func claudeStub(t *testing.T) (lists, messages *atomic.Int32) {
	t.Helper()
	lists, messages = &atomic.Int32{}, &atomic.Int32{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := r.Header.Get("x-api-key")
		fail := func(code int, msg string) {
			w.WriteHeader(code)
			json.NewEncoder(w).Encode(map[string]any{"error": map[string]string{"message": msg}})
		}
		switch {
		case key != "good" && key != "poor":
			fail(401, "invalid x-api-key")
		case r.URL.Path == "/v1/models":
			lists.Add(1)
			w.Write([]byte(`{"data":[{"id":"claude-opus-9-1","display_name":"Claude Opus 9.1","line":"opus","created_at":"2027-02-01T00:00:00Z","lifecycle":"active"},
				{"id":"claude-opus-5-6","display_name":"Claude Opus 5.6","line":"opus","created_at":"2026-11-01T00:00:00Z","lifecycle":"active"}]}`))
		case key == "poor":
			fail(400, "Your credit balance is too low")
		default:
			messages.Add(1)
			w.Write([]byte(`{"content":[],"stop_reason":"max_tokens","usage":{"input_tokens":9,"output_tokens":1}}`))
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	return lists, messages
}

func runClaudeTest(t *testing.T, c *Controller, body string) (int, claudeTest) {
	t.Helper()
	rec := httptest.NewRecorder()
	c.handleTestClaude(rec, httptest.NewRequest("POST", "/api/claude/test", strings.NewReader(body)))
	var out claudeTest
	_ = json.Unmarshal(rec.Body.Bytes(), &out)
	return rec.Code, out
}

func saveKey(t *testing.T, c *Controller, key string) {
	t.Helper()
	enc, err := c.encrypt(key)
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
}

func TestClaudeKeyTest(t *testing.T) {
	_, messages := claudeStub(t)
	c := testController(t)
	c.settings = defaultSettings()
	if code, _ := runClaudeTest(t, c, `{}`); code != 400 {
		t.Errorf("no key at all: %d", code)
	}
	if code, r := runClaudeTest(t, c, `{"key":"bad"}`); code != 200 || r.Key || r.Reply || !strings.Contains(r.Error, "does not accept this key") {
		t.Errorf("a wrong key: %d %+v", code, r)
	}
	if _, r := runClaudeTest(t, c, `{"key":"poor"}`); !r.Key || r.Reply || !strings.Contains(r.Error, "credit balance") {
		t.Errorf("no credit: %+v", r)
	}
	// A typed key that is not saved leaves no trace.
	if _, r := runClaudeTest(t, c, `{"key":" good ","model":"claude-opus-5-6"}`); !r.Key || !r.Reply || r.Models != 2 || r.Model != "Claude Opus 5.6" || len(c.settings.ClaudeModels) != 0 || c.settings.AnthropicKeyEnc != "" {
		t.Errorf("a good key: %+v, kept %v", r, c.settings.ClaudeModels)
	}
	saveKey(t, c, "good")
	if _, r := runClaudeTest(t, c, `{}`); !r.Reply || len(c.settings.ClaudeModels) != 2 {
		t.Errorf("the saved key: %+v, kept %v", r, c.settings.ClaudeModels)
	}
	// At the monthly cap nothing is spent, not even for a test.
	n := messages.Load()
	c.settings.MonthlyCapUSD = 1
	l := c.spendLedger()
	l.mu.Lock()
	l.addLocked(time.Now(), "claude", "a", "A", "Claude", 1, 1, 1, 2)
	l.mu.Unlock()
	if _, r := runClaudeTest(t, c, `{}`); !r.Key || r.Reply || !strings.Contains(r.Error, "monthly cap") || messages.Load() != n {
		t.Errorf("at the cap: %+v", r)
	}
	c.settings.LocalOnly = true
	if code, _ := runClaudeTest(t, c, `{}`); code != 409 {
		t.Errorf("local-only mode: %d", code)
	}
}

func TestClaudeModelListKeepsUp(t *testing.T) {
	lists, _ := claudeStub(t)
	c := testController(t)
	c.settings = defaultSettings()
	c.refreshClaudeModels() // no key: nothing is asked
	if v := c.settings.claudeModelsView(); len(v) != 6 || v[0]["newest"] != true || v[0]["id"] != "claude-sonnet-5-6" {
		t.Errorf("without a key: %v", v)
	}
	saveKey(t, c, "good")
	c.settings.LocalOnly = true
	c.refreshClaudeModels()
	c.settings.LocalOnly = false
	c.refreshClaudeModels()
	c.refreshClaudeModels() // the second page load asks nothing more
	for i := 0; ; i++ {
		c.mu.Lock()
		n := len(c.settings.ClaudeModels)
		c.mu.Unlock()
		if n == 2 {
			break
		}
		if i > 500 {
			t.Fatal("the list never came")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if lists.Load() != 1 {
		t.Errorf("asked %d times", lists.Load())
	}
	c.mu.Lock()
	v := c.settings.claudeModelsView()
	c.mu.Unlock()
	// The new Opus first, the older one after it, and the chosen model although Anthropic does not list it.
	if len(v) != 3 || v[0]["id"] != "claude-opus-9-1" || v[0]["guess"] != true || v[1]["newest"] != nil || v[2]["id"] != defaultClaudeModel || v[2]["gone"] != true {
		t.Fatalf("%v", v)
	}

	// The new model can be picked, and is still picked after a restart.
	rec := httptest.NewRecorder()
	c.handleSaveSettings(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"claude_model":"claude-opus-9-1"}`)))
	if rec.Code != 200 || c.settings.ClaudeModel != "claude-opus-9-1" {
		t.Fatalf("%d %s", rec.Code, c.settings.ClaudeModel)
	}
	c2 := &Controller{dataDir: c.dataDir}
	c2.loadSettings()
	if c2.settings.ClaudeModel != "claude-opus-9-1" || len(c2.settings.ClaudeModels) != 2 {
		t.Errorf("after a restart: %s, %v", c2.settings.ClaudeModel, c2.settings.ClaudeModels)
	}
	if c.settings.knowsClaude("claude-made-up-1") {
		t.Error("a made-up model can be picked")
	}
	// A list read with a key that was replaced meanwhile is dropped.
	c2.keepClaudeModels("another key", nil)
	if len(c2.settings.ClaudeModels) != 2 {
		t.Error("the list of another key was kept")
	}
}
