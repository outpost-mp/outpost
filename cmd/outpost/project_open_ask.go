package main

// Work that a project chat or a thread starts while the owner still owes an answer to it. A local model read a thread's
// question ("JSON or CSV?", with JSON recommended), wrote "The thread got your answer: JSON" and started the build; the
// owner had answered nothing, and had asked to be asked first. A model's word that the owner answered counts for
// nothing: Outpost looks at the owner's messages. Such a task is planned but waits (Task.OpenAsk), and the answer says so:
//
//   - the owner's request says to ask them first, and no question asked since was answered by them;
//   - a question in the project chat or one of its threads, or of a task in them, has no answer from the owner, and the
//     task is started on something else than a message of theirs;
//   - a plan they asked to see and not build yet still waits for their approval, unless they just said to go ahead.
//
// A question about other work holds nothing: it must share a telling word with the task. In doubt it holds.

import (
	"fmt"
	"regexp"
	"slices"
	"time"
)

var (
	askFirstRe = regexp.MustCompile(`(?i)(?:^|[,;:(]\s*|\b(?:please|first|and|then|but|start|you|must|to|always)\s+)ask me\b|\bcheck (?:back )?with me\b|\b(?:wait for|until|before) (?:i|my) (?:answer|answered|reply|replied|choice|choose|decision|decide|have answered|have decided|say so)\b|\blet me (?:choose|decide|pick) (?:first|before)\b`)
	notAskRe   = regexp.MustCompile(`(?i)\b(?:do not|don['’]?t|never|without|no need to|stop)\s+(?:ask|check)`)
	// offerRe: a question at the end of finished work that offers more. Nothing waits for its answer.
	offerRe = regexp.MustCompile(`(?i)\b(?:want|like) me to\b|\b(?:shall|should|can) i also\b|\banything else\b|\bwhat(?:'s| is)? next\b`)
	// commonWork are words that most tasks of a project share.
	commonWork = routeWordSet("file files project code test tests add fix write create build change update make task thread python script program use new run start plan question answer owner result output name")
)

// openAsk says why a task that the conversation chatID is about to start waits for the owner's answer, "" when it does
// not. The caller holds no lock.
func (c *Controller) openAsk(p *Project, chatID, title, request string) string {
	type convo struct {
		id, about string
		msgs      []ChatMsg
		resolved  bool
	}
	read := func(ch *Chat) (v convo, parent, uid string) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		v = convo{ch.ID, ch.Title, slices.Clone(ch.Messages), ch.Resolved}
		if ch.ParentID != "" && len(v.msgs) > 0 {
			v.about += "\n" + clip(v.msgs[0].asked(), 1500)
		}
		return v, ch.ParentID, ch.Owner
	}
	ch := c.getChat(chatID)
	if ch == nil {
		return ""
	}
	self, mainID, uid := read(ch)
	all := []convo{self}
	if mainID == "" {
		mainID = chatID
	} else if m := c.getChat(mainID); m != nil {
		v, _, _ := read(m)
		all = append(all, v)
	}
	for _, th := range c.projectThreads(p, uid) {
		if v, parent, _ := read(th); parent == mainID && v.id != chatID {
			all = append(all, v)
		}
	}

	now := time.Now()
	for _, l := range c.ownerSaysIn(chatID, now, now).asked {
		for _, s := range saidSentences(l.text) {
			if !askFirstRe.MatchString(s) || notAskRe.MatchString(s) {
				continue
			}
			if !slices.ContainsFunc(all, func(v convo) bool { return answeredSince(v.msgs, l.at) }) {
				return fmt.Sprintf("you wrote %q, and no question about it was answered by you", clip(oneLine(s), 200))
			}
		}
	}

	words := workWords(title + "\n" + request)
	related := func(id, about string) bool {
		if id == chatID && id != mainID || len(words) == 0 {
			return true
		}
		other := workWords(about)
		for w := range other {
			if words[w] {
				return true
			}
		}
		return len(other) == 0
	}
	fromOwner, goAhead := false, false // what this answer answers
	for _, m := range slices.Backward(self.msgs) {
		if m.Role != "user" {
			continue
		}
		at := ownReplyAt(m)
		fromOwner = !at.IsZero() && m.Known == nil && !slices.ContainsFunc(self.msgs, func(q ChatMsg) bool {
			return q.Role == "assistant" && q.Error == "" && q.At.After(at) && asksBack(q.Text) // passed on again: older than the question
		})
		text := m.Text
		if len(m.Fwd) > 0 {
			text = m.Fwd[len(m.Fwd)-1].Text
		}
		goAhead = fromOwner && goAheadRe.MatchString(text) && !asksForPlan(text)
		break
	}
	works := c.threadWorks(p, uid)
	if !fromOwner {
		for _, v := range all {
			if v.resolved {
				continue
			}
			if q := openQuestion(v.msgs, works[v.id]); q != "" && related(v.id, v.about+"\n"+q) {
				return fmt.Sprintf("you have not answered %q yet", q)
			}
		}
	}
	for _, t := range c.projectTasks(p, uid) {
		t.mu.Lock()
		in, about, planOnly := t.ChatID, t.Title+"\n"+clip(t.Prompt, 1500), t.PlanOnly && t.Round == 1
		card := askOfTaskLocked(t)
		t.mu.Unlock()
		if card == nil || len(card.Questions) == 0 && card.Kind != "plan" || !slices.ContainsFunc(all, func(v convo) bool { return v.id == in }) {
			continue
		}
		switch {
		case card.Kind == "plan":
			if planOnly && !goAhead && related(in, about) {
				return fmt.Sprintf("the plan %q that you asked to see first still waits for you", clip(oneLine(firstLine(about, 80)), 80))
			}
		case !fromOwner && related(in, about+"\n"+card.Questions[0].Question):
			return fmt.Sprintf("you have not answered %q yet", clip(oneLine(card.Questions[0].Question), statusLineLen))
		}
	}
	return ""
}

