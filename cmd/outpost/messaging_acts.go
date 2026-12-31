package main

// What a message or a pressed button from a messaging app does (messaging.go has the bots and the links).
//
// A plan is approved, and questions are answered, for the exact plan or questions that were shown: the button carries
// the start of their fingerprint (notify_actions.go), and the whole one is checked again when it is used. A plan that is
// held for a click is only announced. Settings, model loads, SSH and the action cards of a chat stay in Outpost.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"time"

	"outpost/internal/netguard"
)

const (
	msgOld       = 10 * time.Minute // a request older than this asks before it starts anything
	msgFocusLife = 30 * time.Minute
	msgRefMax    = 500
	msgHeldMax   = 200
	msgLateMax   = 50
	msgPartsMax  = 5    // more than this many messages for one text: a file, or Outpost
	msgPart      = 3500 // of one message, in UTF-16 units: room for the title and the marks
	msgFpLen     = 12   // characters of a fingerprint on a button
	msgViaAct    = "from a messaging app"
)

// msgCommands are the commands, as the app's menu lists them.
var msgCommands = [][2]string{
	{"task", "Start a task: /task and what to do"},
	{"tasks", "Your newest tasks"},
	{"status", "How the cluster is doing"},
	{"stop", "Stop the answer or a task"},
	{"new", "Start a new chat"},
	{"unlink", "Unlink this account from Outpost"},
	{"help", "What you can send"},
}

const msgHelp = "Send a message to chat with your models.\n\n" +
	"/task and what to do starts a task. The plan comes here to approve.\n" +
	"/tasks lists your newest tasks.\n" +
	"/status shows the nodes and models.\n" +
	"/stop stops the answer, or a task.\n" +
	"/new starts a new chat.\n" +
	"/unlink ends the link with Outpost."

// msgFocus says that the person's next plain message is an answer or a change, not chat.
type msgFocus struct {
	msgRef
	until time.Time
}

// msgRef is what a sent message is about, for a reply to it.
type msgRef struct {
	kind string // "change" (a plan) or "answer" (a question)
	task string
	fp   string // start of the fingerprint
	q    int
}

// msgAsk is one set of questions under way.
type msgAsk struct {
	fp      string
	q       int // the question shown now
	answers map[int][]string
}

type msgHeld struct {
	key string
	in  msgIn
	at  time.Time
}

// msgLate is an alert that could not be sent for want of a connection.
type msgLate struct {
	link                      msgLink
	event, title, text, tasks string
	page                      string // what Open shows, without a task
	at                        time.Time
}

// msgSess is one message being handled, for one person.
type msgSess struct {
	c    *Controller
	cl   msgClient
	link msgLink
	u    *User
}

func (s *msgSess) say(text string, rows ...[]msgBtn) string {
	return s.send(msgOut{Text: text, Rows: rows})
}

func (s *msgSess) send(o msgOut) string {
	id, err := s.c.msgSend(s.cl, s.link, o)
	if err != nil {
		log.Printf("%s: a message was not sent: %v", msgAppName(s.link.App), explainErr(err))
	}
	return id
}

// msgSend sends a text in as many messages as it needs; the buttons go under the last one, whose id it returns.
func (c *Controller) msgSend(cl msgClient, l msgLink, o msgOut) (id string, err error) {
	parts := msgSplit(o.Text, msgPartOf(cl), o.MD)
	for i, p := range parts {
		m := msgOut{Text: p, MD: o.MD}
		if i == 0 {
			m.Title = o.Title
		}
		if i == len(parts)-1 {
			m.Rows = o.Rows
		}
		id, err = cl.send(context.Background(), l.To, m)
		// The parts before this one are there already: wait and send this one, not the whole text again.
		for try := 0; i > 0 && try < 5 && errors.Is(err, errMsgSlow) && !errors.As(err, new(msgPartly)); try++ {
			time.Sleep(msgSlowWait)
			id, err = cl.send(context.Background(), l.To, m)
		}
		if err != nil {
			if errors.Is(err, errMsgBlocked) {
				c.msgr.mu.Lock()
				gone := c.msgr.dropLinksLocked(func(x *msgLink) bool { return x.key() == l.key() && x.User == l.User })
				c.msgr.mu.Unlock()
				if len(gone) > 0 {
					c.auditAs(l.User, "", "", "messaging.unlink", msgAppName(l.App)+" account "+l.Ext+": it blocked the bot")
				}
			}
			if i > 0 {
				err = msgPartly{err}
			}
			return "", err
		}
	}
	return id, nil
}

// msgPartly is a text of which the first messages arrived.
type msgPartly struct{ error }

func (p msgPartly) Unwrap() error { return p.error }

// Variables for the tests: how long before an alert that could not be sent, or a part the app wants later, is tried again.
var (
	msgLateRetry = time.Minute
	msgSlowWait  = 5 * time.Second
)

// msgPartOf is how much of a text goes into one message.
func msgPartOf(cl msgClient) int { return min(msgPart, cl.maxText()-300) }

func utf16Len(s string) int {
	n := 0
	for _, r := range s {
		if n++; r > 0xFFFF {
			n++
		}
	}
	return n
}

// msgSplit cuts a text at line ends into parts of at most n UTF-16 units; a cut code block is closed and opened again.
func msgSplit(text string, n int, md bool) []string {
	var parts []string
	var b strings.Builder
	size, fence := 0, ""
	flush := func() {
		s := b.String()
		if fence != "" {
			s += "```\n"
		}
		if strings.TrimSpace(s) != "" {
			parts = append(parts, strings.TrimRight(s, "\n"))
		}
		b.Reset()
		size = 0
		if fence != "" {
			b.WriteString(fence + "\n")
			size = utf16Len(fence) + 1
		}
	}
	for _, line := range strings.Split(text, "\n") {
		for {
			w := utf16Len(line) + 1
			if size+w <= n {
				b.WriteString(line + "\n")
				size += w
				break
			}
			if w > n/2 { // a line longer than a message is cut where it is
				piece := clipRunes(line, max((n-size)/2, 1))
				if piece == "" {
					piece = line
				}
				b.WriteString(piece + "\n")
				line = line[len(piece):]
			}
			flush()
			if line == "" {
				break
			}
		}
		if md && strings.HasPrefix(strings.TrimSpace(line), "```") {
			if fence == "" {
				fence = clipRunes(strings.TrimSpace(line), 40)
			} else {
				fence = ""
			}
		}
	}
	fence = ""
	flush()
	if len(parts) == 0 {
		parts = []string{""}
	}
	return parts
}

