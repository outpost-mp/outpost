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
	s := fitStart(msgs, 3000, 3000)
	if s <= 1 || s%historyChunk != 1 {
		t.Fatalf("start %d", s)
	}
	if got := fitHistory(msgs, 3000); len(got) != len(msgs)-s+1 || got[1].Content != msgs[s].Content {
		t.Fatalf("fitHistory disagrees with fitStart: %d msgs", len(got))
	}
	if fitStart(msgs, 1<<30, 1<<30) != 1 {
		t.Fatal("all fit")
	}
}

func TestSummaryRequestClips(t *testing.T) {
	r := summaryRequest("old notes", []ChatMessage{{Role: "user", Content: strings.Repeat("x", 5000)}, {Role: "assistant", Content: "ok"}}, 10_000)
	if !strings.Contains(r, "Summary so far:\nold notes") || !strings.Contains(r, "Assistant: ok") || len(r) > 2000 {
		t.Fatalf("request %q", r[:80])
	}
	// 400 messages for a small context: shorter pieces of all of them, or, past that, only the newest.
	var many []ChatMessage
	for i := range 400 {
		many = append(many, ChatMessage{Role: "user", Content: fmt.Sprintf("#%d %s", i, strings.Repeat("y", 900))})
	}
	if r := summaryRequest("", many, 100_000); len(r) > 100_000 || !strings.Contains(r, "#0 ") || !strings.Contains(r, "#399 ") {
		t.Errorf("%d characters for a room of 100,000", len(r))
	}
	if r := summaryRequest("old", many, 10_000); len(r) > 10_000 || strings.Contains(r, "#0 ") || !strings.Contains(r, "#399 ") {
		t.Errorf("%d characters for a room of 10,000", len(r))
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
	out, note := c.withSummary(t.Context(), ch.ID, "n", hist, (2048-512)*3, (2048-512)*3)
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
	if _, note2 := c.withSummary(t.Context(), ch.ID, "n", hist, (2048-512)*3, (2048-512)*3); note2 == "" {
		t.Fatal("second pass lost the summary")
	}
	mu.Lock()
	again := len(specs)
	mu.Unlock()
	if again != calls {
		t.Fatalf("summarized again: %d calls then %d", calls, again)
	}
	// Short chats are left alone.
	if _, n := c.withSummary(t.Context(), ch.ID, "n", hist[:5], (2048-512)*3, (2048-512)*3); n != "" {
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
	if fitStart(hist, full-summaryReserve, full) != 1 || fitStart(hist, full/2, full) <= 1 {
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
	req := fitHistoryIn(func() []ChatMessage {
		h := append([]ChatMessage(nil), hist...)
		h[0].Content += "\n\nThe start of this conversation no longer fits, so these notes stand in for it:\n" + sum
		return h
	}(), full/2, full)
	if dropped := len(hist) - len(req); dropped > covered {
		t.Fatalf("%d messages are cut from the request but the summary covers only %d", dropped, covered)
	}
}

// When the earlier messages do not fit and there is no summary of them, the answer says so.
func TestLostHistoryIsSaid(t *testing.T) {
	c := chatController(t) // no node: a summary cannot be made
	c.mu.Lock()
	c.chats["chat_l"] = &Chat{ID: "chat_l", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir()}
	c.mu.Unlock()
	hist := []ChatMessage{{Role: "system", Content: "sys"}}
	for range 10 {
		hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("q", 900)}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 900)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "and now?"})
	for budget, want := range map[int]string{2500: historyLostNote, 9000: historyLostNote, 100_000: ""} {
		if out, note := c.withSummary(t.Context(), "chat_l", "gone", hist, budget, budget); note != want || len(out) != len(hist) {
			t.Errorf("budget %d: %q", budget, note)
		}
	}
}

// A long system message leaves the conversation a share of the budget, and a small budget does not lose most of it to the grid.
func TestFitStartKeepsAConversation(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: strings.Repeat("s", 9000)}}
	for range 11 {
		hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("q", 184)}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 184)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "and now?"})
	for budget := 1500; budget < 20_000; budget += 100 {
		start := fitStart(hist, budget, 2*budget)
		fits := min(max(budget-9000-24, min(budget/3, 2*budget-9000-24), 0)/200, len(hist)-2) // messages before the newest one
		if kept := len(hist) - 1 - start; kept > fits || kept < min(fits, 2)-1 || fits > 9 && kept < fits-9 {
			t.Errorf("budget %d: %d messages kept, %d fit", budget, kept, fits)
		}
		if hist[start].Role != "user" {
			t.Errorf("budget %d: starts with the %s", budget, hist[start].Role)
		}
	}
}

