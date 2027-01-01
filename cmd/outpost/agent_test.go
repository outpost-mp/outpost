package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// agentTask makes a task with a project folder holding the given files.
func agentTask(t *testing.T, files map[string]string) *Task {
	t.Helper()
	dir := t.TempDir()
	tk := &Task{ID: "t1", dir: dir, Round: 1, Planner: "claude", ClaudeModel: "claude-sonnet-5-5", CapUSD: 10, Title: "demo",
		Plan: &Plan{Title: "demo", Summary: "a demo", TestCommand: "go test ./..."}}
	for p, c := range files {
		full := filepath.Join(tk.repoDir(), filepath.FromSlash(p))
		os.MkdirAll(filepath.Dir(full), 0o755)
		if err := os.WriteFile(full, []byte(c), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return tk
}

func scripted(steps ...*llmResponse) (func(context.Context, llmRequest) (*llmResponse, error), *[]llmRequest) {
	var seen []llmRequest
	var mu sync.Mutex
	i := 0
	return func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, req)
		if i >= len(steps) {
			return &llmResponse{Text: "done"}, nil
		}
		i++
		return steps[i-1], nil
	}, &seen
}

func call(id, name, args string) toolCall { return toolCall{ID: id, Name: name, Args: args} }

func TestAgentToolsReadSearchWrite(t *testing.T) {
	tk := agentTask(t, map[string]string{
		"main.go":       "package main\n\nfunc add(a, b int) int { return a - b }\n",
		"sub/util.go":   "package sub\n// TODO fix\n",
		"sub/binary.go": "x\x00y",
	})
	c := &Controller{}
	step, seen := scripted(
		&llmResponse{Calls: []toolCall{call("a", "list_files", `{}`), call("b", "read_file", `{"path":"main.go"}`)}},
		&llmResponse{Calls: []toolCall{
			call("c", "search", `{"pattern":"TODO|return a"}`),
			call("d", "read_file", `{"path":"main.go","start_line":3,"end_line":3}`),
			call("e", "write_file", `{"path":"main.go","content":"package main\n\nfunc add(a, b int) int { return a + b }"}`),
			call("f", "read_file", `{"path":"../etc/passwd"}`),
			call("g", "nope", `{}`),
			call("h", "run", `{"command":"go test ./..."}`),
			call("i", "read_file", `not json`),
		}},
		&llmResponse{Text: "add subtracted instead of adding; fixed."},
	)
	a := c.newAgent(tk, "", "Fix round 1", "sys", "go", "", []agentTool{toolListFiles, toolReadFile, toolSearch, toolWriteFile, toolRun, toolAskUser})
	a.step = step
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.Calls != 9 || a.Stopped != "" || !strings.Contains(a.Summary, "fixed") {
		t.Fatalf("calls=%d stopped=%q summary=%q", a.Calls, a.Stopped, a.Summary)
	}
	if got, _ := os.ReadFile(filepath.Join(tk.repoDir(), "main.go")); !strings.Contains(string(got), "a + b") || !strings.HasSuffix(string(got), "\n") {
		t.Fatalf("file not written: %q", got)
	}
	if len(a.Written) != 1 || a.Written[0] != "main.go" || len(tk.Touched) != 1 {
		t.Fatalf("written %v touched %v", a.Written, tk.Touched)
	}
	// The undo snapshot of the round exists, like any other write.
	if _, err := os.Stat(filepath.Join(tk.roundDir(1), "orig", "main.go")); err != nil {
		t.Fatalf("no snapshot: %v", err)
	}
	want := map[string]string{
		"a": "main.go (", "b": "return a - b", "c": "sub/util.go:2: // TODO fix", "d": "(lines 3-3 of 4)",
		"e": "wrote main.go", "f": "error:", "g": "error: no such tool", "h": "no node allows commands", "i": "not a JSON object",
	}
	last := (*seen)[2].Msgs
	for _, m := range last {
		if m.Role == "tool" {
			if w, ok := want[m.CallID]; ok && !strings.Contains(m.Text, w) {
				t.Errorf("result %s = %q, want it to contain %q", m.CallID, m.Text, w)
			}
			delete(want, m.CallID)
		}
	}
	if len(want) != 0 {
		t.Errorf("calls without any result: %v", want)
	}
	if len(*seen) != 3 || len((*seen)[0].Tools) != 6 {
		t.Fatalf("requests %d", len(*seen))
	}
}

