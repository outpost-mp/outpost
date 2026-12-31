package main

// What a small model gets wrong when it starts work, done by Outpost from the owner's own words: a task that the model
// only says it started, two tasks that it put into one, and an older plan that a new one replaces.

import (
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
)

const (
	ownWordsNote = "The model said that it was starting a task and wrote none, also when asked again, so Outpost started one with your own words."
	apartNote    = "You asked for separate tasks and the model wrote one, so Outpost started one for each of your points."
)

var (
	orderVerbRe = regexp.MustCompile(orderVerbPat)
	// noOrderRe, up to the verb: a wish, an opinion or a ban. nothingRe, after it: a ban put the other way round.
	noOrderRe    = regexp.MustCompile(`(?i)\b(?:never|not|no|don['’]?t|think|maybe|perhaps|wonder|guess)\b`)
	nothingRe    = regexp.MustCompile(`(?i)^\s*(?:nothing|none|not|never)\b`)
	claimsTaskRe = regexp.MustCompile(`(?i)\btasks?\b`)
	// leansRe: words that need the chat to be understood. "Delete old_notes.txt, I don't need it" says what "it" is.
	leansRe    = regexp.MustCompile(`(?i)\b(?:it|its|that|this|these|those|them|they|again|same|above|earlier|instead|both|threads?)\b`)
	partMarkRe = regexp.MustCompile(`(?:^|[\s:;,(])(\d{1,2})[.)]\s+`)
	apartRe    = regexp.MustCompile(`(?i)\bseparate tasks\b|\b(?:two|three|four|five) (?:different )?tasks(?:,? please)?\s*:|\btask for each\b`)
	notApartRe = regexp.MustCompile(`(?i)\b(?:not|no|don['’]?t|one|single)\b[^.:;\n]{0,30}\btasks?\b`)
)

// startOwnWords gives an answer that says it started a task, and twice had none, a task with the owner's own words. It
// leaves the answer alone unless again, what the model said when it was asked once more, still says so, and the words are
// a plain order that can be understood without the chat.
func (c *Controller) startOwnWords(chatID, text, again string) (string, string) {
	owner, _ := c.ownerAsk(chatID)
	if !c.isMainChat(chatID) || !claimsStart(again) || !plainOrder(owner, orderVerbRe) || !slices.ContainsFunc(startClaimRe.FindAllString(text, -1), claimsTaskRe.MatchString) {
		return text, ""
	}
	return strings.TrimSpace(text) + "\n\n[start task]\n" + strings.TrimSpace(owner) + "\n[/start task]", ownWordsNote
}

// plainOrder reports whether what the owner wrote orders work, all of it here and now, in words that stand alone.
// order is what makes a sentence one.
func plainOrder(s string, order *regexp.Regexp) bool {
	if strings.Contains(s, "[") || strings.Contains(s, "```") || recurringAsk(s) || askFirst(s) != "" || len(s) > maxChatMsgChars/2 {
		return false
	}
	said, any := saidSentences(s), false
	for _, x := range said {
		if strings.HasSuffix(x, "?") && !liftAskRe.MatchString(x) {
			return false // a question beside it: the model has more to answer than Outpost can judge
		}
		if at := leansRe.FindStringIndex(x); at != nil && len(tellingWords(x[:at[0]])) < 2 {
			return false
		}
		if at := order.FindStringIndex(x); at != nil && !noOrderRe.MatchString(x[:at[1]]) && !nothingRe.MatchString(x[at[1]:]) {
			any = true
		}
	}
	return any
}

// numberedParts are the points of a list written as "1. … 2. …", in one line or several. None without at least two in
// order from 1 on. lead is what stands before the first.
func numberedParts(s string) (parts []string, lead string) {
	from := -1
	for _, m := range partMarkRe.FindAllStringSubmatchIndex(s, -1) {
		if s[m[2]:m[3]] != strconv.Itoa(len(parts)+1+min(1, from+1)) {
			continue
		}
		if from >= 0 {
			parts = append(parts, strings.TrimSpace(s[from:m[0]]))
		} else {
			lead = s[:m[0]]
		}
		from = m[1]
	}
	if len(parts) == 0 {
		return nil, ""
	}
	return append(parts, strings.TrimSpace(s[from:])), lead
}

