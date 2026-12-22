package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// Fixes from the line-by-line review, batch A (permissions and paid use).

func resumeAs(c *Controller, uid, id, body string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/tasks/"+id+"/resume", strings.NewReader(body))
	r.SetPathValue("id", id)
	c.withUser(r, c.currentUser(uid))
	w := httptest.NewRecorder()
	c.handleResumeTask(w, r)
	return w
}

// TK-1: Resume may not move a task to a paid planner without the permission, and a refused
// Resume changes nothing on the task.
func TestResumeNeedsPaidPermission(t *testing.T) {
	c := prefsController(t)
	retireTasksAtCleanup(t, c)
	enc, err := c.encrypt("key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	task := &Task{ID: "t1", Owner: "uA", Status: "done", Planner: "node:n", CapUSD: 1, Created: time.Now()}
	c.tasks["t1"] = task
	state := func() (string, float64) {
		task.mu.Lock()
		defer task.mu.Unlock()
		return task.Planner, task.CapUSD
	}
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 403 {
		t.Fatalf("a person without the paid permission switched to Claude: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "node:n" || cap != 1 {
		t.Fatalf("the refused resume changed the task: %s %v", p, cap)
	}
	// The owner lacks the permission: an admin's request is refused too (the owner's task would spend).
	if w := resumeAs(c, adminID, "t1", `{"planner":"claude"}`); w.Code != 403 {
		t.Fatalf("admin on a non-paid owner's task: %d", w.Code)
	}
	// With the permission, a task that is not paused answers 409 and still keeps its planner and cap.
	c.mu.Lock()
	c.userByIDLocked("uA").Paid = true
	c.mu.Unlock()
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 409 {
		t.Fatalf("resume of a finished task: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "node:n" || cap != 1 {
		t.Fatalf("a 409 resume changed the task: %s %v", p, cap)
	}
	// A paused task takes the change.
	task.mu.Lock()
	task.Status = "paused_cap"
	task.mu.Unlock()
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude","cap_usd":50}`); w.Code != 200 {
		t.Fatalf("resume of a paused task: %d %s", w.Code, w.Body)
	}
	if p, cap := state(); p != "claude" || cap != 50 {
		t.Fatalf("the allowed resume did not apply: %s %v", p, cap)
	}
}

// TK-1 backstop: no cloud call is made for a task whose owner may not use paid models.
func TestPlannerCallChecksOwnersPermission(t *testing.T) {
	c := prefsController(t)
	retireTasksAtCleanup(t, c)
	var hits atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		http.Error(w, "stub", 500)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	enc, err := c.encrypt("key")
	if err != nil {
		t.Fatal(err)
	}
	c.settings.AnthropicKeyEnc = enc
	task := &Task{ID: "t1", Owner: "uA", Status: "planning", Planner: "claude", ClaudeModel: "claude-sonnet-5-5", CapUSD: 5, Created: time.Now()}
	c.tasks["t1"] = task
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err = c.plannerCall(ctx, task, llmRequest{MaxTokens: 100})
	if err == nil || !strings.Contains(err.Error(), "permission") || hits.Load() != 0 {
		t.Fatalf("err = %v, cloud calls = %d; want a permission error and no call", err, hits.Load())
	}
}

// TK-2: "Edit plan and run" approves the plan, so a held plan needs the same right as Approve.
func TestEditPlanAndRunKeepsTheHold(t *testing.T) {
	c := chatController(t)
	c.tasks = map[string]*Task{}
	retireTasksAtCleanup(t, c)
	c.apiTokens = []apiToken{{ID: "old", Hash: hashAPIToken("old"), Scope: ""}}
	plan := &Plan{Title: "Plan", Subtasks: []PlanSubtask{{ID: "s1", Title: "One", Instructions: "Write a.txt", Files: []string{"a.txt"}}}}
	task := &Task{ID: "t1", Status: "awaiting_approval", HoldReason: "read a web page", Planner: "node:n", Plan: plan, Created: time.Now()}
	c.tasks["t1"] = task
	body := `{"run":true,"plan":{"title":"Changed","subtasks":[{"id":"s1","title":"One","instructions":"Write a.txt","files":["a.txt"]}]}}`
	r := httptest.NewRequest("POST", "/api/tasks/t1/plan/edit", strings.NewReader(body))
	r.SetPathValue("id", "t1")
	r.Header.Set("Authorization", "Bearer old")
	w := httptest.NewRecorder()
	c.handleEditPlan(w, r)
	if w.Code != 403 || !strings.Contains(w.Body.String(), "held for a click") {
		t.Fatalf("a plain token ran a held plan through Edit plan: %d %s", w.Code, w.Body)
	}
	task.mu.Lock()
	st, ap, title := task.Status, task.Approved, task.Plan.Title
	task.mu.Unlock()
	if st != "awaiting_approval" || ap != nil || title != "Plan" {
		t.Fatalf("the refused request changed the task: %s %v %q", st, ap, title)
	}
}

func mcpToolCaller(t *testing.T, c *Controller) func(name, args string) (string, bool) {
	t.Helper()
	c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("mcp"), Scope: "mcp"}}
	m := http.NewServeMux()
	c.mcpRoutes(m)
	auth := map[string]string{"Authorization": "Bearer mcp", "Content-Type": "application/json"}
	return func(name, args string) (string, bool) {
		t.Helper()
		rec := send(m, "POST", "/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`, auth)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		var out struct{ Result map[string]any }
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
			t.Fatal(err)
		}
		return out.Result["content"].([]any)[0].(map[string]any)["text"].(string), out.Result["isError"].(bool)
	}
}