func TestAgentLimits(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.txt": "x"})
	c := &Controller{}
	n := 0
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile})
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		if strings.HasSuffix(req.Label, "(wrap-up)") {
			if len(req.Tools) != 1 {
				t.Errorf("the wrap-up must keep the tools, so the prompt cache holds: %d", len(req.Tools))
			}
			return &llmResponse{Text: "ran out; found nothing"}, nil
		}
		n++
		return &llmResponse{Calls: []toolCall{call(fmt.Sprint("c", n), "read_file", fmt.Sprintf(`{"path":"a.txt","start_line":%d}`, n))}}, nil
	}
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	if a.Calls != maxAgentCalls || n != maxAgentCalls || !strings.Contains(a.Stopped, "tool calls") || a.Summary != "ran out; found nothing" {
		t.Fatalf("calls=%d n=%d stopped=%q summary=%q", a.Calls, n, a.Stopped, a.Summary)
	}

	// A model that calls a tool although told not to: the call is not run, and its text is not taken for a summary.
	a = c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile})
	a.active = maxAgentTime
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		return &llmResponse{Text: "Let me look.", Calls: []toolCall{call("w", "read_file", `{"path":"a.txt"}`)}}, nil
	}
	if err := a.loop(context.Background()); err != nil || a.Calls != 0 || a.Summary != "Stopped: it ran for 20 minutes." {
		t.Fatalf("err=%v calls=%d summary=%q", err, a.Calls, a.Summary)
	}

	// The time limit counts active time.
	a = c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile})
	a.active = maxAgentTime
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		return &llmResponse{Text: "wrap"}, nil
	}
	if err := a.loop(context.Background()); err != nil || a.Calls != 0 || !strings.Contains(a.Stopped, "20 minutes") {
		t.Fatalf("err=%v stopped=%q", err, a.Stopped)
	}
}

// Small models get stuck on one call: they are told once, then stopped. A changed file starts the count again.
func TestAgentStopsRepeatingItself(t *testing.T) {
	tk := agentTask(t, map[string]string{"a.txt": "x"})
	read := call("c", "read_file", `{"path":"a.txt"}`)
	write := func(s string) toolCall { return call("c", "write_file", `{"path":"a.txt","content":"`+s+`"}`) }
	for _, tc := range []struct {
		calls   []toolCall
		want    int
		stopped bool
	}{
		{[]toolCall{read, read, read, read}, 3, true},
		{[]toolCall{read, read, write("y"), read, read}, 5, false},
	} {
		a := (&Controller{}).newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile, toolWriteFile})
		i := 0
		a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
			if strings.HasSuffix(req.Label, "(wrap-up)") || i == len(tc.calls) {
				return &llmResponse{Text: "done"}, nil
			}
			i++
			return &llmResponse{Calls: tc.calls[i-1 : i]}, nil
		}
		if err := a.loop(context.Background()); err != nil {
			t.Fatal(err)
		}
		if a.Calls != tc.want || (a.Stopped != "") != tc.stopped {
			t.Errorf("%d calls, stopped %q; want %d calls", a.Calls, a.Stopped, tc.want)
		}
		if !strings.Contains(a.msgs[4].Text, "already made exactly this call") || strings.Contains(a.msgs[2].Text, "already made") {
			t.Errorf("the second call should carry the note, the first not: %q %q", a.msgs[2].Text, a.msgs[4].Text)
		}
	}
}

