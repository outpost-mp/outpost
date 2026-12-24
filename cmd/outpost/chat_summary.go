package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"
)

// When a chat outgrows the model's context, two things stand in for the messages that are cut (docs/roadmap/long-chat-memory.md
// has the measurements behind this):
//
//   - Notes, in the system message. The model reads the part about to be cut and writes the lines the notes still lack; they
//     are added below the ones there are. Only when the notes outgrow their room does it write them anew, shorter: every
//     rewriting loses and changes things, and what the model wrote last fell off the end. The cut moves in steps of
//     historyChunk messages, so this happens about once every four turns and the node's cached prompt start stays valid in between.
//   - Excerpts, next to the newest message: the passages of the cut messages that share words with it, word for word. They
//     bring back what no notes can hold, such as the lines of a file, and cost no model call.
//
// If the notes cannot be made, the old messages are just dropped, and the answer says so.

const (
	summaryReserve  = 2000 // characters kept free in the budget for the notes at least
	summaryMsgClip  = 1500 // characters of one answer that go into the request for notes, at most
	summaryUserClip = 4000 // the same for what the person wrote: that is where the facts are
	summaryMsgLeast = 200  // and at least, for both: when that is still too much, the oldest messages are left out
	excerptChunk    = 400  // characters of one passage to look for
)

// notesRoom is how many characters the notes and the excerpts may take in a history budget of so many characters.
func notesRoom(budget int) (notes, excerpts int) {
	notes = min(max(budget/5, summaryReserve-200), 6000)
	if budget >= 3*summaryReserve {
		excerpts = min(max(budget/6, 1000), 4000)
	}
	return notes, excerpts
}

// historyLostNote is shown under an answer the model gave without the earlier messages, or a summary of them.
const historyLostNote = "The model's context is full, so earlier messages were left out of this answer. Loading the model with a bigger context on the Nodes page makes room for them."

// historyShortNote is shown when all earlier messages went along, but long ones not in full.
const historyShortNote = "Long earlier messages were shortened in the middle to fit the model's context."

const notesSystem = "You keep the notes of a long conversation. Its older messages are about to be removed, and your notes are all that stays of them. " +
	"Read the messages and write the notes that are still missing, one short fact per line, each line starting with \"- \".\n" +
	"Write down: who the people are; what the user wants, decided or rejected, and why; rules the user set for the answers; and every name, number, date, " +
	"price, address, code, file name and setting that belongs to the user's own matter, copied exactly.\n" +
	"When a message changes something, write the new value and what it replaces, such as \"- Meeting is on 5 May now (not 3 May)\".\n" +
	"Leave out general knowledge, explanations and advice that anybody could look up: they need no line at all.\n" +
	"Do not repeat what the notes already say. When nothing is missing, write only: none"

const notesShortenSystem = "You keep the notes of a long conversation. They have become too long. Write them again, shorter, one short fact per line, each line starting with \"- \".\n" +
	"Keep every name, number, date, price, address, code, file name and setting exactly, every decision with its reason, and every rule the user set for the answers. " +
	"The notes are in the order things were said: where two disagree, keep only the later one. Join lines about the same thing. " +
	"Leave out general knowledge, advice, finished small talk and open questions of no weight."

// notesHead stands in front of the notes in the system message.
const notesHead = "\n\nThe start of this conversation no longer fits, so these notes stand in for it. They are in the order things were said: where two disagree, the later one holds.\n"

// summaryKey identifies a run of messages by their content.
func summaryKey(msgs []ChatMessage) string {
	h := sha256.New()
	for _, m := range msgs {
		h.Write([]byte(m.Role + "\x00" + m.Content + "\x01"))
	}
	return hex.EncodeToString(h.Sum(nil))[:24]
}

