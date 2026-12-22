package main

import (
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

func TestFitStartMatchesFitHistory(t *testing.T) {
	msgs := []ChatMessage{{Role: "system", Content: "s"}}
	for i := 0; i < 40; i++ {
		msgs = append(msgs, ChatMessage{Role: "user", Content: strings.Repeat("u", 200)}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 200)})
	}
	s := fitStart(msgs, 3000)
	if s <= 1 || s%historyChunk != 1 {
		t.Fatalf("start %d", s)
	}
	if got := fitHistory(msgs, 3000); len(got) != len(msgs)-s+1 || got[1].Content != msgs[s].Content {
		t.Fatalf("fitHistory disagrees with fitStart: %d msgs", len(got))
	}
	if fitStart(msgs, 1<<30) != 1 {
		t.Fatal("all fit")
	}
}

func TestSummaryRequestClips(t *testing.T) {
	r := summaryRequest("old notes", []ChatMessage{{Role: "user", Content: strings.Repeat("x", 5000)}, {Role: "assistant", Content: "ok"}})
	if !strings.Contains(r, "Summary so far:\nold notes") || !strings.Contains(r, "Assistant: ok") || len(r) > 2000 {
		t.Fatalf("request %q", r[:80])
	}
	if summaryKey([]ChatMessage{{Role: "user", Content: "a"}}) == summaryKey([]ChatMessage{{Role: "user", Content: "b"}}) {
		t.Fatal("keys collide")
	}
}

// A long chat gets a summary in its system message instead of silently losing its start.
func TestLongChatIsSummarized(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].LoadPrefs.Ctx = 2048 // a small context: the history budget is a few thousand characters
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	ch := &Chat{ID: "chat_long", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir()}
	c.mu.Lock()
	c.chats[ch.ID] = ch
	c.mu.Unlock()
	var hist []ChatMessage
	hist = append(hist, ChatMessage{Role: "system", Content: "sys"})
	for i := 0; i < 30; i++ {
		hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprintf("question %d %s", i, strings.Repeat("q", 300))},
			ChatMessage{Role: "assistant", Content: fmt.Sprintf("answer %d %s", i, strings.Repeat("a", 300))})
	}
	out, note := c.withSummary(t.Context(), ch.ID, "n", hist, (2048-512)*3)
	if note == "" || !strings.Contains(out[0].Content, "these notes stand in") || !strings.Contains(out[0].Content, "echo:") {
		t.Fatalf("note %q system %q", note, out[0].Content)
	}
	if len(out) != len(hist) || out[1].Content != hist[1].Content {
		t.Fatal("messages must stay as they are; fitHistory cuts them later")
	}
	mu.Lock()
	calls := len(specs)
	mu.Unlock()
	// Same history again: the stored summary is reused, no second call.
	if _, note2 := c.withSummary(t.Context(), ch.ID, "n", hist, (2048-512)*3); note2 == "" {
		t.Fatal("second pass lost the summary")
	}
	mu.Lock()
	again := len(specs)
	mu.Unlock()
	if again != calls {
		t.Fatalf("summarized again: %d calls then %d", calls, again)
	}
	// Short chats are left alone.
	if _, n := c.withSummary(t.Context(), ch.ID, "n", hist[:5], (2048-512)*3); n != "" {
		t.Fatal("a short chat was summarized")
	}
}

// CH-3: an answer that goes through the tool path cuts the history at half the
// budget, so the summary must start there too. A conversation between half and
// the full budget used to lose its oldest turns without a summary.
func TestToolPathChatIsSummarizedAtItsOwnCut(t *testing.T) {
	c, ch, _ := clusterFixture(t)
	c.nodes["n"].LoadPrefs.Ctx = 16384
	ctxTok := c.nodeCtx("n")
	maxOut := chatOutCap(ctxTok, c.nodeSpeed("n"))
	full := (ctxTok - maxOut) * 3
	hist := []ChatMessage{{Role: "system", Content: "sys"}}
	for i := 0; chatChars(hist) < full*13/20; i++ {
		hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprintf("question %d %s", i, strings.Repeat("q", 150))},
			ChatMessage{Role: "assistant", Content: fmt.Sprintf("answer %d %s", i, strings.Repeat("a", 150))})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "and now?"})
	if fitStart(hist, full-summaryReserve) != 1 || fitStart(hist, full/2) <= 1 {
		t.Fatalf("the rig needs a history between half and the full budget (%d chars, full %d)", chatChars(hist), full)
	}
	msg := c.answerChatNode(t.Context(), ch.ID, "auto", hist, false, nil, func() {})
	if msg.Error != "" {
		t.Fatalf("answer failed: %s", msg.Error)
	}
	ch.mu.Lock()
	sum, covered := ch.Summary, ch.SumCount
	ch.mu.Unlock()
	if sum == "" || covered == 0 {
		t.Fatalf("no summary was made for a chat the tool path cuts (note %q)", msg.Note)
	}
	if !strings.Contains(msg.Note, "summarized") {
		t.Errorf("note %q", msg.Note)
	}
	// Every message is either in the request or covered by the summary.
	req := fitHistory(func() []ChatMessage {
		h := append([]ChatMessage(nil), hist...)
		h[0].Content += "\n\nThe start of this conversation no longer fits, so these notes stand in for it:\n" + sum
		return h
	}(), full/2)
	if dropped := len(hist) - len(req); dropped > covered {
		t.Fatalf("%d messages are cut from the request but the summary covers only %d", dropped, covered)
	}
}
