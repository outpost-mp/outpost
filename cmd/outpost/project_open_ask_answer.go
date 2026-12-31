package main

// A task that waits for the owner's answer to a question (openAsk) is looked at again once they gave it, like one that
// waits for a plan (project_open_ask_look.go). Its plan was made before the answer, perhaps on an answer the model had
// made up, so it does not simply start:
//
//   - when the request names just the choice they took, it starts;
//   - else it is planned again with their answer, and that plan starts by itself as any other of the project chat.
//
// Only the owner's own answer counts: a click on the card, or a message at the web UI that reads as an answer. A
// program's, one through a link, and "What's the status?" leave the task waiting. The conversation answers them first:
// when it starts newer work for the same thing, this task stays for a click, and says so. So it does when the question is
// gone, when it may hold words from outside, which must not get into the request, and after an answer like "no" or "not now".

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	notAnsweredStart = "you have not answered "
	askGoneHold      = "the question that this waited for is not there any more, so you decide whether this one starts"
	askOverHold      = "the question that this waited for is settled, but this was planned before that, so you decide whether it still fits"
)

// askQuiet is how long after an answer the conversation may still start work with it. A variable for tests.
var askQuiet = time.Minute

func notAnswered(q string) string { return fmt.Sprintf(notAnsweredStart+"%q yet", q) }

// heldAsk is the question a task waits for: message Msg of a conversation, or of the task Task; or none yet, when the
// owner said at At to be asked first (First is that sentence).
type heldAsk struct {
	Chat  string    `json:"chat,omitempty"`
	Msg   string    `json:"msg,omitempty"`
	Task  string    `json:"task,omitempty"`
	First string    `json:"first,omitempty"`
	At    time.Time `json:"at,omitzero"`
	// Outside: it may hold words from outside, so it never gets into a request.
	Outside bool `json:"outside,omitempty"`
}

// ownerAnswer is what the owner answered to a question.
type ownerAnswer struct {
	q     Question
	text  string
	typed bool // their own words, not a choice that a model wrote
	at    time.Time
}

func (l askLook) settled() string {
	if l.byAnswer {
		return "you answered"
	}
	return "you approved the plan"
}

// lookAtAnswer is lookAgain for a task that waits for an answer.
func (c *Controller) lookAtAnswer(t *Task, l askLook, asked *heldAsk) (askLook, bool) {
	t.mu.Lock()
	chatID, pid, created := t.ChatID, t.ProjectID, t.Created
	about := t.Prompt
	if t.Title != "" {
		about = t.Title + "\n" + about
	}
	t.mu.Unlock()
	p := c.getProject(pid)
	if p == nil {
		return l, false
	}
	all, mainID, _ := c.convosOf(p, chatID)
	if len(all) == 0 {
		return l, false
	}
	old := asked == nil
	if old { // saved by a version that kept only the words
		if asked = askByWords(all, l.was, created); asked == nil {
			return l, false
		}
	}
	l.why, l.asked = l.was, asked
	var got []ownerAnswer
	var state int
	open := "" // a later question that waits, when the first was answered
	switch {
	case asked.Task != "":
		got, open, state = c.taskAnswer(asked)
	case asked.First != "":
		got, state = answersAfter(all, asked, about)
	default:
		got, open, state = chatAnswer(all, asked, mainID, about)
	}
	if state == askAnswered && asked.Outside {
		state = askOver
	}
	switch state {
	case askWaits:
		if open != "" && !asked.Outside {
			l.why = notAnswered(open)
		}
		return l, true
	case askGone:
		l.why, l.asked = askGoneHold, nil
		return l, true
	case askOver:
		l.why, l.asked = askOverHold, nil
		return l, true
	}
	last := time.Time{}
	for _, a := range got {
		if a.at.After(last) {
			last = a.at
		}
	}
	if time.Since(last) < askQuiet || c.convoBusy(mainID, chatID, asked.Chat) {
		return l, true // it may start the work itself
	}
	if n := c.newerWork(t, p, last, about); n != "" {
		l.why, l.asked = fmt.Sprintf("you answered, and newer work for the same thing was started since (%s), so you decide whether this one still starts", n), nil
		return l, true
	}
	if old || slices.ContainsFunc(got, func(a ownerAnswer) bool { return refusesRe.MatchString(a.text) }) {
		l.why, l.asked = askOverHold, nil
		return l, true
	}
	if why := c.heldBackSince(t, created, about); why != "" {
		l.why, l.asked = why, nil
		return l, true
	}
	l.why, l.asked, l.byAnswer = "", nil, true
	if !slices.ContainsFunc(got, func(a ownerAnswer) bool { return !a.fits(about) }) {
		return l, true
	}
	var lines, own []string
	for _, a := range got {
		lines = append(lines, oneLine(a.q.Question)+" → "+a.text)
		if a.typed {
			own = append(own, a.text)
		}
	}
	m := TaskMessage{Role: "user", Kind: "answers", LimitURLs: true, Own: strings.Join(own, "\n"), AskURLs: extractURLs(strings.Join(own, "\n")),
		Text: "The owner answered in the project's chat, after this was first planned. Where the request says otherwise, the answer counts:\n" + strings.Join(lines, "\n")}
	l.again = &m
	return l, true
}

