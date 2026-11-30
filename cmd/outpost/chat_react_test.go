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
		for i := 0; i < 300; i++ {
			ch := c.getChat(id)
			ch.mu.Lock()
			busy := ch.Busy
			ch.mu.Unlock()
			if busy == "" {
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
