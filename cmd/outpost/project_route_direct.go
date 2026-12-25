package main

// A clear request for a review in the project chat starts its thread without asking the chat model.
//
// The prompt says that a review belongs in a thread, and says it again right before the message (threadReminder). Local
// models still wrote the review themselves now and then ("The module is small, so I can answer directly"), and one kept
// writing in the project chat for five minutes while the routing model had been 99% sure of a thread after five seconds.
// So a message that can only be read one way is not put to the chat model at all: the thread starts at once, also while
// every node is busy. Everything else is decided as before.
//
// The test for "one way" is deliberately narrow: a missed request only means that the chat model decides, but a
// thread nobody asked for is a nuisance.
//
// The same goes for "Tell the review thread to also check the LICENSE file." when exactly one thread fits the name
// (toldThread): on a real cluster the chat models lost that message in most tries.

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const routeVerbs = `(?:review|investigate|look into|analy[sz]e|audit|assess|evaluate)`

var (
	// politeRe is what may stand before the request itself.
	politeRe = regexp.MustCompile(`(?i)^(?:(?:hi|hello|hey|ok|okay|now|then|next|so)\b[\s,!.:-]*)*(?:(?:(?:can|could|would|will) you|i(?:'d| would) like you to|i (?:want|need) you to|please)\b[\s,]*)*`)
	// surelyRe: these words make what follows a request. "Can you" does not: "Can you analyze images?" is a question.
	surelyRe  = regexp.MustCompile(`(?i)\b(?:please|you to)\b`)
	askVerbRe = regexp.MustCompile(`(?i)^(?:(?:carefully|thoroughly|fully|properly)\s+)?` + routeVerbs + `\s+(\S)`)
	askNounRe = regexp.MustCompile(`(?i)^(?:do|write|give me|carry out|perform)\s+(?:an?|the)\s+(?:[\w-]+\s+){0,3}?(?:review|audit|write[- ]?up)\s+(?:of|on|about)\s+(\S)`)
	// plainObjectRe is how the thing to look at starts when nothing before it made it a request. Without it "Audit log
	// is empty" and "Review comments are missing" would read as requests.
	plainObjectRe = regexp.MustCompile(`(?i)^(?:the|a|an|all|both|every|each|any|our|my|this|how|why|what|whether|which)\b|^[\w-]*[./][\w./-]*\w`)
	// notNowRe is a message that leans on something said before or on an existing thread, or that is about another time.
	notNowRe = regexp.MustCompile(`(?i)\b(also|too|as well|again|still|continue|instead|above|earlier|previous|your|threads?|tasks?|` +
		`wait|first|until|when you|later|tomorrow|tonight|after|before|once|if|unless|whenever|every time|from now on|always)\b`)
	wholeRe = regexp.MustCompile(`(?i)^(?:this|the|our|my)\s+(?:whole\s+|entire\s+)?(?:project|repo|repository|codebase|app|program)\b`)
	wordRe  = regexp.MustCompile(`[\p{L}\p{N}]+`)

	// pointingWords stand for something the thread would not know: its brief is only the message.
	pointingWords = routeWordSet("it its he she they them their that those these this we us i me you nothing")
	// vagueWords say nothing about which thing is meant.
	vagueWords = routeWordSet("a an the of on in at to for from with by and or not is are was were be been do does did has have had can could should would will may there here all both each every any some no " +
		"how why what when where which whether who so very much many more most new old last latest current same other whole full entire long " +
		"review reviews reviewed investigate look into analyze analyse audit assess evaluate write writeup up please carefully " +
		"change changes changed diff diffs pr prs pull request requests commit commits error errors failure failures failed fail bug bugs issue issues problem problems warning crash " +
		"output outputs result results log logs report reports finding findings test tests run runs " +
		"code file files function functions module modules class classes script scripts package page folder line lines example examples part parts thing things stuff work works " +
		"plan answer proposal idea ideas option options suggestion suggestions list draft reply response message text document data expression number numbers value values image images picture " +
		"project projects repo repository codebase app program")
)

func routeWordSet(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.Fields(s) {
		out[w] = true
	}
	return out
}

// namesSomething reports whether s says which thing it is about before it points at anything said elsewhere:
// "the parser module and how it ..." does, "the changes it made" does not.
func namesSomething(s string) bool {
	for _, w := range wordRe.FindAllString(strings.ToLower(s), -1) {
		switch {
		case pointingWords[w]:
			return false
		case len(w) > 1 && !vagueWords[w]:
			return true
		}
	}
	return false
}

