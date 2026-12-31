package main

// The project chat answers a thread's question itself when the owner has already said the answer: in the project chat,
// on an earlier card, in the project's instructions or in its memory. The owner is told, with the sentence it was taken
// from, and can change it.
//
// The controller decides, and a model only confirms. Code picks the sentences that could be the answer: written by the
// owner, plain statements (no question, no "maybe", no "not"), naming exactly one of the choices, with nothing else the
// owner said that points another way. The model is then asked one thing: whether that sentence is about this question.
// What the thread gets is the owner's sentence and one of the thread's own choices, never words of that model.
//
// Never answered here: a plan to approve, and anything that may cost money, cannot be undone, merges, publishes or
// starts a workflow (knownRiskRe, and the model is asked too); a question from work that read text from outside; and a
// question that is not in English, because the word lists would not see what it is about. Those go to the owner.

import (
	"context"
	"fmt"
	"log"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// KnownAnswer is an answer the project chat gave for the owner.
type KnownAnswer struct {
	Answer string `json:"answer"`
	Quote  string `json:"quote"`           // the owner's sentence, word for word
	Where  string `json:"where"`           // where they said it (knownIn...)
	Msg    string `json:"msg,omitempty"`   // their message in the project chat
	Fixed  bool   `json:"fixed,omitempty"` // for the page: the thread has asked something else since, so a change goes in the thread
}

const (
	knownInChat   = "in the project chat"
	knownInThread = "in this thread"
	knownInCard   = "on an earlier card"
	knownInRules  = "in the project's instructions"
	knownInMemory = "in the project's memory"

	knownDecision  = "Decision: "      // starts a memory made from a card, and a card's answer as evidence
	knownMaxMsg    = 1500              // a longer message is mostly pasted text, which is not what the owner says
	knownMaxLines  = 8                 // sentences the model is shown
	knownMaxInARow = 2                 // answers a thread gets this way before the owner is asked again
	knownWait      = 100 * time.Second // the owner is asked after this, whatever the model is doing
	knownNoOrder   = "This is not an approval: for anything that costs money, cannot be undone, publishes, merges or starts a workflow, ask the owner."
)

var (
	// knownRiskRe also has the ways to ask for leave ("Should I ..."), which only the owner gives.
	knownRiskRe = regexp.MustCompile(`(?i)[$€£]|\b(?:costs?|pay(?:s|ing|ment)?|paid|price[ds]?|pricing|buy|purchas\w*|spend\w*|budget|money|billing|subscri\w*|` +
		`delet\w*|remov\w*|eras\w*|drop(?:s|ped|ping)?|wip(?:e|es|ed|ing)|purg\w*|overwrit\w*|discard\w*|reset\w*|destroy\w*|clean(?:ed|ing)? ?up|format(?:ting)? the|forc(?:e|ed|ing)|replac\w*|` +
		`merg\w*|releas\w*|deploy\w*|publish\w*|push\w*|send(?:s|ing)?|e-?mails?|post(?:s|ed|ing)?|shar(?:e|es|ed|ing)|public|upload\w*|submit\w*|workflows?|pipelines?|dispatch\w*|trigger\w*|` +
		`approv\w*|permi(?:t|ts|ssion|ssions)|allow\w*|authori[sz]\w*|credentials?|passwords?|tokens?|secrets?|licen[sc]\w*|legal|` +
		`production|prod|live|migrat\w*|irreversibl\w*|undo\w*|undone|roll(?:s|ed|ing)? ?back|rollback|restart\w*|reboot\w*|shut\w*|kill\w*|stop\w*|cancel\w*|disabl\w*|proceed|go ahead|install\w*|(?:start|run|launch|execute)(?:ning|ing)? (?:it|this|that|them|the|a)|` +
		`(?:should|shall|can|may|could) (?:i|we)|want me to|like me to|ok(?:ay)? to|fine to)\b`)
	knownEnglishRe = regexp.MustCompile(`(?i)\b(?:the|which|what|should|how|where|would|your|does)\b`)
	// knownHedgeRe: a sentence with one of these does not plainly say what to do.
	knownHedgeRe = regexp.MustCompile(`(?i)\b(?:not|no|nor|never|none|\w+n['’]t|dont|wont|cant|isnt|doesnt|shouldnt|cannot|avoid\w*|without|instead|rather|except|unless|until|than|maybe|perhaps|might|may|could|possibly|probably|unsure|if|think|guess|consider\w*|wonder\w*|or|either|versus|vs|compar\w*|later|was|were|used to|previously|anymore)\b`)
	knownFenceRe = regexp.MustCompile("(?s)```.*?(?:```|$)")
	knownLineRe  = regexp.MustCompile(`(?im)^[\s*_]*line[\s*_]*:[\s*_#]*(\d+)\b`)
	knownRiskyRe = regexp.MustCompile(`(?im)^[\s*_]*risk[\s*_]*:[\s*_]*(\w+)`)

	knownBusy sync.Map // the message that asks -> struct{}: one look at a time
)

const knownSystem = `A worker on a software project asks the project's owner a question. You see the question and numbered sentences the owner already said. Decide whether one of the sentences answers exactly this question.
Reply with two lines and nothing else:
LINE: the number of the sentence that answers it, or NONE
RISK: YES if acting on the answer could cost money, delete or overwrite something, publish, send or merge something, or start a workflow; otherwise NO
Reply LINE: NONE when the sentence is about another matter, when it only mentions the same words, or when you would have to guess.`

// saidLine is one sentence of the owner's.
type saidLine struct {
	text, where string
	msg         string // the message it stands in, of the project chat
	whole       bool   // a decision: the question it answered stands in it
	unsure      bool   // may be in somebody else's words: it can point another way, but is never given as an answer
}

// mayGive reports whether the sentence may be handed on: all of it reaches the thread, not only the choice it names.
func (l saidLine) mayGive() bool { return !l.unsure && !knownRiskRe.MatchString(l.text) }

// decided is the answer part of a decision.
func (l saidLine) decided() string {
	return strings.TrimSpace(l.text[strings.LastIndex(l.text, "?")+1:])
}

// saidSentences splits what the owner wrote into sentences, without code, quoted lines and headings.
func saidSentences(text string) []string {
	var out []string
	for _, ln := range strings.Split(knownFenceRe.ReplaceAllString(text, "\n"), "\n") {
		ln = strings.TrimSpace(ln)
		if ln == "" || ln[0] == '>' || ln[0] == '#' {
			continue
		}
		ln = strings.TrimSpace(listMarkRe.ReplaceAllString(ln, ""))
		for ln != "" {
			end := len(ln)
			if loc := sentenceEndRe.FindStringIndex(ln); loc != nil {
				end = loc[0] + 1
			}
			if s := strings.TrimSpace(ln[:end]); s != "" {
				out = append(out, s)
			}
			ln = strings.TrimSpace(ln[end:])
		}
	}
	return out
}

// saidByOwner reports whether a person wrote this message at the web UI, in their own words and not at length.
func (m ChatMsg) saidByOwner() bool {
	return m.Role == "user" && (m.ByHand || m.Typed) && !m.Picked && !m.Outside && !m.notWritten() && utf8.RuneCountInString(m.Text) <= knownMaxMsg
}

// ownerSaid collects what the person of the project chat main has said that may answer a question, newest first within
// each source. asks is the thread with the question: what they wrote there counts too. No lock is held.
func (c *Controller) ownerSaid(p *Project, main, asks *Chat) []saidLine {
	var out []saidLine
	main.mu.Lock()
	uid, id := main.Owner, main.ID
	for i := len(main.Messages) - 1; i >= 0; i-- {
		m := main.Messages[i]
		if !m.saidByOwner() {
			continue
		}
		for _, s := range saidSentences(m.Text) {
			out = append(out, saidLine{text: s, where: knownInChat, msg: m.ID})
		}
	}
	main.mu.Unlock()
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		if th.ParentID == id {
			asked, outside := "", false // an answer that was changed stands after the thread went on
			for i, m := range th.Messages {
				switch {
				case m.Role == "assistant":
					if asksBack(m.Text) {
						asked = lastQuestion(m.Text)
						sofar := &Chat{Messages: th.Messages[:i+1]} // as it was then: by now the page may be many turns back
						outside = recentOutsideLocked(sofar) || docsFromWeb(sofar.Messages)
					}
				case m.Card && m.Role == "user" && m.From == "" && m.Auto == "":
					if !m.ByHand && !m.Typed || m.Outside {
						continue // sent by a program
					}
					if s := decisionText(asked, m.Text); s != "" {
						out = append(out, saidLine{text: s, where: knownInCard, whole: true, unsure: outside}) // the question is quoted with the answer
					}
				case th == asks && m.saidByOwner():
					for _, s := range saidSentences(m.Text) {
						out = append(out, saidLine{text: s, where: knownInThread})
					}
				}
			}
		}
		th.mu.Unlock()
	}
	p.mu.Lock()
	rules, others := p.Instructions, false // others: somebody else may have written them
	others = p.InstrOthers || !owns(uid, p.Owner) || slices.ContainsFunc(p.Members, func(m ProjectMember) bool { return m.Role != shareUse })
	p.mu.Unlock()
	for _, s := range saidSentences(rules) {
		out = append(out, saidLine{text: s, where: knownInRules, unsure: others})
	}
	if c.memoryOn() {
		for _, f := range c.mem().forScope(uid, p.ID) {
			if strings.HasPrefix(f, knownDecision) {
				out = append(out, saidLine{text: f, where: knownInMemory, whole: true})
				continue
			}
			for _, s := range saidSentences(f) {
				out = append(out, saidLine{text: s, where: knownInMemory})
			}
		}
	}
	return out
}

