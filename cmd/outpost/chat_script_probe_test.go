package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

// A probe with a real model, not a test of the code: does a local model answer better, or with less of its
// context, when it may write a script (chat_script.go)? It runs only when OUTPOST_SCRIPT_PROBE_URL names a
// llama-server started with --jinja (e.g. http://127.0.0.1:8080), and prints one line per run plus a table:
//
//	OUTPOST_SCRIPT_PROBE_URL=http://127.0.0.1:8080 go test ./cmd/outpost -run TestScriptProbe -v -timeout 0
//
// OUTPOST_SCRIPT_PROBE_RUNS sets the repeats (default 2), OUTPOST_SCRIPT_PROBE_CTX the context (default 8192),
// OUTPOST_SCRIPT_PROBE_THINK=1 leaves thinking on. The tools are a made-up issue tracker served over MCP,
// so the calls take the real connector path.

type probeIssue struct {
	Number   int      `json:"number"`
	Title    string   `json:"title"`
	State    string   `json:"state"`
	Labels   []string `json:"labels"`
	Assignee string   `json:"assignee"`
	Body     string   `json:"body,omitempty"`
	LastBy   string   `json:"last_comment_by,omitempty"`
}

func probeIssues() []probeIssue {
	people := []string{"maria", "deshawn", "yuki", "olga"}
	titles := []string{"Export fails on Safari", "Login page flickers", "Sync job stalls overnight", "Dark mode contrast too low", "Upload progress bar jumps",
		"Search ignores accents", "Password reset mail is slow", "Table header overlaps on phones", "Webhook retries never stop", "CSV import drops last row",
		"Session ends too early", "Avatar upload rejects PNG", "Report totals are off by one", "Tooltip stays after click", "Backup restore needs a restart",
		"API returns 500 on empty filter", "Notifications arrive twice", "Calendar shows wrong week", "Font fallback looks odd", "Rate limit message unclear"}
	assignee := strings.Fields("maria deshawn maria yuki maria olga olga maria yuki deshawn yuki deshawn maria deshawn maria yuki deshawn olga maria olga")
	filler := "Steps to reproduce are in the first comment. We saw this on two machines and on the staging server after the last update. " +
		"The logs show nothing unusual before the problem starts, and a restart clears it for a while. Several customers asked about it this week. "
	var out []probeIssue
	for i, t := range titles {
		n := i + 1
		is := probeIssue{Number: n, Title: t, State: "open", Labels: []string{"bug"}, Assignee: assignee[i], LastBy: people[(i*3+1)%len(people)]}
		if n%3 == 0 {
			is.State = "closed"
		}
		if n%4 == 0 {
			is.Labels = []string{"ui"}
		}
		cause := "The cause is not known yet."
		if n == 3 || n == 7 || n == 9 || n == 11 || n == 16 {
			cause = "It looks like a timeout in the gateway: the request is cut after 30 seconds."
		}
		is.Body = strings.Repeat(filler, 5) + cause + " " + strings.Repeat(filler, 3)
		out = append(out, is)
	}
	return out
}

