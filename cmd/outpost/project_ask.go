package main

// Question cards: what a thread or a task waits for, as a card in the project chat that can be answered there. A task's
// questions, a working agent's question and a plan to approve come from the task itself. A thread that ends its answer
// with a question gets a card with a box, and with choices when it listed them as "A. Name: what it leads to". A
// weak model that lists nothing still gets a card that works. Whether a card is answered is read from the task or the
// thread when the chat is opened (chatForPage), so an answer given anywhere closes it.

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

// AskCard is one question on a status item or under an answer.
type AskCard struct {
	Kind      string     `json:"kind"`           // questions | agent | plan (of a task) | reply (a chat's own question)
	Task      string     `json:"task,omitempty"` // the task that waits
	Msg       string     `json:"msg,omitempty"`  // the message that asks, of the task or of the chat
	Text      string     `json:"text,omitempty"` // what is good to know first
	Questions []Question `json:"questions"`
	Steps     []string   `json:"steps,omitempty"` // of a plan
	Acts      []AskAct   `json:"acts,omitempty"`  // what a click on a choice merges or starts (project_click.go), for the page
	// Written for the page only:
	Answer string       `json:"answer,omitempty"`
	Closed bool         `json:"closed,omitempty"` // it no longer waits, answered or not
	Known  *KnownAnswer `json:"known,omitempty"`  // the project chat answered it for the owner (project_known.go)
	Keep   string       `json:"keep,omitempty"`   // the decision as a fact the owner may keep for the project (offerMemory)
	Kept   bool         `json:"kept,omitempty"`   // they did
	at     time.Time    // when it was asked (askOfTaskLocked)
}

const (
	askMinOptions = 1
	askMaxOptions = 6
	askMaxSteps   = 12
	// of a paragraph after the choices
	askClosingLines = 4
	askClosingLen   = 400
)

var (
	askOptionRe    = regexp.MustCompile(`^\s*(?:[-*•]\s+)?(?:\*\*|__)?\(?([A-Fa-f])(?:[.):]|\*\*[.):]?)(?:\*\*|__)?\s+(.+)$`)
	askRecommendRe = regexp.MustCompile(`(?i)\s*[*_]*\((?:my )?recommended\)[*_]*`)
	closingNotRe   = regexp.MustCompile("^\\s*(?:[-*•+]\\s|\\d+[.)]\\s|#|```|\\||>)") // a list, heading, code, table or quote
	closingWaitsRe = regexp.MustCompile(`(?i)\b(?:(?:once|when|until|after|as soon as) you|let me know|tell me|your (?:call|choice|answer|pick)|(?:pick|choose) (?:one|either)|waiting (?:for|on) you)\b`)
	closingChoseRe = regexp.MustCompile(`(?i)\binstead\b|\bI(?:'ve| have)? (?:took|taken|went|gone|chose|chosen|picked|used|did|done|built|finished|kept)\b`) // it went on already
	colonAsksRe    = regexp.MustCompile(`(?i)\b(?:which (?:one |of (?:these|them) )?(?:do|would|should|works)|(?:pick|choose) (?:one|between|from)|let me know which|tell me which|your (?:options|choices|call|pick)|would you (?:like|prefer|rather)|do you (?:want|prefer)|should I)\b`)
	askEmphRe      = regexp.MustCompile("\\*\\*|__|`")
)

// colonAsks reports whether a line that ends in a colon asks the owner to choose between the choices under it
// ("Tell me which you want:"). A list of what was done or found ("I did it:") asks nothing.
func colonAsks(line string, choices int) bool {
	line = strings.Trim(line, "*_ ")
	return choices > 1 && strings.HasSuffix(line, ":") && colonAsksRe.MatchString(line) && !closingChoseRe.MatchString(line)
}