// optionName is a choice without what it leads to: "SQLite" of "SQLite: one file". askSplit in web/askcard.js is the same.
func optionName(o string) string {
	if m := optionNameRe.FindStringSubmatch(o); m != nil {
		return m[1]
	}
	return o
}

var optionNameRe = regexp.MustCompile(`(?s)^(.{1,60}?)(?::| [-\x{2013}\x{2014}]) +.+$`)

// knownBareWords say nothing without their question: "Yes." somewhere in a chat answers no other question.
var knownBareWords = map[string]bool{"yes": true, "yep": true, "yeah": true, "no": true, "nope": true, "ok": true, "okay": true, "sure": true, "both": true, "none": true, "neither": true,
	"all": true, "any": true, "first": true, "second": true, "third": true, "last": true, "other": true, "same": true, "default": true, "keep": true, "option": true, "use": true, "new": true, "old": true}

// optionWords are, for each choice, the telling words that no other choice and not the question has.
func optionWords(q Question) []map[string]bool {
	in := map[string]int{}
	out := make([]map[string]bool, len(q.Options))
	for i, o := range q.Options {
		out[i] = tellingWords(optionName(o))
		for w := range out[i] {
			in[w]++
		}
	}
	asked := tellingWords(q.Question)
	for i := range out {
		for w := range out[i] {
			if in[w] > 1 || asked[w] || knownBareWords[w] {
				delete(out[i], w)
			}
		}
	}
	return out
}

