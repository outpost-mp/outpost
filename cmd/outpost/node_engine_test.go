package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

// fakeOpenAI is a small OpenAI-compatible server, standing in for vLLM or Strata.
type fakeOpenAI struct {
	mu        sync.Mutex
	key       string
	models    []string
	strict    bool             // refuse chat_template_kwargs with 400, like a server that does not know the field
	bodies    []map[string]any // chat requests seen
	reasoning string           // name of the thinking field to stream ("reasoning" or "reasoning_content")
}

func (f *fakeOpenAI) serve(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	auth := func(w http.ResponseWriter, r *http.Request) bool {
		if f.key != "" && r.Header.Get("Authorization") != "Bearer "+f.key {
			http.Error(w, "no", 401)
			return false
		}
		return true
	}
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var data []map[string]string
		for _, m := range f.models {
			data = append(data, map[string]string{"id": m})
		}
		json.NewEncoder(w).Encode(map[string]any{"object": "list", "data": data})
	})
	mux.HandleFunc("POST /v1/chat/completions", func(w http.ResponseWriter, r *http.Request) {
		if !auth(w, r) {
			return
		}
		var body map[string]any
		json.NewDecoder(r.Body).Decode(&body)
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		strict, think := f.strict, f.reasoning
		f.mu.Unlock()
		if _, has := body["chat_template_kwargs"]; has && strict {
			http.Error(w, `{"error":"unknown field chat_template_kwargs"}`, 400)
			return
		}
		w.Header().Set("Content-Type", "text/event-stream")
		if think != "" {
			fmt.Fprintf(w, "data: {\"choices\":[{\"delta\":{%q:\"hm\"}}]}\n\n", think)
		}
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"Hel\"}}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\n")
		fmt.Fprint(w, "data: {\"choices\":[],\"usage\":{\"prompt_tokens\":7,\"completion_tokens\":2}}\n\n")
		fmt.Fprint(w, "data: [DONE]\n\n")
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv
}

func (f *fakeOpenAI) seen() []map[string]any {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]map[string]any(nil), f.bodies...)
}

// attachNode writes engine.json for a test node and gives it an extEngine that has probed once.
func attachNode(t *testing.T, cfg engineConfig) *Node {
	t.Helper()
	n := testNode(t)
	n.rpc = newRPCMgr(n) // buildHeartbeat reads it
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(engineConfigPath(n.dataDir), b, 0o600); err != nil {
		t.Fatal(err)
	}
	n.ext = newExtEngine(n)
	n.ext.probe(context.Background())
	return n
}

func TestEngineConfigAcceptsOnlyThisMachineByDefault(t *testing.T) {
	ok := map[string]string{
		"http://127.0.0.1:8000":     "http://127.0.0.1:8000",
		"http://localhost:8000/v1/": "http://localhost:8000",
		"http://[::1]:8080/":        "http://[::1]:8080",
		"https://127.0.0.1:8000/a":  "https://127.0.0.1:8000/a",
	}
	for in, want := range ok {
		c := engineConfig{URL: in}
		if err := c.normalize(); err != nil || c.URL != want {
			t.Errorf("%s: got %q, %v; want %q", in, c.URL, err, want)
		}
	}
	for _, in := range []string{"http://192.0.2.10:8000", "http://example.local:8000", "http://127.0.0.1.example.local:8000",
		"ftp://127.0.0.1", "127.0.0.1:8000", "http://admin:pw@127.0.0.1:8000", "http://127.0.0.1:8000/?x=1", ""} {
		c := engineConfig{URL: in}
		if err := c.normalize(); err == nil {
			t.Errorf("%q was accepted", in)
		}
	}
	c := engineConfig{URL: "https://192.0.2.10:8000", AllowRemote: true}
	if err := c.normalize(); err != nil {
		t.Errorf("--allow-remote: %v", err)
	}
	for _, label := range []string{"<b>x</b>", strings.Repeat("x", 41), "a\nb"} {
		c := engineConfig{URL: "http://127.0.0.1:1", Label: label}
		if err := c.normalize(); err == nil {
			t.Errorf("label %q was accepted", label)
		}
	}
}