// CL-1: send_chat and chat_reply work only on chats that start_chat made, not on the caller's project
// conversations or ordinary chats.
func TestMCPChatToolsOnlyOnAgentChats(t *testing.T) {
	c, _, specs, specMu := compatMux(t)
	c.tasks = map[string]*Task{}
	tool := mcpToolCaller(t, c)
	mk := func(id, project string) *Chat {
		ch := &Chat{ID: id, Owner: adminID, ProjectID: project, Title: "mine", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir(),
			Messages: []ChatMsg{{ID: "1", Role: "user", Text: "private"}, {ID: "2", Role: "assistant", Text: "my answer"}}}
		c.chatMu.Lock()
		c.chats[id] = ch
		c.chatMu.Unlock()
		return ch
	}
	moved := mk("chat_moved", "p1") // made by start_chat, then moved into a project
	moved.Agent = true
	for _, ch := range []*Chat{mk("chat_proj", "p1"), mk("chat_plain", ""), moved} {
		for _, tc := range []struct{ name, args string }{
			{"chat_reply", `{"chat_id":"` + ch.ID + `"}`},
			{"send_chat", `{"chat_id":"` + ch.ID + `","text":"start a task"}`},
		} {
			if txt, isErr := tool(tc.name, tc.args); !isErr || txt != "no such chat" {
				t.Fatalf("%s on %s: %q", tc.name, ch.ID, txt)
			}
		}
		ch.mu.Lock()
		n := len(ch.Messages)
		ch.mu.Unlock()
		if n != 2 {
			t.Fatalf("%s changed: %d messages", ch.ID, n)
		}
	}
	specMu.Lock()
	defer specMu.Unlock()
	if len(*specs) != 0 || len(c.tasks) != 0 {
		t.Fatalf("a model call (%d) or a task (%d) was started", len(*specs), len(c.tasks))
	}
}

