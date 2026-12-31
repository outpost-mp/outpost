package main

// The status list on the project chat's Outpost message about the threads and tasks it started: a
// summary line ("Nothing needs you right now."), then the items grouped as needs you, done and still
// working, one line each with a link to the thread or task and to any pull request it opened. The
// controller writes it from the threads' and tasks' own state, so it is right whatever the model says;
// the model's answer after it adds only what matters.

import (
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// statusHoldMax is how long finished work is held while other threads or tasks of the same project
// chat are still working. After it the list is posted with those under "Still working".
var statusHoldMax = time.Minute

const (
	statusMaxItems = 20  // items shown on one list
	statusLineLen  = 180 // characters of each item's line
)

// StatusPost is the list shown on the message.
type StatusPost struct {
	Summary string       `json:"summary"`
	Items   []StatusItem `json:"items"`
	More    int          `json:"more,omitempty"` // left out of a long list
	Needs   int          `json:"-"`
	Failed  int          `json:"-"`
	Working int          `json:"-"`
	Label   string       `json:"-"`                 // what it covers, counted before the list is cut
	Waiting string       `json:"waiting,omitempty"` // what still waits for the owner and is not on this list, also part of Summary
	outside bool         // a line quotes a thread whose answer used text from outside the cluster (statusNow)
}

// StatusItem is one thread or task on the list.
type StatusItem struct {
	Kind  string   `json:"kind"`  // thread | task
	ID    string   `json:"id"`    // the thread's chat id or the task id
	Title string   `json:"title"` // as it was when the list was written
	State string   `json:"state"` // needs | done | failed | working
	Line  string   `json:"line,omitempty"`
	PRs   []string `json:"prs,omitempty"`   // pull request links
	Check string   `json:"check,omitempty"` // what the controller knows is not checked, whatever a model says of it
	Ask   *AskCard `json:"ask,omitempty"`   // the question it waits with, answered on the page (project_ask.go)
	Work  bool     `json:"work,omitempty"`  // a thread that ran a task, whose next step the project chat may start

	files   []string // what a thread's tasks wrote, for the model
	outside bool     // statusNow: this row's text may come from outside the cluster
}

var (
	prLinkRe = regexp.MustCompile(`https://[A-Za-z0-9.-]+/[\w.-]+/[\w.-]+/(?:pull|merge_requests)/\d+`)
	mdLinkRe = regexp.MustCompile(`\[([^\]]*)\]\([^)]*\)`)
	mdMarkRe = regexp.MustCompile("[*`#>]+")
	// mdUnderRe: underscores used as emphasis. Those inside a name, as in old_notes.txt or __init__.py, are kept.
	mdUnderRe     = regexp.MustCompile(`(^|[\s("'“])_{1,2}([^_\s](?:[^_]*[^_\s])?)_{1,2}($|[\s)"'”]|[.,;:!?](?:\s|$))`)
	sentenceEndRe = regexp.MustCompile(`[.!?](\s|$)`)
	listMarkRe    = regexp.MustCompile(`^\s*(?:[-•+]|\d+[.)])\s+`)
)

// stripMarks takes Markdown's marks out of a line.
func stripMarks(s string) string {
	return mdUnderRe.ReplaceAllString(mdMarkRe.ReplaceAllString(s, ""), "$1$2$3")
}

// statusLine is the first sentence of a text, without Markdown, cut to statusLineLen.
func statusLine(text string) string {
	var out string
	for _, ln := range strings.Split(text, "\n") {
		if strings.HasPrefix(strings.TrimSpace(ln), "#") {
			continue // a heading says what follows, not what happened
		}
		ln = stripMarks(mdLinkRe.ReplaceAllString(ln, "$1"))
		if ln = withoutTemplate(strings.TrimSpace(listMarkRe.ReplaceAllString(ln, ""))); ln != "" {
			out = ln
			break
		}
	}
	if loc := sentenceEndRe.FindStringIndex(out); loc != nil {
		out = out[:loc[0]+1]
	}
	return clip(out, statusLineLen)
}

// hasTaskResult reports whether the post carries a finished task (not only threads, or tasks still working).
func (p *StatusPost) hasTaskResult() bool {
	for _, si := range p.Items {
		if (si.Kind == "task" || si.Work) && si.State != "working" {
			return true
		}
	}
	return false
}

// lastQuestion is the last sentence of an answer that ends with a question, for a thread waiting on the owner.
func lastQuestion(text string) string {
	if _, q, ok := splitAsk(text); ok {
		return clip(q.Question, statusLineLen)
	}
	t := strings.TrimSpace(stripMarks(mdLinkRe.ReplaceAllString(text, "$1")))
	t = strings.TrimRight(t, " )\"'\n") // as threadStateLocked reads it: "(fix it?)" is a question
	if i := strings.LastIndexAny(strings.TrimRight(t, "? \n"), ".!?\n"); i >= 0 {
		t = t[i+1:]
	}
	return clip(strings.TrimLeft(strings.TrimSpace(t), "(\"' "), statusLineLen)
}

func addPRs(dst []string, links ...string) []string {
	for _, l := range links {
		l = strings.TrimSpace(l)
		if l == "" {
			continue
		}
		dup := false
		for _, d := range dst {
			dup = dup || d == l
		}
		if !dup && len(dst) < 4 {
			dst = append(dst, l)
		}
	}
	return dst
}

// statusPostFor writes the list for a project chat's batch: the finished items, then every other
// thread it briefed and task it started that is still working. nil for a chat that is not a project
// chat. It takes chat and task locks one at a time; the caller holds none.
func (c *Controller) statusPostFor(parent string, items []threadReport) *StatusPost {
	pc := c.getChat(parent)
	if pc == nil {
		return nil
	}
	pc.mu.Lock()
	isProject, pid, owner := pc.ParentID == "" && pc.ProjectID != "", pc.ProjectID, pc.Owner
	pc.mu.Unlock()
	if !isProject {
		return nil
	}
	in := map[string]bool{}
	post := &StatusPost{}
	works := map[string]threadWork{}
	if p := c.getProject(pid); p != nil {
		works = c.threadWorks(p, owner)
	}
	for _, it := range items {
		in[it.id] = true
		if it.needs && it.task != nil && c.getTask(it.id) == nil {
			continue // deleted since: its title does not come back
		}
		post.outside = post.outside || it.outside || works[it.id].outside
		if it.task != nil {
			post.outside = post.outside || c.taskOutside(it.task)
			post.Items = append(post.Items, taskStatusItem(it.task))
			continue
		}
		si := StatusItem{Kind: "thread", ID: it.id, Title: it.title, State: "done", Line: statusLine(it.text)}
		if th := c.getChat(it.id); th != nil {
			th.mu.Lock()
			si.Title = th.Title
			post.outside = post.outside || recentOutsideLocked(th)
			if w := works[it.id]; w.last != nil && w.lastAt.After(lastAnswerLocked(th).At) { // the task ended and nobody has said anything about it: a task started with the Task choice
				si.State, si.Line = w.last.State, w.last.Line
			}
			switch threadStateLocked(th, works[it.id]) {
			case "working":
				si.State = "working"
			case "waiting on the owner":
				si.State, si.Line = "needs", lastQuestion(it.text)
				if w := works[it.id]; w.needs {
					si.Line, si.Ask = w.line, w.ask
				} else {
					si.Ask = askOfAnswer(lastAnswerLocked(th))
				}
			}
			th.mu.Unlock()
		}
		if it.errText != "" && !works[it.id].needs {
			si.State, si.Line = "failed", "Could not answer: "+clip(it.errText, statusLineLen)
		}
		if l := works[it.id].last; l != nil && it.worked {
			si.Check, si.files = strings.TrimSpace(l.Check+" "+c.changedAgainst(c.getTask(l.ID))), works[it.id].files
		}
		si.PRs = addPRs(prLinkRe.FindAllString(it.text, -1), works[it.id].prs...)
		si.Work = it.worked
		post.Items = append(post.Items, si)
	}
	// Still working: threads the project chat briefed that are answering, and tasks it started.
	c.chatMu.Lock()
	var threads []*Chat
	for _, ch := range c.chats {
		if !in[ch.ID] {
			threads = append(threads, ch)
		}
	}
	c.chatMu.Unlock()
	for _, ch := range threads {
		ch.mu.Lock()
		if w := works[ch.ID]; ch.ParentID == parent && (ch.Busy != "" && reportsUp(ch.Messages) || ch.Busy == "" && w.working && !w.needs) {
			line := firstNonEmpty(w.line, "Answering.")
			post.outside = post.outside || w.outside
			post.Items = append(post.Items, StatusItem{Kind: "thread", ID: ch.ID, Title: ch.Title, State: "working", Line: line})
		}
		ch.mu.Unlock()
	}
	c.mu.Lock()
	var tasks []*Task
	for _, t := range c.tasks {
		if t.ChatID == parent && !in[t.ID] {
			tasks = append(tasks, t)
		}
	}
	c.mu.Unlock()
	sortTasksByCreated(tasks)
	for _, t := range tasks {
		t.mu.Lock()
		working := t.FromChat && taskWorkingStatus(t.Status)
		t.mu.Unlock()
		if working {
			post.Items = append(post.Items, taskStatusItem(t))
		}
	}
	post.count()
	if p := c.getProject(pid); p != nil {
		c.addWaiting(post, p, owner)
	}
	return post
}

// addWaiting adds to the summary what waits for the owner from before and is not on this list, so that it does not say
// that nothing needs them while a plan or a question is still open. The counts stay those of the list. The caller holds
// no lock.
func (c *Controller) addWaiting(post *StatusPost, p *Project, uid string) {
	listed := map[string]bool{}
	for _, si := range post.Items {
		listed[si.ID] = true
	}
	var titles []string
	total := 0
	for _, si := range c.statusNow(p, uid, "").Items {
		if si.State != "needs" || listed[si.ID] {
			continue
		}
		total++
		// A title of work that read outside text is counted, not quoted: quoting it would mark this post, and hold the
		// work that its report starts, for something the post is not about.
		if !si.outside && len(titles) < 3 {
			titles = append(titles, `"`+clip(listName(si.Title), 60)+`"`)
		}
	}
	if total == 0 {
		return
	}
	named := strings.Join(titles, ", ")
	switch n := total - len(titles); {
	case len(titles) == 0:
		named = countNoun(n, "thread or task", "threads or tasks")
	case n > 0:
		named += fmt.Sprintf(" and %d more", n)
	}
	post.Waiting = "Still waiting for you from before: " + named + "."
	if post.Needs == 0 {
		post.Summary = post.Waiting
	} else {
		post.Summary += " " + post.Waiting
	}
}

// count fills in the counts, the label and the summary line from the items, and cuts a long list.
func (p *StatusPost) count() {
	p.Needs, p.Failed, p.Working = 0, 0, 0
	for _, si := range p.Items {
		switch si.State {
		case "needs":
			p.Needs++
		case "failed":
			p.Failed++
		case "working":
			p.Working++
		}
	}
	p.Label = p.label()
	p.More = 0
	if len(p.Items) > statusMaxItems {
		rank := map[string]int{"needs": 0, "failed": 1, "working": 2, "done": 3}
		slices.SortStableFunc(p.Items, func(a, b StatusItem) int { return rank[a.State] - rank[b.State] }) // never what needs the person
		p.More = len(p.Items) - statusMaxItems
		p.Items = p.Items[:statusMaxItems]
	}
	switch p.Needs {
	case 0:
		p.Summary = "Nothing needs you right now."
	case 1:
		p.Summary = "One thing needs you."
	default:
		p.Summary = fmt.Sprintf("%d things need you.", p.Needs)
	}
}

// taskWorkingStatus: a task that is planning, queued or running (not waiting on the owner, not ended).
func taskWorkingStatus(s string) bool {
	switch s {
	case "queued", "planning", "running", "testing", "building", "fixing":
		return true
	}
	return false
}

func lastTaskQuestions(msgs []TaskMessage) []Question {
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Kind == "questions" {
			return msgs[i].Questions
		}
	}
	return nil
}

