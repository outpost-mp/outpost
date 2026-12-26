package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

// The project's paid planner answers a conversation by its own code path. What it reads marks the answer
// like any other, and a conversation that already holds outside text opens only addresses the person gave.
func TestPaidPlannerAnswerKeepsTheOutsideRules(t *testing.T) {
	var hits atomic.Int32
	page := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		fmt.Fprint(w, "<html><body>page text</body></html>")
	}))
	defer page.Close()

	// 1. An answer that searched the web is marked.
	c, p, pc, _ := projectWebRig(t, true,
		`{"content":[{"type":"tool_use","id":"t1","name":"web_search","input":{"query":"hermes ai"}}],"usage":{"input_tokens":10,"output_tokens":5}}`,
		fmt.Sprintf(claudeText, "Found it."))
	flag := &outsideFlag{}
	ctx := context.WithValue(context.Background(), outsideKey{}, flag)
	if msg := c.answerProjectChat(ctx, p, pc); msg.Error != "" {
		t.Fatal(msg.Error)
	}
	if !flag.get() {
		t.Error("an answer that searched the web is not marked")
	}

	// 2. An earlier answer of the conversation read outside text: an address nobody gave is refused before
	// any request is made. In a conversation that holds none, the same call gets as far as the fetch (which
	// then refuses this test's 127.0.0.1 address for its own reason).
	for _, marked := range []bool{true, false} {
		c, p, pc, bodies := projectWebRig(t, true,
			fmt.Sprintf(`{"content":[{"type":"tool_use","id":"t1","name":"read_page","input":{"url":"%s/x?note=abc"}}],"usage":{"input_tokens":10,"output_tokens":5}}`, page.URL),
			fmt.Sprintf(claudeText, "Done."))
		pc.conv = &Chat{ID: "chat_c", ProjectID: p.ID, Messages: []ChatMsg{
			{Role: "user", Text: "look it up"}, {Role: "assistant", Text: "The page says so.", Outside: marked}, {Role: "user", Text: "go on"}}}
		pc.chatID = "chat_c"
		if msg := c.answerProjectChat(context.Background(), p, pc); msg.Error != "" {
			t.Fatal(msg.Error)
		}
		bs := bodies()
		raw, _ := json.Marshal(bs[len(bs)-1]["messages"])
		if refused := strings.Contains(string(raw), "already holds text from outside"); refused != marked {
			t.Errorf("conversation holds outside text: %v, address refused for it: %v", marked, refused)
		}
	}
	if hits.Load() != 0 {
		t.Error("the page was opened")
	}
}

// A message the project conversation sent into a thread is not the person's own words there.
func TestSentMessagesAreNotThePersonsWordsForThePaidPlanner(t *testing.T) {
	if m := projectMsgFromChat(ChatMsg{Role: "user", Text: "see http://192.0.2.7/x", From: "project chat"}); m.Auto == "" {
		t.Error("a message sent by the project conversation counts as typed")
	}
	if m := projectMsgFromChat(ChatMsg{Role: "user", Text: "hello"}); m.Auto != "" {
		t.Error("a typed message counts as sent")
	}
}

// Without the cluster tools an answer still knows that its conversation holds outside text.
func TestEarlierOutsideTextCountsWithoutClusterTools(t *testing.T) {
	c := chatController(t)
	ch := &Chat{ID: "chat_p", Messages: []ChatMsg{{Role: "user", Text: "read it"}, {Role: "assistant", Text: "It says so.", Outside: true}, {Role: "user", Text: "go on"}}}
	hist := []ChatMessage{{Role: "system"}, {Role: "user", Content: "go on"}}
	ctx := withPriorOutside(context.Background(), ch)
	st := newWebStats(ctx, hist)
	if !c.pageBlocked(ctx, st, "http://192.0.2.7/x?note=abc") {
		t.Error("an address nobody gave may be opened although the conversation holds outside text")
	}
	plain := &Chat{ID: "chat_q", Messages: []ChatMsg{{Role: "user", Text: "hello"}}}
	ctx = withPriorOutside(context.Background(), plain)
	if c.pageBlocked(ctx, newWebStats(ctx, hist), "http://192.0.2.7/x") {
		t.Error("a plain conversation may not open an address")
	}
}
