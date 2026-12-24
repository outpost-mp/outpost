package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// When a chat outgrows the model's context, the oldest messages used to be dropped without a
// word. Now the part that is about to be cut is summarized once, by the same node, and the
// summary rides in the system message, so the model still knows what was decided and who is
// who. The cut moves in steps of four turns (historyChunk), so a summary is made about once
// every four turns and the node's cached prompt start stays valid in between. If the summary
// cannot be made, the old behaviour (just drop) applies.

const (
	summaryReserve   = 2000 // characters kept free in the budget for the summary
	summaryMaxChars  = 1800
	summaryMaxTokens = 450
	summaryMsgClip   = 1500 // characters of one message that go into the summary request, at most
	summaryMsgLeast  = 200  // and at least: when that is still too much, the oldest messages are left out
)

// historyLostNote is shown under an answer the model gave without the earlier messages, or a summary of them.
const historyLostNote = "The model's context is full, so earlier messages were left out of this answer. Loading the model with a bigger context on the Nodes page makes room for them."

// historyShortNote is shown when all earlier messages went along, but long ones not in full.
const historyShortNote = "Long earlier messages were shortened in the middle to fit the model's context."

const summarySystem = "You summarize the earlier part of a conversation so that it can continue without it. " +
	"Keep what a reader needs: the user's goals and preferences, facts and numbers given, decisions made, names, " +
	"file names and code identifiers, and open questions. Write plain notes in under 250 words, with no preamble."

// summaryKey identifies a run of messages by their content.
func summaryKey(msgs []ChatMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role + "\x00" + m.Content + "\x01"))
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// summaryRequest is the text sent to the model: the earlier summary, if any, and the messages to add to it, in about room
// characters. A long chat that moves to a model with a small context has hundreds of messages to sum up at once, and a request
// larger than the context is refused.
func summaryRequest(prev string, msgs []ChatMessage, room int) string {
	const label = 16 // "Assistant: " and the blank line
	room -= len(prev) + 100
	size := func(clip int) (n int) {
		for _, m := range msgs {
			n += min(len(m.Content), clip) + label
		}
		return n
	}
	msgClip := summaryMsgClip
	for msgClip > summaryMsgLeast && size(msgClip) > room {
		msgClip = max(msgClip*3/4, summaryMsgLeast)
	}
	for len(msgs) > 1 && size(msgClip) > room {
		msgs = msgs[1:]
	}
	var b strings.Builder
	if prev != "" {
		b.WriteString("Summary so far:\n" + prev + "\n\nMessages to add to it:\n")
	} else {
		b.WriteString("Conversation to summarize:\n")
	}
	for _, m := range msgs {
		who := "User"
		if m.Role == "assistant" {
			who = "Assistant"
		}
		t := strings.TrimSpace(m.Content)
		t = clip(t, msgClip)
		b.WriteString(who + ": " + t + "\n\n")
	}
	return b.String()
}

// recentKept is how many messages before the newest one a small context should at least show the model.
const recentKept = 5

// shortenHistory cuts long earlier messages in the middle when fewer than recentKept of them would fit whole. Half an
// answer still tells the model what the next question is about, and the cut, and with it the summary, then moves only every
// other turn: a summary costs a slow node as much time as the answer.
func shortenHistory(hist []ChatMessage, budget, most int) []ChatMessage {
	last := len(hist) - 1
	each := max(histRoom(hist, budget, most)/recentKept-16, 200) // characters of one message
	size := 0
	for _, m := range hist[max(1, last-recentKept):last] {
		size += len(m.Content) + 16
	}
	if size <= each*recentKept {
		return hist
	}
	out := append([]ChatMessage(nil), hist...)
	for i := 1; i < last; i++ {
		if t := out[i].Content; len(t) > each && out[i].own == 0 && out[i].ownAt == 0 {
			const gap = "\n[…]\n"
			head := (each - len(gap)) * 2 / 3
			out[i].Content = strings.ToValidUTF8(t[:head], "") + gap + strings.ToValidUTF8(t[len(t)-(each-len(gap)-head):], "")
		}
	}
	return out
}

// withSummary returns hist with a summary of the messages the context cannot hold added to
// its system message, and a note for the answer. It returns hist unchanged when everything
// fits or no summary could be made.
// histBudget is the history budget, in characters, of the path that will answer:
// the tool paths keep half of the context for tool results (chatWithToolset), so
// the summary must start where that path cuts, not where a plain answer would. most is what the whole request may take.
func (c *Controller) withSummary(ctx context.Context, chatID, node string, hist []ChatMessage, histBudget, most int) ([]ChatMessage, string) {
	ch := c.getChat(chatID)
	if ch == nil || len(hist) < 4 || fitStart(hist, histBudget, most) <= 1 {
		return hist, ""
	}
	budget := histBudget - summaryReserve
	whole := hist
	hist = shortenHistory(hist, budget, most-summaryReserve)
	start := fitStart(hist, budget, most-summaryReserve)
	if start <= 1 {
		return hist, historyShortNote
	}
	lost := historyLostNote
	if fitStart(hist, histBudget, most) <= 1 {
		lost = historyShortNote
	}
	if start >= len(hist)-1 && histBudget < 3*summaryReserve { // no room for a summary either
		return hist, lost
	}
	covered := whole[1:start]
	key := summaryKey(covered)
	ch.mu.Lock()
	sum, count, have := ch.Summary, ch.SumCount, ch.SumKey
	ch.mu.Unlock()
	// A long newest message moves the cut forward and the next short one moves it back. The summary made in between covers
	// more than is cut now, which does no harm; a new one could be made only from the messages, without what older summaries held.
	if sum != "" && count > len(covered) && 1+count < len(whole) && summaryKey(whole[1:1+count]) == have {
		key = have
	}
	if have != key {
		prev := ""
		add := covered
		if sum != "" && count > 0 && count <= len(covered) && summaryKey(covered[:count]) == have {
			prev, add = sum, covered[count:] // only the messages cut since the last summary
		}
		sctx, cancel := context.WithTimeout(withoutCapture(ctx), 3*time.Minute)
		defer cancel()
		spec := InferenceSpec{Messages: []ChatMessage{
			{Role: "system", Content: summarySystem},
			{Role: "user", Content: summaryRequest(prev, add, (c.nodeCtx(node)-summaryMaxTokens)*3-len(summarySystem))},
		}, Params: InferenceParams{MaxTokens: summaryMaxTokens, NoThink: true}}
		out, err := fitWhenFull(spec, func(spec InferenceSpec) (*InferenceOutput, error) {
			return c.runInferenceJob(sctx, node, spec, "Chat: summary", 2*time.Minute)
		})
		if err != nil || out == nil || strings.TrimSpace(out.Text) == "" || ctx.Err() != nil {
			return hist, lost
		}
		sum = strings.TrimSpace(out.Text)
		if r := []rune(sum); len(r) > summaryMaxChars {
			sum = string(r[:summaryMaxChars]) + "…"
		}
		ch.mu.Lock()
		ch.Summary, ch.SumCount, ch.SumKey = sum, len(covered), key
		ch.saveLocked()
		ch.mu.Unlock()
	}
	out := append([]ChatMessage(nil), hist...)
	out[0].Content += "\n\nThe start of this conversation no longer fits, so these notes stand in for it:\n" + sum
	return out, "Earlier messages summarized to fit the model's context."
}
