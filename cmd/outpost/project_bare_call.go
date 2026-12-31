package main

// A local model that has no look-ups left writes one more as text, also when asked again, so the owner's request for a
// change started nothing and the chat showed the raw call. Outpost starts the task itself, with the owner's own words,
// and never shows such a call. Nothing of the call is used: it may be an echo of something the model read.

import (
	"regexp"
	"slices"
	"strings"
)

const (
	unsureHold    = "Outpost was not sure that you asked for this change, so the plan waits for you"
	bareCallAgain = "The owner asked for a change and your answer only asks to read more, which no tool can do now, so nothing was started. " +
		"Write your answer again without a tool call, with the [start task] block for what the owner asked: the task can read and change the files."
	bareCallNote  = "The model gave no answer, also when asked again, so Outpost started a task with your own words."
	noLookupsNote = "**The model ran out of look-ups before it could answer.** Ask again, or name the file to look at."

	bareCallProse = 400 // bytes beside a call that still make the answer nothing but the call
)

var (
	// changeOrderRe: a sentence that begins as an order to change the project's files, at once ("Fix …") or after a
	// look ("Find the cause and fix it"). Looking, checking, planning and merging alone are not such orders.
	changeOrderRe = regexp.MustCompile(`(?i)^(?:(?:hi|hello|hey|thanks|please|pls|now|then|next|also|and|so|ok(?:ay)?|first(?:ly)?|finally|when you (?:can|get a chance)|(?:can|could|will) you|i(?:['’]d| would) like you to|i (?:want|need) you to|let['’]?s|(?:start|create|make) a task to)[\s,:!]+)*` +
		`(?:(?:find|investigate|look|figure|check|debug|reproduce|track)\b[^?]*?\b(?:and|then) (?:then |also |please )?)?` +
		`(?:add|build|change|clean|convert|create|delete|document|extend|fix|handle|implement|improve|make|move|port|refactor|remove|rename|replace|rewrite|speed|split|support|update|write)\b`)
	// explainRe: a sentence that wants to be told something.
	explainRe = regexp.MustCompile(`(?i)^(?:(?:hi|hello|hey|please|and|so|now|can you|could you|will you|would you)[\s,:!]+)*(?:what|why|how|where|who|which|when|is|are|does|do|did|tell|explain|show|describe|summari[sz]e|list|check|look|review|read|walk)\b`)
	// forbidRe: something is not to be done.
	forbidRe = regexp.MustCompile(`(?i)\b(?:don['’]?t|do not|never|no need|leave (?:it|that|the))\b`)
	// tryAgainRe: a follow-up with no request of its own.
	tryAgainRe = regexp.MustCompile(`(?i)\b(?:try (?:it |that )?again|once more|go ahead|please do(?: it)?)\b|^(?:please )?(?:retry|do it)[.! ]*$`)
	// announceRe: a last sentence that only says what the model is about to look at.
	announceRe = regexp.MustCompile(`(?i)^(?:(?:now|so|first|ok(?:ay)?)[\s,]+)*(?:let me|i['’]ll|i will|i need to|i(?:['’]m| am) going to) (?:(?:also|first|now|quickly|take a|have a) )*(?:look|check|read|search|see|find|examine|open)\b`)
	// politeAskRe: an order put as a question.
	politeAskRe = regexp.MustCompile(`(?i)\b(?:please|pls|can you|could you|will you)\b`)
	// waitFirstRe: they want to see something, or be asked, before the work.
	waitFirstRe = regexp.MustCompile(`(?i)\b(?:wait|hold off|not yet|approv\w*|show me|let me see|until (?:i|we)\b|(?:do not|don['’]?t) (?:build|start|change|touch|do|implement)\w*|before (?:you )?(?:do|start|chang|build|writ|touch)\w*)\b`)
	// wrappedCallRe ends at whichever closer comes first, so that an answer after an unclosed wrapper is kept.
	wrappedCallRe = regexp.MustCompile(`(?ims)^ {0,3}<tool_call>.*?(?:</function>(?:\s*</tool_call>)?|</tool_call>|\z)`)
	openCallRe    = regexp.MustCompile(`(?ims)^ {0,3}<[ \t]*function[ \t]*=.*?(?:</function>(?:\s*</tool_call>)?|\z)`)
	strayCloseRe  = regexp.MustCompile(`(?im)^ {0,3}</tool_call>[ \t]*$`)
)

// ordersChange reports whether some sentence of s orders a change. plainOrder asks more, of every sentence: a
// request with a second sentence that says "it" is still a request. A question beside it is more than Outpost can judge.
func ordersChange(s string) bool {
	order := false
	for _, x := range saidSentences(s) {
		at := changeOrderRe.FindStringIndex(x)
		asks := strings.HasSuffix(x, "?")
		switch {
		case asks && (at == nil || !politeAskRe.MatchString(x[:at[1]])):
			return false
		case at != nil && !explainRe.MatchString(x) && !noOrderRe.MatchString(x[:at[1]]) && !nothingRe.MatchString(x[at[1]:]):
			order = true
		}
	}
	return order
}

