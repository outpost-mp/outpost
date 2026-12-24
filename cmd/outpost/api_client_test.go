package main

// What the official client libraries rely on, per API. testing/e2e/clientlibs.py runs the libraries themselves.

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
)

var clientKey = map[string]string{"Authorization": "Bearer tok"}

func clientMux(t *testing.T) (*Controller, *http.ServeMux, func() InferenceSpec) {
	c, _, specs, mu := compatMux(t)
	m := http.NewServeMux()
	c.openAIRoutes(m)
	return c, m, func() InferenceSpec {
		mu.Lock()
		defer mu.Unlock()
		return (*specs)[len(*specs)-1]
	}
}

func decode(t *testing.T, rec *httptest.ResponseRecorder) map[string]any {
	t.Helper()
	var v map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("not JSON: %v: %s", err, rec.Body)
	}
	return v
}

func TestAPIFaultOf(t *testing.T) {
	for _, x := range []struct {
		err     error
		status  int
		context bool
	}{
		{errf("inference_failed", false, "llama-server 400 Bad Request: request (5000 tokens) exceeds the available context size (4096 tokens), try increasing it"), 400, true},
		{errf("inference_failed", false, `llama-server 400 Bad Request: {"error":{"message":"x","type":"exceed_context_size_error"}}`), 400, true},
		{errf("inference_failed", false, "model server: request (5000 tokens) exceeds the available context size (4096 tokens)"), 400, true},
		{errf("inference_failed", false, "llama-server 400 Bad Request: image input is not supported"), 400, false},
		{errf("inference_failed", false, "vLLM 422 Unprocessable Entity: bad schema"), 400, false},
		{errf("inference_failed", false, "vLLM 401 Unauthorized: key"), 502, false}, // the node owner's settings, not the request
		{errf("inference_failed", false, "model server: failed to parse"), 502, false},
		{errf("inference_failed", true, "llama-server 500 Internal Server Error: context size exceeded"), 502, false},
		{errf("inference_unavailable", true, "the model server stopped"), 502, false},
		{errors.New("inference timed_out"), 502, false},
	} {
		if f := apiFaultOf(x.err); f.status != x.status || f.context != x.context || strings.HasPrefix(f.msg, "inference_") {
			t.Errorf("%v: %+v", x.err, f)
		}
	}
	f := apiFaultOf(errf("inference_failed", false, "llama-server 400 Bad Request: request (5000 tokens) exceeds the available context size (4096 tokens), try increasing it"))
	if e := f.openAI(); e["code"] != "context_length_exceeded" || e["type"] != "invalid_request_error" || !strings.Contains(e["message"].(string), "maximum context length is 4096 tokens") {
		t.Errorf("openai: %v", e)
	}
	if status, typ, msg := f.anthropic(); status != 400 || typ != "invalid_request_error" || msg != "prompt is too long: 5000 tokens > 4096 maximum" {
		t.Errorf("anthropic: %d %s %s", status, typ, msg)
	}
}

func TestAPIAuthErrorShapes(t *testing.T) {
	_, m, _ := clientMux(t)
	str := func(path string, hdr map[string]string) map[string]any {
		rec := send(m, "GET", path, "", hdr)
		if rec.Code != 401 {
			t.Fatalf("%s: %d", path, rec.Code)
		}
		return decode(t, rec)
	}
	if e, ok := str("/ollama/api/tags", nil)["error"].(string); !ok || !strings.Contains(e, "token") {
		t.Error("the Ollama libraries expect the error to be a text")
	}
	if e := str("/v1/models", nil)["error"].(map[string]any); e["code"] != "invalid_api_key" {
		t.Errorf("openai %v", e)
	}
	for path, hdr := range map[string]map[string]string{"/anthropic/v1/models": nil, "/v1/models": {"Anthropic-Version": "2026-10-21"}} {
		v := str(path, hdr)
		if v["type"] != "error" || v["error"].(map[string]any)["type"] != "authentication_error" {
			t.Errorf("%s: %v", path, v)
		}
	}
}