// clearThreadAsk reports whether msg asks, on its own and in so many words, for work that belongs in a thread.
func clearThreadAsk(msg string) bool {
	msg = strings.TrimSpace(msg)
	if threadReminder(msg) == "" || notNowRe.MatchString(msg) {
		return false
	}
	lead := politeRe.FindString(msg)
	rest := msg[len(lead):]
	if m := askNounRe.FindStringSubmatchIndex(rest); m != nil {
		return wholeRe.MatchString(rest[m[2]:]) || namesSomething(rest[m[2]:])
	}
	m := askVerbRe.FindStringSubmatchIndex(rest)
	if m == nil {
		return false
	}
	object := rest[m[2]:]
	return (surelyRe.MatchString(lead) || plainObjectRe.MatchString(object)) && (wholeRe.MatchString(object) || namesSomething(object))
}

// threadAskTitle is the thread's title: the request without the polite words before it.
func threadAskTitle(msg string) string {
	msg = strings.TrimSpace(msg)
	t := oneLine(msg[len(politeRe.FindString(msg)):])
	if r, n := utf8.DecodeRuneInString(t); n > 0 {
		t = string(unicode.ToUpper(r)) + t[n:]
	}
	return strings.TrimRight(chatTitle(t), ".?! ")
}

func tellingWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range wordRe.FindAllString(strings.ToLower(s), -1) {
		if len(w) > 1 && !vagueWords[w] && !pointingWords[w] {
			out[w] = true
		}
	}
	return out
}

// mayContinueThread says whether msg may belong to one of the person's threads: it shares a telling word with a
// thread's title, or would get the same title (the message sent again, or edited).
func (c *Controller) mayContinueThread(p *Project, uid, msg string) bool {
	words, own := tellingWords(msg), threadAskTitle(msg)
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		title := th.Title
		th.mu.Unlock()
		if strings.EqualFold(title, own) {
			return true
		}
		for w := range tellingWords(title) {
			if words[w] {
				return true
			}
		}
	}
	return false
}

var (
	tellThreadRe = regexp.MustCompile(`(?i)^(?:tell|ask)\s+((?:the|my|our)\s+(?:.{1,100}?\s+)?thread)\s+to\s+(?:please\s+)?(\S.*)$`)
	// tellNotRe: the rest leans on something only the project chat knows, is about another time, asks for more than
	// passing it on, or is urgent (the message waits until the thread has answered).
	tellNotRe = regexp.MustCompile(`(?i)[.?!;:]\s+\S|^(?:what|which|whom|whose)\b|\b(again|still|continue|instead|above|earlier|previous|your|here|threads?|tasks?|` +
		`wait|until|when|later|tomorrow|tonight|after|before|once|if|unless|whenever|every time|from now on|always|stop|cancel|pause|abort|forget)\b`)
)

// tellAsk splits "Tell the review thread to also check the LICENSE file." into the thread it names and what to tell it.
func tellAsk(msg string) (ref, message string, ok bool) {
	msg = strings.TrimSpace(msg)
	m := tellThreadRe.FindStringSubmatch(msg[len(politeRe.FindString(msg)):])
	if m == nil || tellNotRe.MatchString(m[2]) {
		return "", "", false
	}
	for _, w := range wordRe.FindAllString(strings.ToLower(m[2]), -1) {
		if pointingWords[w] {
			return "", "", false
		}
	}
	return m[1], "Please " + strings.TrimRight(m[2], " .?!") + ".", true
}

// toldThread returns the thread the owner's newest message in the project chat names and what to tell it, when the
// message can only be read that way and exactly one thread fits.
func (c *Controller) toldThread(p *Project, ch *Chat) (id, message string, ok bool) {
	text, plain := directText(ch)
	if !plain {
		return "", "", false
	}
	ref, message, ok := tellAsk(text)
	if !ok {
		return "", "", false
	}
	th, err := c.findThread(p, c.chatOwnerOf(ch.ID), ref)
	if err != nil {
		return "", "", false
	}
	return th.ID, clip(message, maxChatMsgChars), true
}

// directAsk returns the newest message of the project chat ch and whether it is a clear request (clearThreadAsk).
func directAsk(ch *Chat) (string, bool) {
	text, plain := directText(ch)
	return text, plain && clearThreadAsk(text)
}