// tasksApart makes a task of each numbered point when the owner asked for separate tasks and the model wrote one for
// all of it. Each planner also gets the owner's whole message, with what it says beside the points.
func tasksApart(owner string, asks []string) ([]string, string) {
	if len(asks) != 1 || !apartRe.MatchString(owner) || notApartRe.MatchString(owner) {
		return asks, ""
	}
	parts, _ := numberedParts(owner)
	if len(parts) < 2 || len(parts) > maxChatTasks || slices.ContainsFunc(parts, func(s string) bool { return !plainOrder(s, orderRe) }) {
		return asks, ""
	}
	rest, planned := planOnly(asks[0])
	for _, p := range parts { // the one task must be for all of them: the model may have started with one on purpose
		if sharedWords(workWords(p), workWords(rest)) < 2 {
			return asks, ""
		}
	}
	if planned {
		for i := range parts {
			parts[i] = "Plan only\n" + parts[i]
		}
	}
	return parts, apartNote
}

var replacesRe = regexp.MustCompile(`(?i)\b(?:replac(?:es?|ing)|instead of|supersedes?)\b`)

// wroteSincePlan: the owner answered the plan, so it is theirs to decide.
func wroteSincePlan(msgs []TaskMessage) bool {
	for _, m := range slices.Backward(msgs) {
		if m.Kind == "plan" {
			return false
		}
		if m.Role == "user" {
			return true
		}
	}
	return false
}

// stopReplacedPlans stops the older plans that still wait in the thread of t when t's plan is there and replaces them:
// its request says that it replaces the task, by its id, or its name is the older one's and more ("Command line for
// stats.py", "Command line for stats.py with saved results"). A plan that was approved, that a person started or that they
// wrote something about stays.
func (c *Controller) stopReplacedPlans(t *Task) {
	t.mu.Lock()
	id, chat, title, request, created, fromChat := t.ID, t.ChatID, t.Title, t.Prompt, t.Created, t.FromChat && t.Round == 1
	t.mu.Unlock()
	if ch := c.getChat(chat); !fromChat || ch == nil || c.isMainChat(chat) {
		return
	}
	c.mu.Lock()
	var others []*Task
	for _, o := range c.tasks {
		if o != t && o.ChatID == chat {
			others = append(others, o)
		}
	}
	c.mu.Unlock()
	for _, o := range others {
		says := slices.ContainsFunc(strings.Split(request, "\n"), func(l string) bool { return replacesRe.MatchString(l) && strings.Contains(l, o.ID) })
		o.mu.Lock()
		same := says || len(workWords(o.Title)) > 1 && strings.HasPrefix(strings.ToLower(title)+" ", strings.ToLower(strings.TrimSpace(o.Title))+" ")
		stop := same && o.FromChat && o.Status == "awaiting_approval" && o.Round == 1 && o.Approved == nil && o.Created.Before(created) && !wroteSincePlan(o.Messages)
		if stop {
			now := time.Now()
			o.Status, o.AutoResume, o.ProjectPaused, o.Ended = "cancelled", false, false, &now
			o.ReplacedBy = id
			o.saveLocked()
		}
		o.mu.Unlock()
		if !stop {
			continue
		}
		o.logf("info", "Stopped: task %s has a newer plan for the same work.", id)
		o.addMsg(TaskMessage{Role: "event", Kind: "event", Text: "Stopped: a newer plan in the same thread replaces this one. Nothing of it was built. Send a message to plan it again."})
		c.settleSwaps(o)
		c.loanKick.fire()
		c.askKick.fire()
	}
}