// splitAsk reads a question with lettered choices off the end of an answer: rest is what stands before the question.
// ok is false unless the choices run A, B, C in order after a question, or before a question that ends the answer. A
// short paragraph after the choices that waits for the owner ("I'll start once you've picked.") may follow; it goes into
// rest, above the question.
func splitAsk(text string) (rest string, q Question, ok bool) {
	lines := strings.Split(strings.TrimRight(text, " \n\t"), "\n")
	end, tail, closing := len(lines), "", ""
	for end > 0 && strings.TrimSpace(lines[end-1]) == "" {
		end--
	}
	if end > 0 && !askOptionRe.MatchString(lines[end-1]) {
		if last := strings.TrimSpace(lines[end-1]); strings.HasSuffix(strings.Trim(last, "*_ "), "?") {
			tail = last // "A. .. B. .. Which one?"
			end--
		} else if at, p := closingParagraph(lines[:end]); at > 0 {
			end, closing = at, p // "Which one? A. .. B. .. I'll start once you pick."
		} else {
			return text, q, false
		}
	}
	var opts []string
	at := end
	for at > 0 && len(opts) <= askMaxOptions {
		ln := strings.TrimSpace(lines[at-1])
		if ln == "" {
			at--
			continue
		}
		m := askOptionRe.FindStringSubmatch(lines[at-1])
		if m == nil {
			break
		}
		o := strings.TrimSpace(askEmphRe.ReplaceAllString(m[2], ""))
		if askRecommendRe.MatchString(o) {
			o = strings.TrimSpace(askRecommendRe.ReplaceAllString(o, ""))
			q.Recommended = append(q.Recommended, o)
		}
		opts = append([]string{strings.ToUpper(m[1]) + o}, opts...)
		at--
	}
	if len(opts) < askMinOptions || len(opts) > askMaxOptions {
		return text, Question{}, false
	}
	for i, o := range opts {
		if o[0] != byte('A'+i) || len(o) < 2 {
			return text, Question{}, false
		}
		q.Options = append(q.Options, o[1:])
	}
	ask := tail
	if ask == "" {
		if at == 0 {
			return text, Question{}, false
		}
		ask = strings.TrimSpace(lines[at-1])
		if !strings.HasSuffix(strings.Trim(ask, "*_ "), "?") && !colonAsks(ask, len(opts)) {
			return text, Question{}, false
		}
		at--
	}
	q.ID, q.Question = "q", lastQuestion(ask)
	rest = strings.Join(lines[:at], "\n")
	if i := strings.LastIndex(ask, q.Question); i > 0 && strings.Trim(ask[:i], "*_ ") != "" {
		rest += "\n" + strings.Trim(ask[:i], "*_ ") // the sentences before the question on its line
	}
	if closing != "" {
		rest = strings.TrimSpace(rest) + "\n\n" + closing
	}
	return strings.TrimSpace(rest), q, true
}

// closingParagraph is a short paragraph of plain text set off by an empty line after a list of choices, in which the
// writer waits for the owner, and where the choices end. at is 0 when the lines do not end that way.
func closingParagraph(lines []string) (at int, text string) {
	i := len(lines)
	for i > 0 && strings.TrimSpace(lines[i-1]) != "" {
		if askOptionRe.MatchString(lines[i-1]) || closingNotRe.MatchString(lines[i-1]) {
			return 0, ""
		}
		i--
	}
	text = strings.TrimSpace(strings.Join(lines[i:], "\n"))
	if len(lines)-i > askClosingLines || utf8.RuneCountInString(text) > askClosingLen || !closingWaitsRe.MatchString(text) || closingChoseRe.MatchString(text) {
		return 0, ""
	}
	for at = i; at > 0 && strings.TrimSpace(lines[at-1]) == ""; at-- {
	}
	if at == i || at == 0 || !askOptionRe.MatchString(lines[at-1]) {
		return 0, ""
	}
	return at, text
}

// leaveAskRe: a question that asks for leave to build what was planned, which starting the plan settles.
var leaveAskRe = regexp.MustCompile(`(?i)\bapprov(?:e|al)\b|\bgo[ -]ahead\b|\bproceed\b|\b(?:start|build|run|implement) (?:it|this|that|the plan|the task|on (?:it|this|that))\b|\b(?:this|the) plan (?:look|sound)s? (?:good|right|ok(?:ay)?)\b`)

// builtPlan is a task whose plan was started, by the owner or on its own.
type builtPlan struct {
	task string
	at   time.Time
}

// settles reports whether m's question is over without an answer in words: it asked for leave to build, and a plan of
// this thread was started since it was asked, or is the one that m itself started.
func (w threadWork) settles(m ChatMsg) bool {
	if !leaveAskRe.MatchString(lastQuestion(m.Text)) {
		return false
	}
	return slices.ContainsFunc(w.built, func(b builtPlan) bool { return b.at.After(m.At) || slices.Contains(m.Tasks, b.task) })
}

