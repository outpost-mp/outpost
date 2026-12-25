package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
)

func TestMemoryCRUDAndPrompt(t *testing.T) {
	c := chatController(t)
	send := func(method, path, id, body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		if id != "" {
			r.SetPathValue("id", id)
		}
		switch {
		case method == "GET":
			c.handleListMemory(w, r)
		case method == "DELETE":
			c.handleDeleteMemory(w, r)
		case id != "":
			c.handleEditMemory(w, r)
		case strings.HasSuffix(path, "suggestion"):
			c.handleMemorySuggestion(w, r)
		default:
			c.handleAddMemory(w, r)
		}
		return w
	}
	if w := send("POST", "/api/memory", "", `{"text":"   "}`); w.Code != 400 {
		t.Fatalf("empty: %d", w.Code)
	}
	w := send("POST", "/api/memory", "", `{"text":"  Prefers   Go and plain JavaScript. "}`)
	var m Memory
	json.Unmarshal(w.Body.Bytes(), &m)
	if w.Code != 200 || m.Text != "Prefers Go and plain JavaScript." || m.Source != "added by hand" {
		t.Fatalf("add %d %s", w.Code, w.Body)
	}
	if w := send("POST", "/api/memory", "", `{"text":"x","project":"nope"}`); w.Code != 400 {
		t.Fatalf("unknown project: %d", w.Code)
	}
	if !strings.Contains(c.chatSystemPrompt("", ""), "- Prefers Go and plain JavaScript.") {
		t.Fatalf("chat prompt lacks memory: %s", c.chatSystemPrompt("", ""))
	}
	c.settings.MemoryOff = true
	if strings.Contains(c.chatSystemPrompt("", ""), "Prefers Go") {
		t.Fatal("memory off still in prompt")
	}
	c.settings.MemoryOff = false
	if w := send("POST", "/api/memory/"+m.ID, m.ID, `{"text":"Prefers Go."}`); w.Code != 200 || !strings.Contains(w.Body.String(), `"Prefers Go."`) {
		t.Fatalf("edit %d %s", w.Code, w.Body)
	}
	// Saved to disk: a fresh load sees it.
	memories.done = false
	if got := c.mem().forScope("", ""); len(got) != 1 || got[0] != "Prefers Go." {
		t.Fatalf("reload %v", got)
	}
	// A suggestion under a chat answer: Remember saves it and clears the card.
	ch := &Chat{ID: "chat_m", Title: "Dates", dir: c.chatsDir(), Messages: []ChatMsg{{ID: "a1", Role: "assistant", Text: "ok", Suggest: "Uses Gitea for CI."}}}
	c.chats[ch.ID] = ch
	if w := send("POST", "/api/memory/suggestion", "", `{"chat":"chat_m","msg":"a1","text":"Uses Gitea for CI mirrors."}`); w.Code != 200 {
		t.Fatalf("remember %d %s", w.Code, w.Body)
	}
	if ch.Messages[0].Suggest != "" || len(c.mem().all()) != 2 || c.mem().all()[1].Source != `from "Dates"` {
		t.Fatalf("after remember: %+v %+v", ch.Messages[0], c.mem().all())
	}
	if w := send("GET", "/api/memory", "", ""); !strings.Contains(w.Body.String(), `"tokens":`) {
		t.Fatalf("list %s", w.Body)
	}
	if w := send("DELETE", "/api/memory/"+m.ID, m.ID, ""); w.Code != 200 || len(c.mem().all()) != 1 {
		t.Fatalf("forget %d", w.Code)
	}
}

func TestSuggestMemory(t *testing.T) {
	reply := ""
	var got []InferenceSpec
	infer := func(ctx context.Context, spec InferenceSpec) (*InferenceOutput, error) {
		got = append(got, spec)
		return &InferenceOutput{Text: reply}, nil
	}
	for _, tc := range []struct{ reply, want string }{
		{"NONE", ""}, {" none.", ""}, {"\"Uses Go 1.26 on every machine.\"\nBecause they said so.", "Uses Go 1.26 on every machine."},
		{"Prefers Go.", ""}, // already known
		{"ok", ""},
	} {
		reply = tc.reply
		if s := suggestMemory(context.Background(), infer, []string{"I use Go 1.26 everywhere"}, []string{"Prefers Go."}); s != tc.want {
			t.Errorf("%q: got %q want %q", tc.reply, s, tc.want)
		}
	}
	if !strings.Contains(got[0].Messages[1].Content, "- Prefers Go.") || !strings.Contains(got[0].Messages[1].Content, "I use Go 1.26") {
		t.Fatalf("prompt %s", got[0].Messages[1].Content)
	}
	if !got[0].Params.NoThink {
		t.Fatal("a thinking model spends the short answer limit thinking and never suggests anything")
	}
	// A small model may answer with one of the prompt's own examples.
	n := len(got)
	for _, tc := range []struct{ owner, reply, want string }{
		{"What can you help me with?", "Uses Go 1.26.", ""},
		{"Add up the budget", "The home lab runs Gitea.", ""},
		{"Add up the budget", "Style: Short answers, code first.", ""},
		{"I write Go most days", "Uses Go 1.26.", "Uses Go 1.26."},
		{"Please keep it brief", "Style: Short answers, code first.", "Style: Short answers, code first."},
		{"My server is called Atlas", "Has a server called Atlas.", "Has a server called Atlas."},
	} {
		reply = tc.reply
		if s := suggestMemory(context.Background(), infer, []string{tc.owner}, nil); s != tc.want {
			t.Errorf("%q after %q: got %q want %q", tc.reply, tc.owner, s, tc.want)
		}
	}
	got = got[:n]
	if suggestMemory(context.Background(), infer, nil, nil) != "" || len(got) != 5 {
		t.Fatal("no owner text must not call the model")
	}
}