func TestAttachedServerIsTheNodesModel(t *testing.T) {
	f := &fakeOpenAI{key: "s3cret", models: []string{"org/big-model", "other"}}
	srv := f.serve(t)
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte("s3cret\n"), 0o600)
	n := attachNode(t, engineConfig{URL: srv.URL, KeyFile: keyFile, Label: "vLLM"})

	hb := n.buildHeartbeat()
	if hb.LoadedModel != "org/big-model" || !hb.InferenceRdy || hb.Engine != "vLLM" || hb.LlamaError != "" {
		t.Fatalf("heartbeat: model %q ready %v engine %q err %q", hb.LoadedModel, hb.InferenceRdy, hb.Engine, hb.LlamaError)
	}
	if !n.engineInUse() {
		t.Fatal("the attached server should be in use while llama-server has no model")
	}
	var text, think strings.Builder
	out, e := n.ext.chat(context.Background(), InferenceSpec{Model: "org/big-model", Messages: []ChatMessage{{Role: "user", Content: "hi"}}},
		func(reasoning bool, s string) {
			if reasoning {
				think.WriteString(s)
			} else {
				text.WriteString(s)
			}
		}, func(promptProgress) { t.Error("an attached server reports no reading progress") }, nil)
	if e != nil || out == nil || out.Text != "Hello" || text.String() != "Hello" || out.PromptTokens != 7 || out.OutputTokens != 2 || out.Model != "org/big-model" {
		t.Fatalf("chat: %+v %v (streamed %q)", out, e, text.String())
	}
	body := f.seen()[0]
	if body["model"] != "org/big-model" {
		t.Errorf("the request must name the model: %v", body["model"])
	}
	for _, k := range []string{"cache_prompt", "return_progress", "id_slot", "top_k", "min_p", "repeat_penalty"} {
		if _, has := body[k]; has {
			t.Errorf("llama-server's own field %q was sent to the attached server", k)
		}
	}
	// A model the server does not offer through this node is refused before any call.
	if _, e := n.ext.chat(context.Background(), InferenceSpec{Model: "other", Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil); e == nil || e.Code != "model_missing" {
		t.Errorf("wrong model: %v", e)
	}
}

func TestAttachingUnloadsTheNodesOwnModel(t *testing.T) {
	f := &fakeOpenAI{models: []string{"served"}}
	n := attachNode(t, engineConfig{URL: f.serve(t).URL})
	// A llama-server left from before the attach: a real process, so stop() has something to end.
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	n.llama.mu.Lock()
	n.llama.srv, n.llama.model = &child{n: n, cmd: cmd, exited: exited, how: llamaStop}, "local-gguf"
	n.llama.mu.Unlock()
	os.MkdirAll(n.llamaDir(), 0o755)
	n.saveAutoload(&ModelLoad{Name: "local-gguf"})
	if n.engineInUse() {
		t.Fatal("until it is unloaded, the llama.cpp model keeps answering")
	}
	if hb := n.buildHeartbeat(); hb.LoadedModel != "local-gguf" || hb.Engine == "" {
		t.Fatalf("heartbeat before the unload: %q engine %q (the controller must already see the node as attached)", hb.LoadedModel, hb.Engine)
	}
	if !n.releaseLlamaForEngine() {
		t.Fatal("nothing was unloaded")
	}
	if hb := n.buildHeartbeat(); hb.LoadedModel != "served" || hb.Engine == "" || !n.engineInUse() {
		t.Fatalf("after the unload: %q engine %q", hb.LoadedModel, hb.Engine)
	}
	if n.savedAutoload() != nil {
		t.Error("the unloaded model would load again at the next start")
	}
	if n.releaseLlamaForEngine() {
		t.Error("second call should find nothing to unload")
	}
}

