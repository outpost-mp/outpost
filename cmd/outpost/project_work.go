package main

// The project chat hands every piece of work to a thread. A review or a question that needs room is a thread that
// answers (startProjectThreads); file changes are a thread with the task in it (startTaskThread); research is a thread
// with the run in it (startResearchThread). So the person talks to one chat, sees one list, and each result comes back
// the same way: the thread answers when its work ends, and the project chat is told and sums it up
// (project_threads_coord.go). What a thread's tasks are doing counts as what the thread is doing (threadWorks).

import (
	"errors"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"
)

// isMainChat reports whether id is a project chat: a conversation of a project that is not a thread. Its work runs in threads.
func (c *Controller) isMainChat(id string) bool {
	ch := c.getChat(id)
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.ProjectID != "" && ch.ParentID == ""
}

var taskTitleRe = regexp.MustCompile(`(?i)^\s*title\s*:[ \t]*([^\n]+)\n\s*(\S)`)

// taskThreadTitle names the thread of a task: the Title line the model wrote (taken out of the request), else the
// owner's own words when they are short and only one task came of them, else the start of the request.
func taskThreadTitle(prompt, owner string, only bool) (title, body string) {
	if m := taskTitleRe.FindStringSubmatchIndex(prompt); m != nil && m[3]-m[2] <= 120 {
		return clip(oneLine(prompt[m[2]:m[3]]), 80), prompt[m[4]:]
	}
	owner = strings.TrimSpace(owner)
	if only && owner != "" && !strings.Contains(owner, "\n") && utf8.RuneCountInString(owner) <= 60 && len(tellingWords(owner)) > 1 {
		return threadAskTitle(owner), prompt // "do it" or "yes please" says nothing
	}
	return threadAskTitle(prompt), prompt
}

// startedWorkLine is what a thread says that a task was started in, without its model having been asked anything.
const startedWorkLine = "I started the work:"

// onlyStarted reports whether a thread's model has never answered: the project chat started the thread with its task.
func (c *Controller) onlyStarted(chatID string) bool {
	th := c.getChat(chatID)
	if th == nil {
		return false
	}
	th.mu.Lock()
	defer th.mu.Unlock()
	// "waiting": the task ended before the thread said that it started.
	if th.ParentID == "" || th.Busy != "" && th.Busy != "waiting" {
		return false
	}
	found := th.Busy == "waiting"
	for _, m := range th.Messages {
		if m.Role == "assistant" {
			if m.Text != startedWorkLine {
				return false
			}
			found = true
		}
	}
	return found
}

// startTaskThread starts a task in a thread of its own under the project chat parentID. A task that is refused leaves
// no thread behind.
func (c *Controller) startTaskThread(p *Project, parentID string, b threadBlock, node string, outside bool, req createReq, files []attachedFile, opt createOpts) (*Chat, *Task, int, error) {
	b.brief = clip(req.Prompt, maxChatMsgChars)
	th, err := c.makeThread(p, parentID, b, node, outside)
	if err != nil {
		return nil, nil, 400, err
	}
	th.mu.Lock()
	th.Busy = "waiting" // a task that ends at once waits with its report until the thread says that it started
	th.mu.Unlock()
	opt.ChatID = th.ID
	t, code, err := c.createTask(req, files, opt)
	if err != nil {
		c.removeChat(th.ID)
		return nil, nil, code, err
	}
	th.mu.Lock()
	th.Messages = append(th.Messages, ChatMsg{ID: newID("m"), Role: "assistant", Text: startedWorkLine, Tasks: []string{t.ID}, At: time.Now()})
	th.Busy, th.Updated = "", time.Now()
	th.saveLocked()
	th.mu.Unlock()
	taskLive.changed("chat_" + th.ID)
	return th, t, 200, nil
}

// startResearchThread runs research in a thread of its own under the project chat parentID.
func (c *Controller) startResearchThread(p *Project, parentID, question string, outside bool) (*Chat, error) {
	th, err := c.makeThread(p, parentID, threadBlock{title: threadAskTitle(question), brief: clip(question, maxChatMsgChars)}, "", outside)
	if err != nil {
		return nil, err
	}
	th.mu.Lock()
	c.beginProjectResearchLocked(th, p, question)
	th.mu.Unlock()
	taskLive.changed("chat_" + th.ID)
	return th, nil
}

// researchedAlready reports whether the project chat, reading a report and not a message from the owner, asks for a
// research that a thread of it has done or is doing: a model that sees the report may ask for the same thing again.
func (c *Controller) researchedAlready(parentID, question string) bool {
	ch := c.getChat(parentID)
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	auto := false
	for i := len(ch.Messages) - 1; i >= 0; i-- {
		if m := ch.Messages[i]; m.Role == "user" {
			auto = m.Auto != ""
			break
		}
	}
	ch.mu.Unlock()
	if !auto {
		return false
	}
	c.chatMu.Lock()
	list := make([]*Chat, 0, len(c.chats))
	for _, th := range c.chats {
		list = append(list, th)
	}
	c.chatMu.Unlock()
	for _, th := range list {
		th.mu.Lock()
		same := th.ParentID == parentID && len(th.Messages) > 0 && sameWords(th.Messages[0].asked(), question)
		th.mu.Unlock()
		if same {
			return true
		}
	}
	return false
}

