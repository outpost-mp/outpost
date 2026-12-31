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
// A question about other work holds nothing: it must share a telling word with the task. In doubt it holds. Nor does a
// question that the model asked by itself hold what the owner, or a program with their access, plainly orders after it
// (ownOrder). A program's words that only answer the question, or that say to go ahead, are no such order.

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

// openHold is why a task waits, and the tasks whose plans or the question that it waits for.
type openHold struct {
	why   string
	plans []string
	asked *heldAsk
}

func (c *Controller) openAsk(p *Project, chatID, title, request string) string {
	return c.openHoldOf(p, chatID, title, request).why
}

// convosOf are the conversation chatID, its project chat and that one's other threads. The caller holds no lock.
func (c *Controller) convosOf(p *Project, chatID string) (all []convo, mainID, uid string) {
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
		return nil, "", ""
	}
	self, mainID, uid := read(ch)
	all = []convo{self}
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
	return all, mainID, uid
}

// openHoldOf says why a task that the conversation chatID is about to start waits for the owner's answer, nothing when
// it does not. The caller holds no lock.
func (c *Controller) openHoldOf(p *Project, chatID, title, request string) (hold openHold) {
	all, mainID, uid := c.convosOf(p, chatID)
	if len(all) == 0 {
		return hold
	}
	self := all[0]
	work := workWords(title + "\n" + request)
	// related: about the same work, as far as words tell. In doubt it is.
	related := func(id, title, about string) bool {
		if id == chatID && id != mainID || len(work) == 0 {
			return true
		}
		return sharedWords(work, workWords(title)) > 0 || sharesWork(work, workWords(about))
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

	order := newOrder(self, all, mainID)
	// ordered: this work was plainly ordered after question m was asked.
	ordered := func(m ChatMsg) bool { return order.after(m, title, request, work) }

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
			return openHold{why: fmt.Sprintf("you wrote %q, and no question about it was answered by you", clip(oneLine(s), 200)), asked: &heldAsk{First: s, At: l.at}}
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
			if q == "" {
				continue
			}
			m := *lastAsked(v.msgs)
			about := related(v.id, v.title, v.about+"\n"+questionText(m)) || namesChoice(m, doneWords(title, request))
			if v.id == mainID { // its title is only its first message
				about = asksAbout(m, work)
			}
			switch {
			case !about || ordered(m):
			case v.outside || works[v.id].outside:
				return openHold{why: "a question in one of its threads is not answered yet", asked: &heldAsk{Chat: v.id, Msg: m.ID, Outside: true}}
			default:
				return openHold{why: notAnswered(q), asked: &heldAsk{Chat: v.id, Msg: m.ID}}
			}
		}
	}
	for _, t := range c.projectTasks(p, uid) {
		out := c.taskOutside(t)
		t.mu.Lock()
		in, name, about, planOnly, marked := t.ChatID, t.Title, clip(t.Prompt, 1500), t.PlanOnly && t.Round == 1, t.PlanMarked
		card := askOfTaskLocked(t)
		asked := taskAsksLocked(t, card)
		t.mu.Unlock()
		if card == nil || len(card.Questions) == 0 || !slices.ContainsFunc(all, func(v convo) bool { return v.id == in }) || goAhead || asksIt || len(asked) > 0 && !slices.ContainsFunc(asked, func(m ChatMsg) bool { return !ordered(m) }) {
			continue
		}
		q := card.Questions[0].Question
		switch {
		case card.Kind == "plan" && (!planOnly || !related(in, name, about)), card.Kind != "plan" && !related(in, name, about+"\n"+q):
		case card.Kind == "plan": // a question goes before it: only that one has an answer to wait for
			if hold.plans = append(hold.plans, t.ID); hold.why == "" {
				if hold.why = planWaits(firstNonEmpty(name, about), marked); out {
					hold.why = planWaitsOut
				}
			}
		case out:
			return openHold{why: planWaitsOut, asked: &heldAsk{Task: t.ID, Msg: card.Msg, Outside: true}}
		default:
			return openHold{why: notAnswered(clip(oneLine(q), statusLineLen)), asked: &heldAsk{Task: t.ID, Msg: card.Msg}}
		}
	}
	return hold
}

