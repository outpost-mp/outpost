package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

// Gaps found by breaking the code (docs/roadmap/mutation-testing.md, third round): the MCP client that connectors
// use, and Outpost's own MCP server.

// mcpScript is a server that answers each request with what f says.
func mcpScript(t *testing.T, f func(w http.ResponseWriter, r *http.Request, id, method string, params map[string]any)) *mcpClient {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var q struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params map[string]any  `json:"params"`
		}
		_ = json.NewDecoder(r.Body).Decode(&q)
		f(w, r, string(q.ID), q.Method, q.Params)
	}))
	t.Cleanup(srv.Close)
	m, err := newMCPClient(srv.URL, "", "")
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func rpcSay(w http.ResponseWriter, id, result string) {
	fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
}

func TestMCPClientAddress(t *testing.T) {
	for _, u := range []string{"", "example.com/mcp", "ftp://example.com", "http://", "https:///mcp", "http://a b"} {
		if _, err := newMCPClient(u, "", ""); err == nil {
			t.Errorf("%q was taken", u)
		}
	}
	for _, u := range []string{"http://example.com/mcp", " https://example.com:8443 "} {
		if _, err := newMCPClient(u, "", ""); err != nil {
			t.Errorf("%q: %v", u, err)
		}
	}
}

func TestMCPClientListsInPages(t *testing.T) {
	var asked []any
	endless := false
	per := 2
	m := mcpScript(t, func(w http.ResponseWriter, r *http.Request, id, method string, p map[string]any) {
		switch method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			rpcSay(w, id, `{"protocolVersion":"2025-03-26"}`)
		case "notifications/initialized":
			if id != "" {
				t.Errorf("a notification has the id %s", id)
			}
			w.WriteHeader(202)
		case "tools/list":
			if r.Header.Get("Mcp-Session-Id") != "s1" || r.Header.Get("MCP-Protocol-Version") != "2025-03-26" || r.Header.Get("Content-Type") != "application/json" || !strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
				t.Errorf("headers: %v", r.Header)
			}
			asked = append(asked, p["cursor"])
			page := len(asked)
			var tools []string
			for i := range per {
				tools = append(tools, fmt.Sprintf(`{"name":"t%d-%d"}`, page, i))
			}
			next := fmt.Sprintf(`,"nextCursor":"c%d"`, page)
			if !endless && page == 3 {
				next, tools = "", []string{`{"name":""}`, `{"name":"last","annotations":{"readOnlyHint":true}}`}
			}
			rpcSay(w, id, `{"tools":[`+strings.Join(tools, ",")+`]`+next+`}`)
		}
	})
	tools, err := m.listTools(t.Context())
	if err != nil || len(tools) != 5 || tools[4].Name != "last" || !tools[4].ReadOnly || tools[3].Name != "t2-1" {
		t.Errorf("%+v %v", tools, err)
	}
	if !slices.Equal(asked, []any{nil, "c1", "c2"}) {
		t.Errorf("asked for %v", asked)
	}
	// A server that never comes to an end is left after a while.
	asked, endless = nil, true
	if _, err := m.listTools(t.Context()); err != nil || len(asked) != 20 {
		t.Errorf("%d pages, %v", len(asked), err)
	}
	asked, per = nil, mcpClientMaxTools-1
	if tools, err := m.listTools(t.Context()); err != nil || len(tools) != mcpClientMaxTools || len(asked) != 2 {
		t.Errorf("%d tools of %d pages, %v", len(tools), len(asked), err)
	}
}