func workWords(s string) map[string]bool {
	w := tellingWords(s)
	for k := range w {
		if commonWork[k] {
			delete(w, k)
		}
	}
	return w
}

// ownReplyAt is when the owner wrote what a message says, the zero time for one that they did not write: a report, or a
// message of the project chat's own. What the project chat found that they had said before (Known) is an answer.
func ownReplyAt(m ChatMsg) time.Time {
	switch {
	case m.Role != "user" || m.Auto != "":
		return time.Time{}
	case m.Known != nil || m.From == "":
		return m.At
	case len(m.Fwd) > 0:
		return m.Fwd[len(m.Fwd)-1].At
	}
	return time.Time{}
}

// openQuestion is the newest question of a conversation, if the owner has written nothing there since.
func openQuestion(msgs []ChatMsg, w threadWork) string {
	var reply time.Time
	for _, m := range slices.Backward(msgs) {
		if at := ownReplyAt(m); at.After(reply) {
			reply = at
		}
		if m.Role != "assistant" || m.Error != "" || !asksBack(m.Text) {
			continue
		}
		q := lastQuestion(m.Text)
		if !reply.Before(m.At) && !reply.IsZero() || w.settles(m) || offerRe.MatchString(q) && !leaveAskRe.MatchString(q) {
			return ""
		}
		return q
	}
	return ""
}

// answeredSince reports whether the owner answered a question that was asked in msgs after at.
func answeredSince(msgs []ChatMsg, at time.Time) bool {
	var asked time.Time
	for _, m := range msgs {
		if m.Role == "assistant" && m.Error == "" && m.At.After(at) && asksBack(m.Text) {
			asked = m.At
		}
		if m.Known == nil && !asked.IsZero() && ownReplyAt(m).After(asked) {
			return true
		}
	}
	return false
}

// openAskNote goes above an answer that started such a task: the model may have written that the owner answered.
func openAskNote(why string) string {
	return "**What this started waits for you:** " + mdPlain(why) + "."
}

const (
	notAnsweredNote = "(This is from the project chat, not from the owner. The owner has not answered your question yet: do not take this for their answer, and start nothing that depends on it.)"
	reportOpenNote  = "(It ends with a question to the owner, who has not answered it. Do not answer for them, do not say that they did, and start nothing that depends on it.)"
)
