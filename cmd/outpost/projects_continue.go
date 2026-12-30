package main

// Keeping a project going. When a task or a research run that the project's conversation started
// finishes, the conversation gets a message from Outpost with what came out of it, and the lead
// answers again: it carries on with the owner's original request (starts the next step), and
// asks only if a real decision is left. Without this the conversation stopped after the first
// task, however much was still to do. At most maxAutoSteps of these in a row without the owner.

import (
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

// maxAutoSteps is how many Outpost-written continuations may follow one message of the owner's.
const maxAutoSteps = 5

// How often an Outpost message tries to reach a conversation that is busy, and how long one for a thread does before
// the project chat is told instead. One for the project chat itself waits until it is free. One research run alone may take 45 minutes.
var continuePoll, continueWait = 3 * time.Second, 2 * time.Hour

const continueAsk = "Carry on with the owner's original request using this. If a next step of that request is clear and no task or thread in this project is doing or has done it, start it (a task or research); ask the owner only if a real decision is left, and if everything is done, say so briefly."

// autoSteps counts the continuations since the owner's last message.
func autoSteps(msgs []ChatMsg) int {
	n := 0
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].Role != "user" {
			continue
		}
		if msgs[i].Auto == "" {
			break
		}
		n++
	}
	return n
}

// continueProject adds an Outpost message (label is shown, text goes to the model) to the
// project's conversation and answers it. It waits while the conversation is busy.
func (c *Controller) continueProject(chatID, label, text string, outside bool) {
	if c.continueProjectStatus(chatID, label, text, outside, nil) {
		return
	}
	th := c.getChat(chatID)
	if th == nil {
		return
	}
	th.mu.Lock()
	parent, r := th.ParentID, threadReport{id: th.ID, title: th.Title, text: text, outside: outside}
	th.mu.Unlock()
	if parent != "" { // the thread itself says no more, so the project chat hears it as it is
		r.text = strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(text, "[From Outpost, not the owner] ")), continueAsk)
		c.addReport(parent, r)
	}
}

// continueProjectStatus is continueProject with a status list shown on the message (project_status_post.go). It is false
// when this one was not posted and somebody has still to be told: the model has answered maxAutoSteps such messages in
// a row, or a thread stayed busy for continueWait.
func (c *Controller) continueProjectStatus(chatID, label, text string, outside bool, status *StatusPost) bool {
	ch := c.getChat(chatID)
	if ch == nil {
		return true
	}
	for start := time.Now(); ; time.Sleep(continuePoll) {
		pid := ch.projectID() // read again: the chat may have been moved
		if pid == "" || c.getProject(pid) == nil {
			return true
		}
		if c.projectPaused(pid) {
			return false // no model answers on its own in a paused project: the caller says it without one
		}
		ch.mu.Lock()
		if ch.deleted || c.accountOff(ch.Owner) { // removed while this waited, or nothing answers in its name
			ch.mu.Unlock()
			return true
		}
		if ch.Busy == "" {
			if autoSteps(ch.Messages) >= maxAutoSteps {
				ch.mu.Unlock()
				log.Printf("project chat %s: %q not posted: %d Outpost messages in a row already", chatID, label, maxAutoSteps)
				return false
			}
			ch.Messages = append(ch.Messages, ChatMsg{ID: newID("m"), Role: "user", Text: text, Auto: label, Outside: outside, Status: status, At: time.Now()})
			c.beginAnswerLocked(ch, nil, 0)
			return true
		}
		thread := ch.ParentID != ""
		ch.mu.Unlock()
		if thread && time.Since(start) >= continueWait {
			log.Printf("project chat %s: %q not posted: the thread stayed busy", chatID, label)
			return false
		}
	}
}

// tellNotSent says in the project chat that a message to a thread was never delivered. The owner believes it was sent, so
// when the chat's model has had its turns without them, the chat says it itself.
func (c *Controller) tellNotSent(chatID, title, text string, outside bool) {
	label := "Not sent: " + title
	if !c.continueProjectStatus(chatID, label, text, outside, nil) {
		c.postWhenFree(chatID, func() *ChatMsg { return &ChatMsg{Text: label + "\n\n" + text, Outside: outside} })
	}
}

