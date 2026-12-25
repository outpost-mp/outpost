package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"outpost/internal/llm"
)

func claudeRow(t *testing.T, s *Settings, id string) map[string]any {
	t.Helper()
	for _, v := range s.claudeModelsView() {
		if v["id"] == id {
			return v
		}
	}
	t.Fatalf("%s is not in the list: %v", id, s.claudeModelsView())
	return nil
}

// What the picker says about each model: a guessed price, the day it retires, and which one is the newest of its line.
func TestClaudePickerRows(t *testing.T) {
	s := defaultSettings()
	s.ClaudeModel = "claude-opus-5-6"
	s.ClaudeModels = []llm.ClaudeModel{
		{ID: "claude-opus-9-1", Label: "Claude Opus 9.1", Line: "opus", Retires: "2027-03-01"},
		{ID: "claude-opus-5-6", Label: "Claude Opus 5.6", Line: "opus"},
		{ID: "claude-something", Label: "Something"},
	}
	retiring := claudeRow(t, &s, "claude-opus-9-1")
	if retiring["retires"] != "2027-03-01" || retiring["newest"] != nil || retiring["guess"] != true {
		t.Errorf("a model that retires is never the newest one: %v", retiring)
	}
	known := claudeRow(t, &s, "claude-opus-5-6")
	if _, there := known["retires"]; there || known["newest"] != true || known["guess"] != nil {
		t.Errorf("a current model with a known price: %v", known)
	}
	if v := claudeRow(t, &s, "claude-something"); v["newest"] != nil {
		t.Errorf("a model of no line is not the newest of one: %v", v)
	}
	if n := len(s.claudeModelsView()); n != 3 {
		t.Errorf("%d rows for 3 models, the chosen one among them", n)
	}
	// Without a list from Anthropic nothing is known to be gone.
	s.ClaudeModels, s.ClaudeModel = nil, "claude-old-1"
	if v := claudeRow(t, &s, "claude-old-1"); v["gone"] != nil {
		t.Errorf("called gone although Anthropic was never asked: %v", v)
	}
	s.ClaudeModel = ""
	if n := len(s.claudeModelsView()); n != len(llm.BuiltinClaudeModels) {
		t.Errorf("%d rows without a chosen model, want %d", n, len(llm.BuiltinClaudeModels))
	}
}

// The list is asked for again when it is a day old, when its date lies ahead of the clock, and never twice in a row.
func TestWhenTheClaudeListIsReadAgain(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(c *Controller)
		want   bool
	}{
		"a day old": {func(c *Controller) {
			c.settings.ClaudeModelsAt = time.Now().Add(-claudeModelsMaxAge - time.Minute).Unix()
		}, true},
		"read lately": {func(c *Controller) {
			c.settings.ClaudeModelsAt = time.Now().Add(-claudeModelsMaxAge + time.Minute).Unix()
		}, false},
		"read in the future":    {func(c *Controller) { c.settings.ClaudeModelsAt = time.Now().Add(48 * time.Hour).Unix() }, true},
		"tried a moment ago":    {func(c *Controller) { c.claudeModelsTry = time.Now() }, false},
		"tried long ago":        {func(c *Controller) { c.claudeModelsTry = time.Now().Add(-claudeModelsRetryIn - time.Minute) }, true},
		"local-only mode":       {func(c *Controller) { c.settings.LocalOnly = true }, false},
		"no key":                {func(c *Controller) { c.settings.AnthropicKeyEnc = "" }, false},
		"a key nobody can read": {func(c *Controller) { c.settings.AnthropicKeyEnc = "damaged" }, false},
	} {
		t.Run(name, func(t *testing.T) {
			lists, _ := claudeStub(t)
			c := testController(t)
			c.settings = defaultSettings()
			saveKey(t, c, "good")
			tc.change(c)
			c.refreshClaudeModels()
			if !tc.want {
				time.Sleep(50 * time.Millisecond) // a request that should not be made would be on its way
				if lists.Load() != 0 {
					t.Error("Anthropic was asked")
				}
				return
			}
			waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return len(c.settings.ClaudeModels) == 2 })
			// Kept over a restart, with the time it was read.
			waitFor(t, func() bool {
				again := &Controller{dataDir: c.dataDir}
				again.loadSettings()
				return len(again.settings.ClaudeModels) == 2 && time.Since(time.Unix(again.settings.ClaudeModelsAt, 0)) < time.Hour
			})
		})
	}
}