// probeTracker serves list_issues and get_issue over MCP.
func probeTracker(t *testing.T) *httptest.Server {
	issues := probeIssues()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
			Params struct {
				Name string         `json:"name"`
				Args map[string]any `json:"arguments"`
			} `json:"params"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		reply := func(result any) {
			w.Header().Set("Content-Type", "application/json")
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
		}
		text := func(v any) {
			b, _ := json.Marshal(v)
			reply(map[string]any{"content": []any{map[string]any{"type": "text", "text": string(b)}}})
		}
		switch req.Method {
		case "initialize":
			w.Header().Set("Mcp-Session-Id", "s1")
			reply(map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}})
		case "notifications/initialized":
			w.WriteHeader(202)
		case "tools/list":
			ro := map[string]any{"readOnlyHint": true}
			reply(map[string]any{"tools": []any{
				map[string]any{"name": "list_issues", "description": "Lists every issue as JSON: number, title, state (open or closed), labels, assignee. No descriptions.", "annotations": ro,
					"inputSchema": map[string]any{"type": "object", "properties": map[string]any{}}},
				map[string]any{"name": "get_issue", "description": "Returns one issue as JSON with its full description (body) and last_comment_by.", "annotations": ro,
					"inputSchema": map[string]any{"type": "object", "required": []string{"number"}, "properties": map[string]any{"number": map[string]any{"type": "integer", "description": "the issue number"}}}},
			}})
		case "tools/call":
			switch req.Params.Name {
			case "list_issues":
				short := make([]probeIssue, len(issues))
				for i, is := range issues {
					is.Body, is.LastBy = "", ""
					short[i] = is
				}
				text(short)
			case "get_issue":
				n := 0
				switch v := req.Params.Args["number"].(type) {
				case float64:
					n = int(v)
				case string:
					n, _ = strconv.Atoi(v)
				}
				if n < 1 || n > len(issues) {
					text(map[string]any{"error": "no such issue"})
					return
				}
				text(issues[n-1])
			}
		}
	}))
	t.Cleanup(srv.Close)
	return srv
}

type probeCase struct {
	name, ask string
	ok        func(answer string) bool
}

func probeNumbers(s string) []int {
	var out []int
	seen := map[int]bool{}
	for _, m := range regexp.MustCompile(`\d+`).FindAllString(s, -1) {
		if n, _ := strconv.Atoi(m); n >= 1 && n <= 20 && !seen[n] {
			seen[n] = true
			out = append(out, n)
		}
	}
	sort.Ints(out)
	return out
}

func probeCases() []probeCase {
	issues := probeIssues()
	var timeouts []int
	perOpen := map[string]int{}
	for _, is := range issues {
		if is.State == "open" && strings.Contains(is.Body, "timeout") {
			timeouts = append(timeouts, is.Number)
		}
		if is.State == "open" {
			perOpen[is.Assignee]++
		}
	}
	top, topN := "", 0
	for p, n := range perOpen {
		if n > topN {
			top, topN = p, n
		}
	}
	for p, n := range perOpen {
		if n == topN && p != top {
			panic("probe data has a tie")
		}
	}
	return []probeCase{
		{"loop", "In the issue tracker, which of the issues numbered 1 to 12 that are still open mention a timeout in their description? Give just their numbers.",
			func(a string) bool {
				// the answer may repeat "1 to 12" from the question, so 1 and 12 (neither is right) are not held against it
				got := map[int]bool{}
				for _, n := range probeNumbers(a) {
					got[n] = true
				}
				for n := 2; n <= 20; n++ {
					if n == 12 {
						continue
					}
					if want := n <= 12 && slices.Contains(timeouts, n); got[n] != want {
						return false
					}
				}
				return true
			}},
		{"count", "In the issue tracker, who has the most open issues assigned, and how many?",
			func(a string) bool {
				return strings.Contains(strings.ToLower(a), top) && regexp.MustCompile(`\b`+strconv.Itoa(topN)+`\b`).MatchString(a)
			}},
		{"single", "What is the title of issue 7 in the issue tracker?",
			func(a string) bool { return strings.Contains(a, issues[6].Title) }},
		{"chain", "In the issue tracker, find the issue titled \"Webhook retries never stop\" and tell me who commented on it last.",
			func(a string) bool { return strings.Contains(strings.ToLower(a), issues[8].LastBy) }},
	}
}

// probeInfer sends one request to llama-server the way a node does (OpenAI chat completions with tools).
func probeInfer(base string, think bool, stat *probeStat) inferFn {
	return func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		type wireMsg struct {
			Role       string         `json:"role"`
			Content    string         `json:"content"`
			ToolCalls  []WireToolCall `json:"tool_calls,omitempty"`
			ToolCallID string         `json:"tool_call_id,omitempty"`
		}
		var msgs []wireMsg
		for _, m := range spec.Messages {
			msgs = append(msgs, wireMsg{m.Role, m.Content, m.ToolCalls, m.ToolCallID})
		}
		body := map[string]any{"messages": msgs, "max_tokens": spec.Params.MaxTokens, "temperature": 0.7, "top_p": 0.8, "top_k": 20, "cache_prompt": true}
		if think {
			body["temperature"], body["top_p"] = 0.6, 0.95
		} else {
			body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		}
		if len(spec.Tools) > 0 {
			body["tools"] = spec.Tools
		}
		b, _ := json.Marshal(body)
		req, _ := http.NewRequestWithContext(ctx, "POST", base+"/v1/chat/completions", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			return nil, err
		}
		defer resp.Body.Close()
		var r struct {
			Choices []struct {
				Message struct {
					Content   string         `json:"content"`
					ToolCalls []WireToolCall `json:"tool_calls"`
				} `json:"message"`
				FinishReason string `json:"finish_reason"`
			} `json:"choices"`
			Usage struct {
				Prompt     int `json:"prompt_tokens"`
				Completion int `json:"completion_tokens"`
			} `json:"usage"`
			Error any `json:"error"`
		}
		if err := json.NewDecoder(resp.Body).Decode(&r); err != nil || len(r.Choices) == 0 {
			return nil, fmt.Errorf("llama-server: status %d, %v, %v", resp.StatusCode, err, r.Error)
		}
		stat.rounds++
		stat.promptSum += r.Usage.Prompt
		stat.promptMax = max(stat.promptMax, r.Usage.Prompt)
		stat.outSum += r.Usage.Completion
		for _, tc := range r.Choices[0].Message.ToolCalls {
			if tc.Function.Name == toolScript {
				stat.scripts++
				stat.scriptText = append(stat.scriptText, tc.Function.Arguments)
			} else {
				stat.direct++
			}
		}
		m := r.Choices[0].Message
		return &InferenceOutput{Text: m.Content, ToolCalls: m.ToolCalls, FinishReason: r.Choices[0].FinishReason, PromptTokens: r.Usage.Prompt, OutputTokens: r.Usage.Completion}, nil
	}
}

type probeStat struct {
	rounds, promptSum, promptMax, outSum int
	scripts, direct, scriptErrs          int
	scriptText                           []string
	ok                                   bool
	secs                                 float64
	answer                               string
}

func TestScriptProbe(t *testing.T) {
	base := strings.TrimRight(os.Getenv("OUTPOST_SCRIPT_PROBE_URL"), "/")
	if base == "" {
		t.Skip("set OUTPOST_SCRIPT_PROBE_URL to a llama-server started with --jinja")
	}
	runs, ctxTok := 2, 8192
	if n, _ := strconv.Atoi(os.Getenv("OUTPOST_SCRIPT_PROBE_RUNS")); n > 0 {
		runs = n
	}
	if n, _ := strconv.Atoi(os.Getenv("OUTPOST_SCRIPT_PROBE_CTX")); n > 0 {
		ctxTok = n
	}
	think := os.Getenv("OUTPOST_SCRIPT_PROBE_THINK") == "1"
	only := os.Getenv("OUTPOST_SCRIPT_PROBE_CASE")
	srv := probeTracker(t)

	c, a, _ := clusterFixture(t)
	body := fmt.Sprintf(`{"name":"Tracker","url":%q}`, srv.URL)
	rec := httptest.NewRecorder()
	connMux(c).ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors", strings.NewReader(body)))
	var v connectorView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 || len(v.Tools) != 2 {
		t.Fatalf("add connector: %d %s", rec.Code, rec.Body)
	}
	c.conn.mu.Lock()
	for _, x := range c.conn.items { // both tools are read-only: no cards in the probe
		x.Policies = map[string]string{"list_issues": connAlways, "get_issue": connAlways}
	}
	c.conn.mu.Unlock()
	a.Connectors = []string{v.ID}

	type key struct {
		name   string
		script bool
	}
	all := map[key][]*probeStat{}
	var mu sync.Mutex
	for _, pc := range probeCases() {
		if only != "" && only != pc.name {
			continue
		}
		for _, script := range []bool{true, false} {
			for i := 0; i < runs; i++ {
				st := &probeStat{}
				ct := c.newClusterTools(a.ID, true, "")
				ct.noCluster = true
				ct.conn = c.newConnectorTools(a.ID, ct.user, pc.ask)
				// script errors are counted from what the tool answered
				ctx := context.WithValue(context.Background(), clusterKey{}, ct)
				hist := []ChatMessage{{Role: "system", Content: "You are a helpful assistant."}, {Role: "user", Content: pc.ask}}
				start := time.Now()
				infer := probeInfer(base, think, st)
				counted := 0 // messages already looked at
				wrapped := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
					for i := counted; i < len(spec.Messages); i++ {
						if m := spec.Messages[i]; m.Role == "tool" && strings.Contains(m.Content, "call "+toolScript+" again") {
							st.scriptErrs++
							t.Logf("    script error: %s", clip(strings.ReplaceAll(m.Content, "\n", " | "), 260))
						}
					}
					counted = len(spec.Messages)
					return infer(ctx, spec)
				}
				out, _, err := c.chatWithToolset(ctx, wrapped, hist, ctxTok, 1024, chatToolset{noScript: !script})
				st.secs = time.Since(start).Seconds()
				if err != nil {
					t.Logf("%s script=%v run %d: error %v", pc.name, script, i+1, err)
				} else {
					st.answer = out.Text
					st.ok = pc.ok(out.Text)
				}
				mu.Lock()
				all[key{pc.name, script}] = append(all[key{pc.name, script}], st)
				mu.Unlock()
				t.Logf("%-6s script=%-5v run %d: ok=%-5v rounds=%d prompt_sum=%d prompt_max=%d out=%d scripts=%d (errors %d) direct=%d %.0fs  answer: %s",
					pc.name, script, i+1, st.ok, st.rounds, st.promptSum, st.promptMax, st.outSum, st.scripts, st.scriptErrs, st.direct, st.secs, clip(strings.ReplaceAll(st.answer, "\n", " "), 160))
				for _, s := range st.scriptText {
					t.Logf("    script: %s", clip(s, 700))
				}
			}
		}
	}
	t.Log("case    script  right  rounds  prompt_sum  prompt_max  out_tokens  scripts  script_errors  direct_calls  seconds")
	for _, pc := range probeCases() {
		for _, script := range []bool{false, true} {
			rs := all[key{pc.name, script}]
			if len(rs) == 0 {
				continue
			}
			var ok, rounds, ps, pm, outTok, scripts, errs, direct int
			var secs float64
			for _, r := range rs {
				if r.ok {
					ok++
				}
				rounds, ps, pm, outTok, scripts, errs, direct, secs = rounds+r.rounds, ps+r.promptSum, pm+r.promptMax, outTok+r.outSum, scripts+r.scripts, errs+r.scriptErrs, direct+r.direct, secs+r.secs
			}
			n := len(rs)
			t.Logf("%-7s %-7v %d/%d    %-7.1f %-11d %-11d %-11d %-8.1f %-14.1f %-13.1f %.0f",
				pc.name, script, ok, n, float64(rounds)/float64(n), ps/n, pm/n, outTok/n, float64(scripts)/float64(n), float64(errs)/float64(n), float64(direct)/float64(n), secs/float64(n))
		}
	}
}