func TestV1ChatForClients(t *testing.T) {
	_, m, last := clientMux(t)
	msgs := `"messages":[{"role":"user","content":"hi"}]`
	chunks := func(body string) (out []map[string]any) {
		rec := send(m, "POST", "/v1/chat/completions", body, clientKey)
		for _, l := range strings.Split(rec.Body.String(), "\n") {
			if d, ok := strings.CutPrefix(l, "data: "); ok && d != "[DONE]" {
				var v map[string]any
				json.Unmarshal([]byte(d), &v)
				out = append(out, v)
			}
		}
		return out
	}
	cs := chunks(`{"stream":true,"stream_options":{"include_usage":true},` + msgs + `}`)
	end := cs[len(cs)-1]
	if len(end["choices"].([]any)) != 0 || end["usage"].(map[string]any)["total_tokens"] == nil {
		t.Errorf("the last piece must hold the usage and no choices: %v", end)
	}
	for _, c := range chunks(`{"stream":true,` + msgs + `}`) {
		if len(c["choices"].([]any)) != 1 || c["usage"] != nil {
			t.Errorf("without include_usage every piece has a choice: %v", c)
		}
	}
	// A tool call without text has the content null.
	rec := send(m, "POST", "/v1/chat/completions", `{"reasoning_effort":"none","tools":[{"type":"function","function":{"name":"lookup"}}],`+msgs+`}`, clientKey)
	if v := decode(t, rec); v["choices"].([]any)[0].(map[string]any)["finish_reason"] != "tool_calls" {
		t.Errorf("tools: %v", v)
	}
	if !last().Params.NoThink {
		t.Error("reasoning_effort none")
	}
	rec = send(m, "POST", "/v1/chat/completions", `{"model":"nope",`+msgs+`}`, clientKey)
	if e := decode(t, rec)["error"].(map[string]any); rec.Code != 404 || e["code"] != "model_not_found" {
		t.Errorf("unknown model: %d %v", rec.Code, e)
	}
	// Ollama has the OpenAI API at its own address too.
	if rec := send(m, "POST", "/ollama/v1/chat/completions", `{`+msgs+`}`, clientKey); rec.Code != 200 {
		t.Errorf("/ollama/v1: %d", rec.Code)
	}
}

func TestAnthropicForClients(t *testing.T) {
	_, m, last := clientMux(t)
	msgs := `"max_tokens":9,"messages":[{"role":"user","content":"hi"}]`
	rec := send(m, "POST", "/v1/messages", `{"thread":{"type":"create"},`+msgs+`}`, clientKey)
	e, _ := decode(t, rec)["error"].(map[string]any)
	if d, _ := e["details"].(map[string]any); rec.Code != 400 || d["error_code"] != "thread_unsupported_request" {
		t.Errorf("the tool runners only send the whole conversation after this refusal: %d %v", rec.Code, e)
	}
	for _, f := range []string{`"thread":null,"output_config":{"format":{"type":"json_schema","schema":{"type":"object"}}},`, `"output_format":{"type":"json_schema","schema":{"type":"object"}},`} {
		if rec := send(m, "POST", "/v1/messages", `{`+f+msgs+`}`, clientKey); rec.Code != 200 || !strings.Contains(string(last().Params.ResponseFormat), `"schema":{"type":"object"}`) {
			t.Errorf("structured output: %d %s", rec.Code, last().Params.ResponseFormat)
		}
	}
	rec = send(m, "POST", "/v1/messages", `{"top_k":5,"thinking":{"type":"disabled"},"system":"One.","max_tokens":9,"messages":[{"role":"user","content":"a"},{"role":"system","content":"Two."},{"role":"user","content":"b"}]}`, clientKey)
	if s := last(); rec.Code != 200 || len(s.Messages) != 2 || s.Messages[0].Content != "One.\n\nTwo." || s.Messages[1].Content != "a\n\nb" || !s.Params.NoThink || *s.Params.TopK != 5 {
		t.Errorf("an instruction partway through: %d %+v", rec.Code, s)
	}
	for _, path := range []string{"/anthropic/v1/models", "/v1/models"} {
		hdr := map[string]string{"X-Api-Key": "tok", "Anthropic-Version": "2026-10-21"}
		if v := decode(t, send(m, "GET", path, "", hdr)); v["first_id"] != "auto" {
			t.Errorf("%s: %v", path, v)
		}
		if v := decode(t, send(m, "GET", path+"/m", "", hdr)); v["type"] != "model" || v["id"] != "m" || v["display_name"] != "m" {
			t.Errorf("%s/m: %v", path, v)
		}
		if rec := send(m, "GET", path+"/nope", "", hdr); rec.Code != 404 || !strings.Contains(rec.Body.String(), "not_found_error") {
			t.Errorf("%s/nope: %d %s", path, rec.Code, rec.Body)
		}
	}
}