// researchAtOnce answers a message sent to the project chat with the Research choice: its run goes to a thread. ok is
// false for a thread, and for a message with files or a quote, which the run in the chat itself can read.
func (c *Controller) researchAtOnce(p *Project, ch *Chat) (msg ChatMsg, ok bool) {
	text, plain := directText(ch) // not in a thread
	if !plain || text == "" {
		return msg, false
	}
	th, err := c.startResearchThread(p, ch.ID, text, false)
	if err != nil {
		return ChatMsg{Role: "assistant", Error: "could not start a thread: " + explainErr(err)}, true
	}
	return ChatMsg{Role: "assistant", Text: "Started a thread to research this:", Threads: []string{th.ID}}, true
}

// threadWork is what the tasks a thread started amount to.
type threadWork struct {
	any     bool // it started at least one
	needs   bool // one waits for the owner
	ask     *AskCard
	working bool // one is working
	paused  bool // one waits for the project to be resumed
	line    string
	last    *StatusItem // how the newest one ended, when none is open
	lastAt  time.Time
	unclean bool   // one of those that ended leaves something to look at (cleanLocked)
	found   string // what the newest one that ended found, for an investigation
	result  string // how the newest one ended, in full (resultText)
	prs     []string
	outside bool // what line, ask or last say may come from outside text
	built   []builtPlan
	files   []string // what the tasks that ended wrote
}

// threadWorks maps a chat's id to the state of the tasks it started, for one person's tasks in the project. It takes
// c.mu and task locks one at a time; the caller holds none.
func (c *Controller) threadWorks(p *Project, uid string) map[string]threadWork {
	out := map[string]threadWork{}
	for _, t := range c.projectTasks(p, uid) { // oldest first
		t.mu.Lock()
		chat, ended, resuming := t.ChatID, t.Ended, t.Status == "interrupted" && t.AutoResume
		var approved time.Time
		if t.Approved != nil {
			approved = *t.Approved
		}
		t.mu.Unlock()
		if chat == "" {
			continue
		}
		si, w := taskStatusItem(t), out[chat]
		w.any, w.outside = true, w.outside || c.taskOutside(t)
		w.prs = addPRs(w.prs, si.PRs...)
		if !approved.IsZero() {
			w.built = append(w.built, builtPlan{t.ID, approved})
		}
		switch {
		case si.State == "needs":
			if !w.needs {
				w.needs, w.line, w.ask = true, si.Line, si.Ask
			}
		case si.State == "paused":
			w.paused = true
			if !w.needs && !w.working {
				w.line = si.Line
			}
		case si.State == "working" || resuming:
			if !w.needs {
				w.line = si.Line
			}
			w.working = true
		default:
			t.mu.Lock()
			w.files = append(w.files, t.Touched...)
			w.unclean = w.unclean || !cleanLocked(t)
			w.found, w.result = findingsLocked(t), resultText(t)
			t.mu.Unlock()
			w.last, w.lastAt = &si, time.Time{}
			if ended != nil {
				w.lastAt = *ended
			}
		}
		out[chat] = w
	}
	return out
}

// cleanLocked reports whether a task ended with nothing for anybody to look into: done, its tests passed or there are
// none, nothing failed to build, no command was refused and no investigation stopped at a limit. t.mu is held.
func cleanLocked(t *Task) bool {
	switch {
	case t.Status != "done" || t.Held || t.Declined || len(t.Losses) > 0 || t.Mockup && t.Plan != nil && t.Plan.Mockup:
		return false
	case t.BuildStatus == "failed" || t.BuildStatus == "skipped" || strings.Contains(findingsLocked(t), "(Stopped because"):
		return false
	case t.TestStatus == "skipped":
		return !t.TestsNotRun && (t.Plan == nil || t.Plan.TestCommand == "")
	}
	return t.TestStatus == "passed"
}

// findingsLocked is what a task's investigating subtasks reported. t.mu is held.
func findingsLocked(t *Task) string {
	var found []string
	for _, st := range t.Subtasks {
		if r := strings.TrimSpace(st.Report); r != "" {
			found = append(found, r)
		}
	}
	return strings.Join(found, "\n\n")
}