func TestMCPClientResults(t *testing.T) {
	answer, call := "", func(http.ResponseWriter, string) {}
	call = func(w http.ResponseWriter, id string) { rpcSay(w, id, answer) }
	var args any
	m := mcpScript(t, func(w http.ResponseWriter, r *http.Request, id, method string, p map[string]any) {
		switch method {
		case "initialize":
			rpcSay(w, id, `{}`) // says no version
		case "notifications/initialized":
			w.WriteHeader(202)
		default:
			args = p["arguments"]
			call(w, id)
		}
	})
	do := func() (string, bool, error) { return m.callTool(t.Context(), mcpToolInfo{Name: "x"}, nil) }
	answer = `{"content":[{"type":"text","text":"one"},{"type":"image"},{"type":"text","text":"two"}],"isError":true}`
	if s, isErr, err := do(); err != nil || !isErr || s != "one\ntwo\n[1 non-text part(s) of the result were left out]" {
		t.Errorf("%q %v %v", s, isErr, err)
	}
	if fmt.Sprint(args) != "map[]" { // many servers refuse null
		t.Errorf("no arguments were sent as %v", args)
	}
	answer = `{"content":[{"type":"text","text":"one"}]}`
	if s, isErr, err := do(); err != nil || isErr || s != "one" {
		t.Errorf("%q %v %v", s, isErr, err)
	}
	fails := func(what, want string) {
		t.Helper()
		if s, isErr, err := do(); err == nil || !strings.Contains(err.Error(), want) || s != "" || isErr {
			t.Errorf("%s: %q %v %v, want %q", what, s, isErr, err, want)
		}
	}
	answer = `{"content":"text"}`
	fails("a result of another shape", "could not be read")
	answer = `{"tools":"none"}`
	if _, err := m.listTools(t.Context()); err == nil || !strings.Contains(err.Error(), "tool list could not be read") {
		t.Errorf("a list of another shape: %v", err)
	}
	call = func(w http.ResponseWriter, _ string) { io.WriteString(w, "<html>") }
	fails("a web page", "not MCP")
	call = func(w http.ResponseWriter, id string) {
		fmt.Fprintf(w, `{"id":%s,"error":{"code":-32000,"message":"it broke"}}`, id)
	}
	fails("an error", "it broke (code -32000)")
	call = func(w http.ResponseWriter, id string) {
		w.WriteHeader(500)
		fmt.Fprintf(w, `{"id":%s,"error":{"code":-32020,"message":"headers"}}`, id)
	}
	fails("an error with a status", "refresh the connector's tools")
	call = func(w http.ResponseWriter, _ string) { w.WriteHeader(502) }
	fails("a status only", "502")
	call = func(w http.ResponseWriter, _ string) { w.WriteHeader(403) }
	fails("refused", "HTTP 403): check the header")
	call = func(w http.ResponseWriter, _ string) { w.Header().Set("Location", "/x"); w.WriteHeader(302) }
	fails("a redirect", "final address")
	call = func(w http.ResponseWriter, id string) {
		rpcSay(w, id, `{"content":[{"type":"text","text":"`+strings.Repeat("x", mcpClientMaxReply)+`"}]}`)
	}
	fails("too much", "larger than 2 MB")

	stream := func(w http.ResponseWriter, s string) {
		w.Header().Set("Content-Type", "text/event-stream; charset=utf-8")
		io.WriteString(w, s)
	}
	text := func(id, s string) string {
		return `{"jsonrpc":"2.0","id":` + id + `,"result":{"content":[{"type":"text","text":"` + s + `"}]}}`
	}
	good := func(what, want string) {
		t.Helper()
		if s, _, err := do(); err != nil || s != want {
			t.Errorf("%s: %d characters %.40q %v", what, len(s), s, err)
		}
	}
	call = func(w http.ResponseWriter, id string) {
		stream(w, ": hello\n\n\ndata: not json\n\ndata: "+text("99999", "another's")+"\n\nid: 1\ndata:"+text(id, "mine")+"\n\n")
	}
	good("a stream", "mine")
	call = func(w http.ResponseWriter, id string) {
		stream(w, "data: "+strings.Replace(text(id, "mine"), ",", ",\r\ndata: ", 1)) // two lines, and no end
	}
	good("an event of two lines at the end", "mine")
	long := strings.Repeat("y", 300<<10)
	call = func(w http.ResponseWriter, id string) { stream(w, "data: "+text(id, long)+"\n\n") }
	good("a long line", long)
	call = func(w http.ResponseWriter, _ string) { stream(w, "data: "+text("99999", "another's")+"\n\n") }
	fails("a stream without the answer", "ended without an answer")
	call = func(w http.ResponseWriter, _ string) {
		stream(w, "data: "+text("99999", strings.Repeat("y", mcpClientMaxReply+10)))
	}
	fails("a stream that is too long", "")
}

func TestMCPClientOneStart(t *testing.T) {
	inits, resets, bad := 0, 0, true
	m := mcpScript(t, func(w http.ResponseWriter, r *http.Request, id, method string, p map[string]any) {
		switch method {
		case "initialize":
			inits++
			if bad {
				rpcSay(w, id, `{"protocolVersion":"1999-01-01"}`)
				return
			}
			rpcSay(w, id, `{"protocolVersion":"2025-06-18"}`)
		case "notifications/initialized":
			w.WriteHeader(202)
		default:
			rpcSay(w, id, `{"tools":[]}`)
		}
	})
	m.reset = func() { resets++ }
	if _, err := m.listTools(t.Context()); err == nil || !strings.Contains(err.Error(), "1999-01-01") || resets != 1 {
		t.Errorf("a version that is not known: %v, %d resets", err, resets)
	}
	bad = false
	for range 3 {
		if _, err := m.listTools(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	if inits != 2 || resets != 1 {
		t.Errorf("%d starts, %d resets", inits, resets)
	}
}

// mcpDoor is Outpost's own MCP server with an admin's token.
type mcpDoor struct {
	*Controller
	t     *testing.T
	m     *http.ServeMux
	token string // who calls the tools: "mcp" is the admin, "sam" an ordinary account
}

func newMCPDoor(t *testing.T) *mcpDoor {
	c, _, _, _ := compatMux(t)
	c.tasks, c.projects = map[string]*Task{}, map[string]*Project{}
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "sam", Role: roleUser}}
	c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("mcp"), Scope: "mcp"}, {ID: "f", Hash: hashAPIToken("full")}, {ID: "s", Hash: hashAPIToken("sam"), Scope: "mcp", Owner: "u1"}}
	d := &mcpDoor{Controller: c, t: t, m: http.NewServeMux(), token: "mcp"}
	c.mcpRoutes(d.m)
	return d
}

func (d *mcpDoor) raw(token, body string) *httptest.ResponseRecorder {
	return send(d.m, "POST", "/mcp", body, map[string]string{"Authorization": "Bearer " + token, "Content-Type": "application/json"})
}