func TestAgentToolsUnsupported(t *testing.T) {
	tk := agentTask(t, nil)
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolReadFile})
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		return nil, fmt.Errorf("llama-server 500 Internal Server Error: tools param requires --jinja flag")
	}
	if err := a.loop(context.Background()); err != errAgentUnsupported {
		t.Fatalf("got %v", err)
	}
	for _, s := range []string{"OpenRouter 404: No endpoints found that support tool use", "Claude API 400: tools are not supported"} {
		if !toolsUnsupported(fmt.Errorf("%s", s)) {
			t.Errorf("should be unsupported: %s", s)
		}
	}
	if toolsUnsupported(fmt.Errorf("Claude API 401: invalid x-api-key")) || toolsUnsupported(nil) {
		t.Error("an auth error is not an unsupported-tools error")
	}
}

func TestAgentAskUser(t *testing.T) {
	tk := agentTask(t, nil)
	tk.Subtasks = []*SubtaskState{{ID: "t1", Status: "running"}}
	c := &Controller{}
	step, seen := scripted(
		&llmResponse{Calls: []toolCall{call("q", "ask_user", `{"question":"Which database?","options":["SQLite","Postgres"]}`)}},
		&llmResponse{Text: "using SQLite"},
	)
	a := c.newAgent(tk, "", "Investigate", "sys", "go", "t1", []agentTool{toolAskUser})
	a.step = step
	done := make(chan error, 1)
	go func() { done <- a.loop(context.Background()) }()

	var id string
	deadline := time.Now().Add(testPatience)
	for id == "" && time.Now().Before(deadline) {
		tk.mu.Lock()
		for _, m := range tk.Messages {
			if m.Kind == "agent_question" && m.Pending {
				id = m.ID
			}
		}
		waiting := tk.Subtasks[0].Waiting
		tk.mu.Unlock()
		if id != "" && !waiting {
			t.Fatal("subtask should be marked waiting")
		}
		time.Sleep(10 * time.Millisecond)
	}
	if id == "" {
		t.Fatal("no question was posted")
	}
	// the project chat is told of the question on its own time and marks it so (askTold): read under the lock
	tk.mu.Lock()
	needs := tk.hasPendingAsk() && tk.summaryLocked().NeedsYou
	tk.mu.Unlock()
	if !needs {
		t.Fatal("a pending question should need the user")
	}
	select {
	case <-done:
		t.Fatal("the agent must wait for the answer")
	case <-time.After(50 * time.Millisecond):
	}
	if err := tk.deliverAnswer("nope", "x"); err == nil {
		t.Fatal("unknown question accepted")
	}
	if err := tk.deliverAnswer(id, "SQLite"); err != nil {
		t.Fatal(err)
	}
	if err := tk.deliverAnswer(id, "again"); err == nil {
		t.Fatal("a question can be answered once")
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	tk.mu.Lock() // askTold may still be on its way
	pending, waiting := tk.hasPendingAsk(), tk.Subtasks[0].Waiting
	tk.mu.Unlock()
	if a.Summary != "using SQLite" || pending || waiting {
		t.Fatalf("summary=%q pending=%v waiting=%v", a.Summary, pending, waiting)
	}
	res := (*seen)[1].Msgs[2]
	if res.Role != "tool" || !strings.Contains(res.Text, "SQLite") {
		t.Fatalf("answer not passed back: %+v", res)
	}

	// Cancelling while waiting ends the agent.
	ctx, cancel := context.WithCancel(context.Background())
	step2, _ := scripted(&llmResponse{Calls: []toolCall{call("q", "ask_user", `{"question":"x?"}`)}})
	b := c.newAgent(tk, "", "Investigate", "sys", "go", "", []agentTool{toolAskUser})
	b.step = step2
	go func() { time.Sleep(50 * time.Millisecond); cancel() }()
	if err := b.loop(ctx); err != errCancelled {
		t.Fatalf("got %v", err)
	}
}

func TestCompactMsgs(t *testing.T) {
	big := strings.Repeat("x", 5000)
	msgs := []agentMsg{{Role: "user", Text: "task"}}
	for i := 0; i < 5; i++ {
		msgs = append(msgs, agentMsg{Role: "assistant", Calls: []toolCall{call(fmt.Sprint(i), "read_file", `{}`)}}, agentMsg{Role: "tool", CallID: fmt.Sprint(i), Text: big})
	}
	compactMsgs(msgs, 12000)
	if msgs[2].Text == big || msgs[len(msgs)-1].Text != big {
		t.Fatalf("oldest output should be dropped and the newest kept: %q", msgs[2].Text)
	}
	if msgs[0].Text != "task" {
		t.Fatal("the task prompt must stay")
	}
}

// A local model reads everything after a changed message again, so the turn after a compaction must fit as it is.
func TestCompactMsgsLeavesRoom(t *testing.T) {
	var msgs []agentMsg
	add := func() {
		msgs = append(msgs, agentMsg{Role: "assistant"}, agentMsg{Role: "tool", Text: strings.Repeat("x", 5000)})
	}
	msgs = append(msgs, agentMsg{Role: "user", Text: "task"})
	for range 5 {
		add()
	}
	if !compactMsgs(msgs, 16000) {
		t.Fatal("nothing was dropped")
	}
	if add(); compactMsgs(msgs, 16000) {
		t.Fatal("one turn later it dropped more")
	}
}

func TestPlanInvestigateSubtask(t *testing.T) {
	p := &Plan{Subtasks: []PlanSubtask{
		{ID: "i1", Title: "find it", Kind: " Investigate ", Instructions: "dig"},
		{ID: "t1", Title: "fix", Files: []string{"a.go"}, DependsOn: []string{"i1"}, Kind: "weird"},
	}}
	if err := validatePlan(p); err != nil {
		t.Fatal(err)
	}
	if p.Subtasks[0].Kind != "investigate" || p.Subtasks[1].Kind != "" {
		t.Fatalf("kinds %q %q", p.Subtasks[0].Kind, p.Subtasks[1].Kind)
	}
	bad := &Plan{Subtasks: []PlanSubtask{{ID: "t1", Title: "x"}}}
	if validatePlan(bad) == nil {
		t.Fatal("a write subtask without files must be refused")
	}
}

func TestDependencyReports(t *testing.T) {
	tk := agentTask(t, nil)
	tk.Subtasks = []*SubtaskState{{ID: "i1", Report: "the bug is in parse()"}, {ID: "t2"}}
	c := &Controller{}
	got := c.dependencyReports(tk, PlanSubtask{DependsOn: []string{"i1", "t2"}})
	if !strings.Contains(got, "the bug is in parse()") || strings.Contains(got, "t2") {
		t.Fatalf("got %q", got)
	}
	if c.dependencyReports(tk, PlanSubtask{DependsOn: []string{"t2"}}) != "" {
		t.Fatal("no report, no text")
	}
}

// ---------- backends ----------

func TestClaudeToolUse(t *testing.T) {
	var bodies []map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		bodies = append(bodies, b)
		w.Write([]byte(`{"content":[{"type":"text","text":"looking"},{"type":"tool_use","id":"toolu_1","name":"read_file","input":{"path":"a.go"}},{"type":"tool_use","id":"toolu_2","name":"search","input":{"pattern":"x"}}],"usage":{"input_tokens":100,"output_tokens":20}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	resp, err := callClaude(context.Background(), "k", "claude-sonnet-5-5", llmRequest{
		System: "s", MaxTokens: 100, Tools: []agentTool{toolReadFile, toolSearch},
		Msgs: []agentMsg{
			{Role: "user", Text: "go"},
			{Role: "assistant", Text: "ok", Calls: []toolCall{call("toolu_0", "list_files", `{}`), call("toolu_9", "search", `{"pattern":"y"}`)}},
			{Role: "tool", CallID: "toolu_0", Text: "a.go"},
			{Role: "tool", CallID: "toolu_9", Text: "no matches"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Calls) != 2 || resp.Calls[0].ID != "toolu_1" || resp.Calls[0].Name != "read_file" || !strings.Contains(resp.Calls[0].Args, "a.go") || resp.Text != "looking" {
		t.Fatalf("parsed %+v", resp)
	}
	b := bodies[0]
	tools := b["tools"].([]any)
	if len(tools) != 2 || tools[0].(map[string]any)["input_schema"] == nil {
		t.Fatalf("tools %v", tools)
	}
	msgs := b["messages"].([]any)
	if len(msgs) != 3 {
		t.Fatalf("want user, assistant, one user turn with both results; got %d messages", len(msgs))
	}
	results := msgs[2].(map[string]any)["content"].([]any)
	if len(results) != 2 || results[0].(map[string]any)["type"] != "tool_result" || results[1].(map[string]any)["tool_use_id"] != "toolu_9" {
		t.Fatalf("results %v", results)
	}
	if results[1].(map[string]any)["cache_control"] == nil {
		t.Error("the last block should be cached")
	}
	asst := msgs[1].(map[string]any)["content"].([]any)
	if len(asst) != 3 || asst[1].(map[string]any)["type"] != "tool_use" || asst[1].(map[string]any)["input"] == nil {
		t.Fatalf("assistant blocks %v", asst)
	}
}

func TestOpenRouterToolUse(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&body)
		w.Write([]byte(`{"model":"v/m","choices":[{"message":{"content":null,"tool_calls":[{"id":"c1","type":"function","function":{"name":"read_file","arguments":"{\"path\":\"a.go\"}"}}]}}],"usage":{"prompt_tokens":10,"completion_tokens":5,"cost":0.001}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_OPENROUTER_URL", srv.URL)
	resp, err := callOpenRouter(context.Background(), "k", "v/m", llmRequest{System: "s", MaxTokens: 100, Tools: []agentTool{toolReadFile},
		Msgs: []agentMsg{{Role: "user", Text: "go"}, {Role: "assistant", Calls: []toolCall{call("c0", "list_files", `{}`)}}, {Role: "tool", CallID: "c0", Text: "a.go"}}})
	if err != nil {
		t.Fatal(err)
	}
	if len(resp.Calls) != 1 || resp.Calls[0].ID != "c1" || resp.Calls[0].Args != `{"path":"a.go"}` {
		t.Fatalf("calls %+v", resp.Calls)
	}
	msgs := body["messages"].([]any)
	if len(msgs) != 4 || msgs[2].(map[string]any)["tool_calls"] == nil || msgs[3].(map[string]any)["tool_call_id"] != "c0" {
		t.Fatalf("messages %v", msgs)
	}
	if body["tools"].([]any)[0].(map[string]any)["type"] != "function" {
		t.Fatalf("tools %v", body["tools"])
	}
}

// fakeLlamaServer streams tool calls the way llama-server does: the name and
// id first, the arguments in pieces.
func fakeLlamaServer(t *testing.T, got *map[string]any) *httptest.Server {
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(got)
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s) }
		send(`{"choices":[{"delta":{"role":"assistant","content":null,"tool_calls":[{"index":0,"id":"call_a","type":"function","function":{"name":"read_file","arguments":""}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"{\"path\":"}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"arguments":"\"a.go\"}"}}]}}]}`)
		send(`{"choices":[{"delta":{"tool_calls":[{"index":1,"id":"call_b","type":"function","function":{"name":"search","arguments":"{\"pattern\":\"x\"}"}}]}}]}`)
		send(`{"choices":[{"delta":{},"finish_reason":"tool_calls"}],"usage":{"prompt_tokens":50,"completion_tokens":12}}`)
		send(`[DONE]`)
	}))
}