// closeSettled closes the card of a question that a started plan settled. msgs are of a chat whose lock is held.
func (a *AskCard) closeSettled(w threadWork, msgs []ChatMsg) {
	if a.Closed {
		return
	}
	for _, m := range msgs {
		if m.ID == a.Msg {
			a.Closed = w.settles(m)
			return
		}
	}
}

// askOfAnswer is the card for a thread whose last answer ends with a question.
func askOfAnswer(m ChatMsg) *AskCard {
	_, q, ok := splitAsk(m.Text)
	if !ok {
		if q = (Question{ID: "q", Question: lastQuestion(m.Text)}); q.Question == "" {
			return nil
		}
	}
	return &AskCard{Kind: "reply", Msg: m.ID, Questions: []Question{q}}
}

// askOfTaskLocked is the card for what a task waits for, or nil when it waits for something else (a cost cap, a
// result to look at): that is opened instead. t.mu is held.
func askOfTaskLocked(t *Task) *AskCard {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		m := t.Messages[i]
		if m.Superseded {
			continue
		}
		switch {
		case m.Kind == "questions" && t.Status == "awaiting_answers":
			return &AskCard{Kind: "questions", Task: t.ID, Msg: m.ID, Text: m.Text, Questions: m.Questions}
		case m.Kind == "plan" && m.Plan != nil && t.Status == "awaiting_approval":
			a := &AskCard{Kind: "plan", Task: t.ID, Msg: m.ID, Text: m.Plan.Summary, Questions: []Question{{ID: "plan", Question: "Start this plan?"}}}
			if why := t.clickHoldLocked(); why != "" {
				a.Text = strings.TrimSpace(a.Text + "\n\n" + upperFirst(why) + ".")
			}
			if t.PlanOnly && t.Round == 1 {
				a.Text = strings.TrimSpace(a.Text + "\n\n" + upperFirst(t.planOnlyWhy()) + ".")
			}
			for _, s := range m.Plan.Subtasks {
				if len(a.Steps) < askMaxSteps {
					a.Steps = append(a.Steps, s.Title)
				}
			}
			return a
		case m.Pending && len(m.Questions) > 0:
			return &AskCard{Kind: "agent", Task: t.ID, Msg: m.ID, Questions: m.Questions, at: m.Time}
		}
	}
	return nil
}

// answeredTask fills in how a task's card was answered.
func (a *AskCard) answeredTask(t *Task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if now := askOfTaskLocked(t); now != nil && now.Msg == a.Msg {
		return
	}
	a.Closed = true
	seen := false
	for _, m := range t.Messages {
		if m.ID == a.Msg {
			if seen = true; m.Pending { // another agent asked after this one
				a.Closed = false
				return
			}
			continue
		}
		switch {
		case !seen:
		case a.Kind == "questions" && m.Kind == "answers":
			a.Known = m.Known
			a.Answer = firstNonEmpty(m.Own, "You decide")
			return
		case a.Kind == "agent" && m.Kind == "agent_answer" && m.For == a.Msg:
			a.Known, a.Answer = m.Known, m.Text
			if m.Known != nil {
				a.Answer = m.Known.Answer
			}
			return
		case a.Kind == "plan" && (m.Kind == "plan" || m.Role == "user"):
			return // changed before it was approved
		}
	}
	if a.Kind == "plan" && seen && t.Approved != nil {
		a.Answer = "Approved"
	}
}

// answeredIn fills in how a chat's own question was answered: by what the owner wrote next in that chat. msgs belong to
// a chat whose lock is held.
func (a *AskCard) answeredIn(msgs []ChatMsg) {
	a.answeredBy(msgs, nil)
}

