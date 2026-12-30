package main

// Work that a project chat or a thread starts while the owner still owes an answer to it. A local model read a thread's
// question ("JSON or CSV?", with JSON recommended), wrote "The thread got your answer: JSON" and started the build; the
// owner had answered nothing, and had asked to be asked first. A model's word that the owner answered counts for
// nothing: Outpost looks at the owner's messages. Such a task is planned but waits (Task.OpenAsk), and the answer says so:
//
//   - the owner said to ask them first, and no question about the work was answered by them since;
//   - a question about the work in the project chat or one of its threads, or of a task in them, has no answer from the
//     owner, and it is not they who asked for the task just now;
//   - a plan they asked to see and not build yet still waits for their approval, unless they just said to go ahead or
//     asked for this work themselves.
//
// A question about other work holds nothing: it must share a telling word with the task. In doubt it holds.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

var (
	askFirstRe = regexp.MustCompile(`(?i)(?:^|[,;:(]\s*|\b(?:please|first|and|then|but|start|to)\s+)ask me\b|\b(?:check|confirm) (?:back )?with me\b|\b(?:wait for|until|before) (?:i|my) (?:answer|answered|reply|replied|choice|choose|decision|decide|have answered|have decided|say so)\b|\blet me (?:choose|decide|pick) (?:first|before)\b`)
	// askMaybeRe: only in some case, which the model has to judge: "if unsure, ask me", "ask me before deleting anything".
	askMaybeRe = regexp.MustCompile(`(?i)\b(?:if|when(?:ever)?|in case|unless)\b.*\b(?:ask|check|confirm)\b|\b(?:ask me|with me) (?:before (?:you )?(?:delet|remov|overwrit|renam|mov|merg|push|install|spend)\w*|if (?:you|anything|something|unsure|in doubt)|when(?:ever)? |in case )`)
	notAskRe   = regexp.MustCompile(`(?i)\b(?:do not|don['’]?t|never|without|no need to|stop)\s+(?:ask|check)`)
	// offerRe: a question at the end of finished work that offers more. Nothing waits for its answer.
	offerRe = regexp.MustCompile(`(?i)\b(?:want|like) me to\b|\b(?:shall|should|can) i also\b|\banything else\b|\bwhat(?:'s| is)? next\b|\b(?:look|sound|seem)s? (?:right|good|fine|ok(?:ay)?)\b|\ball good\b|\b(?:ok(?:ay)?|right)\?\W*$|\bany (?:other )?(?:questions|changes)\b`)
	// commonWork are words that most tasks of a project share.
	commonWork = routeWordSet("file files project code test tests add fix write create build change update make task thread python script program use new run start plan question answer owner result output name")
)

// convo is a conversation as openAsk reads it.
type convo struct {
	id, title, about string
	msgs             []ChatMsg
	resolved         bool
	outside          bool // its words may come from outside: they are not quoted
}

