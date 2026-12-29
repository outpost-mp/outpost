package main

import "testing"

// A project's own Claude model is used by its tasks and its chat, only the owner sets it, and one that is no longer
// offered falls back to the model in Settings.
func TestProjectClaudeModel(t *testing.T) {
	c, call := shareFixture(t)
	c.settings.ClaudeModel = defaultClaudeModel
	p := c.projects["pA"]
	other := ""
	for id := range claudePrices {
		if id != defaultClaudeModel {
			other = id
			break
		}
	}
	if other == "" {
		t.Fatal("no second model")
	}
	if code, body := call("C", "POST", "/api/projects/pA", `{"claude_model":"`+other+`"}`); code != 403 {
		t.Errorf("an edit member set the model: %d %s", code, body)
	}
	if code, body := call("A", "POST", "/api/projects/pA", `{"claude_model":"claude-nope"}`); code != 400 || p.ClaudeModel != "" {
		t.Errorf("unknown model: %d %s, kept %q", code, body, p.ClaudeModel)
	}
	if code, body := call("A", "POST", "/api/projects/pA", `{"claude_model":"`+other+`"}`); code != 200 || p.ClaudeModel != other {
		t.Fatalf("owner: %d %s, kept %q", code, body, p.ClaudeModel)
	}
	if got := c.settings.claudeFor(p.claudeModel()); got != other {
		t.Errorf("the project's work uses %q, want %q", got, other)
	}
	p.ClaudeModel = "claude-gone"
	if got := c.settings.claudeFor(p.claudeModel()); got != defaultClaudeModel {
		t.Errorf("a model that is gone gives %q", got)
	}
	// Saving the form again with it must not be refused.
	if code, body := call("A", "POST", "/api/projects/pA", `{"claude_model":"claude-gone"}`); code != 200 {
		t.Errorf("saving the old choice again: %d %s", code, body)
	}
}