// answeredBy is answeredIn where is, when set, says whether a typed message answers the question at all: what it
// refuses leaves the card open. next says that it is the first one since the question.
func (a *AskCard) answeredBy(msgs []ChatMsg, is func(m ChatMsg, next bool) bool) {
	typed := 0
	seen := false
	for _, m := range msgs {
		if m.ID == a.Msg {
			seen = true
			continue
		}
		if a.Known != nil && (m.Known != nil || m.Role == "assistant" && asksBack(m.Text)) {
			k := *a.Known
			k.Fixed, a.Known = true, &k
			return // what follows is about the next question
		}
		if !seen || m.Role != "user" || m.Auto != "" {
			continue
		}
		if m.Known != nil {
			a.Closed, a.Answer, a.Known = true, m.Known.Answer, m.Known
			continue // the owner may have changed it
		}
		if a.Known != nil {
			if m.Card { // changed on the card; other words of theirs in the thread are no answer to it
				a.Answer, a.Known = m.Text, nil
				return
			}
			continue
		}
		typed++
		if is != nil && !m.Card && !m.Picked && !is(m, typed == 1) {
			continue
		}
		a.Closed, a.Answer = true, m.Text
		if len(m.Fwd) > 0 {
			a.Answer = m.Fwd[len(m.Fwd)-1].Text
		}
		return
	}
	if !seen {
		a.Closed = true
	}
}

// shortAnswer is the length, in words, up to which the message right after a question is taken as its answer.
const shortAnswer = 8

// answerStartRe is a message that begins as an answer does: yes, no, a choice's letter, or a pointer to one.
var answerStartRe = regexp.MustCompile(`(?i)^\s*(?:(?:yes|yeah|yep|no|nope|ok|okay|sure|neither|both|go ahead|option [a-f]|the (?:first|second|third|last|former|latter|recommended))\b|[a-f](?:[.):,]|\s*$))`)

// answersQuestion reports whether a typed message reads as the answer to q: it begins like one, or is short and comes
// right after the question, or shares two telling words with the question and its choices' names. A long message
// about something else was once kept as the answer, and the question looked settled.
func answersQuestion(q Question, text string, next bool) bool {
	if strings.HasSuffix(strings.TrimSpace(text), "?") {
		return false
	}
	if answerStartRe.MatchString(text) || next && len(strings.Fields(text)) <= shortAnswer {
		return true
	}
	about := q.Question
	for _, o := range q.Options {
		about += "\n" + optionName(o)
	}
	return sharedWords(tellingWords(about), tellingWords(text)) >= 2
}