// sharesWork: two texts are about the same work, as far as their words tell. In doubt they are.
func sharesWork(work, other map[string]bool) bool {
	return len(other) == 0 || sharedWords(work, other) >= min(2, len(work), len(other))
}

// questionText is a question itself, with its choices.
func questionText(m ChatMsg) string {
	if _, q, ok := splitAsk(m.Text); ok {
		return q.Question + "\n" + strings.Join(q.Options, "\n")
	}
	return lastQuestion(m.Text)
}

// asksAbout reports whether a question of the project chat is about the work. One word is enough, as "JSON or CSV?" may
// share no more with it. "What should I do about these?" only says what it is about with the answer it ends.
func asksAbout(m ChatMsg, work map[string]bool) bool {
	if w := workWords(questionText(m)); len(w) > 0 {
		return len(work) == 0 || sharedWords(work, w) > 0
	}
	return sharesWork(work, workWords(m.Text))
}

// taskAsksLocked are the questions on a task's card as messages of a chat, none for a plan. t.mu is held.
func taskAsksLocked(t *Task, card *AskCard) (out []ChatMsg) {
	if card == nil || card.Kind == "plan" {
		return nil
	}
	for _, m := range t.Messages {
		if m.ID != card.Msg {
			continue
		}
		for _, q := range m.Questions {
			text := q.Question
			for i, o := range q.Options {
				text += fmt.Sprintf("\n%c. %s", 'A'+i, o)
			}
			out = append(out, ChatMsg{Role: "assistant", Text: text, At: m.Time})
		}
	}
	return out
}

// ownOrder is the message that the starting answer was written for, when it orders work: said are its sentences that
// do. It may be a program's (byHand is false), which can give work but answer nothing for the owner.
type ownOrder struct {
	said   string
	at     time.Time
	byHand bool
}

// orderRe: a sentence that gives work, by its verb. Verbs that also pick a choice ("use JSON", "keep it") are left out,
// and so is "do it".
var orderRe = regexp.MustCompile(orderVerbPat + `|(?i:\b(?:must|should|shall|needs? to|has to|have to)\b)`)

const orderVerbPat = `(?i:(?:^|[:;]\s+)(?:(?:please|pls|now|then|next|also|and|ok(?:ay)?|first(?:ly)?|second(?:ly)?|third(?:ly)?|finally|separately|(?:can|could|would|will) you|i(?:['’]d| would) like (?:you )?to|i (?:want|need) (?:you )?to|let['’]?s)[\s,:]+)*` +
	`(?:add|build|change|check|clean|compare|convert|create|delete|document|extend|find|fix|handle|implement|improve|investigate|make|merge|move|plan|port|refactor|remove|rename|replace|review|rewrite|speed|split|support|test|turn|update|write)\b)`

func newOrder(self convo, all []convo, mainID string) (o ownOrder) {
	for _, m := range slices.Backward(self.msgs) {
		if m.Role != "user" || len(m.Tasks)+len(m.Threads) > 0 {
			continue
		}
		if n := len(m.Fwd); n > 0 && m.Auto == "" { // passed on by the project chat: the message itself says who wrote it
			id := m.Fwd[n-1].ID
			m = ChatMsg{}
			for _, v := range all {
				if i := slices.IndexFunc(v.msgs, func(x ChatMsg) bool { return x.ID == id && id != "" }); v.id == mainID && i >= 0 {
					m = v.msgs[i]
				}
			}
		}
		if m.Role != "user" || m.notWritten() || m.Outside || m.Picked {
			return o
		}
		var said []string
		for _, s := range saidSentences(clip(m.Text, limitTextMax)) {
			if orderRe.MatchString(s) && (!strings.HasSuffix(s, "?") || liftAskRe.MatchString(s)) {
				said = append(said, s)
			}
		}
		return ownOrder{strings.Join(said, "\n"), m.At, m.byPerson()}
	}
	return o
}

