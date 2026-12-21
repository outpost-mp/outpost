package main

import (
	"bufio"
	"encoding/json"
	"strings"
	"testing"
)

// Input items become chat messages: instructions, typed and untyped messages, a model's text plus its calls as
// one assistant turn, outputs as tool turns, custom tools as one string argument; hosted tools are dropped.
func TestResponsesSpec(t *testing.T) {
	body := `{"model":"auto","instructions":"Be brief.","input":[
	  {"role":"developer","content":"Use Go."},
	  {"type":"message","role":"user","content":[{"type":"input_text","text":"fix it"},{"type":"input_image","image_url":"data:image/png;base64,AA=="}]},
	  {"type":"reasoning","summary":[]},
	  {"type":"message","role":"assistant","content":[{"type":"output_text","text":"Looking."}]},
	  {"type":"function_call","call_id":"c1","name":"shell","arguments":"{\"cmd\":\"ls\"}"},
	  {"type":"custom_tool_call","call_id":"c2","name":"apply_patch","input":"*** Begin Patch"},
	  {"type":"function_call_output","call_id":"c1","output":"main.go"},
	  {"type":"custom_tool_call_output","call_id":"c2","output":[{"type":"input_text","text":"Done"}]},
	  {"type":"compaction","encrypted_content":"x"},
	  {"type":"function_call","call_id":"c3","namespace":"mcp__outpost__","name":"list_models","arguments":"{}"},
	  {"type":"function_call_output","call_id":"c3","output":"m"},
	  {"role":"developer","content":"Later rule."},
	  {"role":"user","content":[{"type":"input_text","text":"one"},{"type":"input_image","image_url":"https://example.com/a.png"}]},
	  {"role":"user","content":"two"}],
	  "tools":[{"type":"function","name":"shell","parameters":{"type":"object"}},{"type":"custom","name":"apply_patch","description":"patch"},{"type":"web_search"},
	    {"type":"namespace","name":"mcp__outpost__","tools":[{"type":"function","name":"list_models","parameters":{"type":"object"}}]}],
	  "tool_choice":{"type":"function","name":"shell"},"max_output_tokens":99,"text":{"format":{"type":"json_schema","name":"x","schema":{"type":"object"}}},
	  "reasoning":{"effort":"minimal"}}`
	var req respRequest
	if err := json.Unmarshal([]byte(body), &req); err != nil {
		t.Fatal(err)
	}
	spec, names, err := req.spec()
	if err != nil {
		t.Fatal(err)
	}
	m := spec.Messages
	// One system message (instructions and every developer item), then the turns; the two last user messages are one.
	if len(m) != 8 || m[0].Role != "system" || m[0].Content != "Be brief.\n\nUse Go.\n\nLater rule." || m[1].Content != "fix it" || len(m[1].Images) != 1 {
		t.Fatalf("messages %+v", m)
	}
	if m[2].Role != "assistant" || m[2].Content != "Looking." || len(m[2].ToolCalls) != 2 || m[2].ToolCalls[1].Function.Arguments != `{"input":"*** Begin Patch"}` {
		t.Fatalf("assistant turn %+v", m[2])
	}
	if m[3].Role != "tool" || m[3].ToolCallID != "c1" || m[3].Content != "main.go" || m[4].ToolCallID != "c2" || m[4].Content != "Done" {
		t.Fatalf("tool turns %+v %+v", m[3], m[4])
	}
	if m[5].ToolCalls[0].Function.Name != "mcp__outpost__list_models" || m[6].ToolCallID != "c3" {
		t.Fatalf("namespaced call %+v", m[5])
	}
	if m[7].Role != "user" || !strings.Contains(m[7].Content, "one") || !strings.Contains(m[7].Content, "[image omitted") || !strings.HasSuffix(m[7].Content, "two") {
		t.Fatalf("merged user turn %+v", m[7])
	}
	if len(spec.Tools) != 3 || !names.custom["apply_patch"] || names.custom["shell"] || names.ns["mcp__outpost__list_models"] != [2]string{"mcp__outpost__", "list_models"} {
		t.Fatalf("tools %+v names %+v", spec.Tools, names)
	}
	var tc WireToolCall
	tc.Function.Name = "mcp__outpost__list_models"
	if it := respCallItem(tc, names, "completed"); it["name"] != "list_models" || it["namespace"] != "mcp__outpost__" || it["call_id"] == "" {
		t.Fatalf("namespaced item %v", it)
	}
	tc.Function.Name, tc.Function.Arguments = "apply_patch", "*** raw patch"
	if it := respCallItem(tc, names, "completed"); it["input"] != "*** raw patch" {
		t.Fatalf("raw custom input %v", it)
	}
	if !strings.Contains(string(spec.Params.ToolChoice), `"name":"shell"`) || spec.Params.MaxTokens != 99 || !spec.Params.NoThink ||
		!strings.Contains(string(spec.Params.ResponseFormat), `"json_schema"`) {
		t.Fatalf("params %+v", spec.Params)
	}
	for _, bad := range []string{`{"input":[{"role":"robot","content":"x"}]}`, `{}`} {
		var r respRequest
		json.Unmarshal([]byte(bad), &r)
		if _, _, err := r.spec(); err == nil {
			t.Fatalf("%s should be refused", bad)
		}
	}
}