func TestAttachedServerPicksTheNamedModelAndReportsTrouble(t *testing.T) {
	f := &fakeOpenAI{key: "k", models: []string{"a", "b"}}
	srv := f.serve(t)
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte("k"), 0o600)

	n := attachNode(t, engineConfig{URL: srv.URL, KeyFile: keyFile, Model: "b"})
	if hb := n.buildHeartbeat(); hb.LoadedModel != "b" || !hb.InferenceRdy {
		t.Fatalf("named model: %+v", hb.LoadedModel)
	}
	n = attachNode(t, engineConfig{URL: srv.URL, KeyFile: keyFile, Model: "gone"})
	if hb := n.buildHeartbeat(); hb.InferenceRdy || !strings.Contains(hb.LlamaError, "does not serve gone") || hb.Engine == "" {
		t.Fatalf("missing model: ready %v err %q", hb.InferenceRdy, hb.LlamaError)
	}
	os.WriteFile(keyFile, []byte("wrong"), 0o600)
	n = attachNode(t, engineConfig{URL: srv.URL, KeyFile: keyFile})
	if hb := n.buildHeartbeat(); hb.InferenceRdy || !strings.Contains(hb.LlamaError, "refused the key") {
		t.Fatalf("wrong key: ready %v err %q", hb.InferenceRdy, hb.LlamaError)
	}
	if strings.Contains(n.buildHeartbeat().LlamaError, "wrong") {
		t.Error("the key must not appear in what the node reports")
	}
	if _, e := n.ext.chat(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil); e == nil || !e.Retryable {
		t.Errorf("a server that is not ready must fail the call as retryable: %v", e)
	}
}

func TestAttachedServerDetachAndReattachAreNoticed(t *testing.T) {
	f := &fakeOpenAI{models: []string{"m"}}
	n := attachNode(t, engineConfig{URL: f.serve(t).URL})
	if !n.ext.attached() {
		t.Fatal("not attached")
	}
	os.Remove(engineConfigPath(n.dataDir))
	if !n.ext.probe(context.Background()) || n.ext.attached() {
		t.Fatal("detach was not noticed")
	}
	if hb := n.buildHeartbeat(); hb.LoadedModel != "" || hb.Engine != "" {
		t.Fatalf("after detach: %q %q", hb.LoadedModel, hb.Engine)
	}
	os.WriteFile(engineConfigPath(n.dataDir), []byte(`{"url":"http://192.0.2.10:8000"}`), 0o600)
	n.ext.probe(context.Background())
	if n.ext.attached() {
		t.Fatal("an engine.json with another machine's address and no allow_remote must not attach")
	}
	if hb := n.buildHeartbeat(); !strings.Contains(hb.LlamaError, "not this machine") {
		t.Errorf("the reason should reach the heartbeat: %q", hb.LlamaError)
	}
}

func TestAttachedServerRetriesWithoutFieldsItRefuses(t *testing.T) {
	f := &fakeOpenAI{models: []string{"m"}, strict: true, reasoning: "reasoning"}
	n := attachNode(t, engineConfig{URL: f.serve(t).URL})
	var think strings.Builder
	out, e := n.ext.chat(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}}, Params: InferenceParams{NoThink: true}},
		func(reasoning bool, s string) {
			if reasoning {
				think.WriteString(s)
			}
		}, nil, nil)
	if e != nil || out.Text != "Hello" {
		t.Fatalf("chat: %+v %v", out, e)
	}
	seen := f.seen()
	if len(seen) != 2 || seen[0]["chat_template_kwargs"] == nil || seen[1]["chat_template_kwargs"] != nil {
		t.Fatalf("want one refused call with the field and one without: %d calls", len(seen))
	}
	if think.String() != "hm" || out.Reasoning != "hm" {
		t.Errorf("thinking sent as \"reasoning\" (newer vLLM) was not read: %q", think.String())
	}
}