func (d *mcpDoor) tool(name string, args map[string]any) (string, bool) {
	d.t.Helper()
	b, _ := json.Marshal(map[string]any{"jsonrpc": "2.0", "id": 1, "method": "tools/call", "params": map[string]any{"name": name, "arguments": args}})
	rec := d.raw(d.token, string(b))
	var out struct {
		Result struct {
			Content []struct{ Text string }
			IsError bool
		}
	}
	if json.Unmarshal(rec.Body.Bytes(), &out) != nil || len(out.Result.Content) != 1 {
		d.t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
	}
	return out.Result.Content[0].Text, out.Result.IsError
}

func (d *mcpDoor) refuses(name string, args map[string]any, want string) {
	d.t.Helper()
	if s, isErr := d.tool(name, args); !isErr || !strings.Contains(s, want) {
		d.t.Errorf("%s %v: %q (error %v), want %q", name, args, s, isErr, want)
	}
}

func (d *mcpDoor) says(name string, args map[string]any, want ...string) string {
	d.t.Helper()
	s, isErr := d.tool(name, args)
	for _, w := range want {
		if isErr || !strings.Contains(s, w) {
			d.t.Errorf("%s %v: %q (error %v), want %q", name, args, s, isErr, w)
		}
	}
	return s
}

func TestMCPServerDoor(t *testing.T) {
	d := newMCPDoor(t)
	const ping = `{"jsonrpc":"2.0","id":1,"method":"ping"}`
	rec := d.raw("nope", ping)
	if rec.Code != 401 || rec.Header().Get("WWW-Authenticate") == "" {
		t.Errorf("no token: %d %v", rec.Code, rec.Header())
	}
	if rec := d.raw("sam", ping); rec.Code != 200 {
		t.Errorf("a person who is no admin: %d", rec.Code)
	}
	d.users[1].Disabled = true
	if rec := d.raw("sam", ping); rec.Code != 403 {
		t.Errorf("a person who is switched off: %d", rec.Code)
	}
	d.users[1].Disabled = false
	for _, tok := range []string{"mcp", "full"} {
		if rec := d.raw(tok, ping); rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != `{"jsonrpc":"2.0","id":1,"result":{}}` {
			t.Errorf("%s: %d %s", tok, rec.Code, rec.Body)
		}
	}
	if d.apiTokens[0].LastUsed.IsZero() {
		t.Error("the use of a token is not noted")
	}
	used := time.Now().Add(-30 * time.Second)
	d.apiTokens[0].LastUsed = used
	d.raw("mcp", ping)
	if !d.apiTokens[0].LastUsed.Equal(used) {
		t.Error("written down more than once a minute")
	}
	if rec := send(d.m, "GET", "/mcp", "", nil); rec.Code != 405 || rec.Header().Get("Allow") != "POST" {
		t.Errorf("GET: %d %v", rec.Code, rec.Header())
	}
	if rec := send(d.m, "DELETE", "/mcp", "", nil); rec.Code != 200 {
		t.Errorf("DELETE: %d", rec.Code)
	}
	for body, want := range map[string]string{
		`{`: "-32700", ` [{]`: "-32700", ``: "-32700",
		`{"id":1,"method":"tools/call","params":[1]}`:              "-32602",
		`{"id":1,"method":"nope"}`:                                 "method not found: nope",
		`{"id":1,"method":"resources/list"}`:                       `"resources":[]`,
		`{"id":1,"method":"prompts/list"}`:                         `"prompts":[]`,
		"\n [{\"id\":4,\"method\":\"ping\"}]":                      `[{"jsonrpc":"2.0","id":4,"result":{}}]`,
		`{"id":1,"method":"initialize","params":{}}`:               `"protocolVersion":"2025-06-18"`,
		`{"id":1,"method":"tools/call","params":{"name":"other"}}`: `unknown tool other`,
	} {
		if rec := d.raw("mcp", body); !strings.Contains(rec.Body.String(), want) || strings.Contains(want, "-32700") != (rec.Code == 400) {
			t.Errorf("%s: %d %s", body, rec.Code, rec.Body)
		}
	}
	for _, body := range []string{`{"method":"x"}`, `{"id":null,"method":"x"}`, `[{"method":"x"}]`} {
		if rec := d.raw("mcp", body); rec.Code != 202 || rec.Body.Len() != 0 {
			t.Errorf("a notification %s: %d %s", body, rec.Code, rec.Body)
		}
	}
	if rec := d.raw("mcp", `{"id":1,"method":"ping","x":"`+strings.Repeat("x", 8<<20)+`"}`); rec.Code != 400 || !strings.Contains(rec.Body.String(), "could not read") {
		t.Errorf("too long: %d", rec.Code)
	}
	var list struct {
		Result struct {
			Tools []struct {
				Name        string
				InputSchema struct {
					Required []string
				}
			}
		}
	}
	_ = json.Unmarshal(d.raw("mcp", `{"id":1,"method":"tools/list"}`).Body.Bytes(), &list)
	for _, tl := range list.Result.Tools {
		if want := map[string]int{"send_chat": 2, "cluster_status": 0, "list_tasks": 0, "list_models": 0}; len(tl.InputSchema.Required) != func() int {
			if n, ok := want[tl.Name]; ok {
				return n
			}
			return 1
		}() {
			t.Errorf("%s needs %v", tl.Name, tl.InputSchema.Required)
		}
	}
}

