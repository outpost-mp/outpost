package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// fuzzAPIRoutes are the model APIs other programs call with an API token (OpenAI, Anthropic and Ollama
// shapes). Their bodies are the most free-form JSON the controller accepts from outside the web UI.
var fuzzAPIRoutes = []string{
	"/v1/chat/completions", "/v1/responses", "/v1/embeddings", "/v1/messages", "/v1/messages/count_tokens",
	"/ollama/api/chat", "/ollama/api/generate", "/ollama/api/show",
}

var fuzzAPI struct {
	once sync.Once
	mux  *http.ServeMux
	err  error
}

// fuzzAPIMux is one controller for the whole fuzz run (a worker runs thousands of inputs a second), with a
// node that answers every model call at once.
func fuzzAPIMux() (*http.ServeMux, error) {
	fuzzAPI.once.Do(func() {
		dir, err := os.MkdirTemp("", "outpost-fuzz-api")
		if err != nil {
			fuzzAPI.err = err
			return
		}
		apiWait = 200 * time.Millisecond // never put back, like the folder, server and socket below: they live as long as the test process, and the fuzz tests run after the ordinary ones
		c := &Controller{dataDir: dir,
			conns: map[string]*nodeConn{}, lastHB: map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}}, lastSeen: map[string]time.Time{},
			jobs: map[string]*JobRec{}, waiters: map[string]chan *JobResult{}, reserved: map[string]int{}, pipelines: map[string]*pipeline{},
			cooldown: map[string]time.Time{}, nodes: map[string]*NodeRec{"n": {ID: "n", Name: "gpu-box", LoadPrefs: &ModelLoad{Name: "m", Ctx: 4096}}},
			chats: map[string]*Chat{}, models: map[string]*ModelRec{}, sessions: map[sessKey]time.Time{}}
		c.settings.MemorySuggestOff, c.settings.ChatClusterToolsOff, c.settings.ChatSkillsOff = true, true, true
		c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("tok"), Scope: "chat"}}
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn, err := websocket.Accept(w, r, nil)
			if err != nil {
				return
			}
			c.mu.Lock()
			c.conns["n"] = &nodeConn{conn: conn}
			c.mu.Unlock()
			<-r.Context().Done()
		}))
		ws, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
		if err != nil {
			fuzzAPI.err = err
			return
		}
		ws.SetReadLimit(64 << 20)
		go func() {
			for {
				_, b, err := ws.Read(context.Background())
				if err != nil {
					return
				}
				var env Envelope
				var jd JobDispatch
				if json.Unmarshal(b, &env) != nil || env.Type != "job.dispatch" || json.Unmarshal(env.Body, &jd) != nil {
					continue
				}
				out := InferenceOutput{Text: "ok", FinishReason: "stop", PromptTokens: 3, OutputTokens: 1, Model: "m", TokensPerSec: 12}
				var spec InferenceSpec
				if json.Unmarshal(jd.Spec, &spec) == nil && spec.Tools != nil {
					var tc WireToolCall
					tc.ID, tc.Type, tc.Function.Name, tc.Function.Arguments = "call_1", "function", "lookup", `{"q":"x"}`
					out.ToolCalls = []WireToolCall{tc}
				}
				o, _ := json.Marshal(JobOutput{JobID: jd.JobID, Stream: "tokens", Data: "ok", Tokens: 1})
				c.handleNodeMessage("n", &Envelope{Type: "job.output", Body: o})
				ob, _ := json.Marshal(out)
				res, _ := json.Marshal(JobResult{JobID: jd.JobID, Status: "succeeded", Output: ob})
				c.handleNodeMessage("n", &Envelope{Type: "job.result", Body: res})
			}
		}()
		for i := 0; i < 200; i++ {
			c.mu.Lock()
			ok := c.conns["n"] != nil
			c.mu.Unlock()
			if ok {
				break
			}
			time.Sleep(5 * time.Millisecond)
		}
		m := http.NewServeMux()
		c.openAIRoutes(m)
		fuzzAPI.mux = m
	})
	return fuzzAPI.mux, fuzzAPI.err
}

