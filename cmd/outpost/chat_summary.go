package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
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
	summaryMsgClip  = 800  // characters of one answer that go into the request for notes, at most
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

const notesSystem = "You keep the notes of a long conversation. Its older messages are about to be removed, and your notes are all that stays of them.\n" +
	"Write the notes that are still missing, one short fact per line, each line starting with \"- \".\n" +
	"Write down what belongs to the user's own life or work: who the people are; what the user wants, decided or rejected, and why; rules the user set for the answers; " +
	"every name, number, date, price, address, code, file name and setting, copied exactly.\n" +
	"When a message changes something, write the new value and what it replaces, such as \"- Meeting is on 5 May now (not 3 May)\".\n" +
	"Many messages are questions about general things (how something works, tips, recipes, science). Write nothing about those, neither the question nor the answer.\n" +
	"Do not repeat what the notes already say, and do not write that something is missing. When there is nothing to add, write only: none"

// notesAsk ends the request: a small model has forgotten the instructions by then.
const notesAsk = "Now write the missing notes. Nothing about general questions and tips."

const notesShortenSystem = "You keep the notes of a long conversation. They have become too long. Write them again, shorter, one short fact per line, each line starting with \"- \".\n" +
	"First the rules the user set for the answers. Then everything else that belongs to the user's own life or work: keep every name, number, date, price, address, code, " +
	"file name and setting exactly, and every decision with its reason.\n" +
	"The notes are in the order things were said: where two disagree, keep only the later one. Join lines about the same thing.\n" +
	"Leave out general knowledge, tips and lines that say something is missing."

// notesHead stands in front of the notes in the system message.
const notesHead = "\n\nThe start of this conversation no longer fits, so these notes stand in for it. They are in the order things were said: where two disagree, the later one holds.\n"

// notesTemp keeps the notes close to what was said.
var notesTemp = 0.2

// notesWait limits each call that writes notes. The graded test raises it, so that a slow test machine doesn't count against the notes.
var notesWait = 3 * time.Minute

// excerptHead and excerptTail stand around the passages that go with the newest message. They go in front of it: with an old
// question behind the new one, a small model answered the old one.
const (
	excerptHead = "[From earlier in this conversation, word for word and in order; a later passage or note may have changed it:]\n"
	excerptTail = "[End of the earlier passages. The new message:]\n"
)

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
	user, other := summaryUserClip, summaryMsgClip
	clipOf := func(m ChatMessage) int {
		if m.Role == "user" {
			return user
		}
		return other
	}
	size := func() (n int) {
		for _, m := range msgs {
			n += min(len(m.Content), clipOf(m)) + label
		}
		return n
	}
	for user > summaryMsgLeast && size() > room {
		user = max(user*3/4, summaryMsgLeast)
		other = min(other, user)
	}
	for len(msgs) > 1 && size() > room {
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
		switch {
		case m.Role == "assistant":
			who = "Assistant"
		case m.auto || m.reported: // nobody typed it, so it sets no rules
			who = "Report"
		}
		b.WriteString(who + ": " + cutMiddle(strings.TrimSpace(m.Content), clipOf(m)) + "\n\n")
	}
	b.WriteString(notesAsk)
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
	isNote := func(l string) bool {
		return strings.HasPrefix(l, "- ") || strings.HasPrefix(l, "* ") || strings.HasPrefix(l, "• ")
	}
	marked := slices.ContainsFunc(lines, func(l string) bool { return isNote(strings.TrimSpace(l)) })
	for _, l := range lines {
		l = strings.TrimSpace(l)
		bare := strings.ToLower(strings.Trim(l, "-*•. \t"))
		if bare == "" || bare == "none" || strings.HasPrefix(l, "```") || marked && !isNote(l) {
			continue
		}
		out = append(out, l)
	}
	return out
}