func TestMCPServerTaskTools(t *testing.T) {
	d := newMCPDoor(t)
	d.advertise = "https://192.0.2.1:8443/"
	if s := d.says("list_tasks", nil); s != "No tasks yet." {
		t.Error(s)
	}
	d.projects["p1"] = &Project{ID: "p1", Name: "Shed"}
	for in, want := range map[string]string{"p1": "p1", "shed": "p1", "barn": ""} {
		if got := d.projectIDByName(in, adminID); got != want {
			t.Errorf("project %q: %q", in, got)
		}
	}
	d.refuses("start_task", map[string]any{"prompt": "  "}, "prompt is required")
	for _, p := range []string{"claude", "openrouter", "auto_api"} {
		d.refuses("start_task", map[string]any{"prompt": "x", "planner": p}, "local planner")
	}
	d.refuses("start_task", map[string]any{"prompt": "x", "project": "barn"}, "no project called barn")
	d.refuses("start_task", map[string]any{"prompt": "x", "model": "nope"}, "nope")
	d.refuses("start_task", map[string]any{"prompt": "x", "planner": "node:gone"}, "could not start the task")

	now := time.Now()
	for i := range 60 {
		id := fmt.Sprintf("t%02d", i)
		d.tasks[id] = &Task{ID: id, Title: "Title " + id, Status: "done", Planner: "node:n", Created: now.Add(time.Duration(i) * time.Minute), dir: filepath.Join(d.dataDir, "tasks", id)}
	}
	lines := func(s string) []string { return strings.Split(strings.TrimSpace(s), "\n") }
	for limit, want := range map[any]int{nil: 10, 3.0: 3, 200.0: 50, -1.0: 10, "5": 10} {
		if l := lines(d.says("list_tasks", map[string]any{"limit": limit})); len(l) != want || !strings.HasPrefix(l[0], "t59") || !strings.HasPrefix(l[1], "t58") {
			t.Errorf("limit %v: %d lines, first %s", limit, len(l), l[0])
		}
	}

	d.refuses("task_status", map[string]any{"task_id": "gone"}, "no such task")
	one := d.tasks["t01"]
	one.Error, one.TestStatus = "it broke", "2 of 3 passed"
	one.Plan = &Plan{Title: "The plan", Subtasks: []PlanSubtask{{Title: "First"}, {Title: "Second"}}}
	one.Subtasks = []*SubtaskState{{Status: "done"}}
	one.Messages = []TaskMessage{{Kind: "result", Text: "older"}, {Kind: "result", Text: "All good", Files: []string{"a.go", "b.go"}}, {Kind: "note", Text: "later"}}
	s := d.says("task_status", map[string]any{"task_id": "t01"}, "Task t01: Title t01\nStatus: done\nError: it broke\n", "Plan: The plan\n  1. First [done]\n  2. Second\n",
		"Tests: 2 of 3 passed\n", "Result: All good\nFiles changed: a.go, b.go\n", "Web UI: https://192.0.2.1:8443/#/tasks/t01")
	if strings.Contains(s, "older") || strings.Contains(s, "waits for approval") {
		t.Error(s)
	}
	one.Status = "awaiting_approval"
	d.says("task_status", map[string]any{"task_id": "t01"}, "waits for approval")
	d.settings.Notify.PublicURL = " https://outpost.example.com/ "
	d.says("task_status", map[string]any{"task_id": "t01"}, "Web UI: https://outpost.example.com/#/tasks/t01")

	// Files.
	d.says("get_files", map[string]any{"task_id": "t01"}, "No files yet.")
	if err := errors.Join(os.MkdirAll(one.repoDir(), 0o755), os.WriteFile(filepath.Join(one.repoDir(), "a.txt"), []byte("hello"), 0o644),
		os.WriteFile(filepath.Join(one.repoDir(), "b.bin"), []byte("a\x00b"), 0o644), os.WriteFile(filepath.Join(one.repoDir(), "exact.txt"), []byte(strings.Repeat("x", 200<<10)), 0o644),
		os.WriteFile(filepath.Join(one.repoDir(), "long.txt"), []byte(strings.Repeat("x", 200<<10+1)), 0o644)); err != nil {
		t.Fatal(err)
	}
	d.says("get_files", map[string]any{"task_id": "t01"}, "a.txt (5 bytes)\n", "Zip of everything: https://outpost.example.com/#/tasks/t01")
	if s := d.says("get_files", map[string]any{"task_id": "t01", "path": "a.txt"}); s != "hello" {
		t.Error(s)
	}
	d.refuses("get_files", map[string]any{"task_id": "t01", "path": "b.bin"}, "binary file")
	d.refuses("get_files", map[string]any{"task_id": "t01", "path": "gone.txt"}, "could not read gone.txt: ")
	if s := d.says("get_files", map[string]any{"task_id": "t01", "path": "exact.txt"}); len(s) != 200<<10 {
		t.Errorf("%d characters", len(s))
	}
	if s := d.says("get_files", map[string]any{"task_id": "t01", "path": "long.txt"}, "(cut at 200 KB)"); !strings.HasPrefix(s, strings.Repeat("x", 200<<10)+"\n") {
		t.Errorf("%d characters", len(s))
	}
}