// after reports whether the order asks for this work and was written after question q. It must say enough of the work,
// and something that the answer with the question did not: "write it as JSON" only answers "JSON or CSV?".
func (o ownOrder) after(q ChatMsg, title, request string, work map[string]bool) bool {
	if o.said == "" || q.At.IsZero() || !o.at.After(q.At) {
		return false
	}
	said, seen := map[string]bool{}, workWords(q.Text)
	fresh := 0
	for w := range workWords(o.said) {
		if work[w] {
			said[w] = true
			if !seen[w] {
				fresh++
			}
		}
	}
	if fresh == 0 || fresh < 2 && len(said) < 3 {
		return false
	}
	return o.byHand || !answersFor(q, workWords(o.said), title, request)
}

// answersFor reports whether work that a program ordered takes the decision that question q leaves to the owner: the
// work names one of the choices in full, whoever put it there, or order and work repeat all of the question, or the work
// is called after something that only the question names. What the work is told to leave alone does not count.
func answersFor(q ChatMsg, order map[string]bool, title, request string) bool {
	work := doneWords(title, request)
	if namesChoice(q, work) {
		return true
	}
	if asked := workWords(lastQuestion(q.Text)); hasWords(order, asked) && hasWords(work, asked) {
		return true
	}
	called := workWords(title)
	for w := range workWords(questionText(q)) {
		if called[w] && !hasWord(order, w) {
			return true
		}
	}
	return false
}

var (
	leaveRe = regexp.MustCompile(`(?i)^(?:do not|don['’]?t|never|leave|keep)\b`)
	orRe    = regexp.MustCompile(`(?i)\bor\b`)
)

// doneWords are the telling words of a task without its sentences about what to leave alone.
func doneWords(title, request string) map[string]bool {
	does := []string{title}
	for _, s := range saidSentences(request) {
		if !leaveRe.MatchString(s) {
			does = append(does, s)
		}
	}
	return workWords(strings.Join(does, "\n"))
}

// namesChoice reports whether work names one of the choices of question q in full.
func namesChoice(q ChatMsg, work map[string]bool) bool {
	return slices.ContainsFunc(choiceWords(q), func(w map[string]bool) bool { return hasWords(work, w) })
}

// choiceWords are the words of each choice of a question. "Should it write JSON or CSV?" has the two beside the "or".
func choiceWords(q ChatMsg) (out []map[string]bool) {
	if _, ask, ok := splitAsk(q.Text); ok {
		for _, w := range optionWords(ask) {
			for k := range w {
				if commonWork[k] {
					delete(w, k)
				}
			}
			out = append(out, w)
		}
		return out
	}
	s := lastQuestion(q.Text)
	for _, at := range orRe.FindAllStringIndex(s, limitMaxHits) {
		for i, side := range []string{s[:at[0]], s[at[1]:]} {
			words := wordRe.FindAllString(strings.ToLower(side), -1)
			if i == 0 {
				slices.Reverse(words)
			}
			for _, w := range words {
				if len(workWords(w)) > 0 {
					out = append(out, map[string]bool{w: true})
					break
				}
			}
		}
	}
	return out
}

// hasWords: all of words, and at least one.
func hasWords(in, words map[string]bool) bool {
	for w := range words {
		if !hasWord(in, w) {
			return false
		}
	}
	return len(words) > 0
}

// hasWord: "match" is also in "it matches".
func hasWord(in map[string]bool, w string) bool {
	return in[w] || in[w+"s"] || in[w+"es"] || len(w) > 3 && (in[strings.TrimSuffix(w, "s")] || in[strings.TrimSuffix(w, "es")])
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