// CL-2: with "MCP allows paid planners" off, answer_task does not wake a task that plans with a paid model.
func TestMCPAnswerTaskRefusesPaidPlanner(t *testing.T) {
	c, _, _, _ := compatMux(t)
	c.tasks = map[string]*Task{}
	retireTasksAtCleanup(t, c)
	tool := mcpToolCaller(t, c)
	for _, tc := range []struct{ status, args string }{
		{"done", `{"task_id":"t1","text":"now add tests"}`},
		{"awaiting_approval", `{"task_id":"t1","text":"change the plan"}`},
		{"awaiting_answers", `{"task_id":"t1","answers":{"q1":"Go"}}`},
	} {
		task := &Task{ID: "t1", Status: tc.status, Planner: "claude", Round: 1, CapUSD: 5, Created: time.Now(),
			Messages: []TaskMessage{{Kind: "questions", Questions: []Question{{ID: "q1", Question: "Which language?", Options: []string{"Go", "Python"}}}}}}
		c.mu.Lock()
		c.tasks["t1"] = task
		c.mu.Unlock()
		txt, isErr := tool("answer_task", tc.args)
		if !isErr || !strings.Contains(txt, "paid") {
			t.Fatalf("%s: answer_task reached a paid-planner task: %q", tc.status, txt)
		}
		task.mu.Lock()
		st, round, n := task.Status, task.Round, len(task.Messages)
		task.mu.Unlock()
		if st != tc.status || round != 1 || n != 1 {
			t.Fatalf("%s: the refused call changed the task: %s round %d, %d messages", tc.status, st, round, n)
		}
	}
}

// D2-1: a chat started over MCP gets no web search: no web tools for the node's model, and nothing of
// its prompt goes to a paid cloud model for a search brief.
func TestMCPAgentChatGetsNoWebSearch(t *testing.T) {
	for _, via := range []string{"local", ""} {
		c, _, specs, specMu := compatMux(t)
		c.tasks = map[string]*Task{}
		var hits atomic.Int32
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			hits.Add(1)
			http.Error(w, "stub", 500)
		}))
		t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
		enc, err := c.encrypt("key")
		if err != nil {
			t.Fatal(err)
		}
		c.settings.AnthropicKeyEnc = enc
		c.settings.ChatWebSearch, c.settings.ChatSearchWith = true, via
		tool := mcpToolCaller(t, c)
		txt, isErr := tool("start_chat", `{"prompt":"review this code","model":"m"}`)
		if isErr {
			t.Fatalf("start_chat (%q): %s", via, txt)
		}
		id := strings.TrimSuffix(strings.Fields(strings.TrimPrefix(txt, "Started chat "))[0], ";")
		if reply, isErr := tool("chat_reply", `{"chat_id":"`+id+`","wait_seconds":10}`); isErr || !strings.Contains(reply, "echo:") {
			t.Fatalf("chat_reply (%q): %q", via, reply)
		}
		if _, isErr := tool("send_chat", `{"chat_id":"`+id+`","text":"and the tests?"}`); isErr {
			t.Fatalf("send_chat (%q)", via)
		}
		if reply, _ := tool("chat_reply", `{"chat_id":"`+id+`","wait_seconds":10}`); !strings.Contains(reply, "and the tests?") {
			t.Fatalf("follow-up (%q): %q", via, reply)
		}
		specMu.Lock()
		for _, sp := range *specs {
			if len(sp.Tools) > 0 {
				t.Errorf("search with %q: an agent's chat was offered %d tools", via, len(sp.Tools))
			}
		}
		specMu.Unlock()
		if n := hits.Load(); n != 0 {
			t.Errorf("search with %q: %d calls went to the cloud model", via, n)
		}
		srv.Close()
	}
}