func TestOllamaForClients(t *testing.T) {
	c, m, last := clientMux(t)
	c.models["nomic-embed-text-v1.5-q8"] = &ModelRec{Name: "nomic-embed-text-v1.5-q8", Status: "ready"}
	rec := send(m, "POST", "/ollama/api/chat", `{"stream":false,"think":true,"options":{"top_k":7,"min_p":0.1},"messages":[{"role":"user","content":"hi"}]}`, clientKey)
	v := decode(t, rec)
	for _, k := range []string{"total_duration", "load_duration", "prompt_eval_duration", "eval_duration"} {
		if n, _ := v[k].(float64); n < 1 {
			t.Errorf("%s = %v: apps divide by it", k, v[k])
		}
	}
	if s := last(); s.Params.NoThink || *s.Params.TopK != 7 || *s.Params.MinP != 0.1 {
		t.Errorf("options: %+v", s.Params)
	}
	// Streamed: thinking has its own field, tool calls come before the last object.
	rec = send(m, "POST", "/ollama/api/chat", `{"think":false,"tools":[{"type":"function","function":{"name":"lookup"}}],"messages":[{"role":"user","content":"hi"}]}`, clientKey)
	lines := strings.Split(strings.TrimSpace(rec.Body.String()), "\n")
	if !last().Params.NoThink || !strings.Contains(lines[0], `"thinking":"thinking…"`) || !strings.Contains(lines[len(lines)-2], `"tool_calls"`) || strings.Contains(lines[len(lines)-1], `"tool_calls"`) {
		t.Errorf("stream: %s", rec.Body)
	}
	// A tool result finds its call by id when the client names it.
	req := ollamaReq{Messages: []ollamaMsg{{Role: "assistant"}, {Role: "tool", ToolCallID: "b", Content: "2"}, {Role: "tool", ToolName: "f", Content: "1"}}}
	json.Unmarshal([]byte(`[{"id":"a","function":{"name":"f"}},{"id":"b","function":{"name":"f"}}]`), &req.Messages[0].ToolCalls)
	if spec, err := req.spec(true); err != nil || spec.Messages[1].ToolCallID != "b" || spec.Messages[2].ToolCallID != "a" {
		t.Errorf("tool results: %v %+v", err, spec.Messages)
	}
	req.Messages = []ollamaMsg{{Role: "assistant"}, {Role: "tool", ToolCallID: "x", ToolName: "f"}}
	json.Unmarshal([]byte(`[{"function":{"name":"f"}}]`), &req.Messages[0].ToolCalls)
	if spec, _ := req.spec(true); spec.Messages[1].ToolCallID != spec.Messages[0].ToolCalls[0].ID {
		t.Errorf("a call sent back without its id: %+v", spec.Messages)
	}
	show := decode(t, send(m, "POST", "/ollama/api/show", `{"model":"nomic-embed-text-v1.5-q8:latest"}`, clientKey))
	if caps, _ := show["capabilities"].([]any); len(caps) != 1 || caps[0] != "embedding" {
		t.Errorf("show: %v", show)
	}
	ps := decode(t, send(m, "GET", "/ollama/api/ps", "", clientKey))["models"].([]any)[1].(map[string]any)
	if at, err := time.Parse(time.RFC3339, ps["expires_at"].(string)); err != nil || at.Before(time.Now()) || ps["name"] != "m" {
		t.Errorf("ps: %v", ps)
	}
	for name, want := range map[string]int{"m:latest": 200, "x": 400} {
		if rec := send(m, "POST", "/ollama/api/pull", `{"model":"`+name+`"}`, clientKey); rec.Code != want {
			t.Errorf("pull %s: %d", name, rec.Code)
		}
	}
	for body, want := range map[string]int{`{"model":"nomic-embed-text-v1.5-q8","input":""}`: 200, `{"model":"m","input":""}`: 404, `{"model":"m","input":"x"}`: 404} {
		if rec := send(m, "POST", "/ollama/api/embed", body, clientKey); rec.Code != want {
			t.Errorf("embed %s: %d %s", body, rec.Code, rec.Body)
		}
	}
}

func TestCutVectors(t *testing.T) {
	vecs := func() [][]float32 { return [][]float32{{3, 4, 5, 6}} }
	res := &EmbedResult{Model: "nomic-embed-text-v1.5-q8", Vectors: vecs()}
	if err := cutVectors(res, 2); err != nil || len(res.Vectors[0]) != 2 || res.Vectors[0][0] != 0.6 {
		t.Errorf("cut %v %v", err, res.Vectors)
	}
	for _, x := range []struct {
		model string
		want  int
		ok    bool
	}{{"bge-m3", 4, true}, {"bge-m3", 2, false}, {"qwen3-embedding-0.6b", 5, false}, {"bge-m3", 0, true}} {
		if err := cutVectors(&EmbedResult{Model: x.model, Vectors: vecs()}, x.want); (err == nil) != x.ok {
			t.Errorf("%+v: %v", x, err)
		}
	}
}

