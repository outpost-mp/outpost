package main

// Outpost as an MCP server: POST /mcp speaks the Model Context Protocol
// (Streamable HTTP transport, JSON responses, no server-sent stream), so
// Claude Code, Claude Desktop and other MCP clients can hand work to the
// cluster: start a task, answer its questions, approve its plan, read its
// files, ask a local model, see the cluster. Auth is an API token with full
// access or the "mcp" scope (Settings → Security and tokens), or a signed-in
// browser session, of any account. An ordinary account reaches only its own
// tasks and chats; an admin's task tools reach everybody's.
//
// Safety defaults: tasks started this way use local planners only unless
// Settings allow paid planners (mcp_allow_paid), and plans wait for approval
// in the web UI unless Settings let the tool approve (mcp_allow_approve).
// The tools call the same handlers the web UI uses, through an in-process
// mux and behind the same gate (gateRoute), so validation, side effects and who
// may reach what stay in one place.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"
)

var mcpProtocols = []string{"2025-06-18", "2025-03-26", "2024-11-05"}

func (c *Controller) mcpRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /mcp", c.authMCP(c.handleMCP))
	mux.HandleFunc("GET /mcp", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Allow", "POST")
		writeJSON(w, 405, map[string]string{"error": "this MCP server answers POST requests only (no event stream)"})
	})
	mux.HandleFunc("DELETE /mcp", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
}

// authMCP accepts a browser session, a full-access token or an "mcp" token.
func (c *Controller) authMCP(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok := false
		c.mu.Lock()
		own := c.sealedUserLocked(r) // from the account's own Hermes or OpenClaw, which holds no key (sealed_run.go)
		if own != nil {
			ok = true
		} else if k, found := c.liveSessionLocked(r); found && c.sessionUserLocked(k) != nil { // as identify judges it
			ok = true
		}
		if i := c.bearerAPIToken(r); !ok && i >= 0 && (c.apiTokens[i].Scope == "" || c.apiTokens[i].Scope == "mcp") {
			ok = true
			withToken(r, c.apiTokens[i])
			if isDue(c.apiTokens[i].LastUsed, time.Now(), time.Minute) {
				c.apiTokens[i].LastUsed = time.Now()
				c.saveAPITokensLocked()
			}
		}
		c.mu.Unlock()
		if ok {
			// Fail closed: a session or token whose account is gone or disabled
			// (identify returns nil) is refused too, not treated as the admin.
			u := own
			if u == nil {
				u = c.identify(r)
			}
			if u == nil {
				writeJSON(w, 403, map[string]string{"error": "the account this token belongs to is switched off or gone"})
				return
			}
			c.withUser(r, u) // the tools act as this person (handleMCP)
		}
		if !ok {
			w.Header().Set("WWW-Authenticate", `Bearer realm="outpost"`)
			writeJSON(w, 401, map[string]string{"error": "missing or unknown API token: make an MCP only token under Settings → Security and tokens"})
			return
		}
		if c.admitted(w, r) {
			return
		}
		h(w, r)
	}
}

type rpcReq struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params,omitempty"`
}

type rpcResp struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcErr         `json:"error,omitempty"`
}

type rpcErr struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (c *Controller) handleMCP(w http.ResponseWriter, r *http.Request) {
	// The tools act as the caller: chats and tasks they start are theirs, and the chat tools reach only
	// their own chats, and unless they are an admin only their own tasks (mcpTask, mcpLocal).
	ctx := r.Context()
	if u, _ := ctx.Value(userKey{}).(*User); u == nil { // fail closed: authMCP always sets it
		writeJSON(w, 403, map[string]string{"error": "the account this token belonged to is gone: make a new token"})
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, 8<<20))
	if err != nil {
		writeJSON(w, 400, rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "could not read the request"}})
		return
	}
	body = bytes.TrimSpace(body)
	if len(body) > 0 && body[0] == '[' { // a batch (2025-03-26)
		var reqs []rpcReq
		if json.Unmarshal(body, &reqs) != nil {
			writeJSON(w, 400, rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}})
			return
		}
		var out []rpcResp
		for _, q := range reqs {
			if res := c.mcpOne(ctx, q); res != nil {
				out = append(out, *res)
			}
		}
		if len(out) == 0 {
			w.WriteHeader(202)
			return
		}
		writeJSON(w, 200, out)
		return
	}
	var q rpcReq
	if json.Unmarshal(body, &q) != nil {
		writeJSON(w, 400, rpcResp{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: &rpcErr{-32700, "parse error"}})
		return
	}
	res := c.mcpOne(ctx, q)
	if res == nil { // a notification: accepted, no body
		w.WriteHeader(202)
		return
	}
	writeJSON(w, 200, res)
}