// taskFinishedToChat tells the conversation that started a task how it ended.
func (c *Controller) taskFinishedToChat(t *Task) {
	t.mu.Lock()
	chat, from, round, status, title, id := t.ChatID, t.FromChat, t.Round, t.Status, t.Title, t.ID
	t.mu.Unlock()
	if chat == "" {
		return
	}
	// The thread's model carries on only from the first round of a task it started, and only when nothing else of the
	// project chat is at work: it has one part of the request, and would start the other parts a second time. How any
	// other task in a thread ended goes straight to the project chat, which sees all of them.
	// A thread whose model was never asked has nothing to carry on with: the project chat started its task, knows the
	// whole request and is told how it ended. Asking that model too is a second paid answer that says the same.
	carryOn := from && round <= 1 && !c.onlyStarted(chat) && !c.othersAtWork(t)
	if ch := c.getChat(chat); !carryOn && (ch == nil || ch.parentID() == "") {
		return // outside a thread the task's card shows how it ended
	}
	label := "Task finished: " + title
	if status != "done" {
		label = "Task " + status + ": " + title
	}
	digest, outside := taskDigest(t, id, title, status), c.taskOutside(t)
	if s := c.changedAgainst(t); s != "" {
		digest = strings.TrimSpace(strings.TrimSuffix(digest, continueAsk)) + "\n\nSay this to the owner first: " + s + "\n\n" + continueAsk
	}
	if ch := c.getChat(chat); ch != nil {
		ch.mu.Lock()
		project, parent, thTitle := ch.ParentID == "", ch.ParentID, ch.Title
		ch.mu.Unlock()
		if !project && !carryOn { // the owner chose Task or asked for more: the project chat says how it ended, the thread's model is not asked too
			body := strings.TrimSpace(strings.TrimSuffix(strings.TrimSpace(strings.TrimPrefix(digest, "[From Outpost, not the owner] ")), continueAsk))
			c.addReport(parent, threadReport{id: chat, title: thTitle, text: body, outside: outside, worked: true})
			return
		}
		if project { // the project chat itself: held and posted with the other work it started
			c.addReport(chat, threadReport{id: id, title: label, text: digest, outside: outside, task: t})
			return
		}
	}
	c.continueProject(chat, label, digest, outside)
}

// othersAtWork reports whether the project chat that t's thread belongs to has other work open: a task that has not
// ended in the chat or in another of its threads, or another thread that is answering it.
func (c *Controller) othersAtWork(t *Task) bool {
	t.mu.Lock()
	chat, project, id := t.ChatID, t.ProjectID, t.ID
	t.mu.Unlock()
	th := c.getChat(chat)
	if th == nil {
		return false
	}
	parent := th.parentID()
	if parent == "" {
		return false // not a thread
	}
	family := map[string]bool{parent: true}
	c.chatMu.Lock()
	list := make([]*Chat, 0, len(c.chats))
	for _, ch := range c.chats {
		list = append(list, ch)
	}
	c.chatMu.Unlock()
	for _, ch := range list {
		ch.mu.Lock()
		sibling := ch.ParentID == parent && ch.ID != chat
		busy := sibling && ch.Busy != "" && reportsUp(ch.Messages)
		ch.mu.Unlock()
		if busy {
			return true
		}
		family[ch.ID] = family[ch.ID] || sibling
	}
	c.mu.Lock()
	var tasks []*Task
	for _, o := range c.tasks {
		if o.ID != id && o.ProjectID == project {
			tasks = append(tasks, o)
		}
	}
	c.mu.Unlock()
	for _, o := range tasks {
		o.mu.Lock()
		open := family[o.ChatID] && !taskEnded(o.Status)
		o.mu.Unlock()
		if open {
			return true
		}
	}
	return false
}

// approvedPlanNote tells a model that the person approved the plan of what was built.
const approvedPlanNote = "The owner saw this task's plan and approved it, and only then was it built. If they asked to see a plan first, that was done: do not say it was built without their leave, and do not ask whether to keep or undo it for that reason."

// taskDigest is what the lead is told about a finished task: how it ended, what an investigation
// found, and the files written.
func taskDigest(t *Task, id, title, status string) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	var b strings.Builder
	fmt.Fprintf(&b, "[From Outpost, not the owner] Task %q (%s) %s.", title, id, status)
	if status == "done" {
		b.WriteString(" " + resultText(t))
		if t.TestRan != "" && (t.TestStatus == "passed" || t.TestStatus == "failing") {
			// Without this a model says nobody has run the tests, as it ran nothing itself.
			result := "passed"
			if t.TestStatus == "failing" {
				result = "failed"
			}
			fmt.Fprintf(&b, " Outpost ran the tests itself (%s), and they %s.", t.TestRan, result)
		}
	} else if t.Error != "" {
		b.WriteString(" " + clip(t.Error, 500))
	}
	b.WriteString("\n")
	// Without this a model that reads "plan first" above the built work says it was built without leave.
	if slices.ContainsFunc(t.Messages, func(m TaskMessage) bool {
		return m.Round == t.Round && m.Kind == "event" && approvedPlanEvent(m.Text)
	}) {
		b.WriteString(approvedPlanNote + "\n")
	}
	var found []string
	for _, st := range t.Subtasks {
		if r := strings.TrimSpace(st.Report); r != "" {
			found = append(found, "Findings from "+st.ID+":\n"+r)
		}
	}
	if len(found) > 0 {
		b.WriteString("\n" + clip(strings.Join(found, "\n\n"), 8000) + "\n")
	}
	if len(t.Touched) > 0 {
		b.WriteString("\nFiles written: " + clip(strings.Join(t.Touched, ", "), 500) + "\n")
	}
	b.WriteString("\n" + continueAsk)
	return b.String()
}

// researchFinishedToChat tells the conversation that a research run is done and where its report is.
func (c *Controller) researchFinishedToChat(chatID, question, saved string) {
	text := fmt.Sprintf("[From Outpost, not the owner] The research on %q finished. Its report is in the conversation above", question)
	if saved != "" {
		text += " and saved in the project's Artifacts as " + saved
	}
	text += ".\n\n" + continueAsk
	c.continueProject(chatID, "Research finished", text, true)
}