func TestLlamaChatToolCalls(t *testing.T) {
	var got map[string]any
	srv := fakeLlamaServer(t, &got)
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	l := newLlamaMgr(nil)
	l.srv, l.ready, l.port, l.model = fakeChild(), true, port, "m"

	spec := InferenceSpec{
		Messages: []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "go"},
			{Role: "assistant", ToolCalls: wireCalls([]toolCall{call("call_0", "list_files", `{}`)})}, {Role: "tool", ToolCallID: "call_0", Content: "a.go"}},
		Tools: toolDefs([]agentTool{toolReadFile, toolSearch}),
	}
	out, e := l.chatT(context.Background(), spec, func(bool, string) {}, nil, nil)
	if e != nil {
		t.Fatal(e)
	}
	calls := fromWireCalls(out.ToolCalls)
	if len(calls) != 2 || calls[0].ID != "call_a" || calls[0].Name != "read_file" || calls[0].Args != `{"path":"a.go"}` || calls[1].Name != "search" {
		t.Fatalf("calls %+v", calls)
	}
	if out.FinishReason != "tool_calls" || out.OutputTokens != 12 || out.Text != "" {
		t.Fatalf("out %+v", out)
	}
	if tools, _ := got["tools"].([]any); len(tools) != 2 {
		t.Fatalf("tools not forwarded: %v", got["tools"])
	}
	msgs := got["messages"].([]any)
	if msgs[2].(map[string]any)["tool_calls"] == nil || msgs[3].(map[string]any)["tool_call_id"] != "call_0" {
		t.Fatalf("messages %v", msgs)
	}

	// A plain request carries no tools and returns no calls.
	got = nil
	if _, e := l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil); e != nil {
		t.Fatal(e)
	}
	if _, has := got["tools"]; has {
		t.Fatal("tools sent on a plain request")
	}
}