// PJ-1: a git address with a login in it is refused before anything is cloned or stored.
func TestGitURLWithLoginRefused(t *testing.T) {
	for _, u := range []string{"https://admin:tok@example.local/a/b.git", "https://tok@example.local/a/b.git", "https://admin:@example.local/a/b.git",
		"ssh://git:pw@example.local/a/b.git", "https://admin:tok@[bad/a.git"} {
		if validGitURL(u) || !gitURLHasLogin(u) {
			t.Errorf("%q should be refused", u)
		}
	}
	for _, u := range []string{"https://example.local/a/b.git", "ssh://git@example.local/a/b.git", "ssh://git@example.local:2222/a/b.git", "git@example.local:a/b.git"} {
		if !validGitURL(u) || gitURLHasLogin(u) {
			t.Errorf("%q should be accepted", u)
		}
	}
	c := &Controller{dataDir: t.TempDir(), projects: map[string]*Project{}, tasks: map[string]*Task{}}
	r := httptest.NewRequest("POST", "/api/projects", strings.NewReader(`{"name":"P","git_url":"https://admin:tok@example.local/a/b.git"}`))
	w := httptest.NewRecorder()
	c.handleCreateProject(w, r)
	if w.Code != 400 || !strings.Contains(w.Body.String(), "HTTPS token box") || strings.Contains(w.Body.String(), "tok@") {
		t.Fatalf("create with a login in the address: %d %s", w.Code, w.Body)
	}
	if len(c.projects) != 0 {
		t.Fatal("the project was kept")
	}
	if left, _ := os.ReadDir(c.projectsDir()); len(left) != 0 {
		t.Fatalf("a project folder was left behind: %v", left)
	}
}

// PJ-2: only an admin's request sets the address used in notification links.
func TestNotifyHostOnlyFromAdmin(t *testing.T) {
	c := prefsController(t)
	poll := func(uid, host string, h http.HandlerFunc) {
		r := httptest.NewRequest("GET", "/api/notifications", nil)
		r.Host = host
		c.withUser(r, c.currentUser(uid))
		h(httptest.NewRecorder(), r)
	}
	host := func() string {
		c.nt.mu.Lock()
		defer c.nt.mu.Unlock()
		return c.nt.host
	}
	poll(adminID, "outpost.example.local:8443", c.handleNotifications)
	poll("uA", "evil.example.local", c.handleNotifications)
	poll("uA", "evil.example.local", c.handleNotifyTest)
	if got := host(); got != "outpost.example.local:8443" {
		t.Fatalf("a plain user's Host header set the link address: %q", got)
	}
	poll(adminID, "192.0.2.10:8443", c.handleNotifications)
	if got := host(); got != "192.0.2.10:8443" {
		t.Fatalf("the admin's request did not set it: %q", got)
	}
}