// mcpOne answers one JSON-RPC message; nil for notifications.
func (c *Controller) mcpOne(ctx context.Context, q rpcReq) *rpcResp {
	if len(q.ID) == 0 || string(q.ID) == "null" {
		return nil
	}
	res := &rpcResp{JSONRPC: "2.0", ID: q.ID}
	switch q.Method {
	case "initialize":
		var p struct {
			ProtocolVersion string `json:"protocolVersion"`
		}
		json.Unmarshal(q.Params, &p)
		ver := mcpProtocols[0]
		for _, v := range mcpProtocols {
			if v == p.ProtocolVersion {
				ver = v
			}
		}
		res.Result = map[string]any{"protocolVersion": ver, "capabilities": map[string]any{"tools": map[string]any{"listChanged": false}},
			"serverInfo":   map[string]string{"name": "outpost", "title": "Outpost cluster", "version": Version},
			"instructions": mcpInstructions}
	case "ping":
		res.Result = map[string]any{}
	case "tools/list":
		res.Result = map[string]any{"tools": mcpTools()}
	case "tools/call":
		var p struct {
			Name      string         `json:"name"`
			Arguments map[string]any `json:"arguments"`
		}
		if err := json.Unmarshal(q.Params, &p); err != nil {
			res.Error = &rpcErr{-32602, "bad params"}
			return res
		}
		if p.Name == "list_models" { // the only tool with structured output too (outpost launch reads it)
			text, data := c.mcpListModels()
			res.Result = map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "structuredContent": data, "isError": false}
			return res
		}
		text, isErr := c.mcpTool(ctx, p.Name, p.Arguments)
		res.Result = map[string]any{"content": []map[string]string{{"type": "text", "text": text}}, "isError": isErr}
	case "resources/list":
		res.Result = map[string]any{"resources": []any{}}
	case "prompts/list":
		res.Result = map[string]any{"prompts": []any{}}
	default:
		res.Error = &rpcErr{-32601, "method not found: " + q.Method}
	}
	return res
}

const mcpInstructions = "Outpost runs work on the user's own machines with local models, for free. To hand work to the cluster: " +
	"list_models shows the loaded models; start_chat runs one prompt (a review, a draft, tests, a summary) on a chosen model and returns at once, " +
	"so several can run side by side on different nodes; fetch each answer with chat_reply and follow up with send_chat. " +
	"For a whole coding job, start_task: a planner splits it into subtasks that nodes write in parallel, then tests and fixes them; poll task_status, " +
	"answer questions with answer_task, and fetch results with get_files. ask_local_model asks one short question and waits for the answer."

func mcpSchema(props map[string]any, required ...string) map[string]any {
	s := map[string]any{"type": "object", "properties": props}
	if len(required) > 0 {
		s["required"] = required
	}
	return s
}

func mcpStr(desc string) map[string]any { return map[string]any{"type": "string", "description": desc} }