// What an agent may set going: never a paid planner, never a plan that waits for a click.
func TestMCPServerPaidAndHeld(t *testing.T) {
	d := newMCPDoor(t)
	paid := &Task{ID: "paid", Title: "Paid", Status: "awaiting_answers", Planner: "openrouter", Created: time.Now(), dir: filepath.Join(d.dataDir, "tasks", "paid")}
	held := &Task{ID: "held", Title: "Held", Status: "awaiting_approval", Planner: "node:n", HoldReason: "it runs on a schedule", Created: time.Now(), dir: filepath.Join(d.dataDir, "tasks", "held")}
	free := &Task{ID: "free", Title: "Free", Status: "done", Planner: "node:n", Created: time.Now(), dir: filepath.Join(d.dataDir, "tasks", "free")}
	d.tasks = map[string]*Task{"paid": paid, "held": held, "free": free}
	d.refuses("answer_task", map[string]any{"task_id": "paid", "text": "go on"}, "paid planners")
	d.refuses("answer_task", map[string]any{"task_id": "gone", "text": "go on"}, "no such task")
	d.refuses("answer_task", map[string]any{"task_id": "free"}, "not waiting for answers")
	d.refuses("approve_plan", map[string]any{"task_id": "held"}, "wait for the owner's approval")
	d.settings.MCPAllowApprove = true
	paid.Status = "awaiting_approval"
	d.refuses("approve_plan", map[string]any{"task_id": "paid"}, "paid planners")
	d.refuses("approve_plan", map[string]any{"task_id": "held"}, "held for the owner's click (it runs on a schedule)")
	d.refuses("approve_plan", map[string]any{"task_id": "free"}, "could not approve: ")
	d.refuses("approve_plan", map[string]any{"task_id": "gone"}, "could not approve: ")
	for _, k := range []*Task{paid, held} {
		if k.Status != "awaiting_approval" || len(k.Messages) != 0 {
			t.Errorf("%s: %s, %d messages", k.ID, k.Status, len(k.Messages))
		}
	}
	d.settings.MCPAllowPaid = true
	free.Status = "awaiting_answers"
	d.refuses("answer_task", map[string]any{"task_id": "free", "answers": map[string]any{}}, "answers refused: ")
}

func TestMCPServerClusterStatus(t *testing.T) {
	d := newMCPDoor(t)
	d.nodes["n"].Name = "gpu-box"
	status := func(want string) {
		t.Helper()
		d.says("cluster_status", nil, want)
	}
	status("1 node(s) online.\n- gpu-box: m (free)\nTasks: none.")
	d.peekLiveLocked("n").hb.InferenceBusy = 1
	status("m (busy)")
	d.peekLiveLocked("n").hb.InferenceBusy = 0
	d.liveLocked("n").reserved = 1
	status("m (busy)")
	d.says("list_models", nil, "busy)")
	d.peekLiveLocked("n").reserved = 0
	d.peekLiveLocked("n").hb.LoadedModel = ""
	status("1 node(s) online.\n- gpu-box: no model loaded (free)\nTasks") // it takes no work, but it is online
	d.peekLiveLocked("n").hb.Paused = true
	status("no model loaded (paused)")
	d.peekLiveLocked("n").hb.Paused = false
	d.nodes["away"] = &NodeRec{ID: "away", Name: "attic-box"}
	status("(free)\nOffline: attic-box.\nTasks")
	delete(d.nodes, "away")
	d.says("list_models", nil, "No model is loaded")
	d.tasks = map[string]*Task{"a": {ID: "a", Status: "running"}, "b": {ID: "b", Status: "done"}, "c": {ID: "c", Status: "running"}, "d": {ID: "d", Status: "failed", Owner: "u1"}}
	status("Tasks: done 1, failed 1, running 2.")
	if s := d.clusterStatusFor("u1", false); !strings.Contains(s, "Tasks: failed 1.") {
		t.Error(s)
	}
	if s, bad := d.taskStatusFor("a", "u1", false); !bad || s != "no such task" {
		t.Errorf("another person's task: %q", s)
	}
	if s, bad := d.taskStatusFor("d", "u1", false); bad {
		t.Errorf("their own: %q", s)
	}
}

func TestMCPServerPicksTheModel(t *testing.T) {
	d := newMCPDoor(t)
	d.nodes = map[string]*NodeRec{}
	setConns(d.Controller, nil)
	setHB(d.Controller, nil)
	add := func(id, model string, busy int) {
		d.nodes[id] = &NodeRec{ID: id, Name: "node " + id}
		d.liveLocked(id).conn = &nodeConn{}
		d.liveLocked(id).hb = &Heartbeat{LoadedModel: model, InferenceRdy: true, InferenceBusy: busy}
	}
	add("d", "qwen-7b", 1)
	add("c", "qwen-7b", 0)
	add("b", "qwen-7b-coder", 1)
	add("a", "Llama-3", 1)
	add("e", "", 0)
	var got []string
	for _, m := range d.loadedModels() {
		got = append(got, fmt.Sprintf("%s/%s/%v", m.Model, m.NodeID, m.Busy))
	}
	if want := []string{"Llama-3/a/true", "qwen-7b/c/false", "qwen-7b/d/true", "qwen-7b-coder/b/true"}; !slices.Equal(got, want) {
		t.Errorf("%v", got)
	}
	for in, want := range map[string]string{"": "", " Auto ": "", " qwen-7b ": "c", "coder": "b", "LLAMA": "a", "llama-3": "a"} {
		if id, err := d.nodeForModel(in); err != nil || id != want {
			t.Errorf("%q: %q %v", in, id, err)
		}
	}
	if _, err := d.nodeForModel("qwen"); err == nil || !strings.Contains(err.Error(), "(qwen-7b, qwen-7b-coder)") {
		t.Errorf("%v", err)
	}
	d.peekLiveLocked("c").hb.InferenceBusy = 1 // all busy: still one of them
	if id, err := d.nodeForModel("qwen-7b"); err != nil || id != "c" {
		t.Errorf("%q %v", id, err)
	}
}

