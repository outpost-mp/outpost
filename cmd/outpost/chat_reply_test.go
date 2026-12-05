package main

import (
	"strings"
	"sync"
	"testing"
)

func lastUserContent(specs []InferenceSpec) string {
	ms := specs[len(specs)-1].Messages
	return ms[len(ms)-1].Content
}

func TestQuotedReply(t *testing.T) {
	c := chatController(t)
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	m := chatMux(c)
	m.HandleFunc("POST /api/chats/{id}/edit", c.handleChatEdit)
	id := newChatID(t, chatDo(m, "POST", "/api/chats", `{"text":"first question"}`))
	ch := c.getChat(id)
	waitChatIdle(t, ch, 2)
	ch.mu.Lock()
	first, ans := ch.Messages[0].ID, ch.Messages[1].ID
	ch.mu.Unlock()
	// Quote the first question; an id from nowhere is dropped.
	if rec := chatDo(m, "POST", "/api/chats/"+id+"/messages", `{"text":"and this?","reply_to":"`+first+`"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	waitChatIdle(t, ch, 4)
	mu.Lock()
	got := lastUserContent(specs)
	mu.Unlock()
	if !strings.Contains(got, "> first question") || !strings.HasSuffix(got, "and this?") {
		t.Fatalf("model did not get the quote: %q", got)
	}
	chatDo(m, "POST", "/api/chats/"+id+"/messages", `{"text":"plain","reply_to":"m_nowhere"}`)
	waitChatIdle(t, ch, 6)
	ch.mu.Lock()
	if rt := ch.Messages[4].ReplyTo; rt != "" {
		t.Fatalf("foreign reply id kept: %q", rt)
	}
	ch.mu.Unlock()
	mu.Lock()
	if strings.Contains(lastUserContent(specs), "> ") {
		t.Fatal("plain message was quoted")
	}
	mu.Unlock()
	// Editing the replying message keeps the quote.
	ch.mu.Lock()
	replyID := ch.Messages[2].ID
	ch.mu.Unlock()
	if rec := chatDo(m, "POST", "/api/chats/"+id+"/edit", `{"msg_id":"`+replyID+`","text":"and that?"}`); rec.Code != 200 {
		t.Fatal(rec.Body)
	}
	waitChatIdle(t, ch, 4)
	mu.Lock()
	got = lastUserContent(specs)
	mu.Unlock()
	if !strings.Contains(got, "> first question") || !strings.HasSuffix(got, "and that?") {
		t.Fatalf("edit lost the quote: %q", got)
	}
	_ = ans
}
