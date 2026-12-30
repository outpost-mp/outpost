package main

// Questions about the threads that the project chat answers without a model: "What are the threads doing?", "What needs
// me?", "How is the parser review going?". The controller knows the answer, a local model often has to wait minutes for a
// node that the threads themselves keep busy, and it can get the answer wrong. The answer is the same list as on
// Outpost's status posts (project_status_post.go). "Stop the review thread" is handled here too.
//
// As in project_route_direct.go the wordings are narrow: anything else goes to the chat model, which has the same facts
// in its prompt (projectThreadsState). What a thread found, and why, is always the model's to answer.

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const statusAskRecent = 24 * time.Hour // finished work older than this is not on the list

const threadsOrTasks = `(?:all\s+)?(?:of\s+)?(?:the|my|our|your)?\s*(?:other\s+)?(?:threads?|tasks?|threads? and tasks?|tasks? and threads?)`

var (
	statusAskRe = regexp.MustCompile(`(?i)^(?:` + strings.Join([]string{
		`(?:what(?:'s|\s+is|\s+are)|show me what(?:'s|\s+is|\s+are)?)\s+` + threadsOrTasks + `\s+(?:are\s+|is\s+)?(?:doing|working on|up to)`,
		`(?:how\s+are|how's|how\s+is)\s+` + threadsOrTasks + `\s+(?:doing|going|coming along|getting on)`,
		`(?:what's|what\s+is)\s+(?:running|in progress|still running|being worked on)`,
		`(?:(?:what's|what\s+is|give me|show me|show)\s+)?(?:the|a)?\s*(?:project\s+)?status(?:\s+(?:update|report))?(?:\s+(?:of|on|for)\s+(?:the project|` + threadsOrTasks + `))?`,
		`(?:does|do)\s+(?:anything|any\s+(?:thread|task)s?)\s+need\s+me`,
		`(?:is|are)\s+(?:anything|any\s+(?:thread|task)s?|` + threadsOrTasks + `)\s+(?:waiting\s+(?:on|for)\s+me|still\s+(?:running|working)|done|finished)(?:\s+yet)?`,
		`what(?:'s|\s+is)?\s+(?:needs|waiting\s+(?:on|for))\s+me`,
		`(?:list|show(?: me)?)\s+` + threadsOrTasks,
	}, "|") + `)(?:\s+(?:right\s+)?now|\s+at the moment|\s+currently)?$`)
	// howGoingRe is as often small talk, so it counts only while something is working.
	howGoingRe = regexp.MustCompile(`(?i)^(?:how(?:'s|\s+is)\s+(?:it|everything)\s+(?:going|coming along)|how\s+are\s+things(?:\s+going)?|what's\s+(?:happening|going on))$`)
	// oneThreadRe names one thread: "How is the parser review going?", "Is the parser thread done?"
	oneThreadRe  = regexp.MustCompile(`(?i)^(?:(?:how\s+is|how's)\s+((?:the|my|our)\s+.{2,80}?)\s+(?:doing|going|coming along|getting on)|(?:what's|what\s+is)\s+((?:the|my|our)\s+.{2,80}?\s+thread)\s+(?:doing|working on|up to)|is\s+((?:the|my|our)\s+.{2,80}?\s+thread)\s+(?:done|finished|still\s+(?:running|working)|waiting\s+(?:on|for)\s+me)(?:\s+yet)?)$`)
	threadNounRe = regexp.MustCompile(`(?i)\b(?:threads?|reviews?|audits?|investigations?|analysis)\b`)
	stopThreadRe = regexp.MustCompile(`(?i)^(?:stop|cancel|end)\s+((?:the|my|our)\s+.{2,80}?\s+thread)$`)
)

// plainAsk is the message without greetings, "please" and the marks at its end.
func plainAsk(msg string) string {
	msg = strings.ReplaceAll(strings.TrimSpace(msg), "’", "'")
	msg = msg[len(politeRe.FindString(msg)):]
	msg = strings.TrimRight(msg, " ?!.")
	for _, end := range []string{", please", " please"} {
		if n := len(msg) - len(end); n > 0 && strings.EqualFold(msg[n:], end) {
			msg = msg[:n]
		}
	}
	return oneLine(msg)
}