// Strata checks a JSON answer after writing it and refuses a bad one with 502 (or with an error in
// the stream). That is the model's answer being wrong, not the node being gone.
func TestAttachedServerAsksAgainWithoutASchemaTheAnswerDidNotMatch(t *testing.T) {
	const refusal = `{"error":{"type":"structured_output_failed","code":"structured_output_failed","message":"model did not return valid JSON: line 1"}}`
	for _, inStream := range []bool{false, true} {
		var mu sync.Mutex
		var bodies []map[string]any
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/v1/models" {
				fmt.Fprint(w, `{"data":[{"id":"m"}]}`)
				return
			}
			var body map[string]any
			json.NewDecoder(r.Body).Decode(&body)
			mu.Lock()
			bodies = append(bodies, body)
			mu.Unlock()
			switch {
			case body["response_format"] == nil:
				fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"{}\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			case inStream:
				fmt.Fprintf(w, "data: %s\n\n", refusal)
			default:
				http.Error(w, refusal, http.StatusBadGateway)
			}
		}))
		n := attachNode(t, engineConfig{URL: srv.URL})
		out, e := n.ext.chat(context.Background(), InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "hi"}},
			Params: InferenceParams{NoThink: true, JSONSchema: json.RawMessage(`{"type":"object"}`)}}, func(bool, string) {}, nil, nil)
		if e != nil || out.Text != "{}" {
			t.Fatalf("in stream %v: %+v %v", inStream, out, e)
		}
		if len(bodies) != 2 || bodies[1]["response_format"] != nil || bodies[1]["chat_template_kwargs"] == nil {
			t.Fatalf("in stream %v: the second call should drop only the schema: %v", inStream, bodies)
		}
		srv.Close()
	}
}

func TestAttachedServerRefusalsThatMayPass(t *testing.T) {
	if e := engineRefused("s", "429 Too Many Requests", 429, nil); !e.Retryable || e.Code != "inference_unavailable" {
		t.Errorf("a busy server is worth another try: %+v", e)
	}
	e := engineRefused("s", "502 Bad Gateway", 502, []byte(`{"error":{"code":"structured_output_failed","message":"bad"}}`))
	if e.Retryable || e.Code != "inference_failed" {
		t.Errorf("a malformed answer says nothing against the node: %+v", e)
	}
}

func TestAttachedServerRedirectIsNotFollowed(t *testing.T) {
	var hit bool
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { hit = true }))
	defer other.Close()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+r.URL.Path, http.StatusTemporaryRedirect)
	}))
	defer srv.Close()
	cfg := &engineConfig{URL: srv.URL}
	if err := cfg.normalize(); err != nil {
		t.Fatal(err)
	}
	if _, err := engineModels(context.Background(), cfg); err == nil || hit {
		t.Fatalf("a redirect must not be followed (err %v, other server reached %v)", err, hit)
	}
}

func TestNodeRefusesLlamaLoadsWhileAttached(t *testing.T) {
	f := &fakeOpenAI{models: []string{"m"}}
	n := attachNode(t, engineConfig{URL: f.serve(t).URL})
	n.autoload() // must return without touching llama-server
	if m, _, _, _ := n.llama.status(); m != "" {
		t.Fatalf("autoload loaded %q on an attached node", m)
	}
	var bare *extEngine // a node built without one (other tests) must behave as not attached
	if bare.attached() || bare.probe(context.Background()) || bare.reload() {
		t.Fatal("nil extEngine")
	}
	hb := Heartbeat{}
	bare.observe(&hb)
}

