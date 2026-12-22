package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestChatReactions(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats", c.handleNewChat)
	m.HandleFunc("POST /api/chats/{id}/messages", c.handleChatSend)
	m.HandleFunc("POST /api/chats/{id}/react", c.handleChatReact)
	do := func(path, body string, want int) {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		if rec.Code != want {
			t.Fatalf("%s: %d %s", path, rec.Code, rec.Body)
		}
	}
	var created struct{ ID string }
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats", strings.NewReader(`{"text":"one"}`)))
	json.Unmarshal(rec.Body.Bytes(), &created)
	id := created.ID
	wait := func() *Chat {
		// Every state these tests wait for ends on an answer, so the count is even; 30 s as waitChatIdle.
		for i := 0; i < 3000; i++ {
			ch := c.getChat(id)
			ch.mu.Lock()
			busy, n := ch.Busy, len(ch.Messages)
			ch.mu.Unlock()
			if busy == "" && n > 0 && n%2 == 0 {
				return ch
			}
			time.Sleep(10 * time.Millisecond)
		}
		t.Fatal("no answer")
		return nil
	}
	ch := wait()
	ans, user := ch.Messages[1].ID, ch.Messages[0].ID
	do("/api/chats/"+id+"/react", `{"msg_id":"`+user+`","react":"👍"}`, 404) // only answers
	do("/api/chats/"+id+"/react", `{"msg_id":"`+ans+`","react":"smile"}`, 400)
	do("/api/chats/"+id+"/react", `{"msg_id":"`+ans+`","react":"👎","note":"too long"}`, 200)
	if m := c.getChat(id).Messages[1]; m.React != "👎" || m.ReactNote != "too long" {
		t.Fatalf("not saved: %+v", m)
	}
	do("/api/chats/"+id+"/messages", `{"text":"two"}`, 200)
	wait()
	mu.Lock()
	sys := specs[len(specs)-1].Messages[0].Content
	mu.Unlock()
	if !strings.Contains(sys, "Disliked") || !strings.Contains(sys, "too long") || !strings.Contains(sys, `"one"`) {
		t.Fatalf("feedback missing from system prompt: %q", sys)
	}
	do("/api/chats/"+id+"/react", `{"msg_id":"`+ans+`","react":""}`, 200)
	ch = c.getChat(id)
	ch.mu.Lock()
	got := reactionPrompt(ch)
	ch.mu.Unlock()
	if got != "" {
		t.Fatalf("cleared reaction still told: %q", got)
	}
}

func TestReactionRuleToInstructions(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_r", Title: "t", Instructions: "Be brief.", dir: c.chatsDir(),
		Messages: []ChatMsg{{ID: "m1", Role: "assistant", Text: "hi", Suggest: "Edit in place", SuggestRule: true}}}
	c.chatMu.Lock()
	c.chats[ch.ID] = ch
	c.chatMu.Unlock()
	rec := httptest.NewRecorder()
	c.handleMemorySuggestion(rec, httptest.NewRequest("POST", "/api/memory/suggestion", strings.NewReader(`{"chat":"chat_r","msg":"m1","text":"Edit in place","target":"instructions"}`)))
	if rec.Code != 200 {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if ch.Instructions != "Be brief.\n- Edit in place" || ch.Messages[0].Suggest != "" || ch.Messages[0].SuggestRule {
		t.Fatalf("instructions %q, message %+v", ch.Instructions, ch.Messages[0])
	}
	if len(c.mem().all()) != 0 {
		t.Fatal("went to memory as well")
	}
}
