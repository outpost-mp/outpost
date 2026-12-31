package main

// What a project chat does about a person who is away. The work goes on and is posted as it comes, so nothing waits for
// them and nothing is held back. When they are back, the controller puts one catch-up over what came meanwhile: each
// thread once, as it is now, grouped by state. The posts it sums up are folded under it, not removed.
//
// Away: the page says that a conversation is looked at (markSeen), only while it is visible and the person has moved,
// typed or scrolled in the last minute; an open tab alone says nothing. The next sign after awayAfter is a return. The
// time is saved with the chat, so a restart loses nothing.
//
// A thread's question and a thread that failed stop work without a task's notification. They go out through the
// notifications the person set up when nobody looked at them for noticeAfter (noticeThreads).

import (
	"fmt"
	"net/http"
	"strings"
	"time"
)

const (
	awayAfter   = 10 * time.Minute // without a sign of the person: the next one is a return
	noticeAfter = 2 * time.Minute  // a question nobody looked at is notified after this
)

// awayTimes is awayAfter and noticeAfter; the test rig shortens them (e2e_hook.go).
var awayTimes = func() (away, notice time.Duration) { return awayAfter, noticeAfter }

const (
	seenSaveEvery = 5 * time.Minute // a chat file can be large: the time alone is not worth a save each minute
	noticeMaxAge  = 24 * time.Hour  // at a start, older questions are left to the page
)

// CatchUp is the one post over what came while the person was away. It is kept on a message, so that the model does
// not read the same things twice.
type CatchUp struct {
	At    time.Time   `json:"at"`
	Since time.Time   `json:"since"`
	Fold  []string    `json:"fold,omitempty"`  // the messages it stands for
	Below bool        `json:"below,omitempty"` // it stands under its message, which came before
	Post  *StatusPost `json:"post"`
}

// handleChatSeen POST /api/chats/{id}/seen: a person at the web UI looks at this conversation. Programs with a token do
// not count, nor does an admin who reads another person's chat.
func (c *Controller) handleChatSeen(w http.ResponseWriter, r *http.Request) {
	ch := c.getChat(r.PathValue("id"))
	if ch == nil {
		writeJSON(w, 404, map[string]string{"error": gone("chat")})
		return
	}
	made := false
	if u := c.me(r); c.byHand(r) && owns(u.ID, ch.Owner) {
		made = c.markSeen(ch, time.Now())
	}
	writeJSON(w, 200, map[string]bool{"catch": made})
}

// markSeen notes that the owner looks at a chat of a project. It is true when they were away and a catch-up was made.
func (c *Controller) markSeen(ch *Chat, now time.Time) bool {
	ch.mu.Lock()
	if ch.SeenAt.After(now) { // the clock was ahead once
		ch.SeenAt, ch.seenSaved = now.Add(-time.Second), time.Time{}
	}
	since, main := ch.SeenAt, ch.ParentID == ""
	if ch.ProjectID == "" || ch.deleted || !now.After(since) {
		ch.mu.Unlock()
		return false
	}
	away, _ := awayTimes()
	back := !since.IsZero() && now.Sub(since) >= away
	ch.SeenAt = now
	if now.Sub(ch.seenSaved) >= seenSaveEvery || back || ch.Updated.After(ch.seenSaved) { // what they saw now is not notified after a restart
		ch.seenSaved = now
		ch.saveLocked()
	}
	ch.mu.Unlock()
	return back && main && c.catchUp(ch, since, now)
}

func ownMessage(m ChatMsg) bool { return m.Role == "user" && m.Auto == "" && m.From == "" }

