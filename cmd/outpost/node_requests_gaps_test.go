package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"sort"
	"strconv"
	"strings"
	"testing"
)

// These tests came out of breaking the node's code on purpose (docs/roadmap/mutation-testing.md, fifth round):
// a setting of a chat that is dropped on its way to the model server gives a worse answer and no error.

func fullParams() InferenceParams {
	temp, topP, minP, pres, freq := 0.0, 0.9, 0.05, 0.3, 0.4
	topK, seed := 0, 0 // zero is a choice too, and not the same as leaving it out
	return InferenceParams{Temperature: &temp, MaxTokens: 77, Stop: []string{"END"}, TopP: &topP, TopK: &topK, MinP: &minP, Seed: &seed,
		PresencePenalty: &pres, FrequencyPenalty: &freq, ToolChoice: json.RawMessage(`"required"`)}
}

func jsonKeys(m map[string]any) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// checkSettings compares the settings of a request with fullParams.
func checkSettings(t *testing.T, body map[string]any, more map[string]any) {
	t.Helper()
	want := map[string]any{"temperature": 0.0, "max_tokens": 77.0, "stop": []any{"END"}, "top_p": 0.9, "seed": 0.0,
		"presence_penalty": 0.3, "frequency_penalty": 0.4, "tool_choice": "required"}
	for k, v := range more {
		want[k] = v
	}
	for k, v := range want {
		if got, has := body[k]; !has || !reflect.DeepEqual(got, v) {
			t.Errorf("%s = %v (sent: %v), want %v", k, got, has, v)
		}
	}
	if tools, _ := body["tools"].([]any); len(tools) != 1 {
		t.Errorf("tools = %v", body["tools"])
	}
}

func throughJSON(t *testing.T, v any) map[string]any {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(b, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func TestAttachedServerGetsEverySetting(t *testing.T) {
	msgs := []ChatMessage{{Role: "user", Content: "hi"}}
	plain := throughJSON(t, engineChatBody("m", InferenceSpec{Messages: msgs}, true))
	if got := jsonKeys(plain); !reflect.DeepEqual(got, []string{"messages", "model", "stream", "stream_options"}) {
		t.Errorf("a request without settings holds %v", got)
	}
	spec := InferenceSpec{Messages: msgs, Params: fullParams(), Tools: []ToolDef{{Type: "function"}}}
	checkSettings(t, throughJSON(t, engineChatBody("m", spec, true)), nil)

	// A tool choice without tools is an error on most servers.
	spec.Tools = nil
	if _, has := engineChatBody("m", spec, true)["tool_choice"]; has {
		t.Error("tool_choice was sent without tools")
	}

	spec.Params = InferenceParams{NoThink: true, ResponseFormat: json.RawMessage(`{"type":"json_object"}`)}
	body := throughJSON(t, engineChatBody("m", spec, true))
	if !reflect.DeepEqual(body["chat_template_kwargs"], map[string]any{"enable_thinking": false}) || !reflect.DeepEqual(body["response_format"], map[string]any{"type": "json_object"}) {
		t.Errorf("no thinking and a JSON answer: %v", body)
	}
	spec.Params.JSONSchema = json.RawMessage(`{"type":"object"}`)
	format, _ := throughJSON(t, engineChatBody("m", spec, true))["response_format"].(map[string]any)
	if format["type"] != "json_schema" {
		t.Errorf("a schema must win over the plain format: %v", format)
	}
	body = throughJSON(t, engineChatBody("m", spec, false))
	if got := jsonKeys(body); !reflect.DeepEqual(got, []string{"messages", "model", "stream", "stream_options"}) {
		t.Errorf("the second try must leave out what the server refused: %v", got)
	}
}

func TestLlamaServerGetsEverySetting(t *testing.T) {
	var seen map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/chat/completions" {
			return // the watchdog's questions
		}
		seen = nil
		json.NewDecoder(r.Body).Decode(&seen)
		w.Header().Set("Content-Type", "text/event-stream")
		w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"yes\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n"))
	}))
	t.Cleanup(srv.Close)
	_, port, _ := net.SplitHostPort(srv.Listener.Addr().String())
	n := newTestPeerNode(t)
	n.llama.cmd, n.llama.ready, n.llama.model = &exec.Cmd{}, true, "m"
	n.llama.port, _ = strconv.Atoi(port)
	ask := func(spec InferenceSpec, slot int, prog func(promptProgress)) map[string]any {
		t.Helper()
		spec.Model, spec.Messages = "m", []ChatMessage{{Role: "user", Content: "hi"}}
		out, e := n.llama.chatSlot(context.Background(), spec, func(bool, string) {}, prog, nil, nil, slot)
		if e != nil || out == nil || out.Text != "yes" {
			t.Fatalf("%+v %+v", out, e)
		}
		return seen
	}

	if got := jsonKeys(ask(InferenceSpec{}, -1, nil)); !reflect.DeepEqual(got, []string{"cache_prompt", "messages", "stream", "stream_options"}) {
		t.Errorf("a request without settings holds %v", got)
	}
	spec := InferenceSpec{Params: fullParams(), Tools: []ToolDef{{Type: "function"}}}
	checkSettings(t, ask(spec, 0, func(promptProgress) {}), map[string]any{"top_k": 0.0, "min_p": 0.05, "id_slot": 0.0, "return_progress": true, "cache_prompt": true})
	spec.Tools = nil
	if _, has := ask(spec, -1, nil)["tool_choice"]; has {
		t.Error("tool_choice was sent without tools")
	}

	spec.Params = InferenceParams{NoThink: true, ResponseFormat: json.RawMessage(`{"type":"json_object"}`)}
	body := ask(spec, -1, nil)
	if !reflect.DeepEqual(body["chat_template_kwargs"], map[string]any{"enable_thinking": false}) || !reflect.DeepEqual(body["response_format"], map[string]any{"type": "json_object"}) {
		t.Errorf("no thinking and a JSON answer: %v", body)
	}
	spec.Params.JSONSchema = json.RawMessage(`{"type":"object"}`)
	if format, _ := ask(spec, -1, nil)["response_format"].(map[string]any); format["type"] != "json_schema" {
		t.Errorf("a schema must win over the plain format: %v", format)
	}
}