// With a small context and long messages the last few stay, shortened, and the summary is not made again on every turn.
func TestLongMessagesInASmallContext(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].LoadPrefs.Ctx = 8192
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu)
	c.mu.Lock()
	c.chats["chat_s"] = &Chat{ID: "chat_s", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir()}
	c.mu.Unlock()
	hist := []ChatMessage{{Role: "system", Content: strings.Repeat("s", 5000)}}
	const turns = 24
	for i := range turns {
		hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprintf("question %d %s?", i, strings.Repeat("q", 1500))})
		out, note := c.withSummary(t.Context(), "chat_s", "n", hist, 4096*3/2, 4096*3)
		req := fitHistoryIn(out, 4096*3/2, 4096*3)
		if note == historyLostNote {
			t.Errorf("turn %d: %s", i, note)
		}
		if last := req[len(req)-1].Content; last != hist[len(hist)-1].Content {
			t.Errorf("turn %d: the newest message was changed", i)
		}
		if i > 0 && (len(req) < 4 || !strings.HasPrefix(req[len(req)-2].Content, fmt.Sprintf("answer %d ", i-1))) {
			t.Errorf("turn %d: the model sees only %d messages", i, len(req))
		}
		hist = append(hist, ChatMessage{Role: "assistant", Content: fmt.Sprintf("answer %d %s", i, strings.Repeat("a", 1500))})
	}
	if mu.Lock(); len(specs) == 0 || len(specs) > turns*2/3 {
		t.Errorf("%d summaries in %d turns", len(specs), turns)
	}
	mu.Unlock()
}

// A plain answer never asks for more than the context holds, however long the newest message is.
func TestPlainRequestStaysInItsBudget(t *testing.T) {
	hist := []ChatMessage{{Role: "system", Content: strings.Repeat("s", 9000)}}
	for range 40 {
		hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("q", 900)}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 900)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("n", 15_000)})
	for _, budget := range []int{24_100, 26_000, 30_000, 50_000} {
		if n := chatChars(fitHistory(hist, budget)); n > budget {
			t.Errorf("budget %d: %d characters", budget, n)
		}
		if n := chatChars(fitHistoryIn(hist, budget/2, budget)); n > budget {
			t.Errorf("budget %d of %d: %d characters", budget/2, budget, n)
		}
	}
}

// What fits goes along untouched; when long messages had to be shortened the answer says so.
func TestShortenedMessagesAreSaid(t *testing.T) {
	c := chatController(t)
	c.mu.Lock()
	c.chats["chat_h"] = &Chat{ID: "chat_h", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir()}
	c.mu.Unlock()
	hist := []ChatMessage{{Role: "system", Content: "sys"}}
	for range 2 {
		hist = append(hist, ChatMessage{Role: "user", Content: strings.Repeat("q", 2300)}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 2300)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "fix it"})
	out, note := c.withSummary(t.Context(), "chat_h", "gone", hist, 9600, 9600)
	if note != "" || chatChars(out) != chatChars(hist) {
		t.Errorf("fits, but %q and %d of %d characters", note, chatChars(out), chatChars(hist))
	}
	out, note = c.withSummary(t.Context(), "chat_h", "gone", hist, 8000, 8000)
	if note != historyShortNote || len(out) != len(hist) || chatChars(out) > 8000 {
		t.Errorf("%q, %d messages, %d characters", note, len(out), chatChars(out))
	}
}

// A summary that covers more than is cut now is used again, not replaced by one made without what it held.
func TestSummaryIsKeptWhenTheCutMovesBack(t *testing.T) {
	c := chatController(t)
	hist := []ChatMessage{{Role: "system", Content: "sys"}}
	for i := range 20 {
		hist = append(hist, ChatMessage{Role: "user", Content: fmt.Sprint("q", i, strings.Repeat("q", 400))}, ChatMessage{Role: "assistant", Content: strings.Repeat("a", 400)})
	}
	hist = append(hist, ChatMessage{Role: "user", Content: "and now?"})
	c.mu.Lock()
	c.chats["chat_b"] = &Chat{ID: "chat_b", Node: "auto", Created: time.Now(), Updated: time.Now(), dir: c.chatsDir(),
		Summary: "The otter is called Nib.", SumCount: 36, SumKey: summaryKey(hist[1:37])}
	c.mu.Unlock()
	out, note := c.withSummary(t.Context(), "chat_b", "gone", hist, 10_000, 10_000) // no node: a new one could not be made
	if !strings.Contains(out[0].Content, "Nib") || note == historyLostNote {
		t.Errorf("%q", note)
	}
}