const (
	askWaits = iota // for the owner
	askGone         // deleted
	askOver         // settled in another way, or by somebody else
	askAnswered
)

// askByWords finds the question that a reason of an older version names.
func askByWords(all []convo, why string, created time.Time) *heldAsk {
	for _, v := range all {
		for _, m := range slices.Backward(v.msgs) {
			if m.Role == "assistant" && !m.At.After(created) && asksBack(m.Text) && notAnswered(lastQuestion(m.Text)) == why {
				return &heldAsk{Chat: v.id, Msg: m.ID}
			}
		}
	}
	return nil
}

// chatAnswer looks for the answer to a question of a conversation, and to those that followed it there: "let me think"
// may have led to the same one again. In the project chat, which speaks of other work too, only those about this work.
func chatAnswer(all []convo, asked *heldAsk, mainID, about string) (got []ownerAnswer, open string, state int) {
	i := slices.IndexFunc(all, func(v convo) bool { return v.id == asked.Chat })
	if i < 0 {
		return nil, "", askGone
	}
	v := all[i]
	j := slices.IndexFunc(v.msgs, func(m ChatMsg) bool { return m.ID == asked.Msg })
	if j < 0 {
		return nil, "", askGone
	}
	work := workWords(about + "\n" + questionText(v.msgs[j]))
	for k, m := range v.msgs[j:] {
		if k > 0 {
			q := lastQuestion(m.Text)
			if m.Role != "assistant" || m.Error != "" || !asksBack(m.Text) || offerRe.MatchString(q) && !leaveAskRe.MatchString(q) ||
				v.id == mainID && sharedWords(work, workWords(questionText(m))) == 0 {
				continue
			}
		}
		a, ok := answerTo(all, v, m)
		switch {
		case ok:
			got, open = append(got, a), ""
		default:
			open = lastQuestion(m.Text)
		}
	}
	switch {
	case (open != "" || len(got) == 0) && v.resolved:
		return nil, "", askOver
	case open != "" || len(got) == 0:
		return nil, open, askWaits
	case v.outside:
		return nil, "", askOver
	}
	return got, "", askAnswered
}

// answersAfter looks for the questions that were asked after the owner said to be asked first. All about the work, or
// about what they wanted to be asked, must have an answer.
func answersAfter(all []convo, asked *heldAsk, about string) (got []ownerAnswer, state int) {
	work, wants := workWords(about), workWords(asked.First)
	outside := false
	for _, v := range all {
		for _, m := range v.msgs {
			if m.Role != "assistant" || m.Error != "" || !m.At.After(asked.At) || !asksBack(m.Text) || offerRe.MatchString(lastQuestion(m.Text)) {
				continue
			}
			if q := workWords(questionText(m)); sharedWords(wants, q)+sharedWords(work, q) == 0 {
				continue
			}
			a, ok := answerTo(all, v, m)
			if !ok {
				return nil, askWaits
			}
			got, outside = append(got, a), outside || v.outside
		}
	}
	switch {
	case len(got) == 0:
		return nil, askWaits
	case outside:
		return nil, askOver
	}
	return got, askAnswered
}