func TestEngineCommand(t *testing.T) {
	f := &fakeOpenAI{key: "k", models: []string{"m1", "m2"}}
	srv := f.serve(t)
	data := t.TempDir()
	keyFile := filepath.Join(t.TempDir(), "key")
	os.WriteFile(keyFile, []byte("k\n"), 0o600)
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		err := runEngineCmd(append(args, "--data", data), &out)
		return out.String(), err
	}
	if _, err := run("status"); err == nil || !strings.Contains(err.Error(), "no node is set up") {
		t.Fatalf("without a node: %v", err)
	}
	os.WriteFile(filepath.Join(data, "node.json"), []byte("{}"), 0o600)
	if out, err := run("status"); err != nil || !strings.Contains(out, "No server is attached") {
		t.Fatalf("status: %q %v", out, err)
	}
	if _, err := run("attach", "--url", "http://192.0.2.10:8000"); err == nil || !strings.Contains(err.Error(), "not this machine") {
		t.Fatalf("remote address: %v", err)
	}
	if _, err := run("attach", "--url", srv.URL); err == nil || !strings.Contains(err.Error(), "Nothing was changed") {
		t.Fatalf("attach without the key should fail the check: %v", err)
	}
	if _, err := os.Stat(engineConfigPath(data)); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("a failed attach wrote engine.json")
	}
	out, err := run("attach", "--url", srv.URL+"/v1", "--key-file", keyFile, "--label", "vLLM", "--model", "m2")
	if err != nil || !strings.Contains(out, "will offer m2") || !strings.Contains(out, "m1") {
		t.Fatalf("attach: %q %v", out, err)
	}
	st, err := os.Stat(engineConfigPath(data))
	if err != nil || (unixModes() && st.Mode().Perm()&0o077 != 0) {
		t.Fatalf("engine.json must be private: %v %v", st.Mode(), err)
	}
	b, _ := os.ReadFile(engineConfigPath(data))
	var saved struct {
		KeyFile string `json:"key_file"`
	}
	_ = json.Unmarshal(b, &saved) // compared decoded: JSON doubles the backslashes of a Windows path
	if strings.Contains(string(b), `"k"`) || saved.KeyFile != keyFile {
		t.Fatalf("engine.json should name the key file, not hold the key: %s", b)
	}
	if out, err := run("status"); err != nil || !strings.Contains(out, "ready, offering m2") {
		t.Fatalf("status: %q %v", out, err)
	}
	if out, err := run("detach"); err != nil || !strings.Contains(out, "Detached") {
		t.Fatalf("detach: %q %v", out, err)
	}
	if out, err := run("detach"); err != nil || !strings.Contains(out, "No server is attached") {
		t.Fatalf("second detach: %q %v", out, err)
	}
	if err := runEngineCmd([]string{"bogus"}, io.Discard); err == nil {
		t.Fatal("unknown subcommand accepted")
	}
}

func TestControllerLeavesAttachedNodesAlone(t *testing.T) {
	c := bestAllCtl()
	c.liveLocked("a").hb.LoadedModel, c.liveLocked("a").hb.Engine = "org/big-model", "vLLM"
	c.mu.Lock()
	rows := rowsByNode(c.bestAllPlanLocked())
	c.mu.Unlock()
	if r := rows["a"]; r.State != "skip" || !strings.Contains(r.Why, "attached") {
		t.Errorf("Pick best for all must skip an attached node: %+v", r)
	}
	if err := c.loadPipeline(context.Background(), "a", ModelLoad{Name: "qwen2.5-coder-3b-q4km"}); err == nil || !strings.Contains(err.Error(), "outpost engine detach") {
		t.Errorf("a load on an attached node must be refused: %v", err)
	}
	for _, path := range []string{"load", "unload"} {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/nodes/a/"+path, strings.NewReader(`{"name":"qwen2.5-coder-3b-q4km"}`))
		r.SetPathValue("id", "a")
		if path == "load" {
			c.mu.Lock()
			c.models["qwen2.5-coder-3b-q4km"] = &ModelRec{Name: "qwen2.5-coder-3b-q4km", Status: "ready"}
			c.mu.Unlock()
			c.handleLoadModel(w, r)
		} else {
			c.handleUnloadModel(w, r)
		}
		if w.Code != 409 || !strings.Contains(w.Body.String(), "outpost engine detach") {
			t.Errorf("%s: %d %s", path, w.Code, w.Body.String())
		}
	}
}