// statusAtOnce answers a question about the threads and tasks, or stops the thread the owner names, without the chat
// model. ok is false when the chat model has to answer. The caller holds no lock.
func (c *Controller) statusAtOnce(ctx context.Context, p *Project, ch *Chat) (msg ChatMsg, ok bool) {
	text, plain := directText(ch)
	if !plain || ctx.Err() != nil {
		return msg, false
	}
	uid, ask := c.chatOwnerOf(ch.ID), plainAsk(text)
	if m := stopThreadRe.FindStringSubmatch(ask); m != nil {
		th, err := c.findThread(p, uid, m[1])
		if err != nil {
			return msg, false
		}
		return c.stopThreadAtOnce(p, uid, th), true
	}
	only := ""
	if m := oneThreadRe.FindStringSubmatch(ask); m != nil && !statusAskRe.MatchString(ask) {
		name := firstNonEmpty(m[1], m[2], m[3])
		if len(tellingWords(name)) == 0 && !threadNounRe.MatchString(name) {
			return msg, false // "How is the project going?" is not about the only thread there is
		}
		th, err := c.findThread(p, uid, name)
		if err != nil {
			return msg, false
		}
		only = th.ID
	} else if !statusAskRe.MatchString(ask) && !howGoingRe.MatchString(ask) {
		return msg, false
	}
	post := c.statusNow(p, uid, only)
	if len(post.Items) == 0 || post.Working == 0 && howGoingRe.MatchString(ask) {
		return msg, false // nothing to list: the model can say more about the project than "nothing"
	}
	return ChatMsg{Role: "assistant", Text: post.plainText(), Status: post, Outside: post.outside}, true
}

// stopThreadAtOnce ends the answer a thread is writing. Tasks the thread started go on: they have their own Stop.
func (c *Controller) stopThreadAtOnce(p *Project, uid string, th *Chat) ChatMsg {
	th.mu.Lock()
	title, busy := th.Title, th.Busy != ""
	if busy && th.cancel != nil {
		th.cancel()
	}
	th.mu.Unlock()
	msg := ChatMsg{Role: "assistant", Text: fmt.Sprintf("The thread \"%s\" was not working on anything.", mdPlain(title))}
	if busy {
		msg.Text = fmt.Sprintf("Stopped the thread \"%s\". Write to it to go on.", mdPlain(title))
	}
	switch n := len(c.workingTasksOf(p, uid, th.ID)); n {
	case 0:
	case 1:
		msg.Text += " A task it started is still running; stop it from the Threads panel."
	default:
		msg.Text += fmt.Sprintf(" %d tasks it started are still running; stop them from the Threads panel.", n)
	}
	return msg
}

// projectTasks lists one person's tasks in the project, oldest first.
func (c *Controller) projectTasks(p *Project, uid string) []*Task {
	c.mu.Lock()
	var list []*Task
	for _, t := range c.tasks {
		if t.ProjectID == p.ID && owns(uid, t.Owner) {
			list = append(list, t)
		}
	}
	c.mu.Unlock()
	sortTasksByCreated(list)
	return list
}

func (c *Controller) workingTasksOf(p *Project, uid, chatID string) []*Task {
	return slices.DeleteFunc(c.projectTasks(p, uid), func(t *Task) bool {
		t.mu.Lock()
		defer t.mu.Unlock()
		return t.ChatID != chatID || !taskWorkingStatus(t.Status)
	})
}

