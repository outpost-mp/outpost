package main

import (
	"encoding/json"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestCleanChatTitle(t *testing.T) {
	cases := map[string]string{
		"\"Fixing a Go race condition\"":   "Fixing a Go race condition",
		"Title: Pasta dough basics.\nMore": "Pasta dough basics",
		"**Planning a trip to Lisbon**":    "Planning a trip to Lisbon",
		"":                                 "",
		"ok":                               "",
		"one two three four five six seven eight nine ten eleven twelve thirteen": "",
	}
	for in, want := range cases {
		if got := cleanChatTitle(in); got != want {
			t.Errorf("cleanChatTitle(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestChatGetsModelTitle(t *testing.T) {
	autoTitleOff = false
	t.Cleanup(func() { autoTitleOff = true })
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := mux2(c)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats", strings.NewReader(`{"text":"hello there"}`)))
	var created struct{ ID string }
	json.Unmarshal(rec.Body.Bytes(), &created)
	for i := 0; i < 3000; i++ { // 30 s, as waitChatIdle
		ch := c.getChat(created.ID)
		ch.mu.Lock()
		title := ch.Title
		ch.mu.Unlock()
		if title == "Greeting a stranger" {
			mu.Lock()
			last := specs[len(specs)-1]
			mu.Unlock()
			if last.Messages[len(last.Messages)-1].Content != chatTitleAsk || !last.Params.NoThink || last.Params.MaxTokens != 32 {
				t.Fatalf("title call %+v", last)
			}
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("the chat was not renamed")
}