// directText returns the owner's newest message in the project chat ch when nothing is attached that would not travel
// to a thread: no picture, document, quoted answer or skill.
func directText(ch *Chat) (string, bool) {
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if len(ch.Messages) == 0 || ch.ParentID != "" {
		return "", false
	}
	m := ch.Messages[len(ch.Messages)-1]
	if m.Role != "user" || m.Auto != "" || m.From != "" || m.ReplyTo != "" || m.Skill != "" || len(m.Images)+len(m.Docs) > 0 {
		return "", false
	}
	return strings.TrimSpace(m.Text), true
}

// routeAtOnce starts the thread, or passes the message to the thread it continues, for a clear request in the project
// chat, and returns the answer that says so. ok is false when the chat model has to decide. The caller holds no lock.
func (c *Controller) routeAtOnce(ctx context.Context, p *Project, ch *Chat) (msg ChatMsg, ok bool) {
	uid := c.chatOwnerOf(ch.ID)
	if th, message, told := c.toldThread(p, ch); told && ctx.Err() == nil {
		return c.sendAtOnce(p, ch, th, message)
	}
	text, clear := directAsk(ch)
	if plain, ok := directText(ch); ok && !clear {
		th := c.meantThread(p, uid, plain)
		if th == nil {
			return msg, false
		}
		pk := c.awaitRouteDecision(ctx, ch.ID, plain)
		if pk == nil || pk.choice != "thread" || pk.threadID != th.ID || ctx.Err() != nil {
			return msg, false
		}
		return c.sendAtOnce(p, ch, th.ID, plain)
	}
	if !clear {
		return msg, false
	}
	msg = ChatMsg{Role: "assistant"}
	if c.mayContinueThread(p, uid, text) {
		// Only the routing model can tell a follow-up from new work here, and its pick is worth the short wait.
		pk := c.awaitRouteDecision(ctx, ch.ID, text)
		switch {
		case pk == nil || pk.conf < decideSure || ctx.Err() != nil:
			return ChatMsg{}, false
		case pk.choice == routeNewThread:
		case pk.choice == "thread" && pk.conf >= decideOverrule && c.routeThreadOK(p, ch.ID, pk.threadID):
			return c.sendAtOnce(p, ch, pk.threadID, text)
		default:
			return ChatMsg{}, false
		}
	}
	if ctx.Err() != nil {
		return ChatMsg{}, false
	}
	ids, err := c.startProjectThreads(p, ch.ID, []threadBlock{{title: threadAskTitle(text), brief: clip(text, maxChatMsgChars)}}, chatOutside(ch))
	if err != nil || len(ids) == 0 {
		return ChatMsg{}, false // the chat model answers, and says what is wrong if it tries the same
	}
	routeRuns.Delete(ch.ID)
	msg.Text, msg.Threads = "Started a thread for this:", ids
	msg.Note = `To get such an answer in this chat instead, add "here" to your message.`
	return msg, true
}

// sendAtOnce passes text on to a thread and returns the answer that says so. ok is false when the thread is gone.
func (c *Controller) sendAtOnce(p *Project, ch *Chat, threadID, text string) (msg ChatMsg, ok bool) {
	ids, note := c.sendToThreads(p, ch.ID, c.chatOwnerOf(ch.ID), []toThreadBlock{{ref: threadID, message: clip(text, maxChatMsgChars)}}, chatOutside(ch))
	if len(ids) == 0 {
		return ChatMsg{}, false
	}
	routeRuns.Delete(ch.ID)
	return ChatMsg{Role: "assistant", Text: "Sent your message to the thread:", Threads: ids, SentTo: ids, Note: note}, true
}

// awaitRouteDecision waits for the pick about the owner's message, as takeRouteDecision does, but leaves it in place
// for the chat model's answer. nil when there is no decision model, or it was too slow.
func (c *Controller) awaitRouteDecision(ctx context.Context, id, owner string) *routePick {
	v, ok := routeRuns.Load(id)
	if !ok {
		return nil
	}
	run := v.(*routeRun)
	t := time.NewTimer(max(time.Until(run.started.Add(routeDecideWait)), 0))
	defer t.Stop()
	select {
	case <-run.done:
		if run.pick != nil && run.owner == owner {
			return run.pick
		}
	case <-t.C:
	case <-ctx.Done():
	}
	return nil
}