// What a command left in its package cache is only kept when it is a plain file of a sane size, and nothing
// half-copied stays behind.
func TestPackageCopyRefusals(t *testing.T) {
	dir := t.TempDir()
	src, dst := filepath.Join(dir, "src"), filepath.Join(dir, "store", "pkg", "dst")
	os.WriteFile(src, []byte("0123456789"), 0o644)
	left := func() []string {
		all, _ := filepath.Glob(filepath.Join(dir, "store", "pkg", "*"))
		return all
	}
	if err := copyFileChecked(src, dst, 9, nil); !errors.Is(err, errPackageTooBig) || len(left()) != 0 {
		t.Errorf("over the limit: %v, left %v", err, left())
	}
	no := errors.New("wrong hash")
	if err := copyFileChecked(src, dst, 10, func(string) error { return no }); err != no || len(left()) != 0 {
		t.Errorf("refused by its check: %v, left %v", err, left())
	}
	if err := copyFileChecked(src, dst, 10, func(tmp string) error {
		if b, _ := os.ReadFile(tmp); string(b) != "0123456789" {
			t.Errorf("the check saw %q", b)
		}
		return nil
	}); err != nil || !reflect.DeepEqual(left(), []string{dst}) {
		t.Errorf("exactly at the limit: %v, left %v", err, left())
	}
	if _, err := readPlainFile(src, 9); !errors.Is(err, errPackageTooBig) {
		t.Errorf("reading over the limit: %v", err)
	}
	if b, err := readPlainFile(src, 10); err != nil || len(b) != 10 {
		t.Errorf("reading at the limit: %q %v", b, err)
	}
	if isPlainFile(dir) || isPlainFile(filepath.Join(dir, "none")) || !isPlainFile(src) {
		t.Error("isPlainFile is wrong about a folder, a missing file or a file")
	}
	for _, bad := range []string{"a/-/a-1.tgz#x", "a/-/a-1 2.tgz", `a/-/a-1\2.tgz`, "a/-/a-1%2f2.tgz%2f", "a/-/a-..tgz"} {
		if _, _, ok := parseNPMKey(npmKeyPrefix + bad); ok {
			t.Errorf("%q passed as a package", bad)
		}
	}
}

func TestCopyTreeCopiesWhatItCan(t *testing.T) {
	src, dst := t.TempDir(), t.TempDir()
	for _, p := range []string{"a/one", "b/two", "c/three", "c/half.tmp"} {
		os.MkdirAll(filepath.Dir(filepath.Join(src, p)), 0o755)
		os.WriteFile(filepath.Join(src, p), []byte(p), 0o644)
	}
	os.WriteFile(filepath.Join(dst, "a"), nil, 0o644) // a file where a folder must go
	err := copyTree(src, dst)
	if err == nil || !strings.Contains(err.Error(), filepath.Join(dst, "a")) {
		t.Errorf("the first error must be told: %v", err)
	}
	for _, p := range []string{"b/two", "c/three"} {
		if b, _ := os.ReadFile(filepath.Join(dst, p)); string(b) != p {
			t.Errorf("%s was not copied after the error: %q", p, b)
		}
	}
	if fileExists(filepath.Join(dst, "c/half.tmp")) {
		t.Error("an unfinished file was copied")
	}
	if err := copyTree(src, t.TempDir()); err != nil {
		t.Errorf("copying everything: %v", err)
	}
}