func TestResponsesAPI(t *testing.T) {
	c, m, _, _ := compatMux(t)
	m.HandleFunc("POST /v1/responses", c.authAPI(c.handleV1Responses))
	key := map[string]string{"Authorization": "Bearer tok", "Content-Type": "application/json"}
	if rec := send(m, "POST", "/v1/responses", `{"input":"hi"}`, nil); rec.Code != 401 {
		t.Fatalf("no token: %d", rec.Code)
	}
	rec := send(m, "POST", "/v1/responses", `{"model":"auto","input":"hello"}`, key)
	if rec.Code != 200 {
		t.Fatalf("plain %d %s", rec.Code, rec.Body)
	}
	var res struct {
		ID         string `json:"id"`
		Object     string `json:"object"`
		Status     string `json:"status"`
		OutputText string `json:"output_text"`
		Output     []map[string]any
		Usage      map[string]any
	}
	json.Unmarshal(rec.Body.Bytes(), &res)
	if res.Object != "response" || res.Status != "completed" || res.OutputText != "echo: hello" || len(res.Output) != 1 || res.Output[0]["type"] != "message" || res.Usage["input_tokens"] != float64(10) {
		t.Fatalf("response %s", rec.Body)
	}
	// previous_response_id continues it; someone else cannot (the token owner is checked by v1State).
	rec = send(m, "POST", "/v1/responses", `{"input":"again","previous_response_id":"`+res.ID+`"}`, key)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "echo: again") {
		t.Fatalf("continue %d %s", rec.Code, rec.Body)
	}
	if rec := send(m, "POST", "/v1/responses", `{"input":"x","previous_response_id":"resp_nope"}`, key); rec.Code != 404 {
		t.Fatalf("unknown previous id %d", rec.Code)
	}
	if rec := send(m, "POST", "/v1/responses", `{"model":"not-loaded","input":"x"}`, key); rec.Code != 404 {
		t.Fatalf("a model that is not loaded must be 404, not a retryable 5xx: %d %s", rec.Code, rec.Body)
	}

	// Tools: the fake node calls "lookup"; as a custom tool it comes back as custom_tool_call.
	rec = send(m, "POST", "/v1/responses", `{"input":"look","tools":[{"type":"function","name":"lookup","parameters":{"type":"object"}}]}`, key)
	if !strings.Contains(rec.Body.String(), `"type":"function_call"`) || !strings.Contains(rec.Body.String(), `"call_id":"call_1"`) || !strings.Contains(rec.Body.String(), `"arguments":"{\"q\":\"x\"}"`) {
		t.Fatalf("function call %s", rec.Body)
	}

	// Streaming: the event order Codex reads.
	rec = send(m, "POST", "/v1/responses", `{"input":"stream me","stream":true,"tools":[{"type":"custom","name":"lookup"}]}`, key)
	var names []string
	var text, final string
	sc := bufio.NewScanner(strings.NewReader(rec.Body.String()))
	for sc.Scan() {
		ln := sc.Text()
		if n, ok := strings.CutPrefix(ln, "event: "); ok {
			names = append(names, n)
		}
		if d, ok := strings.CutPrefix(ln, "data: "); ok {
			var ev map[string]any
			json.Unmarshal([]byte(d), &ev)
			if ev["type"] == "response.output_text.delta" {
				text += ev["delta"].(string)
			}
			if ev["type"] == "response.completed" {
				final = d
			}
		}
	}
	want := "response.created response.in_progress response.output_item.added response.reasoning_summary_part.added response.reasoning_summary_text.delta " +
		"response.reasoning_summary_text.done response.reasoning_summary_part.done response.output_item.done response.output_item.added response.content_part.added response.output_text.delta"
	if got := strings.Join(names, " "); !strings.HasPrefix(got, want) || !strings.HasSuffix(got, "response.custom_tool_call_input.done response.output_item.done response.completed") {
		t.Fatalf("events %s", got)
	}
	if text != "echo: stream me" || !strings.Contains(final, `"type":"custom_tool_call"`) || !strings.Contains(final, `"usage"`) {
		t.Fatalf("stream text %q final %s", text, final)
	}
}