// Review findings on the first version: the command (run as root) must not write through a link the
// node's account planted, a running answer is not cut off at attach, GPU yield does not hide the
// attached model, and tuning and pool lending stay off an attached node.
func TestEngineAttachDoesNotFollowAPlantedLink(t *testing.T) {
	f := &fakeOpenAI{models: []string{"m"}}
	srv := f.serve(t)
	data := t.TempDir()
	os.WriteFile(filepath.Join(data, "node.json"), []byte("{}"), 0o600)
	victim := filepath.Join(t.TempDir(), "victim")
	os.WriteFile(victim, []byte("keep me"), 0o644)
	for _, name := range []string{"engine.json", "engine.json.tmp"} {
		if err := os.Symlink(victim, filepath.Join(data, name)); err != nil {
			t.Skip("no symlinks here")
		}
	}
	if err := runEngineCmd([]string{"attach", "--url", srv.URL, "--data", data}, io.Discard); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(victim); string(b) != "keep me" {
		t.Fatalf("the link's target was overwritten: %q", b)
	}
	if st, err := os.Lstat(engineConfigPath(data)); err != nil || !st.Mode().IsRegular() {
		t.Fatalf("engine.json should be a fresh regular file: %v %v", st, err)
	}
}

func TestAttachWaitsForARunningAnswerAndIgnoresGPUYield(t *testing.T) {
	f := &fakeOpenAI{models: []string{"served"}}
	n := attachNode(t, engineConfig{URL: f.serve(t).URL})
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	n.llama.mu.Lock()
	n.llama.srv, n.llama.model, n.llama.busy = &child{n: n, cmd: cmd, exited: exited, how: llamaStop}, "local-gguf", 1
	n.llama.mu.Unlock()
	if n.releaseLlamaForEngine() {
		t.Fatal("the node's own model was stopped in the middle of an answer")
	}
	n.ext.mu.Lock()
	n.ext.since = n.ext.since.Add(-engineBusyGrace - 1)
	n.ext.mu.Unlock()
	if !n.releaseLlamaForEngine() {
		t.Fatal("after the grace time the model is unloaded even if busy")
	}
	n.llama.yieldMu.Lock()
	n.llama.yield.yielding = true // the owner's server starting up looked like "another program"
	n.llama.yieldMu.Unlock()
	if hb := n.buildHeartbeat(); !hb.InferenceRdy || hb.GPUYielding || hb.LoadedModel != "served" {
		t.Fatalf("GPU yield hides the attached model: ready %v yielding %v model %q", hb.InferenceRdy, hb.GPUYielding, hb.LoadedModel)
	}
	if _, err := n.tuneModel(TuneArgs{Model: "local-gguf"}); err == nil || !strings.Contains(err.Error(), "outpost engine detach") {
		t.Errorf("tuning on an attached node: %v", err)
	}
}

func TestControllerKeepsTuningAndPoolsOffAttachedNodes(t *testing.T) {
	c := bestAllCtl()
	c.liveLocked("a").hb.LoadedModel, c.liveLocked("a").hb.Engine = "org/big-model", "vLLM"
	c.mu.Lock()
	defer c.mu.Unlock()
	if why := c.tuneBlockedLocked("a", "x"); !strings.Contains(why, "attached") {
		t.Errorf("tune: %q", why)
	}
	if err := c.checkPoolLocked("b", []string{"a"}); err == nil || !strings.Contains(err.Error(), "attached") {
		t.Errorf("an attached node was accepted as a pool helper: %v", err)
	}
}

// A node that is removed from its cluster does not keep the key an admin typed for an attached server.
func TestRemovedNodeForgetsTheTypedKey(t *testing.T) {
	n := testNode(t)
	key := engineKeyPath(n.dataDir)
	os.WriteFile(key, []byte("sk-typed"), 0o600)
	b, _ := json.Marshal(engineConfig{URL: "http://127.0.0.1:8000", KeyFile: key})
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	n.wipeCaches()
	for _, p := range []string{key, engineConfigPath(n.dataDir)} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s was left on a removed node", filepath.Base(p))
		}
	}
	// The owner's own attachment, with their own key file, stays.
	own := filepath.Join(t.TempDir(), "my.key")
	os.WriteFile(own, []byte("sk-own"), 0o600)
	b, _ = json.Marshal(engineConfig{URL: "http://127.0.0.1:8000", KeyFile: own})
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	n.wipeCaches()
	for _, p := range []string{own, engineConfigPath(n.dataDir)} {
		if _, err := os.Stat(p); err != nil {
			t.Errorf("the owner's %s was removed", filepath.Base(p))
		}
	}
}