func mcpTools() []map[string]any {
	ro := map[string]any{"readOnlyHint": true}
	return []map[string]any{
		{"name": "cluster_status", "description": "Nodes online, the model each has loaded and whether it is busy, and how many tasks are running or waiting.", "inputSchema": mcpSchema(map[string]any{}), "annotations": ro},
		{"name": "list_tasks", "description": "The most recent tasks with their status.", "inputSchema": mcpSchema(map[string]any{"limit": map[string]any{"type": "integer", "description": "How many (default 10, at most 50)"}}), "annotations": ro},
		{"name": "start_task", "description": "Start a coding task on the cluster. A planner splits it into subtasks that nodes write in parallel, then tests and fixes them. Returns the task id; poll task_status. The planner may ask questions first (answer with answer_task), and the plan may need approval.",
			"inputSchema": mcpSchema(map[string]any{"prompt": mcpStr("What to build or change, in full"), "project": mcpStr("Optional project id or name to work in"),
				"planner": mcpStr("Optional: 'auto' (a local model, the default), 'node:<id>', or 'claude'/'openrouter' if Outpost allows paid planners for MCP"),
				"model":   mcpStr("Optional loaded model name (or part of one) from list_models: the planner runs on the node that has it. Not with planner.")}, "prompt")},
		{"name": "task_status", "description": "Status of a task: questions waiting for answers, the plan, subtask progress, test results and the result note.", "inputSchema": mcpSchema(map[string]any{"task_id": mcpStr("Task id")}, "task_id"), "annotations": ro},
		{"name": "answer_task", "description": "Answer the planner's questions, or send a follow-up or change request to a task. answers maps question ids to the chosen option, a list of options or free text.",
			"inputSchema": mcpSchema(map[string]any{"task_id": mcpStr("Task id"), "text": mcpStr("A note, or the follow-up request"), "answers": map[string]any{"type": "object", "description": "Question id → answer", "additionalProperties": map[string]any{"type": []string{"string", "array"}, "items": map[string]any{"type": "string"}}}}, "task_id")},
		{"name": "approve_plan", "description": "Approve a task's plan so the nodes start writing. Only works if Outpost's settings allow MCP to approve; otherwise the owner approves in the web UI.", "inputSchema": mcpSchema(map[string]any{"task_id": mcpStr("Task id")}, "task_id")},
		{"name": "get_files", "description": "Without path: the list of the task's files. With path: that file's text (up to 200 KB).", "inputSchema": mcpSchema(map[string]any{"task_id": mcpStr("Task id"), "path": mcpStr("Optional file path from the list")}, "task_id"), "annotations": ro},
		{"name": "list_models", "description": "The models loaded on the cluster now: name, node, context size and whether the node is busy.", "inputSchema": mcpSchema(map[string]any{}), "annotations": ro},
		{"name": "start_chat", "description": "Hand one piece of work to a local model on the cluster (free): a review, a draft, tests, a summary, a second opinion. Starts an Outpost chat and returns its id at once, so several can run side by side; fetch the answer with chat_reply. The chat also shows in the user's Outpost web UI.",
			"inputSchema": mcpSchema(map[string]any{"prompt": mcpStr("The whole request, with any code or text the model needs (it cannot see your files)"), "model": mcpStr("Optional loaded model name (or part of one) from list_models; default: Outpost picks")}, "prompt")},
		{"name": "chat_reply", "description": "The latest answer in a chat started with start_chat, or that it is still being written.", "inputSchema": mcpSchema(map[string]any{"chat_id": mcpStr("Chat id"), "wait_seconds": map[string]any{"type": "integer", "description": "Wait up to this many seconds (at most 50) for the answer to finish"}}, "chat_id"), "annotations": ro},
		{"name": "send_chat", "description": "Send a follow-up message to a chat started with start_chat; fetch the answer with chat_reply.", "inputSchema": mcpSchema(map[string]any{"chat_id": mcpStr("Chat id"), "text": mcpStr("The follow-up"), "model": mcpStr("Optional: answer with this loaded model instead")}, "chat_id", "text")},
		{"name": "ask_local_model", "description": "Ask one question of a local model on the cluster (free). Good for second opinions, summaries or bulk text work.", "inputSchema": mcpSchema(map[string]any{"prompt": mcpStr("The question"), "model": mcpStr("Optional model name from cluster_status; default the strongest free node")}, "prompt")},
	}
}

// mcpCallKey marks a request that mcpLocal makes for an MCP client. It carries no session and no token, so
// without the mark it would pass for the owner's own click where a held plan is approved (heldPlanBlocked).
type mcpCallKey struct{}

// viaMCP: mcpLocal made this request for an MCP client.
func viaMCP(ctx context.Context) bool { return ctx.Value(mcpCallKey{}) != nil }

// mcpTask is the task with that id if the caller may reach it, else nil, which the tools answer as for an id
// nobody has. What may be done with it is up to the gate that mcpLocal goes through.
func (c *Controller) mcpTask(ctx context.Context, id string) *Task {
	t := c.getTask(id)
	if t == nil {
		return nil
	}
	if !mcpReachesAll(ctx) && !owns(mcpCaller(ctx), t.Owner) {
		return nil
	}
	return t
}