func TestMemoryOnChatKeepsChatPrefix(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: "s"}, {Role: "user", Content: "q"}}
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: memorySuggestSystem}, {Role: "user", Content: "Known facts:"}}}
	on, ok := memoryOnChat(spec, hist, "a")
	got := on.Messages
	if !ok || got[3].own >= 0 {
		t.Fatal("the memory question must be marked as Outpost's own")
	}
	if len(got) != 4 || got[0].Content != "s" || got[1].Content != "q" || got[2].Role != "assistant" || got[2].Content != "a" || got[3].Role != "user" {
		t.Fatalf("%+v", got)
	}
	other := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "x"}}}
	if o, ok := memoryOnChat(other, hist, "a"); ok || len(o.Messages) != 1 {
		t.Fatal("unrelated call changed")
	}
}

// A task in a project is planned with the project's memory (and the facts for
// everywhere); a task outside a project gets none.
func TestTaskMemory(t *testing.T) {
	c := chatController(t)
	m := c.mem()
	m.mu.Lock()
	m.list = []Memory{{ID: "a", Text: "Uses Go 1.26."}, {ID: "b", Text: "The dice app rolls d20.", Project: "proj_x"}, {ID: "c", Text: "Other project fact.", Project: "proj_y"}}
	m.mu.Unlock()
	got := c.taskMemory(&Task{ProjectID: "proj_x"})
	if !strings.Contains(got, "Uses Go 1.26.") || !strings.Contains(got, "rolls d20") || strings.Contains(got, "Other project") {
		t.Fatalf("project task memory: %q", got)
	}
	if got := c.taskMemory(&Task{}); got != "" {
		t.Fatalf("no project: %q", got)
	}
}

// The memory question follows a chat prompt with tools only while that keeps
// the node from reading the prompt again; a model that reads it again anyway
// goes back to a prompt of its own, on that node only.
func TestMemRideFallsBackPerModel(t *testing.T) {
	var r memRide
	if !r.ok("n1", "m") {
		t.Fatal("a model starts out allowed")
	}
	r.note("n1", "m", 8000, 7900) // reused: fine
	r.note("n1", "m", 500, 0)     // too small to judge by
	if !r.ok("n1", "m") {
		t.Fatal("a good ride or a small prompt turned it off")
	}
	r.note("n1", "m", 8000, 300) // read almost everything again: once can be another request on the slot
	r.note("n1", "m", 8000, 7900)
	r.note("n1", "m", 8000, 300)
	if !r.ok("n1", "m") {
		t.Fatal("single misses with a good ride between them turned it off")
	}
	r.note("n1", "m", 8000, 300) // twice in a row
	if r.ok("n1", "m") {
		t.Fatal("a model that reads the prompt again must fall back")
	}
	if !r.ok("n2", "m") || !r.ok("n1", "other") {
		t.Fatal("the fallback is per node and model")
	}
}

// An answer that never came asked for no fact, so it uses up none of the chat's questions.
func TestFailedAnswersUseNoMemoryQuestion(t *testing.T) {
	c := chatController(t)
	c.settings.MemorySuggestOff = false
	c.lives = hbLives(map[string]*Heartbeat{})
	m := mux2(c)
	var made struct{ ID string }
	json.Unmarshal(chatDo(m, "POST", "/api/chats", `{"text":"hello"}`).Body.Bytes(), &made)
	ch := c.getChat(made.ID)
	waitChatIdle(t, ch, 2)
	if ch.msgCopy(1).Error == "" || ch.MemTries != 0 {
		t.Errorf("error %q, %d questions counted", ch.msgCopy(1).Error, ch.MemTries)
	}
	c.lives = hbLives(map[string]*Heartbeat{"n": {LoadedModel: "m", InferenceRdy: true}})
	specs, mu := &[]InferenceSpec{}, &sync.Mutex{}
	fakeInferNode(t, c, "n", specs, mu)
	chatDo(m, "POST", "/api/chats/"+made.ID+"/messages", `{"text":"hello again"}`)
	waitChatIdle(t, ch, 4)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.Messages[3].Error != "" || ch.MemTries != 1 {
		t.Errorf("error %q, %d questions counted, want 1", ch.Messages[3].Error, ch.MemTries)
	}
}
