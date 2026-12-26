package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

func pictureRig(t *testing.T) (*Controller, func(path, body string) *httptest.ResponseRecorder) {
	c := chatController(t)
	c.models["m"] = &ModelRec{Name: "m", Status: "ready", HFFiles: []string{"mmproj-x.gguf"}}
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats", c.handleNewChat)
	m.HandleFunc("POST /api/chats/{id}/messages", c.handleChatSend)
	return c, func(path, body string) *httptest.ResponseRecorder {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", path, strings.NewReader(body)))
		return rec
	}
}

// A picture that cannot be saved: the message went out without it, the answer was about nothing, and with no text the
// message was gone.
func TestPictureThatCannotBeSaved(t *testing.T) {
	c, do := pictureRig(t)
	if err := os.WriteFile(c.chatsDir(), nil, 0o600); err != nil { // no folder can be made there
		t.Fatal(err)
	}
	body := fmt.Sprintf(`{"text":"what is this?","images":[{"name":"a.png","type":"image/png","data":%q}]}`, onePixelPNG)
	if rec := do("/api/chats", body); rec.Code != 507 || !strings.Contains(rec.Body.String(), "not sent") {
		t.Errorf("a new chat: %d %s", rec.Code, rec.Body)
	}
	c.chatMu.Lock()
	n := len(c.chats)
	ch := &Chat{ID: "c1", Node: "auto", dir: c.chatsDir()}
	c.chats["c1"] = ch
	c.chatMu.Unlock()
	if n != 0 {
		t.Errorf("%d empty chats left", n)
	}
	rec := do("/api/chats/c1/messages", body)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if rec.Code != 507 || len(ch.Messages) != 0 || ch.Busy != "" {
		t.Errorf("in a chat: %d %s, %d messages, busy %q", rec.Code, rec.Body, len(ch.Messages), ch.Busy)
	}
}

// A vision node that rests for a moment after a failed call: a question with a picture was refused at once with "no node
// has a Vision model loaded", while one without a picture waited.
func TestPictureWaitsForItsNode(t *testing.T) {
	for _, node := range []string{"auto", "n", "model:m"} {
		c, do := pictureRig(t)
		c.mu.Lock()
		c.liveLocked("n").cooldown = time.Now().Add(300 * time.Millisecond)
		c.mu.Unlock()
		rec := do("/api/chats", fmt.Sprintf(`{"text":"what is this?","node":%q,"images":[{"name":"a.png","type":"image/png","data":%q}]}`, node, onePixelPNG))
		if rec.Code != 200 {
			t.Errorf("%s: %d %s", node, rec.Code, rec.Body)
			continue
		}
		for _, ch := range c.chats {
			waitChatIdle(t, ch, 2)
			if n := len(ch.Messages); n != 2 || ch.Messages[1].Error != "" || len(ch.Messages[0].Images) != 1 {
				t.Errorf("%s: %+v", node, ch.Messages)
			}
		}
	}
	c, do := pictureRig(t)
	c.models["m"].HFFiles = nil
	if rec := do("/api/chats", fmt.Sprintf(`{"text":"what is this?","node":"n","images":[{"name":"a.png","type":"image/png","data":%q}]}`, onePixelPNG)); rec.Code != 400 {
		t.Errorf("a model that reads no pictures: %d", rec.Code)
	}
}

// The note under a 👎 is offered to be remembered. When the person changes or clears it, the offer goes with it.
func TestChangedNoteChangesTheOffer(t *testing.T) {
	c := chatController(t)
	c.settings.MemorySuggestOff = false
	ch := &Chat{ID: "c1", dir: c.chatsDir(), Messages: []ChatMsg{{ID: "q", Role: "user", Text: "hi"}, {ID: "a", Role: "assistant", Text: "hello"}}}
	c.chats["c1"] = ch
	m := http.NewServeMux()
	m.HandleFunc("POST /api/chats/{id}/react", c.handleChatReact)
	for _, step := range []struct{ react, note, offer string }{{"👎", "too long", "too long"}, {"👎", "too short", "too short"}, {"👎", "", ""}, {"👎", "no jokes", "no jokes"}, {"", "", ""}} {
		rec := httptest.NewRecorder()
		m.ServeHTTP(rec, httptest.NewRequest("POST", "/api/chats/c1/react", strings.NewReader(fmt.Sprintf(`{"msg_id":"a","react":%q,"note":%q}`, step.react, step.note))))
		if a := ch.Messages[1]; rec.Code != 200 || a.Suggest != step.offer || a.SuggestRule != (step.offer != "") {
			t.Errorf("after %+v: %d, offers %q (rule %v)", step, rec.Code, a.Suggest, a.SuggestRule)
		}
	}
}