// A saved key that cannot be read any more is said to be that, not "no key" and not a wrong key.
func TestClaudeKeyThatCannotBeRead(t *testing.T) {
	lists, _ := claudeStub(t)
	c := testController(t)
	c.settings = defaultSettings()
	saveKey(t, c, "good")
	if err := os.WriteFile(filepath.Join(c.dataDir, "secret.key"), []byte(strings.Repeat("x", 32)), 0o600); err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = "bm90IGVuY3J5cHRlZCB3aXRoIHRoaXMga2V5IGF0IGFsbA=="
	rec := httptest.NewRecorder()
	c.handleTestClaude(rec, httptest.NewRequest("POST", "/api/claude/test", strings.NewReader(`{}`)))
	if rec.Code != 500 || !strings.Contains(rec.Body.String(), "cannot be read") {
		t.Errorf("%d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	c.handleTestClaude(rec, httptest.NewRequest("POST", "/api/claude/test", strings.NewReader(`{"key":`)))
	if rec.Code != 400 || strings.Count(rec.Body.String(), `"error"`) != 1 {
		t.Errorf("half a request: %d %s", rec.Code, rec.Body)
	}
	if lists.Load() != 0 {
		t.Error("Anthropic was asked without a key")
	}
	// A model that nobody knows is not tried: the chosen one is.
	if _, r := runClaudeTest(t, c, `{"key":"good","model":"claude-made-up-1"}`); r.Model != llm.ClaudeLabel(c.settings.ClaudeModel) || !r.Reply {
		t.Errorf("a made-up model: %+v", r)
	}
}

// A cap that is not reached does not stop the test, and what is spent up to it does.
func TestClaudeTestAtTheCap(t *testing.T) {
	_, messages := claudeStub(t)
	c := testController(t)
	c.settings = defaultSettings()
	saveKey(t, c, "good")
	c.settings.MonthlyCapUSD = 2
	spend := func() {
		l := c.spendLedger()
		l.mu.Lock()
		l.addLocked(time.Now(), "claude", "a", "A", "Claude", 1, 1, 1, 1)
		l.mu.Unlock()
	}
	spend()
	if _, r := runClaudeTest(t, c, `{}`); !r.Reply || messages.Load() != 1 {
		t.Errorf("half of the cap spent: %+v", r)
	}
	spend()
	if _, r := runClaudeTest(t, c, `{}`); r.Reply || messages.Load() != 1 {
		t.Errorf("exactly the cap spent: %+v", r)
	}
}

// Each kind of failure says what to do about it.
func TestWhatAFailedClaudeTestSays(t *testing.T) {
	for code, want := range map[int]string{401: "does not accept this key", 429: "rate limit", 500: "busy or down", 529: "busy or down", 499: "Anthropic answered: odd", 400: "Anthropic answered: odd"} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(code)
			w.Write([]byte(`{"error":{"message":"odd"}}`))
		}))
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		_, err := llm.ListClaudeModels(t.Context(), "k")
		srv.Close()
		if err == nil || !strings.Contains(claudeTestSays(err), want) {
			t.Errorf("%d: %q, want %q", code, claudeTestSays(err), want)
		}
	}
	if s := claudeTestSays(errors.New("no route")); !strings.Contains(s, "could not be reached") {
		t.Errorf("no answer at all: %q", s)
	}
}