// summaryRequest is the text sent to the model: the notes so far, if any, and the messages to take notes of, in about room
// characters. A long chat that moves to a model with a small context has hundreds of messages to read at once, and a request
// larger than the context is refused.
func summaryRequest(prev string, msgs []ChatMessage, room int) string {
	const label = 16 // "Assistant: " and the blank line
	room -= len(prev) + 100
	least := func(m ChatMessage, c int) int {
		if m.Role == "user" {
			return c * summaryUserClip / summaryMsgClip
		}
		return c
	}
	size := func(c int) (n int) {
		for _, m := range msgs {
			n += min(len(m.Content), least(m, c)) + label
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
		b.WriteString("Notes so far:\n" + prev + "\n\nMessages to add notes of:\n")
	} else {
		b.WriteString("Messages to take notes of:\n")
	}
	for _, m := range msgs {
		who := "User"
		if m.Role == "assistant" {
			who = "Assistant"
		}
		b.WriteString(who + ": " + cutMiddle(strings.TrimSpace(m.Content), least(m, msgClip)) + "\n\n")
	}
	return b.String()
}

// cutMiddle shortens t to about n bytes by taking out its middle.
func cutMiddle(t string, n int) string {
	const gap = "\n[…]\n"
	if len(t) <= n || n <= len(gap) {
		return t
	}
	head := (n - len(gap)) * 2 / 3
	return clipBytes(t, head) + gap + clipEnd(t, n-len(gap)-head)
}

// noteLines are the lines of a model's notes, without a heading, a code fence or a last line cut in half.
func noteLines(text string, cut bool) []string {
	var out []string
	lines := strings.Split(strings.TrimSpace(text), "\n")
	if cut && len(lines) > 1 {
		lines = lines[:len(lines)-1]
	}
	for _, l := range lines {
		l = strings.TrimSpace(l)
		bare := strings.ToLower(strings.Trim(l, "-*•. \t"))
		if bare == "" || bare == "none" || strings.HasPrefix(l, "```") {
			continue
		}
		out = append(out, l)
	}
	return out
}

// addNotes puts the lines of text that prev does not have yet below it.
func addNotes(prev, text string, cut bool) string {
	have := map[string]bool{}
	for _, l := range strings.Split(prev, "\n") {
		have[strings.TrimSpace(l)] = true
	}
	for _, l := range noteLines(text, cut) {
		if have[l] {
			continue
		}
		have[l] = true
		if prev != "" {
			prev += "\n"
		}
		prev += l
	}
	return prev
}

// trimNotes makes notes fit n bytes without a model, by taking lines out of the middle: the first ones say what the
// conversation is about, and the last ones hold the newest word on things.
func trimNotes(notes string, n int) string {
	if len(notes) <= n {
		return notes
	}
	lines := strings.Split(notes, "\n")
	size := len(notes)
	for len(lines) > 2 && size > n {
		at := len(lines) / 3
		size -= len(lines[at]) + 1
		lines = append(lines[:at:at], lines[at+1:]...)
	}
	return cutMiddle(strings.Join(lines, "\n"), n)
}

// excerpts returns the passages of msgs that share the most telling words with ask, word for word and in their order, in
// about room bytes; "" when none does.
func excerpts(msgs []ChatMessage, ask string, room int) string {
	if room <= 0 || strings.TrimSpace(ask) == "" {
		return ""
	}
	ix := &stashIndex{}
	who := make([]string, 0, len(msgs))
	for _, m := range msgs {
		name := "User"
		if m.Role == "assistant" {
			name = "Assistant"
		}
		for _, p := range chunkText("", m.Content, excerptChunk, 0) {
			ix.ps = append(ix.ps, p)
			who = append(who, name)
		}
	}
	ix.build()
	scores, _ := ix.bm25(clipBytes(ask, 2000))
	order := make([]int, 0, len(scores))
	top := 0.0
	for i, s := range scores {
		order = append(order, i)
		top = max(top, s)
	}
	slices.SortFunc(order, func(a, b int) int {
		if scores[a] != scores[b] {
			return cmp.Compare(scores[b], scores[a])
		}
		return b - a // the later of two equal ones
	})
	var take []int
	for _, i := range order {
		n := len(ix.ps[i].Text) + len(who[i]) + 5
		if scores[i] < top*0.4 {
			break
		}
		if n <= room {
			take, room = append(take, i), room-n
		}
	}
	slices.Sort(take)
	var b strings.Builder
	for _, i := range take {
		b.WriteString("[" + who[i] + "] " + ix.ps[i].Text + "\n")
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
			out[i].Content = cutMiddle(t, each)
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