// knownCandidates are the sentences that could answer q, and the choice they all name (-1 for a question without
// choices). None when what the owner said points more than one way. A sentence that also speaks of something risky is
// weighed but never given (mayGive).
func knownCandidates(q Question, said []saidLine) (lines []saidLine, option int) {
	option = -1
	asked := tellingWords(q.Question)
	shared := func(s string) int {
		n := 0
		for w := range tellingWords(s) {
			if asked[w] {
				n++
			}
		}
		return n
	}
	plain := func(l saidLine) bool {
		text := l.text
		if l.whole {
			text = l.decided()
		}
		return !strings.HasSuffix(strings.TrimRight(text, "\"'”) "), "?") && !knownHedgeRe.MatchString(text)
	}
	if len(q.Options) == 0 {
		for _, l := range said {
			if shared(l.text) >= 2 && plain(l) && l.mayGive() && len(lines) < knownMaxLines {
				lines = append(lines, l)
			}
		}
		return lines, -1
	}
	opts := optionWords(q)
	doubt := map[int]bool{} // choices named in a sentence that does not plainly choose them
	for _, l := range said {
		text := l.text
		if l.whole { // only the answer of a decision names a choice; it counts for the same matter only
			if shared(text) == 0 {
				continue
			}
			text = l.decided()
		}
		words, named, n := tellingWords(text), -1, 0
		for i := range opts {
			for w := range opts[i] {
				if words[w] {
					named = i
					n++
					break
				}
			}
		}
		switch {
		case n != 1: // none, or a sentence about several, such as the request to compare them
		case !plain(l):
			doubt[named] = true
		case option >= 0 && option != named:
			return nil, -1
		default:
			option = named
			if len(lines) < knownMaxLines && l.mayGive() {
				lines = append(lines, l)
			}
		}
	}
	if option < 0 || doubt[option] {
		return nil, -1
	}
	return lines, option
}