func TestJinjaFlag(t *testing.T) {
	if hasJinjaArg([]string{"-ngl", "99"}) || !hasJinjaArg([]string{"--jinja"}) || !hasJinjaArg([]string{"--no-jinja"}) {
		t.Fatal("hasJinjaArg")
	}
}

// ---------- the fixer end to end against a stub Claude ----------

func TestAgentFixWithClaude(t *testing.T) {
	var mu sync.Mutex
	var reqs []map[string]any
	replies := []string{
		`{"content":[{"type":"tool_use","id":"u1","name":"read_file","input":{"path":"calc.go"}}],"usage":{"input_tokens":1000,"output_tokens":50}}`,
		`{"content":[{"type":"tool_use","id":"u2","name":"write_file","input":{"path":"calc.go","content":"package calc\n\nfunc Add(a, b int) int { return a + b }\n"}}],"usage":{"input_tokens":1200,"output_tokens":60}}`,
		`{"content":[{"type":"text","text":"Add subtracted; now it adds."}],"usage":{"input_tokens":1300,"output_tokens":20}}`,
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var b map[string]any
		json.NewDecoder(r.Body).Decode(&b)
		mu.Lock()
		defer mu.Unlock()
		reqs = append(reqs, b)
		i := len(reqs) - 1
		if i >= len(replies) {
			i = len(replies) - 1
		}
		w.Write([]byte(replies[i]))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)

	c := &Controller{dataDir: t.TempDir()}
	enc, err := c.encrypt("sk-test")
	if err != nil {
		t.Fatal(err)
	}
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	tk := agentTask(t, map[string]string{"calc.go": "package calc\n\nfunc Add(a, b int) int { return a - b }\n"})
	tk.Prompt = "Add takes two numbers and returns their sum."
	changed, err := c.agentFix(context.Background(), tk, tk.Plan, "go test ./...", "--- FAIL: TestAdd\n    got -1 want 5", []string{"round 1 changed calc.go"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(changed) != 1 || changed[0] != "calc.go" {
		t.Fatalf("changed %v", changed)
	}
	if got, _ := os.ReadFile(filepath.Join(tk.repoDir(), "calc.go")); !strings.Contains(string(got), "a + b") {
		t.Fatalf("not fixed: %s", got)
	}
	if len(reqs) != 3 || reqs[0]["tools"] == nil {
		t.Fatalf("requests %d", len(reqs))
	}
	first := reqs[0]["messages"].([]any)[0].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{"go test ./...", "got -1 want 5", "round 1 changed calc.go", "calc.go (", tk.Prompt} {
		if !strings.Contains(first, want) {
			t.Errorf("prompt lacks %q", want)
		}
	}
	if tk.ClaudeCalls != 3 || tk.CostUSD <= 0 {
		t.Fatalf("cost not counted: calls=%d cost=%v", tk.ClaudeCalls, tk.CostUSD)
	}

	// The same stub that rejects tools makes agentFix report it, so the caller can fall back.
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		w.Write([]byte(`{"error":{"message":"tools are not supported by this model"}}`))
	}))
	defer bad.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", bad.URL)
	if _, err := c.agentFix(context.Background(), tk, tk.Plan, "go test", "fail", nil, 0); err != errAgentUnsupported {
		t.Fatalf("got %v", err)
	}
}