// taskStatusItem is one task's line: how it ended (or how far it is) and its pull request.
func taskStatusItem(t *Task) StatusItem {
	t.mu.Lock()
	defer t.mu.Unlock()
	s := t.summaryLocked()
	si := StatusItem{Kind: "task", ID: t.ID, Title: s.Title}
	switch {
	case s.NeedsYou:
		si.State, si.Ask = "needs", askOfTaskLocked(t)
		switch t.Status {
		case "paused_cap", "interrupted": // why it stopped and what to do, as the task itself says it
			si.Line = "It is waiting on you."
			if t.Status == "interrupted" && si.Ask != nil && t.PausedFrom != "paused_cap" { // a restart left its question open
				si.Line = clip(oneLine(si.Ask.Questions[0].Question), statusLineLen)
			} else if t.PausedWhy != "" {
				si.Line = "Paused. " + t.PausedWhy
			} else if t.PausedSaid != "" {
				si.Line = t.PausedSaid
			}
		case "queued": // for a pull request (projects_samefiles.go)
			si.Line = "It is waiting on you."
			if t.FileWait != nil {
				si.Line = clip(t.FileWait.text(), statusLineLen)
			}
		case "awaiting_approval":
			si.Line = "The plan is waiting for your approval."
		case "awaiting_answers":
			si.Line = "It has questions for you."
			if qs := lastTaskQuestions(t.Messages); len(qs) == 1 {
				si.Line = clip(oneLine(qs[0].Question), statusLineLen)
			}
		case "done":
			if t.Held {
				si.Line = "Not committed yet: " + lossText(t.Losses) + ". It waits for you."
			} else {
				si.Line = "It is waiting on you."
			}
		default:
			si.Line = "It is waiting on you."
			if si.Ask != nil && si.Ask.Kind == "agent" {
				si.Line = clip(oneLine(si.Ask.Questions[0].Question), statusLineLen)
			}
		}
	case t.Status == "interrupted" && t.ProjectPaused:
		si.State, si.Line = "paused", "Paused. It waits for the project to be resumed."
		if s.Total > 0 && s.Done > 0 {
			si.Line = fmt.Sprintf("Paused after %d of %d subtasks.", s.Done, s.Total)
		}
	case t.Status == "done":
		si.State, si.Line = "done", statusLine(resultText(t))
	case t.Status == "failed" || t.Status == "cancelled":
		si.State, si.Line = "failed", "Failed: "+clip(t.Error, statusLineLen)
		if t.Status == "cancelled" {
			si.Line = "Stopped."
		}
	default:
		si.State = "working"
		si.Line = "Working."
		if s.Total > 0 {
			si.Line = fmt.Sprintf("Working, %d of %d subtasks done.", s.Done, s.Total)
		}
		if t.FileWait != nil {
			si.Line = clip(t.FileWait.text(), statusLineLen)
		}
	}
	if t.Status == "done" {
		switch {
		case t.TestStatus == "failing":
			si.Check = "The tests still fail."
		case t.TestStatus == "skipped" && (t.TestsNotRun || t.Plan != nil && t.Plan.TestCommand != ""):
			si.Check = "The tests were not run."
		}
	}
	si.PRs = addPRs(nil, t.feedLocked().PR)
	return si
}