// mcpReachesAll reports whether the caller's task tools reach every person's tasks: an admin's own token or browser.
// An admin's Hermes or OpenClaw (sealed_run.go) does not. It runs what a model made of web pages and can reach the
// internet, so it gets the admin's own tasks and nobody else's.
func mcpReachesAll(ctx context.Context) bool {
	return mcpUser(ctx).isAdmin() && !fromSealedApp(ctx)
}

// mcpProjectLost reports whether the caller may no longer read the files of t's project (projectlost.go). An admin
// opens every project, but an admin's Hermes or OpenClaw only those the admin owns or was given.
func (c *Controller) mcpProjectLost(ctx context.Context, t *Task) bool {
	if mcpReachesAll(ctx) {
		return false
	}
	if c.taskProjectLost(t) {
		return true
	}
	if !fromSealedApp(ctx) {
		return false
	}
	t.mu.Lock()
	owner, pid := t.Owner, t.ProjectID
	t.mu.Unlock()
	p := c.getProject(pid)
	return p != nil && c.projectAccess(owner, p) == ""
}

// fromSealedApp reports whether a call was made by an account's Hermes or OpenClaw (sealed_run.go).
func fromSealedApp(ctx context.Context) bool { return ctx.Value(sealedUserKey{}) != nil }

// mcpLocal calls one of the controller's own handlers in process, as the caller and through the gate that a request
// of theirs from the web UI goes through (scopeGate). ctx must carry the caller: without one the handlers would act as the admin (Controller.me), so nothing is called. Its cancellation is dropped, since a handler may start work that outlives the call.
func (c *Controller) mcpLocal(ctx context.Context, method, path string, body any) (int, []byte) {
	u, _ := ctx.Value(userKey{}).(*User)
	if u == nil {
		return 403, []byte(`{"error":"this call has no account"}`)
	}
	var rd *bytes.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		rd = bytes.NewReader(b)
	} else {
		rd = bytes.NewReader(nil)
	}
	req := httptest.NewRequest(method, path, rd).WithContext(context.WithValue(context.WithoutCancel(ctx), mcpCallKey{}, true))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	mux := c.mcpMux()
	_, pat := mux.Handler(req)
	if u.isAdmin() && !mcpReachesAll(ctx) { // the gate lets an admin reach anybody's item: here it judges as for an ordinary account
		own := *u
		own.Role = roleUser
		u = &own
	}
	c.gateRoute(rec, req, mux, u, pat)
	return rec.Code, rec.Body.Bytes()
}

func (c *Controller) mcpMux() *http.ServeMux {
	c.mcpMuxOnce.Do(func() {
		m := http.NewServeMux()
		m.HandleFunc("POST /api/tasks", c.handleCreateTask)
		m.HandleFunc("GET /api/tasks/{id}", c.handleGetTask)
		m.HandleFunc("POST /api/tasks/{id}/approve", c.taskAct(c.handleApproveTask))
		m.HandleFunc("POST /api/tasks/{id}/messages", c.taskAct(c.handleTaskMessage))
		m.HandleFunc("POST /api/tasks/{id}/answers", c.taskAct(c.handleTaskAnswers))
		m.HandleFunc("GET /api/tasks/{id}/file", c.handleTaskFile)
		c.mcpChatRoutes(m)
		c.mcpMuxV = m
	})
	return c.mcpMuxV
}

func errText(b []byte) string {
	var e struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(b, &e) == nil && e.Error != "" {
		return e.Error
	}
	return strings.TrimSpace(string(b))
}

func argStr(a map[string]any, k string) string {
	s, _ := a[k].(string)
	return strings.TrimSpace(s)
}

func (c *Controller) mcpLink(path string) string {
	c.mu.Lock()
	base := strings.TrimRight(strings.TrimSpace(c.settings.Notify.PublicURL), "/")
	if base == "" {
		base = strings.TrimRight(c.advertise, "/")
	}
	c.mu.Unlock()
	return base + "/#" + path
}