// threadLineLocked is one line on a thread as it is now, for its card and its row in the list: the state (needs,
// working, failed or done) and what to say about it. th.mu is held.
func threadLineLocked(th *Chat, w threadWork, now time.Time) (state, line string) {
	last := lastAnswerLocked(th)
	state = threadStateLocked(th, w)
	if last.Error != "" && state == "waiting on the owner" && !w.needs {
		state = "answered" // the question it goes by is older than the answer that failed
	}
	switch state {
	case "paused":
		return "paused", w.line
	case "working":
		if th.Busy == "" {
			return "working", w.line
		}
		if th.projRes {
			return "working", "Researching."
		}
		return "working", threadDoingLocked(th, now)
	case "waiting on the owner":
		if w.needs {
			return "needs", w.line
		}
		return "needs", lastQuestion(last.Text)
	}
	switch {
	case w.last != nil && w.lastAt.After(last.At): // nobody has said anything about how it ended yet
		return w.last.State, w.last.Line
	case last.Error == "stopped":
		return "done", "Stopped."
	case last.Error != "":
		return "failed", "Could not answer: " + clip(last.Error, statusLineLen)
	case last.ID == "":
		return "done", "No answer yet."
	}
	return "done", statusLine(last.Text)
}

// threadTaskNeeds brings a task that now waits for the owner from its thread to the project chat.
func (c *Controller) threadTaskNeeds(t *Task) {
	t.mu.Lock()
	chat := t.ChatID
	t.mu.Unlock()
	th := c.getChat(chat)
	if th == nil {
		return
	}
	th.mu.Lock()
	parent, r := th.ParentID, threadReport{id: th.ID, title: th.Title, needs: true}
	if th.Resolved { // it is not settled after all
		th.Resolved = false
		th.saveLocked()
	}
	th.mu.Unlock()
	if parent != "" {
		c.addReport(parent, r)
	}
}

// pauseToChat brings a task that stopped to wait for the person, at a cap, for a paid service or after a restart, to
// the project chat: from its thread, or by itself when no thread started it. No model is asked. t.mu must not be held.
func (c *Controller) pauseToChat(t *Task) {
	t.mu.Lock()
	chat, pid, uid, id, title := t.ChatID, t.ProjectID, t.Owner, t.ID, t.Title
	t.mu.Unlock()
	if th := c.getChat(chat); th != nil && th.parentID() != "" {
		c.threadTaskNeeds(t)
		return
	}
	p := c.getProject(pid)
	if p == nil {
		return
	}
	if main := p.mainChatFor(uid); c.getChat(main) != nil {
		c.addReport(main, threadReport{id: id, title: title, needs: true, task: t})
	}
}

// tellStopped brings the tasks that this start left waiting for Resume to their project chats.
func (c *Controller) tellStopped() {
	for _, t := range c.stoppedAtStart {
		c.pauseToChat(t)
	}
}

// postStatus puts a status list in the project chat without asking a model: nothing has to be thought about, or the
// model has already had its turns (maxAutoSteps). It waits while the chat is answering.
func (c *Controller) postStatus(chatID string, items []threadReport) {
	c.postWhenFree(chatID, func() *ChatMsg {
		post := c.statusPostFor(chatID, items)                 // each time: the wait may have been long
		if post == nil || post.Needs == 0 && allNeeds(items) { // answered meanwhile
			return nil
		}
		return &ChatMsg{Text: post.plainText(), Status: post, Outside: post.outside}
	})
}

// postWhenFree puts a message from Outpost in a chat once nothing is being answered there, however long that takes. make is asked for it each
// time, without a lock held; nil means there is nothing to say any more.
func (c *Controller) postWhenFree(chatID string, make func() *ChatMsg) {
	for ; ; time.Sleep(continuePoll) {
		ch, m := c.getChat(chatID), make()
		if ch == nil || m == nil {
			return
		}
		ch.mu.Lock()
		if ch.deleted {
			ch.mu.Unlock()
			return
		}
		if ch.Busy == "" {
			m.ID, m.Role, m.At = newID("m"), "assistant", time.Now()
			if m.Heard != nil {
				ch.addHeardLocked(m) // nothing new for the owner: the chat keeps its place
			} else {
				ch.Messages = append(ch.Messages, *m)
				ch.Updated = m.At
			}
			ch.saveLocked()
			ch.mu.Unlock()
			taskLive.changed("chat_" + chatID)
			return
		}
		ch.mu.Unlock()
	}
}

func allNeeds(items []threadReport) bool {
	for _, it := range items {
		if !it.needs {
			return false
		}
	}
	return true
}

// mainChatFor is the id of the person's own project chat: the project's for its owner, their own for a person it is
// shared with. p.mu is taken; the caller may hold a chat's lock.
func (p *Project) mainChatFor(uid string) string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if owns(uid, p.Owner) {
		return p.ConvChatID
	}
	return p.MemberChats[ownerID(uid)]
}

var errThreadInThread = errors.New("a thread cannot start threads")

// lastAnswerLocked is the newest answer in a chat, or an empty message. th.mu is held.
func lastAnswerLocked(th *Chat) ChatMsg {
	for i := len(th.Messages) - 1; i >= 0; i-- {
		if m := th.Messages[i]; m.Role == "assistant" {
			return m
		}
	}
	return ChatMsg{}
}