// knownAskable reports whether the project chat may answer a question at all.
func knownAskable(q Question, context string) bool {
	all := q.Question + "\n" + strings.Join(q.Options, "\n")
	// one choice is left to the owner: any sentence that names a word of it would pick it
	return !q.Multi && len(q.Options) != 1 && knownEnglishRe.MatchString(q.Question) && !knownRiskRe.MatchString(all+"\n"+context) && !strings.Contains(all, "://")
}

// knownAnswer finds the answer to one question in what the owner said, or nil.
func (c *Controller) knownAnswer(ctx context.Context, p *Project, uid string, q Question, about, before string, said []saidLine) *KnownAnswer {
	lines, option := knownCandidates(q, said)
	if len(lines) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "The work: %s\nThe question: %s\n", oneLine(about), oneLine(q.Question))
	if len(q.Options) > 0 {
		b.WriteString("The choices:\n")
		for _, o := range q.Options {
			b.WriteString("- " + oneLine(o) + "\n")
		}
	}
	if r := []rune(oneLine(before)); len(r) > 0 {
		fmt.Fprintf(&b, "What the worker wrote with it: %s\n", string(r[max(0, len(r)-1200):]))
	}
	b.WriteString("\nWhat the owner said before:\n")
	for i, l := range lines {
		fmt.Fprintf(&b, "%d. %s\n", i+1, clip(oneLine(l.text), 400))
	}
	resp, err := c.projectComplete(ctx, p, uid, projectCall{Spend: spendIDFor("projchat_", p, uid), SpendLabel: p.Name + " · project chat", Job: "Project chat: known answer",
		Label: "Known answer", System: knownSystem, Budget: 8000, MaxOut: 60, NoThink: true, User: func(int) string { return b.String() }})
	if err != nil {
		log.Printf("project %s: a thread's question goes to the owner: %v", p.ID, explainErr(err))
		return nil
	}
	n := knownVerdict(resp.Text)
	if n < 1 || n > len(lines) {
		return nil
	}
	l := lines[n-1]
	k := &KnownAnswer{Answer: l.text, Quote: l.text, Where: l.where, Msg: l.msg}
	if option >= 0 {
		k.Answer = q.Options[option]
	} else if l.whole {
		k.Answer = l.decided()
	}
	if k.Answer == "" || knownRiskRe.MatchString(k.Answer) {
		return nil
	}
	return k
}

// knownVerdict reads the model's verdict: the number of the sentence, or 0. It must say that nothing is at risk.
func knownVerdict(text string) int {
	line, risk := knownLineRe.FindAllStringSubmatch(text, -1), knownRiskyRe.FindAllStringSubmatch(text, -1)
	if len(line) != 1 || len(risk) != 1 || !strings.EqualFold(risk[0][1], "no") {
		return 0
	}
	n, _ := strconv.Atoi(line[0][1])
	return n
}