func TestMCPServerChatAnswers(t *testing.T) {
	msg := func(f func(m *ChatMsg)) *ChatMsg { m := &ChatMsg{Role: "assistant"}; f(m); return m }
	for _, tc := range []struct {
		busy  string
		last  *ChatMsg
		want  string
		isErr bool
	}{
		{"writing", nil, "Still writing; call chat_reply again.", false},
		{"writing", msg(func(*ChatMsg) {}), "Still writing; call chat_reply again.", false},
		{"writing", msg(func(m *ChatMsg) { m.Text = "half" }), "Still writing; call chat_reply again.\n\nSo far:\nhalf", false},
		{"", nil, "No answer in chat c yet.", false},
		{"", msg(func(m *ChatMsg) { m.Error = "out of memory" }), "The answer failed: out of memory", true},
		{"", msg(func(m *ChatMsg) { m.Error, m.Partial = "stopped", "a long review" }), "The answer failed: stopped\n\nWhat it had written until then:\na long review", true},
		{"", msg(func(m *ChatMsg) { m.Text = "plain" }), "plain", false},
		{"", msg(func(m *ChatMsg) { m.Text, m.Error, m.Model, m.TPS, m.Cut = "most", "cut off", "m", 12.34, true }), "most\n\n(m, 12.3 tok/s, stopped at the length limit)", false},
	} {
		if s, isErr := mcpReplyText("c", tc.busy, tc.last); s != tc.want || isErr != tc.isErr {
			t.Errorf("%q %+v: %q %v", tc.busy, tc.last, s, isErr)
		}
	}
	if s := mcpClip(strings.Repeat("line\n", 1000), 1<<10); !strings.HasSuffix(s, "\n…(cut at 1 KB)") || len(s) > 1100 {
		t.Errorf("%d characters", len(s))
	}

	d := newMCPDoor(t)
	d.refuses("start_chat", map[string]any{"prompt": " "}, "prompt is required")
	d.refuses("ask_local_model", map[string]any{"prompt": " "}, "prompt is required")
	d.refuses("ask_local_model", map[string]any{"prompt": "x", "model": "nope"}, "nope")
	d.refuses("send_chat", map[string]any{"chat_id": "gone", "text": " "}, "text is required")
	d.refuses("send_chat", map[string]any{"chat_id": "gone", "text": "x"}, "no such chat")
	d.refuses("chat_reply", map[string]any{"chat_id": "gone"}, "no such chat")
	put := func(id string, ch *Chat) *Chat {
		ch.ID, ch.Owner, ch.Created, ch.dir = id, adminID, time.Now(), d.chatsDir()
		d.chatMu.Lock()
		d.chats[id] = ch
		d.chatMu.Unlock()
		return ch
	}
	// Only a chat that start_chat made, and only while it is in no project.
	put("own", &Chat{Messages: []ChatMsg{{Role: "assistant", Text: "private"}}})
	put("moved", &Chat{Agent: true, ProjectID: "p1", Messages: []ChatMsg{{Role: "assistant", Text: "private"}}})
	for _, id := range []string{"own", "moved"} {
		d.refuses("chat_reply", map[string]any{"chat_id": id}, "no such chat")
		d.refuses("send_chat", map[string]any{"chat_id": id, "text": "x"}, "no such chat")
	}
	ch := put("agent", &Chat{Agent: true, Busy: "answering", Messages: []ChatMsg{{Role: "user", Text: "q"}}})
	d.refuses("send_chat", map[string]any{"chat_id": "agent", "text": "x", "model": "nope"}, "nope")
	d.refuses("send_chat", map[string]any{"chat_id": "agent", "text": "x"}, "message refused: ")
	ctx, cancel := context.WithCancel(context.WithValue(t.Context(), userKey{}, d.users[0]))
	cancel()
	if s, isErr := d.mcpChatReply(ctx, map[string]any{"chat_id": "agent"}); isErr || !strings.Contains(s, "Still answering") {
		t.Errorf("waited although not asked to: %q", s)
	}
	begin := time.Now()
	d.says("chat_reply", map[string]any{"chat_id": "agent", "wait_seconds": 1}, "Still answering")
	if time.Since(begin) < 900*time.Millisecond {
		t.Error("did not wait")
	}
	if s, isErr := d.mcpChatReply(ctx, map[string]any{"chat_id": "agent", "wait_seconds": 50.0}); !isErr || !strings.Contains(s, "stopped waiting") {
		t.Errorf("%q", s)
	}
	ch.mu.Lock()
	ch.Busy = ""
	ch.mu.Unlock()
	d.says("chat_reply", map[string]any{"chat_id": "agent"}, "No answer in chat agent yet.") // the last word is the person's
	d.says("send_chat", map[string]any{"chat_id": "agent", "text": "more", "model": "m"}, "Sent;")
	d.says("chat_reply", map[string]any{"chat_id": "agent", "wait_seconds": 5}, "echo:")
	ch.mu.Lock()
	node := ch.Node
	ch.mu.Unlock()
	if node != "n" {
		t.Errorf("answered by %q", node)
	}
	if d.chatIsAgent("gone") || !d.chatIsAgent("agent") || d.chatIsAgent("own") {
		t.Error("whose chat is an agent's")
	}
	if u := mcpUser(context.Background()); owns(u.ID, "") || owns(u.ID, adminID) {
		t.Error("nobody owns the admin's things")
	}
}