// catchUp puts the catch-up over what came after since in the project chat ch. It is false when there is too little to
// sum up: one update stands below the New line as it is.
func (c *Controller) catchUp(ch *Chat, since, now time.Time) bool {
	var ids, fold []string // threads and tasks in the order they were told; messages to fold
	lines, seen, tasks := map[string]string{}, map[string]bool{}, map[string]bool{}
	var known []StatusItem
	posts, coming := 0, reportsOnTheWay(ch.ID) // read before the messages: a report is in one of the two
	note := func(si StatusItem) {
		if !seen[si.ID] {
			seen[si.ID] = true
			ids = append(ids, si.ID)
		}
		tasks[si.ID] = si.Kind == "task"
	}
	ch.mu.Lock()
	pid, uid, id, start := ch.ProjectID, ch.Owner, ch.ID, len(ch.Messages)
	for i := len(ch.Messages) - 1; i >= 0; i-- { // they were here when they wrote, and at an earlier catch-up
		if m := ch.Messages[i]; ownMessage(m) || m.Catch != nil || !m.At.After(since) {
			if ownMessage(m) && m.At.After(since) {
				since = m.At
			}
			break
		}
		start = i
	}
	msgs := ch.Messages[start:]
	plain := func(m ChatMsg) bool { // nothing in it that the list would hide
		if m.Status != nil && asksBack(m.Status.Summary) || m.Status == nil && asksBack(m.Text) { // the project chat's own question
			return false
		}
		return m.Role == "assistant" && m.Error == "" && m.Heard == nil && m.Offer == nil && len(m.Tasks)+len(m.Threads)+len(m.SentTo)+len(m.Schedules) == 0
	}
	for i := 0; i < len(msgs); i++ {
		m := msgs[i]
		if m.Status == nil {
			continue
		}
		posts++
		if m.Known != nil {
			known, fold = append(known, m.Status.Items...), append(fold, m.ID)
			continue
		}
		only := ""
		for _, si := range m.Status.Items {
			if si.State == "working" {
				continue
			}
			note(si)
			only = si.ID
			delete(lines, si.ID) // that was about an earlier answer
			if m.Role != "user" && si.Line != "" {
				lines[si.ID] = si.Line
			}
		}
		if m.Role != "user" {
			if plain(m) {
				fold = append(fold, m.ID)
			}
			continue
		}
		if i+1 < len(msgs) && plain(msgs[i+1]) { // the project chat's answer to the report
			next := msgs[i+1]
			fold = append(fold, m.ID, next.ID)
			switch {
			case next.Status != nil: // with a line for each
				for _, si := range next.Status.Items { // the same post
					if si.State != "working" && si.Line != "" {
						lines[si.ID] = si.Line
					}
				}
			case m.Status.settled() == 1:
				lines[only] = statusLine(next.Text)
			}
			i++
		}
	}
	at, below := "", false
	var old CatchUp // one that already stands where this one goes, and whose lines must not go with it
	if len(fold) > 0 {
		at = fold[0]
	} else if n := len(ch.Messages); n > 0 {
		at, below = ch.Messages[n-1].ID, true
		if cu := ch.Messages[n-1].Catch; cu != nil {
			old = *cu
		}
	}
	ch.mu.Unlock()
	p := c.getProject(pid)
	if p == nil || at == "" {
		return false
	}
	// The threads themselves are asked too: a report that a restart or a busy chat swallowed is told here.
	works, untold := c.threadWorks(p, uid), 0
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		state, _ := threadLineLocked(th, works[th.ID], now)
		last := lastAnswerLocked(th)
		news := state != "working" && last.At.After(since) && last.Error != "stopped" && !th.SeenAt.After(last.At) && reportsUp(th.Messages)
		if th.ParentID == id && !th.Resolved && !seen[th.ID] && (news || state == "needs") {
			if news && coming[th.ID] && state != "needs" {
				th.mu.Unlock()
				continue // its report is on the way
			}
			if news && !coming[th.ID] {
				untold++
			}
			note(StatusItem{Kind: "thread", ID: th.ID})
		}
		th.mu.Unlock()
	}
	if posts < 2 && untold == 0 {
		return false
	}
	if old.Post != nil {
		fold, since, below = old.Fold, old.Since, old.Below
		for _, si := range old.Post.Items {
			if si.Ask != nil && si.State == "done" { // answered for them (tellKnown): its message is folded away
				known = append(known, si)
				continue
			}
			was := seen[si.ID]
			note(si)
			if !was && lines[si.ID] == "" && si.State == "done" { // news since then keeps its own line
				lines[si.ID] = si.Line
			}
		}
	}
	var items []threadReport
	for _, x := range ids {
		if tasks[x] {
			if t := c.getTask(x); t != nil {
				items = append(items, threadReport{id: x, task: t})
			}
			continue
		}
		if th := c.getChat(x); th != nil {
			th.mu.Lock()
			last := lastAnswerLocked(th)
			r := threadReport{id: x, title: th.Title, text: last.Text, worked: works[x].any}
			if last.Error != "stopped" {
				r.errText = last.Error
			}
			th.mu.Unlock()
			items = append(items, r)
		}
	}
	post := c.statusPostFor(id, items)
	if post == nil {
		return false
	}
	for i := range post.Items {
		if si := &post.Items[i]; si.State == "done" && lines[si.ID] != "" {
			si.Line = lines[si.ID] // what the project chat's model wrote says more than the thread's first sentence
		}
	}
	if n := len(known); n > 0 {
		post.Summary += fmt.Sprintf(" The project chat answered %s from what you said before.", countNoun(n, "question", "questions"))
		post.Items = append(post.Items, known[:min(n, statusMaxItems)]...)
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	i := ch.msgIndex(at)
	if i < 0 || ch.deleted {
		return false
	}
	ch.Messages[i].Catch = &CatchUp{At: now, Since: since, Fold: fold, Below: below, Post: post}
	ch.saveLocked()
	go taskLive.changed("chat_" + id)
	return true
}

