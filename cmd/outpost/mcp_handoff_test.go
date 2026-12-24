package main

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"
)

// The hand-off tools: list_models, start_chat on a chosen model, chat_reply, send_chat, and the
// caller-only rule for chats.
func TestMCPHandoffTools(t *testing.T) {
	c, _, specs, specMu := compatMux(t)
	c.settings.ChatClusterToolsOff = false // on, as by default: an agent's chat must still get none
	c.tasks = map[string]*Task{}
	c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("mcp"), Scope: "mcp"}}
	m := http.NewServeMux()
	c.mcpRoutes(m)
	auth := map[string]string{"Authorization": "Bearer mcp", "Content-Type": "application/json"}
	call := func(name, args string) map[string]any {
		rec := send(m, "POST", "/mcp", `{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"`+name+`","arguments":`+args+`}}`, auth)
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", name, rec.Code, rec.Body)
		}
		var out struct{ Result map[string]any }
		json.Unmarshal(rec.Body.Bytes(), &out)
		return out.Result
	}
	tool := func(name, args string) (string, bool) {
		res := call(name, args)
		return res["content"].([]any)[0].(map[string]any)["text"].(string), res["isError"].(bool)
	}

	res := call("list_models", `{}`)
	if txt := res["content"].([]any)[0].(map[string]any)["text"].(string); !strings.Contains(txt, "m on gpu-box (context 4096 tokens, free)") {
		t.Fatalf("list_models %q", txt)
	}
	sc, _ := json.Marshal(res["structuredContent"])
	if !strings.Contains(string(sc), `"model":"m"`) || !strings.Contains(string(sc), `"context":4096`) {
		t.Fatalf("structured %s", sc)
	}

	if txt, isErr := tool("start_chat", `{"prompt":"x","model":"nope"}`); !isErr || !strings.Contains(txt, "list_models") {
		t.Fatalf("unknown model must be refused: %q", txt)
	}
	txt, isErr := tool("start_chat", `{"prompt":"review this","model":"M"}`)
	if isErr || !strings.Contains(txt, "Started chat ") || !strings.Contains(txt, "/#/chat/") {
		t.Fatalf("start_chat %q", txt)
	}
	id := strings.TrimSuffix(strings.Fields(strings.TrimPrefix(txt, "Started chat "))[0], ";")
	ch := c.getChat(id)
	if ch == nil {
		t.Fatalf("no chat %q", id)
	}
	ch.mu.Lock()
	node, owner, run, agent := ch.Node, ch.Owner, ch.RunCode, ch.Agent
	ch.mu.Unlock()
	if node != "n" || !owns(adminID, owner) || run || !agent {
		t.Fatalf("chat node %q owner %q run code %v agent %v", node, owner, run, agent)
	}
	reply, isErr := tool("chat_reply", `{"chat_id":"`+id+`","wait_seconds":5}`)
	if isErr || !strings.Contains(reply, "echo:") {
		t.Fatalf("chat_reply %q", reply)
	}
	specMu.Lock()
	for _, sp := range *specs {
		if len(sp.Tools) > 0 {
			t.Errorf("an agent's chat was offered %d tools", len(sp.Tools))
		}
	}
	specMu.Unlock()
	if txt, isErr := tool("send_chat", `{"chat_id":"`+id+`","text":"and the tests?"}`); isErr {
		t.Fatalf("send_chat %q", txt)
	}
	reply, _ = tool("chat_reply", `{"chat_id":"`+id+`","wait_seconds":5}`)
	if !strings.Contains(reply, "and the tests?") {
		t.Fatalf("follow-up reply %q", reply)
	}

	// Someone else's chat: not found, whatever the id, and nothing is sent to it.
	other := &Chat{ID: "chat_other", Owner: "u_someone", Title: "theirs", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir(),
		Messages: []ChatMsg{{ID: "1", Role: "user", Text: "secret"}, {ID: "2", Role: "assistant", Text: "their answer"}}}
	c.chatMu.Lock()
	c.chats[other.ID] = other
	c.chatMu.Unlock()
	for _, tc := range []struct{ name, args string }{
		{"chat_reply", `{"chat_id":"chat_other"}`},
		{"send_chat", `{"chat_id":"chat_other","text":"hi"}`},
	} {
		if txt, isErr := tool(tc.name, tc.args); !isErr || txt != "no such chat" {
			t.Fatalf("%s on someone else's chat: %q", tc.name, txt)
		}
	}
	other.mu.Lock()
	n := len(other.Messages)
	other.mu.Unlock()
	if n != 2 {
		t.Fatalf("someone else's chat changed: %d messages", n)
	}

	// A part of a name that fits two models is refused with both.
	c.mu.Lock()
	c.peekLiveLocked("n").hb.LoadedModel = "qwen-7b"
	c.mu.Unlock()
	fakeInferNode(t, c, "n2", specs, specMu)
	c.mu.Lock()
	c.liveLocked("n2").hb = &Heartbeat{LoadedModel: "llama-7b", InferenceRdy: true}
	c.mu.Unlock()
	if txt, isErr := tool("start_chat", `{"prompt":"x","model":"7b"}`); !isErr || !strings.Contains(txt, "llama-7b, qwen-7b") {
		t.Fatalf("ambiguous model %q", txt)
	}

	// start_task with a model plans on that model's node; model and planner together are refused.
	if txt, isErr := tool("start_task", `{"prompt":"x","model":"m","planner":"auto"}`); !isErr || !strings.Contains(txt, "not both") {
		t.Fatalf("model+planner %q", txt)
	}
}

func TestV1ModelsContextLength(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	rec := send(func() *http.ServeMux {
		m := http.NewServeMux()
		m.HandleFunc("GET /v1/models", c.handleV1Models)
		return m
	}(), "GET", "/v1/models", "", nil)
	var out struct {
		Data []struct {
			ID  string `json:"id"`
			Ctx int    `json:"context_length"`
		}
	}
	json.Unmarshal(rec.Body.Bytes(), &out)
	got := map[string]int{}
	for _, d := range out.Data {
		got[d.ID] = d.Ctx
	}
	if got["m"] != 4096 || got["auto"] != 4096 {
		t.Fatalf("context_length %v (%s)", got, rec.Body)
	}
}
