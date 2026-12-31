package main

// A local model that has no look-ups left writes one more as text, also when asked again, so the owner's request for a
// change started nothing and the chat showed the raw call. Outpost starts the task itself, with the owner's own words,
// and never shows such a call. Nothing of the call is used: it may be an echo of something the model read.

import (
	"regexp"
	"strings"
)

const (
	bareCallAgain = "The owner asked for a change and your answer only asks to read more, which no tool can do now, so nothing was started. " +
		"Write your answer again without a tool call, with the [start task] block for what the owner asked: the task can read and change the files."
	bareCallNote  = "The model only asked to read more files, also when asked again, so Outpost started a task with your own words."
	noLookupsNote = "**The model ran out of look-ups before it could answer.** Ask again, or name the file to look at."

	bareCallProse = 400 // bytes beside a call that still make the answer nothing but the call
)

var (
	// changeOrderRe: a sentence that orders the project's files changed. Looking, checking, planning and merging are not.
	changeOrderRe = regexp.MustCompile(`(?i)^(?:(?:hi|hello|hey|thanks|please|pls|now|then|next|also|and|so|ok(?:ay)?|first(?:ly)?|finally|when you (?:can|get a chance)|(?:can|could|will) you|i(?:['’]d| would) like you to|i (?:want|need) you to|let['’]?s)[\s,:!]+)*` +
		`(?:add|build|change|clean|convert|create|delete|document|extend|fix|handle|implement|improve|make|move|port|refactor|remove|rename|replace|rewrite|speed|split|support|update|write)\b`)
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
		case at != nil && !noOrderRe.MatchString(x[:at[1]]) && !nothingRe.MatchString(x[at[1]:]):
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

// askForCall is what an answer that is only a call is asked, when the owner ordered a change; nil when it does not
// apply. When the model starts nothing then either, Outpost does.
func (c *Controller) askForCall(chatID, owner, text string) *nextAsk {
	if !c.isMainChat(chatID) || !onlyCall(text) || !ordersChange(owner) || askFirst(owner) != "" || recurringAsk(owner) ||
		len(owner) > maxChatMsgChars/2 || !holdsStart(owner, startBlock(owner)) {
		return nil
	}
	return &nextAsk{bareCallAgain, func(text, again string) (string, string) {
		if again != "" && !onlyCall(again) {
			return again, "" // it answered after all
		}
		rest, _ := stripCalls(text)
		ask := strings.TrimSpace(owner)
		if waitFirstRe.MatchString(ask) || ordersPlan(ask) {
			ask = "Plan only\n" + ask // projectBlocks keeps the mark only where the words may ask to wait
		}
		return joinParagraphs(rest, startBlock(ask)), bareCallNote
	}}
}