// mcpTool runs one tool; the bool is MCP's isError.
func (c *Controller) mcpTool(ctx context.Context, name string, a map[string]any) (string, bool) {
	c.mu.Lock()
	allowPaid, allowApprove := c.settings.MCPAllowPaid, c.settings.MCPAllowApprove
	c.mu.Unlock()
	switch name {
	case "cluster_status":
		return c.clusterStatusFor(mcpCaller(ctx), mcpReachesAll(ctx)), false
	case "list_tasks":
		n := 10
		if f, ok := a["limit"].(float64); ok && f > 0 {
			n = min(int(f), 50)
		}
		return c.listTasksFor(n, mcpCaller(ctx), mcpReachesAll(ctx)), false
	case "start_task":
		prompt := argStr(a, "prompt")
		if prompt == "" {
			return "prompt is required", true
		}
		planner := firstNonEmpty(argStr(a, "planner"), "auto")
		if !allowPaid && (planner == "claude" || planner == "openrouter" || planner == "auto_api") {
			return "Outpost only lets MCP start tasks with a local planner (Settings → Security and tokens → MCP allows paid planners is off). Use planner 'auto'.", true
		}
		if m := argStr(a, "model"); m != "" {
			if argStr(a, "planner") != "" {
				return "give model or planner, not both", true
			}
			node, err := c.nodeForModel(m)
			if err != nil {
				return err.Error(), true
			}
			if node != "" {
				planner = "node:" + node
			}
		}
		req := map[string]any{"prompt": prompt, "planner": planner}
		if p := argStr(a, "project"); p != "" {
			id := c.projectIDByName(p, mcpCaller(ctx))
			if id == "" {
				return "no project called " + p, true
			}
			req["project"] = id
		}
		code, b := c.mcpLocal(ctx, "POST", "/api/tasks", req)
		if code != 200 {
			return "could not start the task: " + errText(b), true
		}
		var r struct{ ID string }
		json.Unmarshal(b, &r)
		return fmt.Sprintf("Started task %s. Poll task_status with this id; the planner may ask questions first. Web UI: %s", r.ID, c.mcpLink("/tasks/"+r.ID)), false
	case "task_status":
		return c.taskStatusFor(argStr(a, "task_id"), mcpCaller(ctx), mcpReachesAll(ctx))
	case "answer_task":
		id := argStr(a, "task_id")
		t := c.mcpTask(ctx, id)
		if t == nil {
			return "no such task", true
		}
		t.mu.Lock()
		status, planner := t.Status, t.Planner
		t.mu.Unlock()
		if !allowPaid && isCloudPlanner(planner) {
			// An answer or a follow-up makes the task's planner work again, which is a paid call here.
			return "This task plans with a paid cloud model, and Outpost does not let MCP use paid planners (Settings → Security and tokens → MCP allows paid planners is off). Answer it in the web UI: " + c.mcpLink("/tasks/"+id), true
		}
		text := argStr(a, "text")
		// The task is marked where the answer or message is taken (takeTaskMessage, answerQuestions): the plan
		// that follows waits for a click (Task.MCPSteered).
		if status == "awaiting_answers" {
			t.mu.Lock()
			qs, _ := waitingQuestionsLocked(t)
			t.mu.Unlock()
			ans, why := mcpAnswers(a["answers"], qs)
			if why != "" {
				return "answers refused, nothing was sent: " + why, true
			}
			code, b := c.mcpLocal(ctx, "POST", "/api/tasks/"+url.PathEscape(id)+"/answers", map[string]any{"answers": ans, "note": text})
			if code != 200 {
				return "answers refused: " + errText(b), true
			}
			return "Answers sent; the planner continues. Poll task_status.", false
		}
		if text == "" {
			return "the task is not waiting for answers; send text to give it a follow-up request", true
		}
		code, b := c.mcpLocal(ctx, "POST", "/api/tasks/"+url.PathEscape(id)+"/messages", map[string]any{"text": text})
		if code != 200 {
			return "message refused: " + errText(b), true
		}
		return "Sent to the task. Poll task_status.", false
	case "approve_plan":
		id := argStr(a, "task_id")
		if !allowApprove {
			return "Plans started from MCP wait for the owner's approval in the web UI: " + c.mcpLink("/tasks/"+id) + " (Settings can let MCP approve). Poll task_status.", true
		}
		if t := c.mcpTask(ctx, id); t != nil {
			t.mu.Lock()
			held, planner := t.clickHoldLocked(), t.Planner
			t.mu.Unlock()
			if !allowPaid && isCloudPlanner(planner) {
				// Approving starts the writing, review and fix rounds, which this task's planner is paid for.
				return "This task plans with a paid cloud model, and Outpost does not let MCP use paid planners (Settings → Security and tokens → MCP allows paid planners is off). Approve it in the web UI: " + c.mcpLink("/tasks/"+id), true
			}
			if held != "" { // held for a click: never approved from MCP, whatever the setting says
				return "This plan is held for the owner's click (" + held + "). Approve it in the web UI: " + c.mcpLink("/tasks/"+id), true
			}
		}
		code, b := c.mcpLocal(ctx, "POST", "/api/tasks/"+url.PathEscape(id)+"/approve", map[string]any{})
		if code != 200 {
			return "could not approve: " + errText(b), true
		}
		return "Plan approved; the nodes are writing. Poll task_status.", false
	case "get_files":
		id, path := argStr(a, "task_id"), argStr(a, "path")
		t := c.mcpTask(ctx, id)
		if t == nil {
			return "no such task", true
		}
		if c.mcpProjectLost(ctx, t) { // the task's files are the project's (projectlost.go)
			return msgProjectLost, true
		}
		if err := c.restoreTree(ctx, t); err != nil {
			return err.Error(), true
		}
		if path == "" {
			files := listRepo(t.repoDir())
			if len(files) == 0 {
				return "No files yet.", false
			}
			var sb strings.Builder
			for _, f := range files {
				fmt.Fprintf(&sb, "%s (%d bytes)\n", f.Path, f.Bytes)
			}
			fmt.Fprintf(&sb, "\nZip of everything: %s", c.mcpLink("/tasks/"+id))
			return sb.String(), false
		}
		code, b := c.mcpLocal(ctx, "GET", "/api/tasks/"+url.PathEscape(id)+"/file?path="+url.QueryEscape(path), nil)
		if code != 200 {
			return "could not read " + path + ": " + errText(b), true
		}
		if bytes.IndexByte(b, 0) >= 0 {
			return path + " is a binary file; download it from the web UI: " + c.mcpLink("/tasks/"+id), true
		}
		text := string(b)
		if len(text) > 200<<10 {
			text = clipBytes(text, 200<<10) + "\n…(cut at 200 KB)"
		}
		return text, false
	case "start_chat":
		return c.mcpStartChat(ctx, a)
	case "chat_reply":
		return c.mcpChatReply(ctx, a)
	case "send_chat":
		return c.mcpSendChat(ctx, a)
	case "ask_local_model":
		prompt := argStr(a, "prompt")
		if prompt == "" {
			return "prompt is required", true
		}
		// A library model may be loaded for the question, but an agent's request never removes others to make room.
		run, _, err := c.apiAcquire(ctx, argStr(a, "model"), false)
		if err != nil {
			return err.Error(), true
		}
		defer run.release()
		out, err := c.apiInfer(ctx, run, InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: chatBase()}, {Role: "user", Content: prompt}}}, "MCP: ask", nil)
		if err != nil {
			return err.Error(), true
		}
		return out.Text + "\n\n(" + run.model + " on " + c.nodeLabel(run.node) + ")", false
	}
	return "unknown tool " + name, true
}