// label is the line the owner sees above the list: "4 threads", "2 threads, 1 task".
func (p *StatusPost) label() string {
	th, tk := 0, 0
	for _, si := range p.Items {
		if si.Kind == "task" {
			tk++
		} else {
			th++
		}
	}
	var parts []string
	if th > 0 {
		parts = append(parts, countNoun(th, "thread", "threads"))
	}
	if tk > 0 {
		parts = append(parts, countNoun(tk, "task", "tasks"))
	}
	return strings.Join(parts, ", ")
}

// modelNote tells the model what the owner already sees, so its answer does not repeat it, and how to write one that
// goes into the list (foldReport).
func (p *StatusPost) modelNote() string {
	var b strings.Builder
	many := p.settled() > 1
	if !many {
		b.WriteString("\n\nAbove your answer the owner sees only the name and state of the thread, with a link. So say what came out of it.")
	}
	asks := false
	for _, si := range p.Items {
		if si.State == "working" {
			fmt.Fprintf(&b, "\nStill working: %s %q (%s).", si.Kind, si.Title, si.ID)
		}
		if si.Check != "" {
			fmt.Fprintf(&b, "\nThe owner sees beside %q: %s Do not claim otherwise.", si.Title, si.Check)
		}
		if len(si.files) > 0 {
			fmt.Fprintf(&b, "\nFiles that the work in %q wrote, from Outpost's own record: %s. Do not leave out one that the owner would not expect.", si.Title, fewOf(slices.Compact(sortedCopy(si.files))))
		}
		asks = asks || si.Ask != nil
	}
	if many {
		b.WriteString("\n\nAnswer with one line for each of these, in this form:")
		for _, si := range p.Items {
			if si.State != "working" {
				fmt.Fprintf(&b, "\n- %s: (one or two short sentences: what was found or done, how it was checked, what is left)", oneLine(si.Title))
			}
		}
		b.WriteString("\nWrite one opening sentence before the lines only if something matters across them. Outpost puts the lines into a list with links, grouped by state, so write no headings and no states.")
	} else {
		b.WriteString("\nBegin with the result, in one to four short sentences: what was found or done, how it was checked, and any decision or problem that is left. Leave out what your earlier answers already told the owner. Do not write headings or a status list, and do not say that a thread answered.")
	}
	if p.Waiting != "" {
		b.WriteString("\n" + p.Waiting + " Do not say that nothing needs the owner.")
	}
	if asks {
		b.WriteString("\nWhat waits for the owner is shown as a card they can answer: do not ask it again.")
	}
	return b.String()
}