// answerTo finds what the owner answered to question m of conversation v: there, up to the next question, or with a typed
// message anywhere that names just one of its choices.
func answerTo(all []convo, v convo, m ChatMsg) (a ownerAnswer, ok bool) {
	_, ask, choices := splitAsk(m.Text)
	if !choices {
		ask = Question{Question: lastQuestion(m.Text)}
	}
	a.q = ask
	after, next := false, true
	for _, x := range v.msgs {
		if x.ID == m.ID {
			after = true
			continue
		}
		if !after {
			continue
		}
		if x.Role == "assistant" && asksBack(x.Text) && x.Known == nil && x.Heard == nil {
			break // what follows is about that one
		}
		text, typed, at := x.Text, x.byPerson() && !x.Picked, ownReplyAt(x)
		if n := len(x.Fwd); n > 0 && x.From != "" {
			text, typed = x.Fwd[n-1].Text, x.Fwd[n-1].Typed
		}
		if at.Before(m.At) || at.IsZero() || x.Outside || x.Known != nil {
			continue
		}
		if x.Card || x.Picked || answersQuestion(ask, text, next) {
			a.text, a.typed, a.at = strings.TrimSpace(text), typed, at
			return a, a.text != ""
		}
		next = false
	}
	if !choices || len(ask.Options) < 2 {
		return a, false
	}
	names := optionWords(ask)
	for _, o := range all {
		if o.id == v.id {
			continue
		}
		for _, x := range o.msgs {
			if !x.byPerson() || x.Picked || x.At.Before(m.At) || strings.HasSuffix(strings.TrimSpace(x.Text), "?") {
				continue
			}
			said, n := tellingWords(x.Text), 0
			for _, w := range names {
				n += min(1, sharedWords(said, w))
			}
			if n == 1 {
				a.text, a.typed, a.at = strings.TrimSpace(x.Text), true, x.At
				return a, true
			}
		}
	}
	return a, false
}

// taskAnswer looks for the answers to the questions of another task, which may ask more than once.
func (c *Controller) taskAnswer(asked *heldAsk) (got []ownerAnswer, open string, state int) {
	o := c.getTask(asked.Task)
	if o == nil {
		return nil, "", askGone
	}
	out := c.taskOutside(o)
	o.mu.Lock()
	defer o.mu.Unlock()
	var q *TaskMessage
	seen := false
	for i := range o.Messages {
		m := &o.Messages[i]
		seen = seen || m.ID == asked.Msg
		switch {
		case !seen:
		case len(m.Questions) > 0:
			q = m
		case m.Kind == "answers" && !m.ByHand || m.Kind == "agent_answer":
			return nil, "", askOver // a program, a link, or an agent's question: who answered is not known
		case m.Kind == "answers" && q != nil:
			var names []string
			for _, x := range q.Questions {
				names = append(names, oneLine(x.Question))
			}
			got = append(got, ownerAnswer{q: Question{Question: strings.Join(names, " / ")}, text: m.Text, at: m.Time})
			q = nil
		}
	}
	switch {
	case !seen:
		return nil, "", askGone
	case q != nil && !q.Superseded && !taskEnded(o.Status) && (o.Status == "awaiting_answers" || q.Pending):
		if len(q.Questions) > 0 && !out {
			open = clip(oneLine(q.Questions[0].Question), statusLineLen)
		}
		return nil, open, askWaits
	case len(got) == 0 || out || q != nil:
		return nil, "", askOver
	}
	return got, "", askAnswered
}

