package main

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"time"

	"outpost/internal/llm"
)

// The Claude card under Settings → API keys: the key test and the list of Claude models, which Anthropic's models API
// keeps up to date (internal/llm/claude_models.go). The list is saved with the settings, so a model picked from it is
// still known after a restart without internet.

const (
	defaultClaudeModel  = "claude-sonnet-5-5"
	claudeModelsMaxAge  = 24 * time.Hour
	claudeModelsRetryIn = time.Hour // after a refresh that failed
)

// claudeFor is the model to use where own was chosen for one project: own while it is on the list, else the one in
// Settings.
func (s Settings) claudeFor(own string) string {
	for _, m := range []string{own, s.ClaudeModel} {
		if m != "" && s.knowsClaude(m) {
			return m
		}
	}
	return defaultClaudeModel
}

// knowsClaude: the model may be picked. Either it has a price in this Outpost or Anthropic listed it.
func (s *Settings) knowsClaude(id string) bool {
	if _, ok := claudePrices[id]; ok {
		return true
	}
	return slices.ContainsFunc(s.ClaudeModels, func(m llm.ClaudeModel) bool { return m.ID == id })
}

// claudeModelsView is the list for the pickers. The newest model of each line comes first ("newest"); a chosen model
// that Anthropic no longer lists stays visible as "gone", so that the picker never shows a different one as chosen.
func (s *Settings) claudeModelsView() []map[string]any {
	list := s.ClaudeModels
	if len(list) == 0 {
		list = llm.BuiltinClaudeModels
	}
	row := func(m llm.ClaudeModel) map[string]any {
		p := llm.PriceOf(m.ID)
		v := map[string]any{"id": m.ID, "label": m.Label, "in": p.In, "out": p.Out}
		if p.Guess {
			v["guess"] = true
		}
		if m.Retires != "" {
			v["retires"] = m.Retires
		}
		return v
	}
	var newest, older []map[string]any
	lines, found := map[string]bool{}, false
	for _, m := range list {
		found = found || m.ID == s.ClaudeModel
		v := row(m)
		if m.Line != "" && !lines[m.Line] && m.Retires == "" {
			lines[m.Line] = true
			v["newest"] = true
			newest = append(newest, v)
			continue
		}
		older = append(older, v)
	}
	if !found && s.ClaudeModel != "" {
		v := row(llm.ClaudeModel{ID: s.ClaudeModel, Label: llm.ClaudeLabel(s.ClaudeModel)})
		if len(s.ClaudeModels) > 0 {
			v["gone"] = true
		}
		older = append(older, v)
	}
	return append(newest, older...)
}

// keepClaudeModels saves a list that was read with the key enc (encrypted, as saved). A key changed meanwhile wins.
func (c *Controller) keepClaudeModels(enc string, list []llm.ClaudeModel) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.AnthropicKeyEnc != enc {
		return
	}
	if !reflect.DeepEqual(c.settings.ClaudeModels, list) {
		log.Printf("Claude models: %d available", len(list))
	}
	c.settings.ClaudeModels, c.settings.ClaudeModelsAt = list, time.Now().Unix()
	c.saveSettingsKeptLocked()
}

// refreshClaudeModels reads the list again in the background when it is a day old. It is called when an admin opens
// the web UI, so an Outpost nobody looks at asks nothing.
func (c *Controller) refreshClaudeModels() {
	c.mu.Lock()
	enc, now := c.settings.AnthropicKeyEnc, time.Now()
	age := now.Sub(time.Unix(c.settings.ClaudeModelsAt, 0))
	if enc == "" || c.settings.LocalOnly || (age >= 0 && age < claudeModelsMaxAge) || time.Since(c.claudeModelsTry) < claudeModelsRetryIn {
		c.mu.Unlock()
		return
	}
	c.claudeModelsTry = now
	c.mu.Unlock()
	key, err := c.decrypt(enc)
	if err != nil || key == "" {
		return
	}
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		list, err := llm.ListClaudeModels(ctx, key)
		if err != nil {
			log.Printf("Claude models: the list could not be read, the last one stays: %v", explainErr(err))
			return
		}
		c.keepClaudeModels(enc, list)
	}()
}

// claudeTest is the answer of the key test. Key: Anthropic accepted the key. Reply: the model answered.
type claudeTest struct {
	Key    bool   `json:"key"`
	Reply  bool   `json:"reply"`
	Model  string `json:"model"`
	Models int    `json:"models,omitempty"`
	Error  string `json:"error,omitempty"`
}

// handleTestClaude checks a Claude key: the one typed, or the saved one. It reads the model list, which is free, and
// then asks the chosen model for one token, which is the only way to notice an account without credit.
func (c *Controller) handleTestClaude(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Key   string `json:"key"`
		Model string `json:"model"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": "send the key to test, or an empty one for the saved key"})
		return
	}
	c.mu.Lock()
	enc, model, localOnly := c.settings.AnthropicKeyEnc, c.settings.ClaudeModel, c.settings.LocalOnly
	if c.settings.knowsClaude(req.Model) {
		model = req.Model
	}
	c.mu.Unlock()
	key, saved := strings.TrimSpace(req.Key), false
	if key == "" {
		var err error
		if key, err = c.decrypt(enc); err != nil {
			writeJSON(w, 500, map[string]string{"error": "the saved key cannot be read: paste it again and save it (" + err.Error() + ")"})
			return
		}
		saved = true
	}
	if key == "" {
		writeJSON(w, 400, map[string]string{"error": "paste an API key first"})
		return
	}
	if localOnly {
		writeJSON(w, 409, map[string]string{"error": "Local-only mode is on, so Claude cannot be reached. Turn it off under Settings → Security and tokens"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	out := claudeTest{Model: llm.ClaudeLabel(model)}
	list, err := llm.ListClaudeModels(ctx, key)
	if err != nil {
		out.Error = claudeTestSays(err)
		writeJSON(w, 200, out)
		return
	}
	out.Key, out.Models = true, len(list)
	if saved {
		c.keepClaudeModels(enc, list)
	}
	if limit, spent := c.monthlyCap(); limit > 0 && spent >= limit {
		out.Error = "No reply was asked for, because the monthly cap is reached."
	} else if err := llm.PingClaude(ctx, key, model); err != nil {
		out.Error = claudeTestSays(err)
	} else {
		out.Reply = true
	}
	writeJSON(w, 200, out)
}

// claudeTestSays puts a failed test in words.
func claudeTestSays(err error) string {
	status, msg := llm.ClaudeStatus(err)
	switch {
	case status == 401:
		return "Anthropic does not accept this key. Check that all of it was pasted and that it is still active in the Claude Console."
	case status == 429:
		return "Anthropic says this key is over its rate limit. Try again in a minute."
	case status >= 500:
		return "Anthropic's service is busy or down. Try again in a few minutes."
	case status > 0:
		return fmt.Sprintf("Anthropic answered: %s", strings.TrimSpace(clipRunes(msg, 300)))
	case errors.Is(err, context.DeadlineExceeded):
		return "Anthropic did not answer in time. Try again."
	}
	return "Anthropic could not be reached: " + explainErr(err)
}