func TestAPISentRest(t *testing.T) {
	var got []string
	sink := &apiSink{
		delta: func(s string, reason bool) {
			got = append(got, map[bool]string{true: "think ", false: "text "}[reason]+s)
		},
		tool: func(d *ToolDelta, first bool) { got = append(got, "tool "+d.Name+d.Args) },
	}
	call := WireToolCall{}
	call.Function.Name, call.Function.Arguments = "f", `{"a":1}`
	out := &InferenceOutput{Text: "hello world", Reasoning: "hm", ToolCalls: []WireToolCall{call, call}}
	s := newAPISent(sink)
	s.delta("hello", false)
	s.tool(&ToolDelta{Name: "f", Args: `{"a"`})
	if err := s.rest(out); err != nil {
		t.Fatal(err)
	}
	if want := []string{"text hello", `tool f{"a"`, "text  world", "tool :1}", `tool f{"a":1}`}; !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
	// Numbered from 1: the finished answer has this call first, and it must not go out again.
	got = nil
	odd := newAPISent(sink)
	odd.delta("hello world", false)
	odd.tool(&ToolDelta{Index: 1, Name: "f", Args: `{"a":1}`})
	if err := odd.rest(&InferenceOutput{Text: "hello world", ToolCalls: []WireToolCall{call}}); err != nil || len(got) != 2 {
		t.Errorf("sent again: %v %q", err, got)
	}
	odd.args[1].WriteString("?")
	if odd.rest(&InferenceOutput{Text: "hello world", ToolCalls: []WireToolCall{call}}) != nil {
		t.Error("longer than the finished call: nothing to add")
	}
	lost := newAPISent(sink)
	lost.delta("other", false)
	if lost.rest(out) == nil {
		t.Error("a part that does not fit must be an error, not a silent gap")
	}
}

func TestAPICutCalls(t *testing.T) {
	whole, cut := WireToolCall{}, WireToolCall{}
	whole.Function.Arguments, cut.Function.Arguments = `{"a":1}`, `{"a":`
	out := &InferenceOutput{FinishReason: "length", ToolCalls: []WireToolCall{whole, cut}}
	if apiCutCalls(out); len(out.ToolCalls) != 1 || antStop(out) != "max_tokens" {
		t.Errorf("%+v %s", out.ToolCalls, antStop(out))
	}
}

// A long wait: the answer starts before it is there, and a failure after that cuts the connection.
func TestAPIHold(t *testing.T) {
	after, quiet := apiHoldAfter, apiQuietMax
	apiHoldAfter, apiQuietMax = 30*time.Millisecond, 20*time.Millisecond
	t.Cleanup(func() { apiHoldAfter, apiQuietMax = after, quiet })
	srv := httptest.NewServer(logRequests(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hold := newAPIHold(w, r)
		var st *apiStream
		if r.URL.Path == "/stream" {
			st = hold.streamed("text/event-stream")
			st.fill = func() { st.printf(": wait\n\n") }
		}
		if r.URL.Path != "/quick" {
			hold.during(func() { time.Sleep(100 * time.Millisecond) })
		}
		switch {
		case st != nil:
			st.printf("data: x\n\n")
		case r.URL.Path == "/ok":
			writeJSON(hold, 200, map[string]int{"n": 1})
		default:
			writeJSON(hold, 404, map[string]int{"n": 2})
		}
	})))
	defer srv.Close()
	get := func(path string) (int, string, error) {
		res, err := http.Get(srv.URL + path)
		if err != nil {
			return 0, "", err
		}
		defer res.Body.Close()
		b, err := io.ReadAll(res.Body)
		return res.StatusCode, string(b), err
	}
	code, body, err := get("/ok")
	var v map[string]int
	if json.Unmarshal([]byte(body), &v); err != nil || code != 200 || v["n"] != 1 || !strings.HasPrefix(body, "  ") {
		t.Errorf("ok: %d %q %v", code, body, err)
	}
	if code, body, err := get("/fails"); err == nil {
		t.Errorf("a late failure must not look like an answer: %d %q", code, body)
	}
	if code, _, err := get("/quick"); err != nil || code != 404 {
		t.Errorf("a quick failure keeps its status: %d %v", code, err)
	}
	if _, body, err := get("/stream"); err != nil || !strings.HasPrefix(body, ": wait\n\n") || !strings.HasSuffix(body, "data: x\n\n") {
		t.Errorf("stream: %q %v", body, err)
	}
}

func TestAPICORSClientHeaders(t *testing.T) {
	r := httptest.NewRequest("OPTIONS", "/v1/chat/completions", nil)
	r.Header.Set("Access-Control-Request-Headers", "authorization,x-stainless-lang,openai-project,x-other,x-stainless-a b")
	if h := apiCORSHeaders(r); !strings.Contains(h, "x-stainless-lang, openai-project") || strings.Contains(h, "x-other") || strings.Contains(h, "a b") {
		t.Error(h)
	}
}