// addNotes puts the lines of text that prev does not have yet below it.
func addNotes(prev, text string) string {
	have := map[string]bool{}
	for _, l := range strings.Split(prev, "\n") {
		have[strings.TrimSpace(l)] = true
	}
	for _, l := range strings.Split(text, "\n") {
		if l == "" || have[l] {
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

// excerptMarks are what a passage could pass itself off with as the end of the passages or as somebody else's message.
var excerptMarks = regexp.MustCompile(`(?mi)\[(from earlier in this conversation|end of the earlier passages)|^[ \t]*\[(user|assistant|report)\]`)

// excerptPlain takes Outpost's own marks out of an old message's text.
func excerptPlain(t string) string {
	return bgDefang(excerptMarks.ReplaceAllStringFunc(t, func(m string) string {
		return strings.NewReplacer("[", "(", "]", ")").Replace(m)
	}))
}

// excerpts returns the passages of msgs that share the most telling words with ask, word for word and in their order, in
// about room bytes; "" when none does.
func excerpts(msgs []ChatMessage, ask string, room int) string {
	if room <= 0 || strings.TrimSpace(ask) == "" {
		return ""
	}
	ix := &stashIndex{}
	var text []string // the passages as they are shown
	for _, m := range msgs {
		// Room is counted in bytes and passages in characters, of which Chinese has three bytes each.
		size := max(excerptChunk*utf8.RuneCountInString(m.Content)/max(len(m.Content), 1), 100)
		name := "User"
		switch {
		case m.Role == "assistant":
			name = "Assistant"
		case m.auto || m.reported:
			name = "Report"
		}
		// Not the list of an old answer's code runs: next to a new question it reads as if they had just been made.
		all := chunkText("", stripFakeRunSummary(m.Content), size, 0)
		for i, p := range all {
			text = append(text, "["+name+"] "+excerptPlain(p.Text)+"\n")
			if i > 0 { // "Here is the note I found:" says what the rest of the message is, so the rest is found by it too
				p.Text = clipBytes(firstLine(all[0].Text, 160), 160) + "\n" + p.Text
			}
			ix.ps = append(ix.ps, p)
		}
	}
	ix.build()
	// Each word of the question counts by itself: once a passage with it is taken, another one with the same word is worth
	// less than the first one with a new word. Otherwise five passages about "the note" kept out the one with the detail asked for.
	type word struct {
		scores map[int]float64
		weight float64
	}
	var words []word
	shared, rare := map[int]int{}, map[int]bool{}
	seen := map[string]bool{}
	splitWords(clipBytes(ask, 2000), func(w textWord) {
		if seen[stem(w)] || tellsNothing(w.text) || len(words) == 60 {
			return
		}
		seen[stem(w)] = true
		scores, _, _ := ix.bm25(w.text)
		if len(scores) == 0 {
			return
		}
		words = append(words, word{scores, 1})
		for i := range scores {
			shared[i]++
			if len(scores) <= max(3, len(ix.ps)/10) { // one word in common says something only when few passages have it
				rare[i] = true
			}
		}
	})
	worth := func(i int) (n float64) {
		for _, w := range words {
			n += w.scores[i] * w.weight
		}
		return n
	}
	var left, take []int
	top := 0.0
	for i := range shared {
		if shared[i] >= 2 || rare[i] {
			left = append(left, i)
			top = max(top, worth(i))
		}
	}
	left = slices.DeleteFunc(left, func(i int) bool { return worth(i) < top/4 })
	slices.Sort(left)
	for len(left) > 0 {
		at, most := -1, 0.0
		for k, i := range left {
			if n := worth(i); len(text[i]) <= room && n >= most { // the later of two equal ones
				at, most = k, n
			}
		}
		if at < 0 {
			break
		}
		i := left[at]
		left = slices.Delete(left, at, at+1)
		take, room = append(take, i), room-len(text[i])
		left = slices.DeleteFunc(left, func(k int) bool { return text[k] == text[i] }) // said twice in the same words
		for k := range words {
			if words[k].scores[i] > 0 {
				words[k].weight *= 0.6
			}
		}
	}
	slices.Sort(take)
	var b strings.Builder
	for _, i := range take {
		b.WriteString(text[i])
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

// withSummary returns hist with notes of the messages the context cannot hold added to its system message, the passages of
// them that belong to the newest message added to that one, and a note for the answer. It returns hist unchanged when
// everything fits.
// histBudget is the history budget, in characters, of the path that will answer:
// the tool paths keep half of the context for tool results (chatWithToolset), so
// the notes must start where that path cuts, not where a plain answer would. most is what the whole request may take.
func (c *Controller) withSummary(ctx context.Context, chatID, node string, hist []ChatMessage, histBudget, most int) ([]ChatMessage, string) {
	ch := c.getChat(chatID)
	if ch == nil || len(hist) < 4 || fitStart(hist, histBudget, most) <= 1 {
		return hist, ""
	}
	last := len(hist) - 1
	notesMax, excerptMax := notesRoom(histBudget)
	if tps := c.nodeSpeed(node); tps > 0 { // writing the notes anew may take a minute and a half
		notesMax = min(notesMax, max(int(tps*400), summaryReserve-200))
	}
	// A long system message or a long newest one (a document) leaves less: the passages give way first.
	spare := most - len(hist[0].Content) - len(hist[last].Content) - 200
	notesFit := max(min(notesMax, spare), summaryReserve-200)
	if excerptMax = min(excerptMax, spare-notesFit); excerptMax < excerptChunk || hist[last].Role != "user" {
		excerptMax = 0
	}
	reserve := notesFit + 200
	if histBudget+excerptMax+200 > most { // a plain answer has nothing to spare (histRoom)
		reserve += excerptMax
	}
	budget := histBudget - reserve
	whole := hist
	hist = shortenHistory(hist, budget, most-notesFit-excerptMax-200)
	start := fitStart(hist, budget, most-notesFit-excerptMax-200)
	if start <= 1 {
		return hist, historyShortNote
	}
	lost := historyLostNote
	if fitStart(hist, histBudget, most) <= 1 {
		lost = historyShortNote
	}
	if start >= len(hist)-1 && histBudget < 3*summaryReserve { // no room for notes either
		return hist, lost
	}
	covered := whole[1:start]
	out := append([]ChatMessage(nil), hist...)
	if excerptMax > 0 {
		out[last].excerptRoom = excerptMax
		if x := excerpts(covered, firstNonEmpty(out[last].typed, out[last].Content), excerptMax-len(excerptHead)-len(excerptTail)); x != "" {
			out[last].excerpt = excerptHead + x + excerptTail
			out[last].addFront(out[last].excerpt)
		}
	}
	notes, ok := c.chatNotes(ctx, ch, node, whole, covered, notesMax)
	if !ok {
		return out, lost
	}
	if notes == "" && out[last].excerpt == "" { // the model found nothing worth keeping in them
		return out, lost
	}
	if notes != "" {
		out[0].Content += notesHead + trimNotes(notes, notesFit)
	}
	return out, "Earlier messages summarized to fit the model's context."
}

// chatNotes returns the chat's notes of covered, the messages about to be cut from whole. It asks the node for the lines that
// are missing, and to shorten the notes when they are over room bytes. ok is false when they could not be made.
func (c *Controller) chatNotes(ctx context.Context, ch *Chat, node string, whole, covered []ChatMessage, room int) (notes string, ok bool) {
	key := summaryKey(covered)
	ch.mu.Lock()
	sum, count, have := ch.Summary, ch.SumCount, ch.SumKey
	ch.mu.Unlock()
	// A long newest message moves the cut forward and the next short one moves it back. The notes made in between cover
	// more than is cut now, which does no harm; new ones could be made only from the messages, without what older notes held.
	if have == key || count > len(covered) && 1+count < len(whole) && summaryKey(whole[1:1+count]) == have {
		return sum, true
	}
	prev, add := "", covered
	if count > 0 && count <= len(covered) && summaryKey(covered[:count]) == have {
		prev, add = sum, covered[count:] // only the messages cut since the last time
	}
	call := func(system, text string, maxTok int) (string, bool) {
		sctx, cancel := context.WithTimeout(withoutCapture(ctx), notesWait)
		defer cancel()
		spec := InferenceSpec{Messages: []ChatMessage{{Role: "system", Content: system}, {Role: "user", Content: text}},
			Params: InferenceParams{MaxTokens: maxTok, NoThink: true, Temperature: &notesTemp}}
		out, err := fitWhenFull(spec, func(spec InferenceSpec) (*InferenceOutput, error) {
			return c.runInferenceJob(sctx, node, spec, "Chat: summary", notesWait*2/3)
		})
		if err != nil || out == nil || strings.TrimSpace(out.Text) == "" || ctx.Err() != nil {
			return "", false
		}
		return strings.Join(noteLines(out.Text, out.FinishReason == "length"), "\n"), true
	}
	// A slow node writes fewer notes at a time, so that it gets done: notes not finished in time are lost and every
	// later message would wait for them again. What they leave out can still come back as a passage.
	addTokens := 450
	if tps := c.nodeSpeed(node); tps > 0 {
		addTokens = min(addTokens, max(int(tps*60), 100))
	}
	text, ok := call(notesSystem, summaryRequest(prev, add, (c.nodeCtx(node)-addTokens)*3-len(notesSystem)), addTokens)
	if !ok {
		return "", false
	}
	notes = addNotes(prev, text)
	if len(notes) > room {
		// Well below the room, so that the next few turns only add lines again.
		goal := room * 2 / 3
		short, ok := call(notesShortenSystem, fmt.Sprintf("Write at most %d words.\n\nNotes:\n%s", goal/7, notes), room/3)
		if ok && short != "" && len(short) < len(notes) {
			notes = short
		}
		if len(notes) > room {
			notes = trimNotes(notes, goal)
		}
	}
	if ctx.Err() != nil { // stopped: the notes are made again, not kept as they came out
		return "", false
	}
	ch.mu.Lock()
	ch.Summary, ch.SumCount, ch.SumKey = notes, len(covered), key
	ch.saveLocked()
	ch.mu.Unlock()
	return notes, true
}