// statusNow is the list of the person's threads and tasks in the project as they are now: all that need them or are
// working, and what finished in the last day. only (a thread's id) keeps that thread and the tasks it started.
func (c *Controller) statusNow(p *Project, uid, only string) *StatusPost {
	type row struct {
		StatusItem
		at      time.Time
		outside bool
	}
	var rows []row
	works, now := c.threadWorks(p, uid), time.Now()
	listed := map[string]bool{}
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		r := row{StatusItem{Kind: "thread", ID: th.ID, Title: th.Title}, th.Updated, false}
		r.State, r.Line = threadLineLocked(th, works[th.ID], now)
		if r.State == "needs" {
			if r.Ask = works[th.ID].ask; !works[th.ID].needs {
				r.Ask = askOfAnswer(lastAnswerLocked(th))
			}
		}
		// Its line may repeat what the thread or one of its tasks read, as in statusPostFor, or a
		// document from a link, which every answer of its chat may repeat (chatOutside).
		r.outside = works[th.ID].outside || lastAnswerLocked(th).Outside || recentOutsideLocked(th) || docsFromWeb(th.Messages)
		skip := th.Archived || only == "" && th.Resolved || only != "" && th.ID != only
		th.mu.Unlock()
		if skip {
			continue
		}
		r.PRs = addPRs(nil, works[r.ID].prs...)
		listed[r.ID] = true
		rows = append(rows, r)
	}
	for _, t := range c.projectTasks(p, uid) {
		t.mu.Lock()
		s := t.summaryLocked()
		at, from := s.Updated, t.ChatID
		if t.Ended != nil && t.Ended.After(at) {
			at = *t.Ended
		}
		t.mu.Unlock()
		if s.Resolved || only != "" && from != only || only == "" && listed[from] { // a thread's line says what its tasks do
			continue
		}
		rows = append(rows, row{taskStatusItem(t), at, c.taskOutside(t)})
	}
	sort.SliceStable(rows, func(i, j int) bool { return rows[i].at.After(rows[j].at) })
	post := &StatusPost{Items: []StatusItem{}}
	for _, state := range []string{"needs", "failed", "working", "done"} { // the longest list loses finished work first
		for _, r := range rows {
			if r.State != state || only == "" && (state == "done" || state == "failed") && now.Sub(r.at) > statusAskRecent {
				continue
			}
			r.StatusItem.outside = r.outside
			post.Items = append(post.Items, r.StatusItem)
			post.outside = post.outside || r.outside
		}
	}
	post.count()
	return post
}

// threadDoingLocked says what a working thread is at: waiting for a node, or for how long it has been answering and the
// last file or page it looked at. th.mu is held.
func threadDoingLocked(th *Chat, now time.Time) string {
	if th.Busy == "waiting" {
		if th.Ahead > 0 {
			return fmt.Sprintf("Waiting for a free node, %d ahead of it.", th.Ahead)
		}
		return "Waiting for a node."
	}
	s := "Answering"
	if d := now.Sub(th.Updated); !th.Updated.IsZero() && d >= time.Minute {
		s += " for " + countOf(int(d/time.Minute), "minute")
	}
	if n := len(th.Reading); n > 0 {
		s += ". Last: " + clip(th.Reading[n-1], 80)
	}
	return s + "."
}

// listName is mdPlain for a title or a line of the list: underscores inside a file name stay.
func listName(s string) string {
	return strings.TrimSpace(strings.Map(func(c rune) rune {
		if strings.ContainsRune("[]<>|\\", c) {
			return -1
		}
		return c
	}, stripMarks(s)))
}

// plainText is the list as text: what Copy gives, and what the model reads on later turns.
func (p *StatusPost) plainText() string {
	var b strings.Builder
	b.WriteString(p.Summary)
	names := map[string]string{"needs": "needs you", "failed": "failed", "done": "done", "working": "working"}
	for _, si := range p.Items {
		fmt.Fprintf(&b, "\n- %s (%s, %s)", listName(si.Title), si.Kind, names[si.State])
		if si.Line != "" {
			b.WriteString(": " + listName(si.Line))
		}
		for _, l := range si.PRs {
			b.WriteString(" " + l)
		}
	}
	if p.More > 0 {
		fmt.Fprintf(&b, "\n- and %d more", p.More)
	}
	return b.String()
}