// noticeLater looks after noticeAfter whether the person has seen what waits for them in the project chat's threads.
func (c *Controller) noticeLater(mainID string) {
	_, wait := awayTimes()
	time.AfterFunc(wait, func() { c.noticeThreads(mainID, time.Now()) })
}

// noticeAtStart does it for every project chat after a start: the timers did not survive it.
func (c *Controller) noticeAtStart() {
	c.resumeWaiting() // here because this is what a start runs for project chats
	c.tellStopped()   // after it: a report saved before the stop is in the batch again, and is not posted twice
	_, wait := awayTimes()
	time.Sleep(wait)
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		main := ch.ProjectID != "" && ch.ParentID == ""
		ch.mu.Unlock()
		if main {
			c.noticeThreads(ch.ID, time.Now())
		}
	}
}

func later(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

// stops is true for an answer that leaves the owner's work standing: it failed, or it ends with choices to pick from.
func stops(m ChatMsg) bool {
	if m.Error != "" {
		return m.Error != "stopped"
	}
	_, _, asks := splitAsk(m.Text)
	return asks
}

// noticeThreads notifies the person of each question and failure in the project chat's threads that they have not
// looked at, once. What a task waits with or failed of has its own notification (notifyTask).
func (c *Controller) noticeThreads(mainID string, now time.Time) {
	main := c.getChat(mainID)
	if main == nil {
		return
	}
	main.mu.Lock()
	pid, uid, looked := main.ProjectID, main.Owner, main.SeenAt
	if looked.After(now) { // the clock was ahead once
		looked = time.Time{}
	}
	told := map[string]time.Time{} // when the project chat last showed a thread or task
	for _, m := range main.Messages {
		if ownMessage(m) && m.At.After(looked) {
			looked = m.At
		}
		if m.Status != nil {
			for _, si := range m.Status.Items {
				told[si.ID] = m.At
			}
		}
		if m.Catch != nil {
			for _, si := range m.Catch.Post.Items {
				told[si.ID] = later(told[si.ID], m.Catch.At)
			}
		}
	}
	main.mu.Unlock()
	p := c.getProject(pid)
	if p == nil {
		return
	}
	type found struct{ title, line string }
	news, works := map[string][]found{}, c.threadWorks(p, uid)
	for _, th := range c.projectThreads(p, uid) {
		th.mu.Lock()
		w, last := works[th.ID], lastAnswerLocked(th)
		state, line := threadLineLocked(th, w, now)
		key, at, event := last.ID, last.At, ""
		switch {
		case th.ParentID != mainID || th.Resolved || th.deleted:
		case w.needs:
			if w.ask != nil && w.ask.Kind == "agent" {
				event, key, at = "question", w.ask.Msg, w.ask.at
			}
		case state == "needs" && (reportsUp(th.Messages) || stops(last)):
			event = "question"
		case state == "failed" && last.Error != "":
			event = "failed"
		}
		// Looking at the project chat shows it only once it is told there: the report may have waited for a busy chat.
		seen := !th.SeenAt.After(now) && !th.SeenAt.Before(at) || !told[th.ID].Before(at) && !looked.Before(told[th.ID])
		if event != "" && key != "" && key != th.NoticeFor && !seen && now.Sub(at) < noticeMaxAge {
			th.NoticeFor = key
			th.saveLocked()
			news[event] = append(news[event], found{th.Title, line})
		}
		th.mu.Unlock()
	}
	for _, event := range []string{"question", "failed"} {
		list := news[event]
		if len(list) == 0 {
			continue
		}
		title, text := list[0].title, list[0].line
		if len(list) > 1 {
			p.mu.Lock()
			title = p.Name
			p.mu.Unlock()
			var b strings.Builder
			for _, f := range list {
				b.WriteString(f.title + ": " + f.line + "\n")
			}
			text = strings.TrimSpace(b.String())
		}
		c.deliverNotificationAt(uid, event, title, text, "", "projects/"+pid)
	}
}