// msgTell sends something nobody asked for just now.
func (c *Controller) msgTell(l msgLink, o msgOut) {
	if now, cl, ok := c.msgr.linkNow(l); ok && cl != nil && c.currentUser(now.User) != nil {
		if _, err := c.msgSend(cl, now, o); err != nil {
			log.Printf("%s: a message was not sent: %v", msgAppName(l.App), explainErr(err))
		}
	}
}

// ---- acting as the person ----

type msgUserKey struct{}

// msgViaKey names the app a request made by msgCall came from.
type msgViaKey struct{}

// inAppUserLocked is the active account a request made by msgCall is for. The key is this file's own, so nothing that
// comes over the network can carry it. c.mu must be held.
func (c *Controller) inAppUserLocked(r *http.Request) *User {
	if id, ok := r.Context().Value(msgUserKey{}).(string); ok && id != "" {
		return c.activeUserLocked(id)
	}
	return nil
}

// msgCall makes one of the web UI's own requests as the person, through the same gate and handlers.
func (s *msgSess) msgCall(method, path string, body, out any) (int, string) {
	m := &s.c.msgr
	m.once.Do(func() {
		if m.mux == nil { // a test without a running controller
			m.mux = s.c.scopeGate(s.c.controllerRoutes())
		}
	})
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req = req.WithContext(context.WithValue(context.WithValue(context.Background(), msgUserKey{}, s.u.ID), msgViaKey{}, s.link.App))
	req.Header.Set("Content-Type", "application/json")
	rec := httptest.NewRecorder()
	m.mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		var e struct {
			Error string `json:"error"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &e)
		return rec.Code, firstNonEmpty(e.Error, "Outpost refused the request")
	}
	if out != nil {
		_ = json.Unmarshal(rec.Body.Bytes(), out)
	}
	return 200, ""
}

// msgTask is the person's own task, if they can still act on it.
func (s *msgSess) msgTask(id string) *Task {
	t := s.c.getTask(id)
	if t == nil {
		return nil
	}
	t.mu.Lock()
	mine := owns(s.u.ID, t.Owner)
	t.mu.Unlock()
	if !mine || s.c.taskProjectLost(t) {
		return nil
	}
	return t
}

// follow sends the task's updates to this app from now on: the person acted on it here, and is told that more comes.
func (s *msgSess) follow(t *Task) {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.Via != s.link.App {
		t.Via = s.link.App
		t.saveLocked()
	}
}

func (s *msgSess) audit(action, detail string) {
	s.c.auditAs(s.u.ID, s.u.Name, "", action, "from "+msgAppName(s.link.App)+": "+detail)
}

// openBtn is a link to a page of Outpost, only when an address for links was typed in Settings: it is sent through the
// messaging service, so no address is guessed.
func (c *Controller) openBtn(page string) []msgBtn {
	c.mu.Lock()
	base := strings.TrimRight(strings.TrimSpace(c.settings.Notify.PublicURL), "/")
	c.mu.Unlock()
	if !strings.HasPrefix(base, "https://") && !strings.HasPrefix(base, "http://") {
		return nil
	}
	return []msgBtn{{Label: "Open in Outpost", URL: base + "/#/" + page}}
}

// ---- alerts ----

// msgClusterEvents go to every linked admin. Other events without a task belong to one person.
var msgClusterEvents = map[string]bool{"node_offline": true, "backup_failed": true, "disk_low": true, "update_failed": true, "model_failed": true}

// msgAlert sends a notification to the people it is for (deliverNotificationTo has checked that the event is on) and
// who want it on their phone (msgWanted).
func (c *Controller) msgAlert(owner, event, title, text, taskID, page string) {
	m := &c.msgr
	m.mu.Lock()
	links := make([]msgLink, 0, len(m.st.Links))
	for _, l := range m.st.Links {
		if m.st.Bots[l.App] != nil {
			links = append(links, *l)
		}
	}
	m.mu.Unlock()
	if len(links) == 0 {
		return
	}
	via := c.taskVia(taskID, page)
	for _, l := range links {
		u := c.currentUser(l.User)
		if u == nil || !msgWanted(l.Send, event, via == l.App) {
			continue
		}
		if owns(l.User, owner) || taskID == "" && owner == "" && msgClusterEvents[event] && u.isAdmin() {
			c.msgSendAlert(msgLate{link: l, event: event, title: title, text: text, tasks: taskID, page: page, at: time.Now()}, false)
		}
	}
}

// taskVia is the app the notification's task was started in, "" for none. A notification without a task id may still
// name one in its page.
func (c *Controller) taskVia(taskID, page string) string {
	if id, ok := strings.CutPrefix(page, "tasks/"); ok && taskID == "" {
		taskID = id
	}
	t := c.getTask(taskID)
	if t == nil {
		return ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.Via
}

// msgSendAlert sends one alert, or keeps it when the app cannot be reached. What a task's alert says is made from the
// task as it is now, so a late one never offers a plan that is gone.
func (c *Controller) msgSendAlert(a msgLate, late bool) {
	m := &c.msgr
	link, cl, ok := m.linkNow(a.link)
	u := c.currentUser(a.link.User)
	if u == nil {
		return
	}
	var err error
	switch {
	case !ok || cl == nil && netguard.On():
		return
	case cl != nil:
		s := &msgSess{c: c, cl: cl, link: link, u: u}
		if err = s.alert(a, late); err == nil {
			return
		}
	}
	if err != nil && !netguard.NeverSent(err) && !errors.Is(err, errMsgSlow) {
		log.Printf("%s: notification %q was not sent: %v", msgAppName(a.link.App), a.event, explainErr(err))
		return
	}
	if errors.As(err, new(msgPartly)) && a.event != "cut" {
		// Its first messages are there already: sending it all again would repeat them.
		a.event, a.title, a.text = "cut", "A long message was cut off", "Not all of it arrived. Open it in Outpost, or send /tasks."
	}
	m.mu.Lock()
	m.late = append(m.late, a)
	if len(m.late) > msgLateMax {
		m.late = slices.Clone(m.late[len(m.late)-msgLateMax:])
	}
	// With the connection up nothing else would send it before the next one.
	if app := a.link.App; err != nil && !m.retry[app] {
		if m.retry == nil {
			m.retry = map[string]bool{}
		}
		m.retry[app] = true
		time.AfterFunc(msgLateRetry, func() {
			m.mu.Lock()
			delete(m.retry, app)
			m.mu.Unlock()
			c.msgSendLate(app)
		})
	}
	m.mu.Unlock()
}

// msgSendLate sends the alerts that waited for the connection.
func (c *Controller) msgSendLate(app string) {
	m := &c.msgr
	m.mu.Lock()
	var list []msgLate
	m.late = slices.DeleteFunc(m.late, func(a msgLate) bool {
		if a.link.App != app {
			return false
		}
		list = append(list, a)
		return true
	})
	m.mu.Unlock()
	for _, a := range list {
		now, _, ok := m.linkNow(a.link) // the choice may have changed while it waited
		if time.Since(a.at) < lateNoteAge && ok && (a.event == "cut" || msgWanted(now.Send, a.event, c.taskVia(a.tasks, a.page) == app)) {
			c.msgSendAlert(a, true)
		}
	}
}

// msgForgetTask drops what is remembered about a deleted task.
func (c *Controller) msgForgetTask(id string) {
	m := &c.msgr
	m.mu.Lock()
	defer m.mu.Unlock()
	m.late = slices.DeleteFunc(m.late, func(a msgLate) bool { return a.tasks == id })
	for k := range m.asks {
		if strings.HasSuffix(k, "\n"+id) {
			delete(m.asks, k)
		}
	}
	for k, f := range m.focus {
		if f.task == id {
			delete(m.focus, k)
		}
	}
}

func (s *msgSess) alert(a msgLate, late bool) error {
	if a.tasks != "" {
		t := s.msgTask(a.tasks)
		if t == nil {
			return nil
		}
		switch a.event {
		case "plan":
			return s.sendPlan(t)
		case "question":
			return s.sendQuestions(t)
		case "done":
			return s.sendDone(t)
		}
	}
	o := msgOut{Title: map[string]string{"failed": "Failed: ", "question": "Question: ", "cap": "Paused: ", "stalled": "No progress: "}[a.event] + a.title, Text: a.text}
	if late {
		o.Text = sentence(o.Text) + " (Sent late: this was at " + a.at.Format("Jan 2, 15:04") + ", when there was no connection.)"
	}
	page := firstNonEmpty(a.page, eventPage[a.event], "nodes")
	if a.tasks != "" {
		page = "tasks/" + a.tasks
	}
	if b := s.c.openBtn(page); b != nil {
		o.Rows = append(o.Rows, b)
	}
	_, err := s.c.msgSend(s.cl, s.link, o)
	return err
}

func taskTitleLocked(t *Task) string { return firstNonEmpty(firstLine(t.Title, 120), "Task") }

// sendPlan shows a waiting plan, with its buttons.
func (s *msgSess) sendPlan(t *Task) error {
	t.mu.Lock()
	if t.Status != "awaiting_approval" || t.Plan == nil {
		t.mu.Unlock()
		return nil
	}
	title, held, fp := taskTitleLocked(t), t.clickHoldLocked(), planFingerprintLocked(t)
	text := msgPlanTextLocked(t)
	t.mu.Unlock()
	open := s.c.openBtn("tasks/" + t.ID)
	long := len(msgSplit(text, msgPartOf(s.cl), false)) > msgPartsMax
	if held != "" || long {
		why := "This plan has to be read and approved in Outpost: " + sentence(held)
		if held == "" {
			why = "This plan is too long to show here. Read and approve it in Outpost."
		}
		o := msgOut{Title: "Plan waiting: " + title, Text: why}
		if open != nil {
			o.Rows = append(o.Rows, open)
		}
		_, err := s.c.msgSend(s.cl, s.link, o)
		return err
	}
	fp = fp[:msgFpLen]
	rows := [][]msgBtn{{{Label: "Approve", Data: "a:" + t.ID + ":" + fp}, {Label: "Change it", Data: "c:" + t.ID + ":" + fp}}}
	if open != nil {
		rows = append(rows, open)
	}
	id, err := s.c.msgSend(s.cl, s.link, msgOut{Title: "Plan ready: " + title, Text: text, Rows: rows})
	s.remember(id, msgRef{kind: "change", task: t.ID, fp: fp})
	return err
}

// msgPlanTextLocked is what approving starts: every step, every command, what is removed and the cap. t.mu must be held.
func msgPlanTextLocked(t *Task) string {
	p := t.Plan
	var b strings.Builder
	para := func(s string) {
		if s = strings.TrimSpace(s); s != "" {
			b.WriteString(s + "\n\n")
		}
	}
	para(p.Summary)
	var steps []string
	for i, st := range p.Subtasks {
		line := fmt.Sprintf("%d. %s", i+1, firstLine(st.Title, 200))
		if len(st.Files) > 0 {
			line += "\n    " + msgOneLine(strings.Join(st.Files, ", "))
		}
		steps = append(steps, line)
	}
	para(strings.Join(steps, "\n"))
	para(p.Note)
	var picks []string
	for _, a := range p.Assumptions {
		picks = append(picks, "• "+msgOneLine(a.Topic+": "+a.Choice))
	}
	if len(picks) > 0 {
		para("The planner chose:\n" + strings.Join(picks, "\n"))
	}
	gone := slices.Clone(p.Delete)
	for _, r := range p.Rename {
		gone = append(gone, r.From+" → "+r.To)
	}
	if len(gone) > 0 {
		para("Deletes or renames: " + msgOneLine(strings.Join(gone, ", ")))
	}
	var cmds []string
	for _, k := range []string{p.SetupCommand, p.TestCommand, p.BuildCommand, p.PreviewCommand} {
		if k = msgOneLine(k); k != "" {
			cmds = append(cmds, "• "+k)
		}
	}
	if len(cmds) > 0 {
		para("Commands it runs:\n" + strings.Join(cmds, "\n"))
	}
	if isCloudPlanner(t.Planner) && t.AfterPlan == "" && t.CapUSD > 0 {
		para("Spending cap: " + fmtUSD(t.CapUSD))
	}
	para("These are the steps in short. The full instructions are in Outpost.")
	return strings.TrimSpace(b.String())
}

// msgOneLine keeps a value the planner wrote from looking like another part of the message.
func msgOneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func (s *msgSess) sendDone(t *Task) error {
	t.mu.Lock()
	if t.Status != "done" {
		t.mu.Unlock()
		return nil
	}
	o := msgOut{Title: "Done: " + taskTitleLocked(t), Text: resultText(t)}
	size, files := t.summaryLocked().ResultBytes, len(t.Touched)
	t.mu.Unlock()
	var row []msgBtn
	if files > 0 || size > 0 {
		label := "Send the zip"
		if size > 0 {
			label += " (" + humanBytes(size) + ")"
		}
		row = append(row, msgBtn{Label: label, Data: "z:" + t.ID})
	}
	row = append(row, s.c.openBtn("tasks/"+t.ID)...)
	if row != nil {
		o.Rows = [][]msgBtn{row}
	}
	_, err := s.c.msgSend(s.cl, s.link, o)
	return err
}

// ---- questions, one at a time ----

func (s *msgSess) askKey(taskID string) string { return s.link.key() + "\n" + taskID }

// sendQuestions starts the planner's questions from the first one.
func (s *msgSess) sendQuestions(t *Task) error {
	t.mu.Lock()
	qs, fp := waitingQuestionsLocked(t)
	waiting := t.Status == "awaiting_answers" && len(qs) > 0
	title, note := taskTitleLocked(t), ""
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if t.Messages[i].Kind == "questions" {
			note = strings.TrimSpace(t.Messages[i].Text)
			break
		}
	}
	t.mu.Unlock()
	if !waiting {
		return nil
	}
	m := &s.c.msgr
	m.mu.Lock()
	if m.asks == nil {
		m.asks = map[string]*msgAsk{}
	}
	m.asks[s.askKey(t.ID)] = &msgAsk{fp: fp, answers: map[int][]string{}}
	m.mu.Unlock()
	return s.sendQuestion(t.ID, qs, fp, 0, "Question for you: "+title, note)
}

func (s *msgSess) sendQuestion(taskID string, qs []Question, fp string, i int, title, note string) error {
	text := qs[i].Question
	if len(qs) > 1 {
		text = fmt.Sprintf("%d of %d. %s", i+1, len(qs), text)
	}
	if note != "" {
		text = note + "\n\n" + text
	}
	if len(qs[i].Recommended) > 0 {
		text += "\n\nThe planner suggests: " + strings.Join(qs[i].Recommended, ", ")
	}
	short := msgOptionsShort(qs[i].Options)
	if !short { // a button shows only the start of a long option
		for n, o := range qs[i].Options {
			text += fmt.Sprintf("\n%d. %s", n+1, o)
		}
	}
	id, err := s.c.msgSend(s.cl, s.link, msgOut{Title: title, Text: text, Rows: msgQuestionRows(taskID, fp, i, qs[i], nil)})
	s.remember(id, msgRef{kind: "answer", task: taskID, fp: fp[:msgFpLen], q: i})
	return err
}

func msgOptionsShort(opts []string) bool {
	return !slices.ContainsFunc(opts, func(o string) bool { return utf16Len(o) > 40 })
}

func msgQuestionRows(taskID, fp string, i int, q Question, picked []string) [][]msgBtn {
	data := func(what string) string { return fmt.Sprintf("q:%s:%s:%d:%s", taskID, fp[:msgFpLen], i, what) }
	var rows [][]msgBtn
	short := msgOptionsShort(q.Options)
	for n, o := range q.Options {
		label := o
		if !short {
			label = fmt.Sprintf("%d. %s", n+1, clipRunes(o, 34))
		}
		if slices.Contains(picked, o) {
			label = "✓ " + label
		}
		rows = append(rows, []msgBtn{{Label: label, Data: data(strconv.Itoa(n))}})
	}
	if q.Multi {
		rows = append(rows, []msgBtn{{Label: "Done choosing", Data: data("n")}})
	}
	return append(rows, []msgBtn{{Label: "Write my own answer", Data: data("w")}, {Label: "Let the planner decide", Data: data("d")}})
}

// waiting returns the questions that have this fingerprint, if the task still waits for them.
func (s *msgSess) waiting(taskID, fp string) (t *Task, qs []Question, full string) {
	if t = s.msgTask(taskID); t == nil {
		return nil, nil, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	qs, full = waitingQuestionsLocked(t)
	if t.Status != "awaiting_answers" || len(qs) == 0 || len(fp) != msgFpLen || !strings.HasPrefix(full, fp) {
		return nil, nil, ""
	}
	return t, qs, full
}

const msgGone = "That is no longer waiting: it was answered, changed or stopped in the meantime. /tasks shows where your tasks stand."

func (s *msgSess) pressQuestion(in msgIn, taskID, fp, num, what string) {
	t, qs, full := s.waiting(taskID, fp)
	i, err := strconv.Atoi(num)
	if t == nil || err != nil || i < 0 || i >= len(qs) {
		s.done(in)
		s.say(msgGone)
		return
	}
	m := &s.c.msgr
	m.mu.Lock()
	ask := m.asks[s.askKey(taskID)]
	known := ask != nil && ask.fp == full
	if !known && i > 0 {
		m.mu.Unlock() // the controller restarted in between, so the earlier answers are gone
		s.done(in)
		s.say("Outpost was restarted and lost your earlier answers, so here are the questions again.")
		_ = s.sendQuestions(t)
		return
	}
	if !known {
		ask = &msgAsk{fp: full, answers: map[int][]string{}}
		if m.asks == nil {
			m.asks = map[string]*msgAsk{}
		}
		m.asks[s.askKey(taskID)] = ask
	}
	if ask.q != i { // an earlier question's buttons
		m.mu.Unlock()
		s.done(in)
		return
	}
	opt := -1
	switch what {
	case "w":
		m.setFocusLocked(s.link.key(), msgRef{kind: "answer", task: taskID, fp: fp, q: i})
		m.mu.Unlock()
		s.say("Write your answer now. Your next message goes to the planner.")
		return
	case "d":
		delete(ask.answers, i)
	case "n":
	default:
		if opt, err = strconv.Atoi(what); err != nil || opt < 0 || opt >= len(qs[i].Options) {
			m.mu.Unlock()
			return
		}
		o := qs[i].Options[opt]
		if !qs[i].Multi {
			ask.answers[i] = []string{o}
			break
		}
		if at := slices.Index(ask.answers[i], o); at >= 0 {
			ask.answers[i] = slices.Delete(ask.answers[i], at, at+1)
		} else {
			ask.answers[i] = append(ask.answers[i], o)
		}
		rows := msgQuestionRows(taskID, full, i, qs[i], ask.answers[i])
		m.mu.Unlock()
		_ = s.cl.setButtons(context.Background(), s.link.To, in.Msg, rows)
		return
	}
	m.mu.Unlock()
	s.done(in)
	s.nextQuestion(t, qs, full, i)
}

// nextQuestion shows the question after i, or sends all the answers.
func (s *msgSess) nextQuestion(t *Task, qs []Question, full string, i int) {
	m := &s.c.msgr
	m.mu.Lock()
	ask := m.asks[s.askKey(t.ID)]
	if ask == nil || ask.fp != full || ask.q != i {
		m.mu.Unlock()
		return
	}
	delete(m.focus, s.link.key())
	said := firstNonEmpty(strings.Join(ask.answers[i], ", "), "the planner decides")
	if i+1 < len(qs) {
		ask.q = i + 1
		m.mu.Unlock()
		_ = s.sendQuestion(t.ID, qs, full, i+1, "", "Answered: "+said)
		return
	}
	delete(m.asks, s.askKey(t.ID))
	m.mu.Unlock()
	s.follow(t)
	answers := map[string][]string{}
	for n, q := range qs {
		if a := ask.answers[n]; len(a) > 0 {
			answers[q.ID] = a
		}
	}
	t.actMu.Lock()
	code, _ := s.c.answerQuestions(t, answers, "", full)
	t.actMu.Unlock()
	if code != 200 {
		s.say(msgGone)
		return
	}
	s.audit("task.answer", s.titleOf(t))
	t.logf("info", "Questions answered %s.", msgViaAct)
	s.say("Answered: " + said + "\n\nThe planner is working on the plan. It comes here when it is ready.")
}

func (s *msgSess) titleOf(t *Task) string {
	t.mu.Lock()
	defer t.mu.Unlock()
	return taskTitleLocked(t)
}

// ---- focus and replies ----

func (m *messenger) setFocusLocked(key string, r msgRef) {
	if m.focus == nil {
		m.focus = map[string]msgFocus{}
	}
	m.focus[key] = msgFocus{r, time.Now().Add(msgFocusLife)}
}

// remember notes what a sent message is about.
func (s *msgSess) remember(id string, r msgRef) {
	if id == "" {
		return
	}
	m := &s.c.msgr
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.refs == nil {
		m.refs = map[string]msgRef{}
	}
	k := s.link.key() + "\n" + id
	m.refs[k] = r
	m.refIDs = append(m.refIDs, k)
	if len(m.refIDs) > msgRefMax {
		delete(m.refs, m.refIDs[0])
		m.refIDs = slices.Clone(m.refIDs[1:])
	}
}

// about is what a plain message belongs to: the message it replies to, or the button pressed before it.
func (s *msgSess) about(in msgIn) (msgRef, bool) {
	m := &s.c.msgr
	m.mu.Lock()
	defer m.mu.Unlock()
	if in.ReplyTo != "" {
		if r, ok := m.refs[s.link.key()+"\n"+in.ReplyTo]; ok {
			return r, true
		}
	}
	f, ok := m.focus[s.link.key()]
	if ok && time.Now().After(f.until) {
		delete(m.focus, s.link.key())
		return msgRef{}, false
	}
	return f.msgRef, ok
}

// msgForPlanner tells a plan or a question by how its message begins.
func msgForPlanner(text string) bool {
	return slices.ContainsFunc([]string{"Plan ready: ", "Question for you: ", "Answered: "}, func(p string) bool { return strings.HasPrefix(text, p) })
}

// done takes the buttons away from a message whose button was used.
func (s *msgSess) done(in msgIn) {
	_ = s.cl.setButtons(context.Background(), s.link.To, in.Msg, nil)
}

// ---- buttons ----

func (s *msgSess) button(in msgIn) {
	f := strings.Split(in.Button, ":")
	f = append(f, "", "", "", "")
	switch f[0] {
	case "a":
		s.approve(in, f[1], f[2])
	case "c":
		if t, _ := s.waitingPlan(f[1], f[2]); t == nil {
			s.done(in)
			s.say(msgGone)
			return
		}
		m := &s.c.msgr
		m.mu.Lock()
		m.setFocusLocked(s.link.key(), msgRef{kind: "change", task: f[1], fp: f[2]})
		m.mu.Unlock()
		s.say("What should change? Your next message goes to the planner.")
	case "q":
		s.pressQuestion(in, f[1], f[2], f[3], f[4])
	case "z":
		s.zip(f[1])
	case "x":
		s.done(in)
		s.stopTask(f[1])
	case "g", "n": // a request that came late: go on, or never mind
		s.done(in)
		m := &s.c.msgr
		m.mu.Lock()
		h, ok := m.held[f[1]]
		ok = ok && h.key == s.link.key()
		if ok {
			delete(m.held, f[1])
		}
		m.mu.Unlock()
		switch {
		case f[0] == "n":
			s.say("Forgotten. Nothing was started.")
		case !ok:
			s.say("Outpost no longer has that message. Send it again.")
		default:
			h.in.Age = 0
			s.text(h.in)
		}
	}
}

// waitingPlan is the task when it still waits with this plan and may be approved from here.
func (s *msgSess) waitingPlan(taskID, fp string) (t *Task, full string) {
	if t = s.msgTask(taskID); t == nil {
		return nil, ""
	}
	t.mu.Lock()
	defer t.mu.Unlock()
	if full = actBindLocked(t, "approve"); len(fp) != msgFpLen || !strings.HasPrefix(full, fp) {
		return nil, ""
	}
	return t, full
}

func (s *msgSess) approve(in msgIn, taskID, fp string) {
	t, full := s.waitingPlan(taskID, fp)
	s.done(in)
	if t == nil {
		s.say(msgGone)
		return
	}
	s.follow(t)
	t.actMu.Lock() // as taskAct: not beside a click in the web UI
	code, _ := s.c.approvePlan(t, approveOpts{HeldBlocked: true, SameModels: true, OnlyPlan: full, Via: "from " + msgAppName(s.link.App)})
	t.actMu.Unlock()
	if code != 200 {
		s.say(msgGone)
		return
	}
	s.audit("task.approve", s.titleOf(t))
	s.say("Approved: " + s.titleOf(t) + ". The nodes are starting on it.")
}

// zip sends a finished task's files. It can take minutes, so it does not hold up other messages.
func (s *msgSess) zip(taskID string) {
	t := s.msgTask(taskID)
	if t == nil {
		s.say("That task is not there any more, or you cannot open it now.")
		return
	}
	t.mu.Lock()
	done := t.Status == "done"
	t.mu.Unlock()
	if !done {
		s.follow(t)
		s.say("That task is being worked on again. Its files come when it is done.")
		return
	}
	m := &s.c.msgr
	k := "zip\n" + s.link.key()
	run := m.begin(k)
	if run == 0 {
		s.say("One file is still on its way. Try again when it has arrived.")
		return
	}
	go func() {
		defer m.end(k, run)
		var path, name string
		err := s.c.restoreTree(context.Background(), t)
		if err == nil {
			path, name, err = taskResultZip(t)
		}
		if err == nil {
			err = s.file(path, name+".zip")
		}
		if err != nil {
			s.say("The file could not be sent: " + explainErr(err))
			return
		}
		s.audit("task.download", s.titleOf(t))
	}()
}

var errMsgFileBig = errors.New("it is larger than this app takes from a bot; download it in Outpost")

func (s *msgSess) file(path, name string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return err
	}
	if st.Size() > s.cl.maxFile(s.link.To) {
		return errMsgFileBig
	}
	return s.cl.sendFile(context.Background(), s.link.To, name, f, st.Size())
}

// begin marks one long piece of work, so that it does not run twice at once. It returns 0 when it is under way already.
func (m *messenger) begin(key string) int64 {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.beginLocked(key)
}

func (m *messenger) beginLocked(key string) int64 {
	if m.busy[key] != 0 {
		return 0
	}
	if m.busy == nil {
		m.busy = map[string]int64{}
	}
	m.runs++
	m.busy[key] = m.runs
	return m.runs
}

func (m *messenger) end(key string, run int64) {
	if p := recover(); p != nil {
		defer crashAfterCleanup("a messaging app's work", p)()
	}
	m.mu.Lock()
	if m.busy[key] == run { // awaited may have let go of it already
		delete(m.busy, key)
		delete(m.again, key)
	}
	m.mu.Unlock()
}

// ---- text ----

func (s *msgSess) text(in msgIn) {
	if in.Other {
		s.say("Only text is read here. Add pictures and files in Outpost.")
		return
	}
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return
	}
	cmd, rest := "", ""
	if strings.HasPrefix(text, "/") {
		cmd, rest = splitCommand(text)
		cmd, _, _ = strings.Cut(cmd, "@") // Telegram adds the bot's name in some places
	}
	m := &s.c.msgr
	switch cmd {
	case "help", "start":
		s.say(msgHelp)
		return
	case "tasks":
		s.tasks()
		return
	case "status":
		s.say(s.c.clusterStatusFor(s.u.ID, false))
		return
	case "unlink":
		m.mu.Lock()
		gone := m.dropLinksLocked(func(l *msgLink) bool { return l.key() == s.link.key() })
		m.mu.Unlock()
		if len(gone) > 0 {
			s.audit("messaging.unlink", "account "+s.link.Ext)
		}
		s.say("Unlinked. Outpost sends nothing here any more. To link again, make a new code in Outpost.")
		return
	}
	if in.Age > msgOld { // Outpost was off or offline when it was sent
		s.holdLate(text, in)
		return
	}
	if cmd != "" {
		m.mu.Lock()
		delete(m.focus, s.link.key())
		m.mu.Unlock()
	}
	switch cmd {
	case "":
		if r, ok := s.about(in); ok {
			s.answer(r, text)
			return
		}
		if msgForPlanner(in.ReplyText) { // from before a restart, or long ago
			s.say("That message is too old to reply to, so yours was not used. Here is what waits for you now; reply to that.")
			s.tasks()
			return
		}
		s.chat(text)
	case "new":
		s.setChat("", "") // an answer on its way still comes
		s.say("Your next message starts a new chat. The earlier one stays in Outpost.")
	case "task":
		if rest == "" {
			s.say("Write what to do after it, like: /task Make a page that shows the weather")
			return
		}
		var got struct {
			ID string `json:"id"`
		}
		if code, why := s.msgCall("POST", "/api/tasks", map[string]string{"prompt": rest}, &got); code != 200 {
			s.say("The task did not start: " + advised(why))
			return
		}
		s.audit("task.create", firstLine(rest, 120))
		s.say("The planner is working on it. The plan comes here to approve.", s.rowsOpen("tasks/"+got.ID)...)
	case "stop":
		s.stop()
	default:
		s.say("There is no command /" + clipRunes(cmd, 40) + ". /help shows what you can send.")
	}
}

func (s *msgSess) rowsOpen(page string) [][]msgBtn {
	if b := s.c.openBtn(page); b != nil {
		return [][]msgBtn{b}
	}
	return nil
}

func (s *msgSess) holdLate(text string, in msgIn) {
	m := &s.c.msgr
	id := randHex(8)
	m.mu.Lock()
	for k, h := range m.held {
		if time.Since(h.at) > 24*time.Hour {
			delete(m.held, k)
		}
	}
	full := len(m.held) >= msgHeldMax
	if !full {
		if m.held == nil {
			m.held = map[string]msgHeld{}
		}
		m.held[id] = msgHeld{key: s.link.key(), in: in, at: time.Now()}
	}
	m.mu.Unlock()
	what := "“" + firstLine(text, 200) + "”\n\nOutpost was not connected when you sent this " + msgAgo(in.Age) + " ago, so nothing was started."
	if full {
		s.say(what + " Send it again if you still want it.")
		return
	}
	s.say(what+" Do you still want it?", []msgBtn{{Label: "Yes, go on", Data: "g:" + id}, {Label: "No, forget it", Data: "n:" + id}})
}

func msgAgo(d time.Duration) string {
	if d < time.Hour {
		return countOf(int(d.Minutes()), "minute")
	}
	return countOf(int(d.Hours()), "hour")
}

// answer gives a typed text to the plan or question it is about.
func (s *msgSess) answer(r msgRef, text string) {
	m := &s.c.msgr
	m.mu.Lock()
	delete(m.focus, s.link.key())
	m.mu.Unlock()
	if r.kind == "change" {
		t, _ := s.waitingPlan(r.task, r.fp)
		if t == nil {
			s.say(msgGone + " Your message was not used.")
			return
		}
		seen := ""
		t.mu.Lock()
		for _, x := range slices.Backward(t.Messages) {
			if x.Kind == "plan" && !x.Superseded {
				seen = x.ID
				break
			}
		}
		t.mu.Unlock()
		s.follow(t)
		if code, why := s.msgCall("POST", "/api/tasks/"+t.ID+"/replan", map[string]string{"feedback": text, "seen": seen}, nil); code != 200 {
			s.say("The planner did not get it: " + advised(why))
			return
		}
		s.audit("task.replan", s.titleOf(t))
		s.say("The planner is changing the plan. The new one comes here.")
		return
	}
	t, qs, full := s.waiting(r.task, r.fp)
	if t == nil || r.q >= len(qs) {
		s.say(msgGone + " Your message was not used.")
		return
	}
	m.mu.Lock()
	ask := m.asks[s.askKey(t.ID)]
	ok := ask != nil && ask.fp == full && ask.q == r.q
	if ok {
		ask.answers[r.q] = append(ask.answers[r.q], clipRunes(text, 4000))
	}
	m.mu.Unlock()
	if !ok {
		s.say("That question is not the one that is open now, so your message was not used. Reply to the newest question.")
		return
	}
	s.nextQuestion(t, qs, full, r.q)
}

// ---- tasks ----

var msgStatusWords = map[string]string{"planning": "planning", "awaiting_answers": "has questions for you", "awaiting_approval": "plan waits for you",
	"running": "running", "testing": "testing", "building": "building", "fixing": "fixing", "paused_cap": "paused", "done": "done",
	"failed": "failed", "cancelled": "stopped", "interrupted": "interrupted"}

func msgTaskWorks(status string) bool {
	switch status {
	case "done", "failed", "cancelled", "interrupted":
		return false
	}
	return true
}

// tasks lists the newest tasks and shows again what waits for an answer.
func (s *msgSess) tasks() {
	list := s.c.taskSummaries(s.u.ID)
	if len(list) == 0 {
		s.say("You have no tasks yet. /task and what to do starts one.")
		return
	}
	var lines []string
	var wait []string
	for i, t := range list {
		if t.Status == "awaiting_answers" || t.Status == "awaiting_approval" {
			wait = append(wait, t.ID)
		}
		if i < 10 {
			lines = append(lines, "• "+firstNonEmpty(firstLine(t.Title, 80), "Task")+": "+firstNonEmpty(msgStatusWords[t.Status], t.Status))
		}
	}
	s.send(msgOut{Title: "Your newest tasks", Text: strings.Join(lines, "\n")})
	for i, id := range wait {
		if i == 3 {
			break
		}
		if t := s.msgTask(id); t != nil {
			if err := errors.Join(s.sendPlan(t), s.sendQuestions(t)); err != nil {
				return
			}
		}
	}
}

// stop ends the answer being written; for running tasks it asks which one.
func (s *msgSess) stop() {
	said := ""
	ids := append([]string{s.link.Chat, s.link.Wait}, s.link.Left...) // /new leaves one that is still being answered
	slices.Sort(ids)
	for _, id := range slices.Compact(ids) {
		ch := s.ownChat(id)
		if ch == nil {
			continue
		}
		ch.mu.Lock()
		busy := ch.Busy != ""
		ch.mu.Unlock()
		if busy {
			if code, _ := s.msgCall("POST", "/api/chats/"+ch.ID+"/stop", nil, nil); code == 200 {
				said = "Stopping the answer."
			}
		}
	}
	var rows [][]msgBtn
	for _, t := range s.c.taskSummaries(s.u.ID) {
		if msgTaskWorks(t.Status) && len(rows) < 8 {
			rows = append(rows, []msgBtn{{Label: "Stop: " + firstNonEmpty(firstLine(t.Title, 40), "Task"), Data: "x:" + t.ID}})
		}
	}
	switch {
	case len(rows) > 0:
		s.say(strings.TrimSpace(said+" Which task should stop?"), rows...)
	case said != "":
		s.say(said)
	default:
		s.say("Nothing is running.")
	}
}

func (s *msgSess) stopTask(id string) {
	t := s.msgTask(id)
	if t == nil {
		s.say("That task is not there any more, or you cannot open it now.")
		return
	}
	if code, why := s.msgCall("POST", "/api/tasks/"+t.ID+"/cancel", nil, nil); code != 200 {
		s.say("It did not stop: " + advised(why))
		return
	}
	s.audit("task.cancel", s.titleOf(t))
	s.say("Stopped: " + s.titleOf(t))
}

// ---- chat ----

// ownChat is the person's own chat of this id, or nil.
func (s *msgSess) ownChat(id string) *Chat {
	if id == "" {
		return nil
	}
	ch := s.c.getChat(id)
	if ch == nil || !owns(s.u.ID, ch.Owner) {
		return nil
	}
	return ch
}

// msgLeftMax is how many answers of chats left with /new are still sent.
const msgLeftMax = 5

// msgAwaits reports whether the answer of this chat is still to be sent to the link.
func msgAwaits(l msgLink, chat string) bool { return l.Wait == chat || slices.Contains(l.Left, chat) }

// setChat saves the chat plain messages go to and the one whose answer is awaited. The one awaited before stays so.
func (s *msgSess) setChat(chat, wait string) {
	m := &s.c.msgr
	defer s.c.messagingSavedNow() // once m.mu is free
	m.mu.Lock()
	defer m.mu.Unlock()
	l := m.linkOfLocked(s.link.App, s.link.Ext)
	if l == nil || l.User != s.link.User {
		return
	}
	left := slices.DeleteFunc(slices.Clone(l.Left), func(id string) bool { return id == wait || id == l.Wait })
	if l.Wait != "" && l.Wait != wait {
		left = append(left, l.Wait)
		left = left[max(len(left)-msgLeftMax, 0):]
	}
	l.Chat, l.Wait, l.Left = chat, wait, left
	s.link.Chat, s.link.Wait, s.link.Left = chat, wait, left
	_ = m.saveLocked()
}

func (s *msgSess) chat(text string) {
	code, why := 404, ""
	if ch := s.ownChat(s.link.Chat); ch != nil {
		code, why = s.msgCall("POST", "/api/chats/"+ch.ID+"/messages", map[string]string{"text": text}, nil)
	}
	id := s.link.Chat
	if code == 404 { // none yet, or deleted in Outpost
		var got struct {
			ID string `json:"id"`
		}
		code, why = s.msgCall("POST", "/api/chats", map[string]string{"text": text, "node": "auto"}, &got)
		id = got.ID
	}
	switch code {
	case 200:
	case 409:
		s.say("The last answer is still being written, so this message was not used. Send it again when the answer is here, or stop it with /stop.")
		return
	default:
		s.say("Your message was not answered: " + advised(why))
		return
	}
	s.setChat(id, id)
	s.c.msgAwait(s.link, true)
}

// msgResume waits again for the answers that were still to be sent when the controller ended.
func (c *Controller) msgResume(app string) {
	m := &c.msgr
	m.mu.Lock()
	var list []msgLink
	for _, l := range m.st.Links {
		if l.App != app {
			continue
		}
		for _, id := range append([]string{l.Wait}, l.Left...) {
			if id != "" {
				one := *l
				one.Wait = id // the chat this wait is for
				list = append(list, one)
			}
		}
	}
	m.mu.Unlock()
	for _, l := range list {
		c.msgAwait(l, false)
	}
}

// msgAwait sends the answer of the link's chat once it is written. posted says that the person has just written there,
// so an answer is on its way even if the link no longer waits for one; msgResume only takes up waits that are still open.
func (c *Controller) msgAwait(l msgLink, posted bool) {
	k := "chat\n" + l.key() + "\n" + l.Wait
	m := &c.msgr
	m.mu.Lock()
	run := m.beginLocked(k)
	if run == 0 {
		if m.again == nil {
			m.again = map[string]bool{}
		}
		m.again[k] = true // it may just be sending the answer before this one
		m.mu.Unlock()
		return
	}
	if x := m.linkOfLocked(l.App, l.Ext); posted && x != nil && x.User == l.User && x.Wait == "" && !msgAwaits(*x, l.Wait) { // cleared by the wait that just ended
		x.Wait = l.Wait
		_ = m.saveLocked()
	}
	m.mu.Unlock()
	go func() {
		defer m.end(k, run)
		asked, typed, sent := "", time.Time{}, ""
		for {
			now, cl, ok := c.msgr.linkNow(l)
			u := c.currentUser(l.User)
			if !ok || u == nil || !msgAwaits(now, l.Wait) {
				return // unlinked, switched off or another chat now
			}
			if cl == nil {
				time.Sleep(3 * time.Second)
				continue
			}
			s := &msgSess{c: c, cl: cl, link: now, u: u}
			ch := s.ownChat(l.Wait)
			if ch == nil {
				m.awaited(k, l)
				return
			}
			ch.mu.Lock()
			busy, title := ch.Busy, ch.Title
			var last ChatMsg
			for i := len(ch.Messages) - 1; i >= 0; i-- {
				if last = ch.Messages[i]; last.Heard == nil { // a line about a thread is no answer
					break
				}
			}
			prompt := ""
			if p := ch.Prompt; p != nil && (p.State == "ask" || p.State == "allow" || p.State == "action") {
				prompt = p.State + p.ID + p.Node + p.Model
			}
			ch.mu.Unlock()
			if busy == "" {
				if last.Role == "assistant" && last.ID != sent {
					if s.sendAnswer(ch.ID, last) != nil {
						time.Sleep(10 * time.Second)
						continue
					}
					sent = last.ID
				}
				if m.awaited(k, l) {
					return
				}
				continue
			}
			if prompt != "" && prompt != asked {
				asked = prompt
				s.say("The chat “"+firstLine(title, 80)+"” asks for your decision before it goes on. Answer it in Outpost.", s.rowsOpen("chat/"+ch.ID)...)
			}
			if time.Since(typed) > 5*time.Second && prompt == "" {
				typed = time.Now()
				cl.typing(context.Background(), now.To)
			}
			time.Sleep(700 * time.Millisecond)
		}
	}()
}

// awaited ends the wait for a chat's answer, unless the person has written again meanwhile. The mark and the wait go in
// one step, so a message that comes now either sees the wait running or starts its own.
func (m *messenger) awaited(k string, l msgLink) bool {
	var save *saveResult
	defer func() { _ = save.wait() }() // once m.mu is free. The answer was sent first: a crash in between sends it once more, but never loses it
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.again[k] {
		delete(m.again, k)
		return false
	}
	if x := m.linkOfLocked(l.App, l.Ext); x != nil && x.User == l.User && msgAwaits(*x, l.Wait) {
		if x.Wait == l.Wait {
			x.Wait = ""
		}
		x.Left = slices.DeleteFunc(slices.Clone(x.Left), func(id string) bool { return id == l.Wait })
		save = m.saveLocked()
	}
	delete(m.busy, k)
	return true
}

// sendAnswer sends one answer; the error is only set when nothing arrived.
func (s *msgSess) sendAnswer(chatID string, a ChatMsg) error {
	text := strings.TrimSpace(a.Text)
	if a.Error != "" {
		text = strings.TrimSpace(firstNonEmpty(text, strings.TrimSpace(a.Partial)) + "\n\nThe answer stopped: " + advised(a.Error))
	}
	if a.Cut {
		text += "\n\n(The answer stopped at the length limit.)"
	}
	if text == "" {
		text = "The model gave an empty answer."
	}
	var err error
	if len(msgSplit(text, msgPartOf(s.cl), true)) > msgPartsMax {
		if err = s.cl.sendFile(context.Background(), s.link.To, "answer.md", strings.NewReader(text), int64(len(text))); err == nil {
			s.say("The answer is long, so it is in the file.")
		}
	} else {
		_, err = s.c.msgSend(s.cl, s.link, msgOut{Text: text, MD: true, Rows: s.rowsOpen("chat/" + chatID)})
	}
	var partly msgPartly
	if !errors.As(err, &partly) && (netguard.NeverSent(err) || errors.Is(err, errMsgSlow)) {
		return err
	}
	if err != nil {
		log.Printf("%s: an answer was not sent: %v", msgAppName(s.link.App), explainErr(err))
	}
	return nil
}