func TestAgentFixFileBlocksFallback(t *testing.T) {
	// A model that ignores the tools and answers with file blocks still fixes.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Write([]byte(`{"content":[{"type":"text","text":"<<<FILE calc.go>>>\npackage calc\n<<<END>>>"}],"usage":{"input_tokens":10,"output_tokens":5}}`))
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_ANTHROPIC_URL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	enc, _ := c.encrypt("sk-test")
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = enc
	tk := agentTask(t, map[string]string{"calc.go": "old"})
	changed, err := c.agentFix(context.Background(), tk, tk.Plan, "go test", "fail", nil, 0)
	if err != nil || len(changed) != 1 {
		t.Fatalf("changed %v err %v", changed, err)
	}
	if got, _ := os.ReadFile(filepath.Join(tk.repoDir(), "calc.go")); !strings.HasPrefix(string(got), "package calc") {
		t.Fatalf("got %q", got)
	}
}

// A thinking model's reasoning is streamed to the live pane but is not part of the answer.
func TestLlamaChatStreamsReasoning(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		send := func(s string) { fmt.Fprintf(w, "data: %s\n\n", s) }
		send(`{"choices":[{"delta":{"reasoning_content":"checking "}}]}`)
		send(`{"choices":[{"delta":{"reasoning_content":"the file"}}]}`)
		send(`{"choices":[{"delta":{"content":"<<<OK>>>"},"finish_reason":"stop"}]}`)
		send(`[DONE]`)
	}))
	defer srv.Close()
	var port int
	fmt.Sscanf(srv.URL, "http://127.0.0.1:%d", &port)
	l := newLlamaMgr(nil)
	l.srv, l.ready, l.port, l.model = fakeChild(), true, port, "m"
	var live string
	out, e := l.chatT(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "review"}}}, func(_ bool, s string) { live += s }, nil, nil)
	if e != nil {
		t.Fatal(e)
	}
	if live != "checking the file<<<OK>>>" || out.Text != "<<<OK>>>" {
		t.Fatalf("live %q text %q", live, out.Text)
	}
}