// text is what the thread or the task reads.
func (k *KnownAnswer) text() string {
	from := "The owner already said this " + k.Where
	switch k.Where { // kept by the owner, but perhaps in the words of a suggestion they accepted
	case knownInRules:
		from = "The project's instructions say"
	case knownInMemory:
		from = "The project's memory says"
	}
	return fmt.Sprintf("%s: “%s” So the answer is: %s. %s", from, k.Quote, strings.TrimRight(k.Answer, "."), knownNoOrder)
}

// mayKnow reports whether a chat's question may be looked up: a thread of a project chat whose recent work read
// nothing from outside, and that did not get its last answers this way. main is its project chat.
func (c *Controller) mayKnow(th *Chat) (p *Project, main *Chat, title string, ok bool) {
	th.mu.Lock()
	pid, parent, outside, n := th.ProjectID, th.ParentID, recentOutsideLocked(th) || docsFromWeb(th.Messages), 0
	title = th.Title
	for _, m := range th.Messages {
		switch {
		case m.Known != nil:
			n++
		case m.Role == "user" && !m.notWritten():
			n = 0
		}
	}
	uid := th.Owner
	gone := th.deleted
	th.mu.Unlock()
	if gone || outside || n >= knownMaxInARow || parent == "" {
		return nil, nil, "", false
	}
	p, main = c.getProject(pid), c.getChat(parent)
	return p, main, title, p != nil && main != nil && !c.projectLost(uid, pid)
}

// answerThreadKnown answers the question a thread's last answer ended with from what the owner said. It is false when
// the owner has to be asked. The caller holds no lock.
func (c *Controller) answerThreadKnown(th *Chat, msg ChatMsg) bool {
	if msg.Error != "" || !asksBack(msg.Text) {
		return false
	}
	card := askOfAnswer(msg)
	p, main, title, ok := c.mayKnow(th)
	if card == nil || !ok || msg.Outside {
		return false
	}
	q := card.Questions[0]
	if !knownAskable(q, msg.Text) { // all of it: what the thread is about to do may stand anywhere
		return false
	}
	if _, busy := knownBusy.LoadOrStore(msg.ID, struct{}{}); busy {
		return false
	}
	defer knownBusy.Delete(msg.ID)
	ctx, cancel := context.WithTimeout(context.Background(), knownWait)
	defer cancel()
	k := c.knownAnswer(ctx, p, main.Owner, q, title, msg.Text, c.ownerSaid(p, main, th))
	if k == nil {
		return false
	}
	m := ChatMsg{ID: newID("m"), Role: "user", From: threadFrom, Known: k}
	m.handOver(nil, k.text(), false) // the one sentence, not the message it stands in: that may ask for other work
	th.mu.Lock()
	if last := th.Messages[len(th.Messages)-1]; last.ID != msg.ID || th.Busy != "" || th.deleted { // the owner was quicker
		th.mu.Unlock()
		return true
	}
	m.At = time.Now()
	th.Messages = append(th.Messages, m)
	c.beginAnswerLocked(th, nil, 0) // unlocks th.mu
	c.tellKnown(main.ID, StatusItem{Kind: "thread", ID: th.ID, Title: title, State: "done", Ask: card}, []Question{q}, []*KnownAnswer{k})
	return true
}