// openAsk says why a task that the conversation chatID is about to start waits for the owner's answer, "" when it does
// not. The caller holds no lock.
func (c *Controller) openAsk(p *Project, chatID, title, request string) string {
	read := func(ch *Chat) (v convo, parent, uid string) {
		ch.mu.Lock()
		defer ch.mu.Unlock()
		v = convo{id: ch.ID, title: ch.Title, about: ch.Title, msgs: slices.Clone(ch.Messages), resolved: ch.Resolved, outside: recentOutsideLocked(ch) || docsFromWeb(ch.Messages)}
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
	work := workWords(title + "\n" + request)
	// related: about the same work, as far as words tell. In doubt it is.
	related := func(id, title, about string) bool {
		if id == chatID && id != mainID || len(work) == 0 {
			return true
		}
		other := workWords(about)
		return len(other) == 0 || sharedWords(work, workWords(title)) > 0 || sharedWords(work, other) >= min(2, len(work), len(other))
	}

	// What the answer that starts the task was written for.
	var asksIt, answers, goAhead bool // the owner asked for this work, answered a question, or said to go ahead
	for i, m := range slices.Backward(self.msgs) {
		if m.Role != "user" || len(m.Tasks)+len(m.Threads) > 0 {
			continue
		}
		at, text, typed := ownReplyAt(m), m.Text, m.byPerson() && !m.Picked
		if n := len(m.Fwd); n > 0 {
			text, typed = m.Fwd[n-1].Text, m.Fwd[n-1].Typed
		}
		q := lastAsked(self.msgs[:i])
		if at.IsZero() || m.Known != nil || q != nil && q.At.After(at) { // the last: passed on again, older than the question
			break
		}
		answers = i > 0 && q != nil && q.ID == lastAnswerIn(self.msgs[:i]).ID
		goAhead = typed && goAheadRe.MatchString(text) && !asksForPlan(text)
		asksIt = typed && !answers && sharedWords(work, workWords(text)) > 0
		break
	}

	now := time.Now()
	told := c.ownerSaysIn(chatID, now, now)
	for _, l := range slices.Backward(told.all) {
		s := askFirst(l.text)
		if s == "" {
			continue
		}
		asked := slices.ContainsFunc(told.asked, func(a ownerLine) bool { return a.id == l.id })
		if !asked && !related("", "", l.text) {
			continue
		}
		wants := workWords(s) // what they want to be asked, when they say it: "whether I want JSON or CSV"
		about := func(v convo, q string) bool {
			return sharedWords(wants, workWords(q)) > 0 || v.id == chatID && answers && len(wants) == 0 || related(v.id, v.title, v.about+"\n"+lastQuestion(q))
		}
		if !(goAhead && !asked) && !answeredSince(all, l.at, about) {
			return fmt.Sprintf("you wrote %q, and no question about it was answered by you", clip(oneLine(s), 200))
		}
		break // the newest such word counts
	}

	works := c.threadWorks(p, uid)
	if !asksIt && !goAhead {
		for _, v := range all {
			if v.resolved || v.id == chatID && answers {
				continue
			}
			q := openQuestion(all, v, works[v.id])
			switch {
			case q == "" || !related(v.id, v.title, v.about+"\n"+q):
			case v.outside || works[v.id].outside:
				return "a question in one of its threads is not answered yet"
			default:
				return fmt.Sprintf("you have not answered %q yet", q)
			}
		}
	}
	for _, t := range c.projectTasks(p, uid) {
		out := c.taskOutside(t)
		t.mu.Lock()
		in, name, about, planOnly := t.ChatID, t.Title, clip(t.Prompt, 1500), t.PlanOnly && t.Round == 1
		card := askOfTaskLocked(t)
		t.mu.Unlock()
		if card == nil || len(card.Questions) == 0 || !slices.ContainsFunc(all, func(v convo) bool { return v.id == in }) || goAhead || asksIt {
			continue
		}
		q := card.Questions[0].Question
		switch {
		case card.Kind == "plan" && (!planOnly || !related(in, name, about)), card.Kind != "plan" && !related(in, name, about+"\n"+q):
		case out:
			return "a question or a plan of another task still waits for you"
		case card.Kind == "plan":
			return fmt.Sprintf("the plan %q that you asked to see first still waits for you", clip(oneLine(firstNonEmpty(name, about)), 80))
		default:
			return fmt.Sprintf("you have not answered %q yet", clip(oneLine(q), statusLineLen))
		}
	}
	return ""
}

// askFirst is the sentence that tells the chat to ask before it works, or "".
func askFirst(text string) string {
	for _, s := range saidSentences(clip(text, limitTextMax)) {
		if askFirstRe.MatchString(s) && !notAskRe.MatchString(s) && !askMaybeRe.MatchString(s) {
			return s
		}
	}
	return ""
}

func sharedWords(a, b map[string]bool) (n int) {
	for w := range a {
		if b[w] {
			n++
		}
	}
	return n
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

// byPerson: sent at the web UI by the signed-in person, typed or clicked; not by a program, and not from outside.
func (m ChatMsg) byPerson() bool {
	return m.Role == "user" && !m.notWritten() && !m.Outside && (m.ByHand || m.Typed || m.Picked)
}

// ownReplyAt is when the owner wrote what a message says, the zero time for one that they did not write: a report, a
// program's, or a message of the project chat's own. What the project chat found that they had said before (Known) is
// an answer.
func ownReplyAt(m ChatMsg) time.Time {
	switch n := len(m.Fwd); {
	case m.Role == "user" && m.Known != nil || m.byPerson():
		return m.At
	case m.Role == "user" && m.Auto == "" && n > 0 && m.Fwd[n-1].Own:
		return m.Fwd[n-1].At
	}
	return time.Time{}
}

// lastAsked is the newest message that ends with a question.
func lastAsked(msgs []ChatMsg) *ChatMsg {
	for i := len(msgs) - 1; i >= 0; i-- {
		if m := &msgs[i]; m.Role == "assistant" && m.Error == "" && asksBack(m.Text) {
			return m
		}
	}
	return nil
}

func lastAnswerIn(msgs []ChatMsg) ChatMsg {
	for _, m := range slices.Backward(msgs) {
		if m.Role == "assistant" {
			return m
		}
	}
	return ChatMsg{}
}

// answeredIn reports whether the owner answered question q of conversation v: with a message there, or anywhere else
// with a typed one that names just one of its choices. Known answers count only when known is set.
func answeredIn(all []convo, v convo, q ChatMsg, known bool) bool {
	if slices.ContainsFunc(v.msgs, func(m ChatMsg) bool {
		return (known || m.Known == nil) && !ownReplyAt(m).Before(q.At) && !ownReplyAt(m).IsZero()
	}) {
		return true
	}
	_, ask, ok := splitAsk(q.Text)
	if !ok || len(ask.Options) < 2 { // one choice: any message that names a word of it would count
		return false
	}
	choices := optionWords(ask)
	for _, o := range all {
		for _, m := range o.msgs {
			if !m.byPerson() || m.Picked || m.At.Before(q.At) || strings.HasSuffix(strings.TrimSpace(m.Text), "?") {
				continue
			}
			said, n := tellingWords(m.Text), 0
			for _, w := range choices {
				n += min(1, sharedWords(said, w))
			}
			if n == 1 {
				return true
			}
		}
	}
	return false
}

// openQuestion is the newest question of a conversation, if it still waits for the owner.
func openQuestion(all []convo, v convo, w threadWork) string {
	m := lastAsked(v.msgs)
	if m == nil {
		return ""
	}
	q := lastQuestion(m.Text)
	if w.settles(*m) || offerRe.MatchString(q) && !leaveAskRe.MatchString(q) || answeredIn(all, v, *m, true) ||
		slices.ContainsFunc(w.built, func(b builtPlan) bool { return b.at.After(m.At) }) { // the work went on since, with the owner's leave
		return ""
	}
	return q
}

// answeredSince reports whether the owner answered a question about the work that was asked after at.
func answeredSince(all []convo, at time.Time, about func(v convo, text string) bool) bool {
	return slices.ContainsFunc(all, func(v convo) bool {
		return slices.ContainsFunc(v.msgs, func(m ChatMsg) bool {
			return m.Role == "assistant" && m.Error == "" && m.At.After(at) && asksBack(m.Text) && about(v, m.Text) && answeredIn(all, v, m, false)
		})
	})
}

// openAskNote goes above an answer that started such a task: the model may have written that the owner answered.
func openAskNote(why string) string {
	return "**What this started waits for you:** " + mdPlain(why) + "."
}

const (
	notAnsweredNote = "(This is from the project chat, not from the owner. The owner has not answered your question yet: do not take this for their answer, and start nothing that depends on it.)"
	reportOpenNote  = "(It ends with a question to the owner, who has not answered it. Do not answer for them, do not say that they did, and start nothing that depends on it.)"
)