const parseErrText = `llama-server 500 Internal Server Error: Failed to parse tool call arguments as JSON: [json.exception.parse_error.101] parse error at line 1, column 6307: syntax error while parsing value - invalid string: missing closing quote`

func TestAgentAsksAgainForADroppedToolCall(t *testing.T) {
	tk := agentTask(t, nil)
	a := (&Controller{}).newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolWriteFile})
	n := 0
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		switch n++; n {
		case 1: // as it reached the controller from a node before this was cut short
			return nil, errf("inference_failed", false, "model server: Invalid diff: now finding less tool calls!\n  Previous (1):\n    - name: 'write_file', args: '{'")
		case 2:
			return &llmResponse{Calls: []toolCall{call("a", "write_file", `{"path":"x.py","content":"a = 1"}`)}}, nil
		}
		return &llmResponse{Text: "done"}, nil
	}
	if err := a.loop(context.Background()); err != nil || n != 3 || len(a.Written) != 1 {
		t.Fatalf("%v after %d steps, wrote %v", err, n, a.Written)
	}
}

func TestAgentRetriesCutOffToolCall(t *testing.T) {
	tk := agentTask(t, nil)
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolWriteFile, toolAppendFile})
	n := 0
	var lastMsgs []agentMsg
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		n++
		lastMsgs = req.Msgs
		switch n {
		case 1:
			return nil, fmt.Errorf("%s", parseErrText)
		case 2:
			return &llmResponse{Calls: []toolCall{call("a", "write_file", `{"path":"x.py","content":"a = 1"}`)}}, nil
		case 3:
			return &llmResponse{Calls: []toolCall{call("b", "append_file", `{"path":"x.py","content":"b = 2\n"}`)}}, nil
		}
		return &llmResponse{Text: "done"}, nil
	}
	if err := a.loop(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(tk.repoDir(), "x.py"))
	if string(got) != "a = 1\nb = 2\n" {
		t.Fatalf("file = %q", got)
	}
	found := false
	for _, m := range lastMsgs {
		found = found || (m.Role == "user" && strings.Contains(m.Text, "cut off"))
	}
	if !found {
		t.Error("the model was not told its call was cut off")
	}
}