// mcpCaller is the id of the person a tool call acts for.
func mcpCaller(ctx context.Context) string {
	if u, _ := ctx.Value(userKey{}).(*User); u != nil {
		return u.ID
	}
	return ""
}

// projectIDByName finds a project by id or name among the ones the person can open: a name only somebody
// else uses is no project of theirs, and with one name on two accounts their own is the one meant.
func (c *Controller) projectIDByName(p, uid string) string {
	if pr := c.getProject(p); pr != nil && c.projectAccess(uid, pr) != "" {
		return p
	}
	c.mu.Lock()
	var named []*Project
	for _, pr := range c.projects {
		if strings.EqualFold(pr.Name, p) {
			named = append(named, pr)
		}
	}
	c.mu.Unlock()
	best, rank := "", 0
	for _, pr := range named {
		if r := accessRank[c.projectAccess(uid, pr)]; r > rank {
			best, rank = pr.ID, r
		}
	}
	return best
}

// statusNodes lists every node that is connected, those that can take work first and strongest first, then the others
// (no model, loading, paused) by name; and the names of the nodes that are offline.
func (c *Controller) statusNodes() (online, offline []string) {
	online = c.workerNodes()
	var rest []string
	c.mu.Lock()
	for id, n := range c.nodes {
		switch {
		case c.peekLiveLocked(id).conn == nil:
			offline = append(offline, displayName(n))
		case !slices.Contains(online, id):
			rest = append(rest, id)
		}
	}
	sort.Slice(rest, func(i, j int) bool { return displayName(c.nodes[rest[i]]) < displayName(c.nodes[rest[j]]) })
	c.mu.Unlock()
	sort.Strings(offline)
	return append(online, rest...), offline
}

