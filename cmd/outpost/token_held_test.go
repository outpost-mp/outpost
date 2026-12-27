package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// A plan held for a click is approved by a signed-in browser or by a full-access
// token that was given the right when it was made, and by no other token.
func TestHeldPlanNeedsSessionOrChosenToken(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{}
	c.sessions = map[sessKey]savedSession{sessionKey("sess"): {Expires: time.Now().Add(time.Hour)}}
	c.apiTokens = []apiToken{
		{ID: "old", Hash: hashAPIToken("old"), Scope: ""}, // a token from before the option
		{ID: "yes", Hash: hashAPIToken("yes"), Scope: "", ApproveHeld: true},
		{ID: "odd", Hash: hashAPIToken("odd"), Scope: "mcp", ApproveHeld: true}, // not creatable; must not count
	}
	req := func(bearer, cookie string) *http.Request {
		r := httptest.NewRequest("POST", "/api/tasks/t1/approve", strings.NewReader("{}"))
		r.SetPathValue("id", "t1")
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cookie})
		}
		return r
	}
	for _, tc := range []struct {
		name, bearer, cookie string
		blocked              bool
	}{
		{"token from before the option", "old", "", true},
		{"token with the right", "yes", "", false},
		{"scoped token", "odd", "", true},
		{"browser session", "", "sess", false},
		{"expired cookie and a plain token", "old", "gone", true},
		{"in-process call (MCP checks the hold itself)", "", "", false},
	} {
		if got := c.heldPlanBlocked(req(tc.bearer, tc.cookie)); got != tc.blocked {
			t.Errorf("%s: blocked = %v, want %v", tc.name, got, tc.blocked)
		}
	}

	// The handler refuses, and leaves the task as it was.
	task := &Task{ID: "t1", Status: "awaiting_approval", HoldReason: "read a web page", Created: time.Now()}
	c.tasks["t1"] = task
	w := httptest.NewRecorder()
	c.handleApproveTask(w, req("old", ""))
	if w.Code != 403 || !strings.Contains(w.Body.String(), "held for a click") {
		t.Fatalf("a plain token approved a held plan: %d %s", w.Code, w.Body.String())
	}
	task.mu.Lock()
	st, ap := task.Status, task.Approved
	task.mu.Unlock()
	if st != "awaiting_approval" || ap != nil {
		t.Fatalf("the refused approval changed the task: %s %v", st, ap)
	}
}

// The option is stored only for a full-access token and shown in the list.
func TestNewAPITokenApproveHeld(t *testing.T) {
	c := chatController(t)
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c.handleNewAPIToken(w, httptest.NewRequest("POST", "/", strings.NewReader(body)))
		return w
	}
	if w := post(`{"name":"a","scope":"chat","approve_held":true}`); w.Code != 400 {
		t.Fatalf("a scoped token took the option: %d", w.Code)
	}
	if w := post(`{"name":"plain"}`); w.Code != 200 {
		t.Fatalf("plain: %d %s", w.Code, w.Body.String())
	}
	if w := post(`{"name":"may","approve_held":true}`); w.Code != 200 {
		t.Fatalf("with the option: %d %s", w.Code, w.Body.String())
	}
	if len(c.apiTokens) != 2 || c.apiTokens[0].ApproveHeld || !c.apiTokens[1].ApproveHeld {
		t.Fatalf("stored: %+v", c.apiTokens)
	}
	w := httptest.NewRecorder()
	c.handleListAPITokens(w, httptest.NewRequest("GET", "/", nil))
	var list []map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &list); err != nil || len(list) != 2 || list[0]["approve_held"] != false || list[1]["approve_held"] != true {
		t.Fatalf("list: %v %s", err, w.Body.String())
	}
}

// MCP never approves a held plan, even when the setting lets it approve.
func TestMCPDoesNotApproveHeldPlan(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{"t1": {ID: "t1", Status: "awaiting_approval", HoldReason: "read a web page", Created: time.Now()}}
	c.settings.MCPAllowApprove = true
	txt, isErr := c.mcpTool(context.WithValue(t.Context(), userKey{}, &User{ID: adminID, Role: roleAdmin}), "approve_plan", map[string]any{"task_id": "t1"})
	if !isErr || !strings.Contains(txt, "held") {
		t.Fatalf("MCP approved a held plan: %q", txt)
	}
	if st := c.tasks["t1"].Status; st != "awaiting_approval" {
		t.Fatalf("status %s", st)
	}
}