// CH-1: the name of a file a run_code program wrote is cleaned before it becomes part of a path on the
// controller (a backslash is a folder separator when the controller runs on Windows).
func TestRunReportCleansFileNames(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_r", Owner: adminID, Created: time.Now(), dir: c.chatsDir()}
	r := &codeRunner{c: c, ch: ch}
	run := &CodeRun{ID: "run1", Node: "n"}
	res := &JobResult{Files: []FileEntry{
		{Path: `out/a\..\..\..\users.json`, InlineB64: base64.StdEncoding.EncodeToString([]byte("x"))},
		{Path: `out/C:evil.txt`, InlineB64: base64.StdEncoding.EncodeToString([]byte("y"))},
	}}
	text := r.report(run, &ExecOutput{}, res, "")
	if len(run.Files) != 2 {
		t.Fatalf("files kept: %+v", run.Files)
	}
	for _, f := range run.Files {
		if strings.ContainsAny(f.File, `\/:`) || strings.ContainsAny(f.Name, `\/:`) {
			t.Errorf("unsafe stored name: %+v", f)
		}
		if _, err := os.Stat(filepath.Join(ch.runsDir(), f.File)); err != nil {
			t.Errorf("%s is not in the chat's runs folder: %v", f.File, err)
		}
	}
	if strings.Contains(text, `\`) {
		t.Errorf("the model was shown the raw name: %q", text)
	}
	if left, _ := os.ReadDir(ch.runsDir()); len(left) != 2 {
		t.Errorf("runs folder holds %d entries, want 2", len(left))
	}
}

// AU-3: "outpost controller --reset-password" signs out the sessions it had already loaded.
func TestResetPasswordSignsOutLoadedSessions(t *testing.T) {
	dir := t.TempDir()
	mk := func() *Controller {
		return &Controller{dataDir: dir, sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{}, loginFails: map[string][]time.Time{}}
	}
	c := mk()
	if err := c.setAdminPassword("correct horse"); err != nil {
		t.Fatal(err)
	}
	c.loadUsers()
	c.mu.Lock()
	tok := c.newSessionLocked(httptest.NewRequest("POST", "/api/login", nil), adminID)
	c.mu.Unlock()
	c.flushState()
	if got := userOfCookie(c, tok); got != adminID {
		t.Fatalf("before the reset the cookie signs in %q", got)
	}

	c2 := mk() // the start with --reset-password, in runController's order
	c2.loadSessions()
	c2.loadAPITokens()
	if err := c2.loadAdmin(true); err != nil {
		t.Fatal(err)
	}
	if got := userOfCookie(c2, tok); got != "" {
		t.Fatalf("after the reset the old cookie still signs in as %q", got)
	}
	if err := c2.setAdminPassword("another good one"); err != nil { // first-run setup done
		t.Fatal(err)
	}
	c2.mu.Lock()
	newTok := c2.newSessionLocked(httptest.NewRequest("POST", "/api/login", nil), adminID)
	c2.mu.Unlock()
	c2.flushState()
	c3 := mk() // and the start after that
	c3.loadSessions()
	if err := c3.loadAdmin(false); err != nil {
		t.Fatal(err)
	}
	if got := userOfCookie(c3, tok); got != "" {
		t.Fatalf("the old cookie came back after a restart as %q", got)
	}
	if got := userOfCookie(c3, newTok); got != adminID {
		t.Fatalf("the new sign-in was lost: %q", got)
	}
}

// CL-2, the same for approve_plan: with MCP approval on and MCP paid planners off, a paid-planner task is not approved.
func TestMCPApprovePlanRefusesPaidPlanner(t *testing.T) {
	c, _, _, _ := compatMux(t)
	c.tasks = map[string]*Task{}
	retireTasksAtCleanup(t, c)
	c.mu.Lock()
	c.settings.MCPAllowApprove, c.settings.MCPAllowPaid = true, false
	task := &Task{ID: "t1", Status: "awaiting_approval", Planner: "claude", Round: 1, CapUSD: 5, Created: time.Now()}
	c.tasks["t1"] = task
	c.mu.Unlock()
	txt, isErr := mcpToolCaller(t, c)("approve_plan", `{"task_id":"t1"}`)
	if !isErr || !strings.Contains(txt, "paid") {
		t.Fatalf("approve_plan reached a paid-planner task: %q", txt)
	}
	task.mu.Lock()
	st := task.Status
	task.mu.Unlock()
	if st != "awaiting_approval" {
		t.Fatalf("the refused call changed the task: %s", st)
	}
}

// Without a saved key, an account that lacks the paid permission is still told 403 (not the 409 about the
// missing key) when it asks for a cloud planner, on a new task and on a resume. Found by the lab attack
// stage on a cluster with no key.
func TestPaidPermissionIsCheckedBeforeTheKey(t *testing.T) {
	c := prefsController(t)
	retireTasksAtCleanup(t, c)
	for _, p := range []string{"claude", "openrouter"} {
		if _, code, err := c.createTask(createReq{Prompt: "x", Planner: p}, nil, createOpts{Owner: "uA"}); code != 403 {
			t.Fatalf("new task on %s with no key and no permission: %d %v", p, code, err)
		}
	}
	c.tasks["t1"] = &Task{ID: "t1", Owner: "uA", Status: "done", Planner: "node:n", CapUSD: 1, Created: time.Now()}
	if w := resumeAs(c, "uA", "t1", `{"planner":"claude"}`); w.Code != 403 {
		t.Fatalf("resume on claude with no key and no permission: %d %s", w.Code, w.Body)
	}
	// With the permission the missing key is the answer.
	if _, code, _ := c.createTask(createReq{Prompt: "x", Planner: "claude"}, nil, createOpts{Owner: adminID}); code != 409 {
		t.Fatalf("admin's new task on claude with no key: %d", code)
	}
}