// chatForPage is the chat as the page gets it: with the cards of the questions in it, and whether they are answered.
func (c *Controller) chatForPage(ch *Chat) []byte {
	ch.mu.Lock()
	project, pid, uid := ch.ProjectID != "", ch.ProjectID, ch.Owner
	posts := map[string]*StatusPost{}
	for _, m := range ch.Messages {
		if m.Status != nil && m.Status.hasAsk() {
			posts[m.ID] = m.Status
		}
		if m.Catch != nil && m.Catch.Post.hasAsk() {
			posts["catch "+m.ID] = m.Catch.Post
		}
	}
	ch.mu.Unlock()
	var facts []string              // for a card that may be offered as one
	var works map[string]threadWork // for questions that a started plan settled
	if p := c.getProject(pid); project && p != nil {
		works = c.threadWorks(p, uid)
	}
	remember := project && c.memoryOn()
	if remember {
		facts = c.mem().forScope(uid, pid)
	}
	for id, p := range posts { // one lock at a time
		post := *p
		post.Items = append([]StatusItem(nil), p.Items...)
		for i := range post.Items {
			if post.Items[i].Ask == nil {
				continue
			}
			a := *post.Items[i].Ask
			if a.Task != "" {
				if t := c.getTask(a.Task); t != nil {
					a.answeredTask(t)
				} else {
					a.Closed = true
				}
			} else if th := c.getChat(post.Items[i].ID); th != nil {
				th.mu.Lock()
				a.answeredIn(th.Messages)
				a.closeSettled(works[th.ID], th.Messages)
				if k := th.msgIndex(a.Msg); k >= 0 {
					a.Acts = th.Messages[k].Acts
				}
				th.mu.Unlock()
			} else {
				a.Closed = true
			}
			if remember {
				a.offerMemory(facts)
			}
			post.Items[i].Ask = &a
		}
		posts[id] = &post
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	kept := ch.Messages
	if project {
		ch.Messages = append(make([]ChatMsg, 0, len(kept)), kept...) // never null: the page counts them
		for i := range ch.Messages {
			m := &ch.Messages[i]
			if p := posts[m.ID]; p != nil {
				m.Status = p
			}
			if p := posts["catch "+m.ID]; p != nil {
				cu := *m.Catch
				cu.Post, m.Catch = p, &cu
			}
			if m.Role != "assistant" || m.Error != "" || m.Status != nil || m.Heard != nil {
				continue
			}
			if rest, q, ok := splitAsk(m.Text); ok {
				a := &AskCard{Kind: "reply", Msg: m.ID, Text: rest, Questions: []Question{q}, Acts: m.Acts}
				if ch.ParentID == "" { // the project chat: the owner types other things there while its question waits
					a.answeredBy(kept, func(m ChatMsg, next bool) bool { return answersQuestion(q, m.Text, next) })
				} else {
					a.answeredIn(kept)
				}
				a.closeSettled(works[ch.ID], kept)
				if remember {
					a.offerMemory(facts)
				}
				m.Ask = a
			}
		}
	}
	b, _ := json.Marshal(ch)
	ch.Messages = kept
	return b
}

func (p *StatusPost) hasAsk() bool {
	for _, si := range p.Items {
		if si.Ask != nil {
			return true
		}
	}
	return false
}

// foldReport turns the project chat's answer to a report about several threads into one grouped list: the controller
// knows the threads and their states, so of the answer only the sentence about each is used, and what else it says
// goes above the list. When the answer names no thread, the list with the threads' own lines stays above it.
func foldReport(msgs []ChatMsg, msg *ChatMsg) {
	if len(msgs) == 0 || msg.Error != "" || msg.Status != nil {
		return
	}
	last := msgs[len(msgs)-1]
	if last.Role != "user" || last.Status == nil || last.Status.settled() < 2 {
		return
	}
	post := *last.Status
	post.Items = append([]StatusItem(nil), last.Status.Items...)
	var rest []string
	found, at := 0, -1 // at: the item whose sentence may go on in the next line
	for _, ln := range strings.Split(msg.Text, "\n") {
		if i, line := post.lineFor(ln); i >= 0 {
			post.Items[i].Line = clip(line, 2*statusLineLen)
			found, at = found+1, i
			continue
		}
		if t := strings.TrimSpace(ln); at >= 0 && t != "" && strings.HasPrefix(ln, "  ") && !strings.HasPrefix(t, "-") {
			post.Items[at].Line = clip(post.Items[at].Line+" "+oneLine(t), 2*statusLineLen)
			continue
		}
		at = -1
		if !strings.HasPrefix(strings.TrimSpace(ln), "#") { // its own group headings
			rest = append(rest, ln)
		}
	}
	if found == 0 {
		return
	}
	if s := strings.TrimSpace(strings.Join(rest, "\n")); s != "" {
		post.Summary = s
		if post.Waiting != "" { // the model's sentence does not take the place of what Outpost knows
			post.Summary += "\n\n" + post.Waiting
		}
	}
	msg.Status = &post
}

// lineFor finds the item that a line like "- Title: what came of it" is about.
func (p *StatusPost) lineFor(ln string) (int, string) {
	ln = strings.TrimSpace(stripMarks(mdLinkRe.ReplaceAllString(listMarkRe.ReplaceAllString(strings.TrimSpace(ln), ""), "$1")))
	for i, si := range p.Items {
		title := strings.TrimSpace(stripMarks(si.Title))
		rest, ok := cutFold(strings.TrimLeft(ln, `"'“ `), title)
		if !ok || title == "" {
			continue
		}
		rest = strings.TrimLeft(rest, `"'” `)
		for _, sep := range []string{":", "—", "–", "-"} {
			if s, ok := strings.CutPrefix(rest, sep); ok && strings.TrimSpace(s) != "" {
				return i, strings.TrimSpace(s)
			}
		}
	}
	return -1, ""
}

func cutFold(s, prefix string) (string, bool) {
	if len(s) < len(prefix) || !strings.EqualFold(s[:len(prefix)], prefix) {
		return s, false
	}
	return s[len(prefix):], true
}

// settled is how many of its items are not working any more.
func (p *StatusPost) settled() int {
	n := 0
	for _, si := range p.Items {
		if si.State != "working" {
			n++
		}
	}
	return n
}

func upperFirst(s string) string {
	if s == "" {
		return s
	}
	r, n := utf8.DecodeRuneInString(s)
	return string(unicode.ToUpper(r)) + s[n:]
}