// clusterStatusFor is cluster_status; with all false the task counts are the person's own (chat tools).
func (c *Controller) clusterStatusFor(uid string, all bool) string {
	var sb strings.Builder
	nodes, offline := c.statusNodes()
	fmt.Fprintf(&sb, "%d node(s) online.\n", len(nodes))
	for _, id := range nodes {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		busy := c.peekLiveLocked(id).reserved > 0
		c.mu.Unlock()
		model, state := "no model loaded", "free"
		if hb != nil && hb.LoadedModel != "" {
			model = hb.LoadedModel
		}
		if busy || (hb != nil && hb.InferenceBusy > 0) {
			state = "busy"
		}
		if hb != nil && hb.LoadedModel != "" && !hb.InferenceRdy {
			state = "loading"
		}
		if hb != nil && hb.Paused {
			state = "paused"
		}
		fmt.Fprintf(&sb, "- %s: %s (%s)\n", c.nodeLabel(id), model, state)
	}
	if len(offline) > 0 {
		fmt.Fprintf(&sb, "Offline: %s.\n", strings.Join(offline, ", "))
	}
	counts := map[string]int{}
	for _, t := range c.tasksFor(uid, all) {
		t.mu.Lock()
		counts[t.Status]++
		t.mu.Unlock()
	}
	var keys []string
	for k := range counts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var parts []string
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%s %d", k, counts[k]))
	}
	if len(parts) == 0 {
		parts = []string{"none"}
	}
	fmt.Fprintf(&sb, "Tasks: %s.", strings.Join(parts, ", "))
	return sb.String()
}

// listTasksFor is list_tasks; with all false only the person's own tasks.
func (c *Controller) listTasksFor(n int, uid string, all bool) string {
	if out := taskList(n, c.tasksFor(uid, all)); out != "" {
		return out
	}
	return "No tasks yet."
}

// listProjectTasks is list_tasks in a project conversation: the person's tasks of that project, and how many
// others there are, which are not listed.
func (c *Controller) listProjectTasks(n int, uid, projectID string) string {
	var mine []*Task
	others := 0
	for _, t := range c.tasksFor(uid, false) {
		t.mu.Lock()
		in := t.ProjectID == projectID
		t.mu.Unlock()
		if in {
			mine = append(mine, t)
		} else {
			others++
		}
	}
	out := taskList(n, mine)
	if out == "" {
		out = "This project has no tasks yet.\n"
	}
	if others > 0 {
		out += fmt.Sprintf("Only this project's tasks are listed. %d more belong elsewhere and are not work of this project; they are on the Tasks page.\n", others)
	}
	return out
}