func TestAgentGivesUpOnRepeatedCutOff(t *testing.T) {
	tk := agentTask(t, nil)
	c := &Controller{}
	a := c.newAgent(tk, "", "Fix", "sys", "go", "", []agentTool{toolWriteFile})
	n := 0
	a.step = func(ctx context.Context, req llmRequest) (*llmResponse, error) {
		n++
		return nil, fmt.Errorf("%s", parseErrText)
	}
	err := a.loop(context.Background())
	if !errors.Is(err, errAgentToolParse) || n != maxToolParseRetries+1 {
		t.Fatalf("err=%v steps=%d", err, n)
	}
	if toolsUnsupported(fmt.Errorf("%s", parseErrText)) || !toolCallParseError(fmt.Errorf("%s", parseErrText)) {
		t.Error("misclassified the parse error")
	}
}

// A scheduled (unattended) task never waits for an answer: the agent is told
// to decide itself, so the run cannot hang and block the schedule.
func TestAgentAskUserUnattended(t *testing.T) {
	tk := agentTask(t, nil)
	tk.Unattended = true
	tk.Subtasks = []*SubtaskState{{ID: "t1", Status: "running"}}
	c := &Controller{}
	step, seen := scripted(
		&llmResponse{Calls: []toolCall{call("q", "ask_user", `{"question":"Which database?"}`)}},
		&llmResponse{Text: "picked SQLite"},
	)
	a := c.newAgent(tk, "", "Investigate", "sys", "go", "t1", []agentTool{toolAskUser})
	a.step = step
	done := make(chan error, 1)
	go func() { done <- a.loop(context.Background()) }()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(testPatience):
		t.Fatal("an unattended agent must not wait for an answer")
	}
	if tk.hasPendingAsk() || tk.Subtasks[0].Waiting {
		t.Fatal("no question should be left pending")
	}
	for _, m := range tk.Messages {
		if m.Kind == "agent_question" {
			t.Fatal("no question should be posted in an unattended task")
		}
	}
	res := (*seen)[1].Msgs[2]
	if res.Role != "tool" || !strings.Contains(res.Text, "Decide yourself") {
		t.Fatalf("agent not told to decide: %+v", res)
	}
}
