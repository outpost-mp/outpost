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
	summaryMsgClip   = 1500 // characters of one message that go into the summary request
)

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

// summaryRequest is the text sent to the model: the earlier summary, if any, and the messages to add to it.
func summaryRequest(prev string, msgs []ChatMessage) string {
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
		if r := []rune(t); len(r) > summaryMsgClip {
			t = string(r[:summaryMsgClip]) + "…"
		}
		b.WriteString(who + ": " + t + "\n\n")
	}
	return b.String()
}

// withSummary returns hist with a summary of the messages the context cannot hold added to
// its system message, and a note for the answer. It returns hist unchanged when everything
// fits or no summary could be made.
// histBudget is the history budget, in characters, of the path that will answer:
// the tool paths keep half of the context for tool results (chatWithToolset), so
// the summary must start where that path cuts, not where a plain answer would.
func (c *Controller) withSummary(ctx context.Context, chatID, node string, hist []ChatMessage, histBudget int) ([]ChatMessage, string) {
	ch := c.getChat(chatID)
	if ch == nil || len(hist) < 4 {
		return hist, ""
	}
	budget := histBudget - summaryReserve
	start := fitStart(hist, budget)
	if start <= 1 || start >= len(hist)-1 {
		return hist, ""
	}
	covered := hist[1:start]
	key := summaryKey(covered)
	ch.mu.Lock()
	sum, count, have := ch.Summary, ch.SumCount, ch.SumKey
	ch.mu.Unlock()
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
			{Role: "user", Content: summaryRequest(prev, add)},
		}, Params: InferenceParams{MaxTokens: summaryMaxTokens, NoThink: true}}
		out, err := c.runInferenceJob(sctx, node, spec, "Chat: summary", 2*time.Minute)
		if err != nil || out == nil || strings.TrimSpace(out.Text) == "" || ctx.Err() != nil {
			return hist, ""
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