// taskList is one line for each of the n newest tasks, or "".
func taskList(n int, tasks []*Task) string {
	type row struct {
		id, title, status string
		at                time.Time
	}
	var rows []row
	for _, t := range tasks {
		t.mu.Lock()
		rows = append(rows, row{t.ID, t.Title, t.Status, t.Created})
		t.mu.Unlock()
	}
	sort.Slice(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	var sb strings.Builder
	for i, r := range rows {
		if i >= n {
			break
		}
		fmt.Fprintf(&sb, "%s  %s  %s\n", r.id, r.status, r.title)
	}
	return sb.String()
}

// mcpAnswers reads the answers argument for the waiting questions, or says what is wrong with it: an answer that is left
// out without a word would have the planner decide for itself.
func mcpAnswers(v any, qs []Question) (map[string][]string, string) {
	ans := map[string][]string{}
	if v == nil {
		return ans, ""
	}
	m, ok := v.(map[string]any)
	if !ok {
		return nil, "answers must be an object of question id and answer"
	}
	var ids []string
	for _, q := range qs {
		ids = append(ids, q.ID)
	}
	for _, k := range slices.Sorted(maps.Keys(m)) {
		if !slices.Contains(ids, k) {
			return nil, fmt.Sprintf("no waiting question has the id %q. The ids are: %s", k, strings.Join(ids, ", "))
		}
		list, ok := m[k].([]any)
		if !ok {
			list = []any{m[k]}
		}
		for _, x := range list {
			s, ok := x.(string)
			if !ok {
				return nil, fmt.Sprintf("the answer to %s must be text or a list of texts", k)
			}
			if s != "" {
				ans[k] = append(ans[k], s)
			}
		}
	}
	return ans, ""
}

// taskStatusFor is task_status; with all false another person's task answers "no such task".
func (c *Controller) taskStatusFor(id, uid string, all bool) (string, bool) {
	t := c.getTask(id)
	if t != nil && !all && !owns(uid, t.Owner) {
		t = nil
	}
	if t == nil {
		return "no such task", true
	}
	var sb strings.Builder
	t.mu.Lock()
	defer t.mu.Unlock()
	fmt.Fprintf(&sb, "Task %s: %s\nStatus: %s\n", t.ID, t.Title, t.Status)
	if t.Error != "" {
		fmt.Fprintf(&sb, "Error: %s\n", t.Error)
	}
	if t.Status == "awaiting_answers" {
		for i := len(t.Messages) - 1; i >= 0; i-- {
			if m := t.Messages[i]; m.Kind == "questions" {
				sb.WriteString("The planner asks (answer with answer_task, answers keyed by id):\n")
				for _, q := range m.Questions {
					fmt.Fprintf(&sb, "- [%s] %s", q.ID, q.Question)
					if len(q.Options) > 0 {
						fmt.Fprintf(&sb, " Options: %s", strings.Join(q.Options, " | "))
						if q.Multi {
							sb.WriteString(" (several may be chosen: answer with a list)")
						}
					}
					sb.WriteString("\n")
				}
				break
			}
		}
	}
	if t.Plan != nil {
		fmt.Fprintf(&sb, "Plan: %s\n", firstNonEmpty(t.Plan.Summary, t.Plan.Title))
		for i, s := range t.Plan.Subtasks {
			state := ""
			if i < len(t.Subtasks) && t.Subtasks[i] != nil {
				state = " [" + t.Subtasks[i].Status + "]"
			}
			fmt.Fprintf(&sb, "  %d. %s%s\n", i+1, s.Title, state)
		}
	}
	if t.Status == "awaiting_approval" {
		sb.WriteString("The plan waits for approval (the owner in the web UI, or approve_plan where Outpost's settings let it).\n")
	}
	if t.TestStatus != "" {
		fmt.Fprintf(&sb, "Tests: %s\n", t.TestStatus)
	}
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if m := t.Messages[i]; m.Kind == "result" {
			fmt.Fprintf(&sb, "Result: %s\n", m.Text)
			if len(m.Files) > 0 {
				fmt.Fprintf(&sb, "Files changed: %s\n", strings.Join(m.Files, ", "))
			}
			break
		}
	}
	fmt.Fprintf(&sb, "Web UI: %s", c.mcpLink("/tasks/"+t.ID))
	return sb.String(), false
}

// tasksFor is every task, or only the person's own.
func (c *Controller) tasksFor(uid string, all bool) []*Task {
	ts := c.allTasks()
	if all {
		return ts
	}
	out := ts[:0:0]
	for _, t := range ts {
		if owns(uid, t.Owner) {
			out = append(out, t)
		}
	}
	return out
}

// allTasks copies the task list so each task can be locked without c.mu held.
func (c *Controller) allTasks() []*Task {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := make([]*Task, 0, len(c.tasks))
	for _, t := range c.tasks {
		out = append(out, t)
	}
	return out
}