// refusesRe: an answer that may mean that the work is not wanted, or not now. Whether it does takes a person.
var refusesRe = regexp.MustCompile(`(?i)\b(?:not|no|nope|don['’]?t|never|neither|none|nothing|nevermind|stop|cancel|skip|leave|later|wait|hold|forget|drop|think|unsure|maybe|explain|difference|what|why|how)\b`)

// fits reports whether a request says what the owner answered already: the answer is one choice and nothing more, and the
// request names that one and none of the others.
func (a ownerAnswer) fits(about string) bool {
	if len(a.q.Options) < 2 {
		return false
	}
	said, does := tellingWords(a.text), doneWords("", about)
	picked, other := -1, false
	for i, w := range optionWords(a.q) {
		if len(w) == 0 {
			return false
		}
		if optionName(a.q.Options[i]) == a.text || sharedWords(said, w) > 0 {
			if picked >= 0 {
				return false
			}
			picked = i
			for x := range said {
				if !w[x] && optionName(a.q.Options[i]) != a.text {
					return false // they said more than the choice
				}
			}
			if !hasWords(does, w) {
				return false
			}
		} else if sharedWords(does, w) > 0 {
			other = true
		}
	}
	return picked >= 0 && !other
}

// convoBusy: one of the conversations is writing, or waits to.
func (c *Controller) convoBusy(ids ...string) bool {
	return slices.ContainsFunc(ids, func(id string) bool {
		ch := c.getChat(id)
		if ch == nil {
			return false
		}
		ch.mu.Lock()
		defer ch.mu.Unlock()
		return ch.Busy != "" || len(ch.Queued)+len(ch.Unreported) > 0
	})
}

// newerWork names a task for the same work that was started after the owner answered, "" when there is none.
func (c *Controller) newerWork(t *Task, p *Project, since time.Time, about string) string {
	t.mu.Lock()
	owner := t.Owner
	t.mu.Unlock()
	work := workWords(about)
	for _, o := range c.projectTasksOf(p.ID) {
		if o == t {
			continue
		}
		out := c.taskOutside(o)
		o.mu.Lock()
		name, title, words := o.planNameLocked(), o.Title, o.Title+"\n"+o.Prompt
		same := o.Owner == owner && o.Created.After(since)
		o.mu.Unlock()
		if same && (sharedWords(work, workWords(title)) > 0 || sharesWork(work, workWords(words))) { // in doubt it is
			if out {
				return "another task"
			}
			return fmt.Sprintf("%q", clip(oneLine(name), 80))
		}
	}
	return ""
}

// planWithAnswer has a waiting task planned again with the owner's answer. One whose plan the owner wrote about, or saw
// change before, keeps waiting for them. t.actMu is held.
func (c *Controller) planWithAnswer(t *Task, plan *Plan, l askLook) {
	t.mu.Lock()
	if t.Status != "awaiting_approval" || t.deleted || t.Plan != plan || t.OpenAsk != l.was {
		t.mu.Unlock()
		return
	}
	shown := 0
	for _, m := range t.Messages {
		if m.Kind == "plan" && m.Round == t.Round {
			shown++
		}
	}
	if !t.FromChat || t.Round > 1 || shown != 1 || wroteSincePlan(t.Messages) {
		t.OpenAsk, t.OpenAskPlans, t.OpenAskOf = askOverHold, nil, nil
		t.addMsgLocked(TaskMessage{Role: "event", Kind: "event", Text: "Waiting for you: " + askOverHold + "."})
		t.mu.Unlock()
		return
	}
	for i := range t.Messages {
		if m := &t.Messages[i]; m.Kind == "plan" && m.Round == t.Round {
			m.Superseded, m.Remade = true, true
		}
	}
	t.OpenAsk, t.OpenAskPlans, t.OpenAskOf = "", nil, nil
	t.Status = "planning" // with the answer, under one hold of the lock: a restart in between plans again too
	t.addMsgLocked(*l.again)
	t.mu.Unlock()
	c.replan(t, "Planning again with your answer from the project's chat.")
}