// answerTaskKnown does the same for the questions of a planner or a working agent in a thread. All of a planner's
// questions are answered, or none.
func (c *Controller) answerTaskKnown(t *Task) bool {
	t.mu.Lock()
	card, chat, given := askOfTaskLocked(t), t.ChatID, 0
	for _, m := range t.Messages {
		if m.Known != nil {
			given++
		} else if m.Role == "user" {
			given = 0
		}
	}
	t.mu.Unlock()
	th := c.getChat(chat)
	if card == nil || card.Kind == "plan" || len(card.Questions) == 0 || th == nil || given >= knownMaxInARow || c.taskOutside(t) {
		return false
	}
	p, main, title, ok := c.mayKnow(th)
	if !ok {
		return false
	}
	for _, q := range card.Questions {
		if !knownAskable(q, card.Text) {
			return false
		}
	}
	if _, busy := knownBusy.LoadOrStore(t.ID+card.Msg, struct{}{}); busy {
		return false
	}
	defer knownBusy.Delete(t.ID + card.Msg)
	ctx, cancel := context.WithTimeout(context.Background(), knownWait)
	defer cancel()
	said, answers, all := c.ownerSaid(p, main, th), map[string][]string{}, []*KnownAnswer(nil)
	for _, q := range card.Questions { // before a model is asked: one that nobody answered sends them all to the owner
		if lines, _ := knownCandidates(q, said); len(lines) == 0 {
			return false
		}
	}
	for _, q := range card.Questions {
		k := c.knownAnswer(ctx, p, main.Owner, q, title, card.Text, said)
		if k == nil {
			return false
		}
		answers[q.ID], all = []string{k.Answer}, append(all, k)
	}
	if card.Kind == "agent" {
		if t.deliverAnswerFor(card.Msg, all[0].Answer, all[0]) != nil {
			return true // answered or gone meanwhile
		}
		c.goOnAnswered(t)
	} else if t.staleCard("questions", card.Msg) {
		return true
	} else if code, _ := c.answerQuestionsFor(t, answers, "", "", all); code != 200 {
		return true
	}
	c.tellKnown(main.ID, StatusItem{Kind: "thread", ID: th.ID, Title: title, State: "done", Ask: card}, card.Questions, all)
	return true
}

// tellKnown says in the project chat what was answered for the owner.
func (c *Controller) tellKnown(mainID string, si StatusItem, qs []Question, all []*KnownAnswer) {
	var b strings.Builder
	fmt.Fprintf(&b, "Answered %q from what the owner said before.", si.Title)
	for i, q := range qs {
		fmt.Fprintf(&b, "\nIt asked: %s The answer: %s (%s: “%s”).", q.Question, strings.TrimRight(all[i].Answer, "."), all[i].Where, all[i].Quote)
	}
	post := &StatusPost{Summary: "Nothing needs you right now.", Items: []StatusItem{si}}
	go c.postWhenFree(mainID, func() *ChatMsg {
		now := *post
		if ch := c.getChat(mainID); ch != nil {
			if p := c.getProject(ch.projectID()); p != nil {
				c.addWaiting(&now, p, c.chatOwnerOf(mainID))
			}
		}
		return &ChatMsg{Text: b.String(), Status: &now, Outside: now.outside, Known: all[0]}
	})
}

// ---------- a decision as a memory ----------

// decisionText is a question and what the owner decided as one fact, or "" when it is none worth keeping: no
// preference, a choice that only allowed one step (knownRiskRe), or too long.
func decisionText(question, answer string) string {
	question, answer = oneLine(question), strings.TrimRight(oneLine(optionName(answer)), ".")
	if question == "" || answer == "" || strings.EqualFold(answer, "you decide") || knownRiskRe.MatchString(question+" "+answer) {
		return ""
	}
	if !strings.HasSuffix(question, "?") {
		question += "?"
	}
	if s := knownDecision + question + " " + answer + "."; utf8.RuneCountInString(s) <= maxMemoryChars {
		return s
	}
	return ""
}

// offerMemory puts the fact on an answered card that the owner may keep for the project. Nothing is saved here.
// kept are the person's facts.
func (a *AskCard) offerMemory(kept []string) {
	if !a.Closed || a.Known != nil || a.Kind == "plan" || len(a.Questions) != 1 {
		return
	}
	s := decisionText(a.Questions[0].Question, a.Answer)
	if s == "" {
		return
	}
	head := s[:strings.LastIndex(s, "?")+1]
	if a.Kept = slices.ContainsFunc(kept, func(f string) bool { return strings.HasPrefix(f, head) }); !a.Kept {
		a.Keep = s
	}
}