// FuzzModelAPIBody posts broken JSON to the model APIs with a valid token. A handler may refuse a body,
// but it must answer (no panic, which would drop the caller's connection without a word), in bounded
// time, with a status and, for an error, a JSON body the caller's library can read.
func FuzzModelAPIBody(f *testing.F) {
	route := func(p string) uint8 {
		for i, r := range fuzzAPIRoutes {
			if r == p {
				return uint8(i)
			}
		}
		panic(p)
	}
	f.Add(route("/v1/chat/completions"), []byte(`{"model":"auto","messages":[{"role":"system","content":"be brief"},{"role":"user","content":[{"type":"text","text":"hi"},{"type":"image_url","image_url":{"url":"data:image/png;base64,AAAA"}}]}],"max_tokens":5,"temperature":0.2,"stop":["x"]}`))
	f.Add(route("/v1/chat/completions"), []byte(`{"model":"m","stream":true,"stream_options":{"include_usage":true},"tools":[{"type":"function","function":{"name":"lookup","parameters":{"type":"object"}}}],"tool_choice":"auto","messages":[{"role":"user","content":"go"},{"role":"assistant","tool_calls":[{"id":"c1","type":"function","function":{"name":"lookup","arguments":"{}"}}]},{"role":"tool","tool_call_id":"c1","content":"found"}]}`))
	f.Add(route("/v1/chat/completions"), []byte(`{"messages":[],"n":-1,"max_tokens":-5,"response_format":{"type":"json_schema","json_schema":{"schema":{"type":"object"}}}}`))
	f.Add(route("/v1/responses"), []byte(`{"model":"auto","input":"hello","instructions":"be brief","store":true,"max_output_tokens":9}`))
	f.Add(route("/v1/responses"), []byte(`{"model":"auto","stream":true,"previous_response_id":"resp_missing","input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hi"},{"type":"input_image","image_url":"data:image/png;base64,AAAA"}]},{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"},{"type":"function_call_output","call_id":"c1","output":"x"}],"tools":[{"type":"function","name":"lookup","parameters":{}}]}`))
	f.Add(route("/v1/embeddings"), []byte(`{"model":"m","input":["a","b"],"dimensions":-1,"encoding_format":"base64"}`))
	f.Add(route("/v1/embeddings"), []byte(`{"input":[[1,2,3]]}`))
	f.Add(route("/v1/messages"), []byte(`{"model":"claude-x","max_tokens":50,"system":[{"type":"text","text":"Be brief."}],"messages":[{"role":"user","content":"look it up"},{"role":"assistant","content":[{"type":"text","text":"ok"},{"type":"tool_use","id":"toolu_1","name":"lookup","input":{"q":"a"}}]},{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[{"type":"text","text":"found"}]},{"type":"image","source":{"type":"base64","media_type":"image/png","data":"AAAA"}}]}]}`))
	f.Add(route("/v1/messages"), []byte(`{"model":"auto","max_tokens":50,"stream":true,"thinking":{"type":"enabled","budget_tokens":-1},"tools":[{"name":"lookup","input_schema":{"type":"object"}}],"tool_choice":{"type":"tool","name":"lookup"},"messages":[{"role":"user","content":"go"}]}`))
	f.Add(route("/v1/messages/count_tokens"), []byte(`{"model":"auto","messages":[{"role":"user","content":[{"type":"text","text":"hi"}]}]}`))
	f.Add(route("/ollama/api/chat"), []byte(`{"model":"m","stream":false,"format":"json","options":{"num_ctx":-1,"temperature":1e308,"stop":["a"]},"messages":[{"role":"user","content":"hi","images":["AAAA"]}],"tools":[{"type":"function","function":{"name":"lookup"}}],"keep_alive":"5m"}`))
	f.Add(route("/ollama/api/generate"), []byte(`{"model":"m","prompt":"hi","system":"s","stream":true,"raw":true,"images":["!"],"options":{"num_predict":-2}}`))
	f.Add(route("/ollama/api/show"), []byte(`{"model":"m","name":"m","verbose":true}`))
	f.Add(route("/v1/chat/completions"), []byte(`null`))
	f.Add(route("/v1/responses"), []byte(`{"input":[null,1,"x",{"type":"message","content":null},{"content":[null]}]}`))
	f.Add(route("/v1/messages"), []byte(`{"messages":[null,{"role":"user","content":[null,{"type":"tool_result","content":[null]}]}],"tools":[null],"system":7}`))

	f.Fuzz(func(t *testing.T, which uint8, body []byte) {
		m, err := fuzzAPIMux()
		if err != nil {
			t.Skip(err)
		}
		path := fuzzAPIRoutes[int(which)%len(fuzzAPIRoutes)]
		req := httptest.NewRequest("POST", path, bytes.NewReader(body))
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		start := time.Now()
		m.ServeHTTP(rec, req)
		if took := time.Since(start); took > 5*time.Second {
			t.Fatalf("%s took %s for %s", path, took, body)
		}
		if rec.Code < 200 || rec.Code > 599 || rec.Code == 401 || rec.Code == 403 {
			t.Fatalf("%s answered %d for %s", path, rec.Code, body)
		}
		if rec.Code >= 400 && !json.Valid(rec.Body.Bytes()) {
			t.Fatalf("%s answered %d with a body that is not JSON: %q", path, rec.Code, rec.Body.String())
		}
	})
}
