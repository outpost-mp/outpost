package main

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// An admin's Hermes or OpenClaw runs commands that a model thought up after reading web pages, and it can reach the
// internet. So it gets the admin's own tasks and nothing of anybody else's: what an admin's token reaches over the MCP
// server (every person's tasks) is not handed to it. Its own plans it approves only where the settings let MCP approve.
func TestAdminsSealedAppReachesOnlyTheAdminsOwnTasks(t *testing.T) {
	h, _ := sealedFixture(t)
	h.c.settings.MCPAllowApprove = true
	wait := func(id, owner string) *Task {
		return &Task{ID: id, Title: "Title of " + id, Owner: owner, Status: "awaiting_approval", Created: time.Now(),
			Plan: &Plan{Summary: "s", Subtasks: []PlanSubtask{{ID: "a", Title: "one", Files: []string{"a.txt"}}}}}
	}
	h.c.tasks = map[string]*Task{"sams": wait("sams", "u1"), "admins": wait("admins", adminID)}
	api := h.api(newSealedBox(h.kind, adminID, 1, "tok"), h.st.Version)
	call := func(tool, args string) string {
		body := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":%q,"arguments":%s}}`, tool, args)
		w := httptest.NewRecorder()
		api.ServeHTTP(w, httptest.NewRequest("POST", "http://outpost/mcp", strings.NewReader(body)))
		if w.Code != 200 {
			t.Fatalf("%s: HTTP %d %s", tool, w.Code, w.Body)
		}
		return w.Body.String()
	}
	if got := call("list_tasks", `{}`); !strings.Contains(got, "Title of admins") || strings.Contains(got, "Title of sams") {
		t.Errorf("the admin's Hermes lists: %s", got)
	}
	if got := call("task_status", `{"task_id":"admins"}`); !strings.Contains(got, "Title of admins") {
		t.Errorf("its own task: %s", got)
	}
	for _, tool := range []string{"task_status", "get_files", "answer_task", "approve_plan"} {
		got := call(tool, `{"task_id":"sams","text":"do it another way"}`)
		if strings.Contains(got, "Title of sams") || !strings.Contains(got, `"isError":true`) {
			t.Errorf("%s on somebody else's task: %s", tool, got)
		}
	}
	// Its own plan follows "Let MCP approve plans", as for any MCP client (the owner's choice, 2026-12-28).
	h.c.settings.MCPAllowApprove = false
	if got := call("approve_plan", `{"task_id":"admins"}`); !strings.Contains(got, `"isError":true`) {
		t.Errorf("approve_plan with the setting off: %s", got)
	}
	if st := h.c.tasks["admins"]; st.Status != "awaiting_approval" {
		t.Errorf("approved with the setting off: status %s", st.Status)
	}
	h.c.settings.MCPAllowApprove = true
	if st := h.c.tasks["sams"]; st.Status != "awaiting_approval" || st.MCPSteered || len(st.Messages) != 0 {
		t.Errorf("somebody else's task was changed: status %s, steered %v, %d messages", st.Status, st.MCPSteered, len(st.Messages))
	}

	// The route gate, which lets an admin reach anybody's item, judges a sealed call as an ordinary account's.
	h.c.mu.Lock()
	adm := h.c.userByIDLocked(adminID)
	h.c.mu.Unlock()
	sealedCtx := context.WithValue(context.WithValue(context.Background(), userKey{}, adm), sealedUserKey{}, adminID)
	if code, body := h.c.mcpLocal(sealedCtx, "GET", "/api/tasks/sams", nil); code == 200 {
		t.Errorf("the gate let the admin's Hermes read somebody else's task: %s", body)
	}
	if code, body := h.c.mcpLocal(context.WithValue(context.Background(), userKey{}, adm), "GET", "/api/tasks/sams", nil); code != 200 {
		t.Errorf("the gate refused the admin's own token: %d %s", code, body)
	}
	// A project of somebody else's that the admin was never given: its files are not the admin's Hermes's to list.
	h.c.projects = map[string]*Project{}
	h.c.projects["p1"] = &Project{ID: "p1", Name: "Sam's", Owner: "u1"}
	h.c.tasks["admins"].ProjectID = "p1"
	if got := call("get_files", `{"task_id":"admins"}`); !strings.Contains(got, `"isError":true`) {
		t.Errorf("files of a project the admin was not given: %s", got)
	}
	h.c.tasks["admins"].ProjectID = ""

	// The admin's own token still reaches every person's tasks, as before.
	h.c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("full"), Owner: adminID}}
	r := httptest.NewRequest("POST", "http://outpost/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_tasks","arguments":{}}}`))
	r.Header.Set("Authorization", "Bearer full")
	w := httptest.NewRecorder()
	h.c.authMCP(h.c.handleMCP)(w, r)
	if !strings.Contains(w.Body.String(), "Title of sams") {
		t.Errorf("an admin's token lists: %s", w.Body)
	}

	// With the setting on, a copy approves a plan of its own account. Last: the task runs on from here.
	if got := call("approve_plan", `{"task_id":"admins"}`); !strings.Contains(got, "Plan approved") {
		t.Errorf("approve_plan with the setting on: %s", got)
	}
}
