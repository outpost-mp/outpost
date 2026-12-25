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
	// askVerbRe is a request that starts with the work: "review ...", "do a full review of ...".
	askVerbRe = regexp.MustCompile(`(?i)^(?:(?:carefully|thoroughly|fully|properly)\s+)?` + routeVerbs + `\s+(\S+(?:\s+\S+)?)`)
	askNounRe = regexp.MustCompile(`(?i)^(?:do|write|give me|run|carry out|perform)\s+(?:an?|the)\s+(?:[\w-]+\s+){0,3}?(?:review|audit|analysis|investigation|assessment|evaluation|write[- ]?up)\s+(?:of|on|for|about)\b`)
	// plainObjectRe is how the thing to look at starts when nothing polite came before. Without it "Audit log is empty"
	// and "Review comments are missing" would read as requests.
	plainObjectRe = regexp.MustCompile(`(?i)^(?:the|a|an|all|both|every|each|any|our|my|this|how|why|what|whether|which|if|for)\b|^[\w-]*[./][\w./-]*\w`)
	// earlierRe is a message that leans on something said before, on an existing thread, or that wants the answer here.
	earlierRe  = regexp.MustCompile(`(?i)\b(also|too|as well|again|still|continue|instead|above|earlier|previous|before you|you (?:said|wrote|suggested|found|made)|your|threads?|tasks?|wait|first|until|when you)\b`)
	pointingRe = regexp.MustCompile(`(?i)^(?:it|its|that|these|those|them|this(?:\s+(?:(?:project|repo|repository|codebase|app|program)\b)?)?|the\s+(?:plan|answer|proposal|idea|options?|suggestions?|list|draft|reply|response|message|text|results?|findings?|report|same|last|latest))(?:\W|$)`)
	wholeRe    = regexp.MustCompile(`(?i)^this\s+(?:project|repo|repository|codebase|app|program)\b`)
	routeStops = map[string]bool{}
)

func init() {
	for _, w := range strings.Fields("review reviews investigate look into analyze analyse analysis audit assess evaluate write writeup please could would whole full entire " +
		"module modules project code file files function functions package page report examples example with from that this what when where which whether their there they about does have handles handle works work treats takes find found issues problems") {
		routeStops[w] = true
	}
}

// clearThreadAsk reports whether msg asks, on its own and in so many words, for work that belongs in a thread.
func clearThreadAsk(msg string) bool {
	msg = strings.TrimSpace(msg)
	if threadReminder(msg) == "" || earlierRe.MatchString(msg) {
		return false
	}
	rest := msg[len(politeRe.FindString(msg)):]
	if askNounRe.MatchString(rest) {
		return true
	}
	m := askVerbRe.FindStringSubmatchIndex(rest)
	if m == nil {
		return false
	}
	object := rest[m[2]:]
	if pointingRe.MatchString(object) && !wholeRe.MatchString(object) {
		return false
	}
	polite := len(rest) < len(msg) && regexp.MustCompile(`(?i)\b(you|please)\b`).MatchString(msg[:len(msg)-len(rest)])
	return polite || plainObjectRe.MatchString(object)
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

func routeWords(s string) map[string]bool {
	out := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(s), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }) {
		if len(w) >= 4 && !routeStops[w] {
			out[w] = true
		}
	}
	return out
}

// mayContinueThread says whether msg shares a telling word with the title of one of the person's threads: it may then
// belong there.
func (c *Controller) mayContinueThread(p *Project, uid, msg string) bool {
	words := routeWords(msg)
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		title := th.Title
		th.mu.Unlock()
		for w := range routeWords(title) {
			if words[w] {
				return true
			}
		}
	}
	return false
}

// routeAtOnce starts the thread, or passes the message to the thread it continues, for a clear request in the project
// chat, and returns the answer that says so. ok is false when the chat model has to decide. The caller holds no lock.
func (c *Controller) routeAtOnce(ctx context.Context, p *Project, ch *Chat) (msg ChatMsg, ok bool) {
	ch.mu.Lock()
	uid, last := ch.Owner, ChatMsg{}
	if n := len(ch.Messages); n > 0 {
		last = ch.Messages[n-1]
	}
	main := ch.ParentID == ""
	ch.mu.Unlock()
	if !main || last.Role != "user" || last.Auto != "" || last.From != "" || last.ReplyTo != "" || last.Skill != "" || len(last.Images)+len(last.Docs) > 0 || !clearThreadAsk(last.Text) {
		return msg, false // a picture, a document or a quoted answer does not travel to the thread
	}
	text := strings.TrimSpace(last.Text)
	msg = ChatMsg{Role: "assistant"}
	if c.mayContinueThread(p, uid, text) {
		// Only the routing model can tell a follow-up from new work here, and its pick is worth the short wait.
		pk := c.awaitRouteDecision(ctx, ch.ID, text)
		switch {
		case pk == nil || pk.conf < decideSure || ctx.Err() != nil:
			return ChatMsg{}, false
		case pk.choice == routeNewThread:
		case pk.choice == "thread" && pk.conf >= decideOverrule && c.routeThreadOK(p, ch.ID, pk.threadID):
			ids, note := c.sendToThreads(p, ch.ID, uid, []toThreadBlock{{ref: pk.threadID, message: clip(text, maxChatMsgChars)}}, chatOutside(ch))
			if len(ids) == 0 {
				return ChatMsg{}, false
			}
			routeRuns.Delete(ch.ID)
			msg.Text, msg.Threads, msg.SentTo, msg.Note = "Sent your message to the thread:", ids, ids, note
			return msg, true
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