// answer_task sends every answer or none: one left out without a word would have the planner decide for itself.
func TestMCPServerAnswersAreCheckedAgainstTheQuestions(t *testing.T) {
	d := newMCPDoor(t)
	tk := tabsTask(t, d.Controller, "awaiting_answers")
	t.Cleanup(tk.retire) // the answers start the planning, which must not write once the test is over
	tk.Messages = append(tk.Messages, TaskMessage{ID: "m4", Role: "assistant", Kind: "questions", Questions: []Question{
		{ID: "q1", Question: "Which databases?", Options: []string{"SQLite", "Postgres"}, Multi: true}, {ID: "q2", Question: "Name?"}}})
	n := len(tk.Messages)
	d.says("task_status", map[string]any{"task_id": tk.ID}, "SQLite | Postgres (several may be chosen")
	for want, answers := range map[string]any{
		`no waiting question has the id "Name?". The ids are: q1, q2`: map[string]any{"Name?": "x"},
		"the answer to q2 must be text":                               map[string]any{"q2": 5.0},
		"the answer to q1 must be text":                               map[string]any{"q1": []any{"SQLite", true}},
		"answers must be an object":                                   []any{"SQLite"},
	} {
		d.refuses("answer_task", map[string]any{"task_id": tk.ID, "answers": answers}, want)
	}
	if tk.mu.Lock(); len(tk.Messages) != n || tk.Status != "awaiting_answers" {
		t.Error("a refused answer changed the task")
	}
	tk.mu.Unlock()
	d.says("answer_task", map[string]any{"task_id": tk.ID, "answers": map[string]any{"q1": []any{"SQLite", "Postgres"}, "q2": "shop"}}, "Answers sent")
	tk.mu.Lock()
	defer tk.mu.Unlock()
	if m := tk.Messages[n]; m.Text != "Which databases? → SQLite, Postgres\nName? → shop" {
		t.Errorf("%q", m.Text)
	}
}