// stripCalls takes out of an answer the tool calls that nothing ran, outside code fences and quoted lines.
func stripCalls(text string) (string, bool) {
	if !unreadCall(text) {
		// The other spellings count only when the answer is nothing else.
		if calls, rest := textToolCalls(text, projectReadTools); len(calls) > 0 && rest == "" {
			return "", true
		}
		return text, false
	}
	masked, restore := maskQuoted(text)
	masked = openCallRe.ReplaceAllString(wrappedCallRe.ReplaceAllString(masked, ""), "")
	masked = strayCloseRe.ReplaceAllString(masked, "")
	return strings.TrimSpace(restore(masked)), true
}

// onlyCall reports whether an answer is a call, with no more than a few words about it.
func onlyCall(text string) bool {
	rest, had := stripCalls(text)
	return had && len(rest) <= bareCallProse && !asksBack(rest)
}

// triesAgain reports whether some sentence of s asks for the same once more.
func triesAgain(s string) bool {
	return slices.ContainsFunc(saidSentences(s), func(x string) bool {
		return tryAgainRe.MatchString(x) && !forbidRe.MatchString(x) && !explainRe.MatchString(x) && !strings.HasSuffix(x, "?")
	})
}

// asksSomething reports whether s is plainly a question or asks to be told something.
func asksSomething(s string) bool {
	said := saidSentences(s)
	return len(said) > 0 && explainRe.MatchString(said[0]) ||
		slices.ContainsFunc(said, func(x string) bool { return strings.HasSuffix(x, "?") })
}

// saysNothing reports whether text, an answer that starts nothing, also answers nothing: a call, a block Outpost cannot
// read, or words about what the model is going to look at.
func saysNothing(text string) bool {
	t := strings.TrimSpace(text)
	if t == "" || onlyCall(t) {
		return true
	}
	if len(t) > bareCallProse || asksBack(t) {
		return false
	}
	said := saidSentences(t)
	return unreadBlock(t) || len(said) > 0 && announceRe.MatchString(said[len(said)-1])
}

// earlierAsk is what the owner asked before their newest message, when nothing was started since.
func (c *Controller) earlierAsk(chatID string) string {
	ch := c.getChat(chatID)
	if ch == nil {
		return ""
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	seen := 0
	for _, m := range slices.Backward(ch.Messages) {
		if len(m.Tasks)+len(m.Threads) > 0 {
			return ""
		}
		if m.Role != "user" || m.Auto != "" || m.From != "" {
			continue
		}
		if seen++; seen == 1 {
			continue // the newest
		}
		if ordersChange(m.Text) || !asksSomething(m.Text) && !tryAgainRe.MatchString(m.Text) {
			return m.Text
		}
		if seen > 3 {
			break
		}
	}
	return ""
}

// requested is the change the owner asked for, in their own words, and whether it is plainly an order. "" when they
// asked a question, want to be asked first, or wrote too little to go by.
func (c *Controller) requested(chatID, owner string) (ask string, clear bool) {
	ask = strings.TrimSpace(owner)
	clear = ordersChange(ask)
	if !clear && triesAgain(ask) {
		before := strings.TrimSpace(c.earlierAsk(chatID))
		if before == "" {
			return "", false
		}
		clear = ordersChange(before)
		ask = before + "\n\nThen they wrote: " + ask
	} else if !clear && (asksSomething(ask) || forbidRe.MatchString(ask) || len(tellingWords(ask)) < 3) {
		return "", false
	}
	if askFirst(ask) != "" || recurringAsk(ask) ||
		len(ask) > maxChatMsgChars/2 || !holdsStart(ask, startBlock(ask)) {
		return "", false
	}
	return ask, clear
}

// askForCall is what an answer that answers nothing is asked, when the owner asked for a change; nil when it does not
// apply. When the model starts nothing then either, Outpost does. Where the words are not plainly an order, the plan
// waits for the owner.
func (c *Controller) askForCall(chatID, owner, text string) *nextAsk {
	if !c.isMainChat(chatID) || !saysNothing(text) {
		return nil
	}
	ask, clear := c.requested(chatID, owner)
	if ask == "" {
		return nil
	}
	next := &nextAsk{prompt: bareCallAgain, own: func(text, again string) (string, string) {
		if again != "" && !saysNothing(again) {
			return again, "" // it answered after all
		}
		rest, _ := stripCalls(text)
		if unreadBlock(rest) {
			rest = "" // the model's own block must not run into Outpost's
		}
		start := ask
		if waitFirstRe.MatchString(start) || ordersPlan(start) {
			start = "Plan only\n" + start // projectBlocks keeps the mark only where the words may ask to wait
		}
		return joinParagraphs(rest, startBlock(start)), bareCallNote
	}}
	if !clear {
		next.hold = unsureHold
	}
	return next
}