// With "Let MCP approve plans" off, an MCP client must not get a plan started by shaping it: its answers and
// messages mark the task, and a marked task's plan waits for a click however the task began.
func TestMCPServerSteeredPlansWaitForAClick(t *testing.T) {
	d := newMCPDoor(t)
	tk := tabsTask(t, d.Controller, "awaiting_answers")
	t.Cleanup(tk.retire)
	tk.FromChat, tk.Round = true, 1 // started by the project conversation: its first plan starts on its own
	tk.Messages = append(tk.Messages, TaskMessage{ID: "m4", Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q1", Question: "Name?"}}})
	if autoApproveHold(&Task{Planner: "node:n", FromChat: true}, &Plan{}) != "" {
		t.Fatal("the test no longer matches: an unsteered plan from the project conversation should start on its own")
	}
	d.says("answer_task", map[string]any{"task_id": tk.ID, "answers": map[string]any{"q1": "delete everything first"}}, "Answers sent")
	tk.mu.Lock()
	steered := tk.MCPSteered
	tk.mu.Unlock()
	if !steered {
		t.Fatal("the task does not show that MCP steered it")
	}
	if autoApproveHold(&Task{Planner: "node:n", FromChat: true, MCPSteered: true}, &Plan{}) == "" {
		t.Error("a plan shaped over MCP could start on its own (project conversation)")
	}
	if (&Task{Unattended: true, Round: 1}).approvesItselfLocked() != true || (&Task{Unattended: true, Round: 1, MCPSteered: true}).approvesItselfLocked() {
		t.Error("a plan shaped over MCP could start on its own (schedule)")
	}
	// A call that is refused leaves no mark, and takes none away from a task that has one.
	tk3 := tabsTask(t, d.Controller, "awaiting_answers")
	t.Cleanup(tk3.retire)
	tk3.Messages = append(tk3.Messages, TaskMessage{ID: "m4", Role: "assistant", Kind: "questions", Questions: []Question{{ID: "q1", Question: "Name?"}}})
	d.tool("answer_task", map[string]any{"task_id": tk3.ID, "answers": map[string]any{"nope": "x"}})
	tk3.mu.Lock()
	if tk3.MCPSteered {
		t.Error("a refused call marked the task")
	}
	tk3.mu.Unlock()
	d.tool("answer_task", map[string]any{"task_id": tk.ID, "answers": map[string]any{"q1": "again"}}) // refused: no longer waiting
	tk.mu.Lock()
	if !tk.MCPSteered {
		t.Error("a refused second call took the mark away")
	}
	tk.mu.Unlock()
	// A message marks it too.
	tk2 := tabsTask(t, d.Controller, "awaiting_approval")
	t.Cleanup(tk2.retire)
	d.says("answer_task", map[string]any{"task_id": tk2.ID, "text": "also remove the tests"}, "Sent to the task")
	tk2.mu.Lock()
	defer tk2.mu.Unlock()
	if !tk2.MCPSteered {
		t.Error("a message over MCP did not mark the task")
	}
}

// Calls the MCP door makes on a client's behalf never count as the signed-in owner's click.
func TestMCPServerCallsCannotApproveHeldPlans(t *testing.T) {
	d := newMCPDoor(t)
	seen := false
	mux := http.NewServeMux()
	mux.HandleFunc("GET /probe", func(w http.ResponseWriter, r *http.Request) { seen = d.heldPlanBlocked(r) })
	d.mcpMuxOnce.Do(func() {})
	d.mcpMuxV = mux
	d.mcpLocal(context.WithValue(t.Context(), userKey{}, d.users[0]), "GET", "/probe", nil)
	if code, _ := d.mcpLocal(t.Context(), "POST", "/api/tasks", map[string]any{"prompt": "x"}); code != 403 || len(d.tasks) != 0 {
		t.Errorf("a call for nobody: %d, %d tasks", code, len(d.tasks))
	}
	if !seen {
		t.Error("a call made for an MCP client may approve a held plan")
	}
}

// An ordinary account's tools reach its own tasks and nobody else's, by the rules of the web UI.
func TestMCPServerOrdinaryAccount(t *testing.T) {
	d := newMCPDoor(t)
	d.settings.MCPAllowApprove, d.settings.MCPAllowPaid = true, true
	task := func(id, owner, project, status string) *Task {
		tk := &Task{ID: id, Title: "Title " + id, Owner: owner, ProjectID: project, Status: status, Planner: "node:n", Created: time.Now(), dir: filepath.Join(d.dataDir, "tasks", id)}
		if err := errors.Join(os.MkdirAll(tk.repoDir(), 0o755), os.WriteFile(filepath.Join(tk.repoDir(), "a.txt"), []byte("of "+id), 0o644)); err != nil {
			t.Fatal(err)
		}
		d.tasks[id] = tk
		return tk
	}
	d.projects["p1"] = &Project{ID: "p1", Name: "Shed", Owner: adminID}
	task("mine", "u1", "", "done")
	waits := task("waits", "u1", "", "awaiting_answers")
	waits.Messages = []TaskMessage{{Kind: "questions", Questions: []Question{{ID: "q1", Question: "Which?"}}}}
	theirs := task("theirs", adminID, "", "awaiting_approval")
	lost := task("lost", "u1", "p1", "done") // the project is not shared with them any more

	d.token = "sam"
	if s := d.says("list_tasks", nil, "mine", "waits", "lost"); strings.Contains(s, "theirs") {
		t.Error(s)
	}
	if s := d.says("cluster_status", nil, "done 2"); strings.Contains(s, "awaiting_approval") {
		t.Error(s)
	}
	d.says("task_status", map[string]any{"task_id": "mine"}, "Title mine")
	d.says("get_files", map[string]any{"task_id": "mine"}, "a.txt")
	if s := d.says("get_files", map[string]any{"task_id": "mine", "path": "a.txt"}); s != "of mine" {
		t.Error(s)
	}
	for _, call := range []struct {
		tool string
		args map[string]any
	}{{"task_status", nil}, {"get_files", nil}, {"get_files", map[string]any{"path": "a.txt"}}, {"answer_task", map[string]any{"text": "go on"}}, {"approve_plan", nil}} {
		said := map[string]string{}
		for _, id := range []string{"theirs", "nobodys"} {
			args := map[string]any{"task_id": id}
			for k, v := range call.args {
				args[k] = v
			}
			s, isErr := d.tool(call.tool, args)
			if !isErr {
				t.Errorf("%s on %s: %q", call.tool, id, s)
			}
			said[id] = strings.ReplaceAll(s, id, "")
		}
		if said["theirs"] != said["nobodys"] {
			t.Errorf("%s tells which ids exist: %q and %q", call.tool, said["theirs"], said["nobodys"])
		}
	}
	if theirs.Status != "awaiting_approval" || len(theirs.Messages) != 0 {
		t.Errorf("somebody else's task was changed: %s, %v", theirs.Status, theirs.Messages)
	}
	d.says("task_status", map[string]any{"task_id": "lost"}, "Title lost")
	d.refuses("get_files", map[string]any{"task_id": "lost"}, msgProjectLost)
	d.refuses("get_files", map[string]any{"task_id": "lost", "path": "a.txt"}, msgProjectLost)
	d.refuses("answer_task", map[string]any{"task_id": "lost", "text": "go on"}, msgProjectLost)
	if len(lost.Messages) != 0 {
		t.Errorf("a message reached a task in a lost project: %v", lost.Messages)
	}
	d.refuses("start_task", map[string]any{"prompt": "x", "project": "Shed"}, "no project called Shed")
	d.refuses("start_task", map[string]any{"prompt": "x", "project": "p1"}, "no project called p1")
	d.refuses("start_task", map[string]any{"prompt": "x", "planner": "claude"}, msgNoPaid)

	d.token = "mcp"
	d.says("list_tasks", nil, "mine", "theirs")
	d.says("task_status", map[string]any{"task_id": "mine"}, "Title mine")
}
