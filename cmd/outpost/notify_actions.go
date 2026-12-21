package main

// Approve a plan or answer the planner's questions from a phone notification.
//
// When Settings → Notifications → "Approve and answer from the notification" is on, the ntfy message for a waiting
// plan or question carries a button that opens a small page on the controller. The page needs no sign-in: the code
// in its address is the proof. It shows what is waiting and one button; pressing it does the same as the web UI.
//
// Safety rules kept here:
//   - A link is 32 random bytes. Only its SHA-256 is kept, and only in memory, so a controller restart cancels every link.
//   - A link works once, for one task and one action, for actLife. It is tied to the exact plan (or set of questions)
//     that was waiting when it was made: after a re-plan, an answer, an approval or a cancel it is dead.
//   - A plan that is held for a click (Task.HoldReason) never gets a link, and the hold is checked again when a link is used.
//   - Links are made only for the admin's own tasks (the ntfy topic is the admin's), only for ntfy (never the webhook or
//     the browser list), and only when the link address is https.
//   - Opening the page (GET) changes nothing, so a link preview cannot approve. Only the form's POST acts.
//   - Unknown, used, expired and outdated links all answer the same page. Ten wrong codes from one address in
//     15 minutes lock that address out of these pages (not out of signing in).
//   - Switching the setting off stops every link at once.
//   - actMu is never held while taking c.mu or a task's lock.

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"html/template"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	actLife        = 2 * time.Hour
	actTokenPrefix = "ota_"
	maxActLinks    = 200
	maxActNote     = 2000
	maxActBody     = 64 << 10
)

// actLink is one unused link. Only the hash of its code is kept (the map key).
type actLink struct {
	taskID string
	kind   string // "approve" or "answer"
	bind   string // fingerprint of the plan or questions it was made for
	exp    time.Time
}

func actHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// planFingerprintLocked identifies the plan that is waiting; t.mu must be held.
func planFingerprintLocked(t *Task) string {
	if t.Plan == nil {
		return ""
	}
	b, _ := json.Marshal(t.Plan)
	sum := sha256.Sum256(append([]byte(fmt.Sprintf("plan\x00%s\x00%d\x00", t.ID, t.Round)), b...))
	return hex.EncodeToString(sum[:])
}

// waitingQuestionsLocked returns the planner's newest questions and their fingerprint; t.mu must be held.
func waitingQuestionsLocked(t *Task) ([]Question, string) {
	for i := len(t.Messages) - 1; i >= 0; i-- {
		if m := t.Messages[i]; m.Kind == "questions" {
			b, _ := json.Marshal(m.Questions)
			sum := sha256.Sum256(append([]byte(fmt.Sprintf("ask\x00%s\x00%s\x00%d\x00", t.ID, m.ID, i)), b...))
			return m.Questions, hex.EncodeToString(sum[:])
		}
	}
	return nil, ""
}

// actBindLocked is the fingerprint a link of this kind would be tied to right now, or "" when the task is not
// waiting for that action (or the plan is held for a click); t.mu must be held.
func actBindLocked(t *Task, kind string) string {
	switch {
	case kind == "approve" && t.Status == "awaiting_approval" && t.HoldReason == "":
		return planFingerprintLocked(t)
	case kind == "answer" && t.Status == "awaiting_answers":
		if qs, fp := waitingQuestionsLocked(t); len(qs) > 0 {
			return fp
		}
	}
	return ""
}

// actionsOn reports whether the setting is on.
func (c *Controller) actionsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.Notify.Actions
}

// mintAct makes a link for the task's waiting plan ("plan") or questions ("question"). It returns the button's
// label and the link's path, or "" when this event or task gets no link.
func (c *Controller) mintAct(taskID, event string) (label, path string) {
	kind := map[string]string{"plan": "approve", "question": "answer"}[event]
	t := c.getTask(taskID)
	if kind == "" || t == nil {
		return "", ""
	}
	t.mu.Lock()
	owner, bind := t.Owner, actBindLocked(t, kind)
	t.mu.Unlock()
	if bind == "" || !owns(adminID, owner) {
		return "", ""
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		return "", ""
	}
	token := actTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	now := time.Now()
	nt := &c.nt
	nt.actMu.Lock()
	if nt.acts == nil {
		nt.acts = map[string]*actLink{}
	}
	for h, l := range nt.acts { // a task has one live link: the newest notification's
		if l.taskID == taskID || now.After(l.exp) {
			delete(nt.acts, h)
		}
	}
	if len(nt.acts) >= maxActLinks {
		nt.actMu.Unlock()
		return "", ""
	}
	nt.acts[actHash(token)] = &actLink{taskID: taskID, kind: kind, bind: bind, exp: now.Add(actLife)}
	nt.actMu.Unlock()
	if kind == "approve" {
		return "Approve", "/act/" + token
	}
	return "Answer", "/act/" + token
}

// actFind returns a copy of the live link for this code, or nil. With take, the link is removed in the same
// step, so only one request can ever use it.
func (c *Controller) actFind(token string, take bool) *actLink {
	if !strings.HasPrefix(token, actTokenPrefix) {
		return nil
	}
	h := actHash(token)
	nt := &c.nt
	nt.actMu.Lock()
	defer nt.actMu.Unlock()
	l := nt.acts[h]
	if l == nil {
		return nil
	}
	if take || time.Now().After(l.exp) {
		delete(nt.acts, h)
	}
	if time.Now().After(l.exp) {
		return nil
	}
	cp := *l
	return &cp
}

func (c *Controller) actDrop(token string) {
	c.nt.actMu.Lock()
	delete(c.nt.acts, actHash(token))
	c.nt.actMu.Unlock()
}

// actBlocked reports whether this address has sent too many wrong codes; with fail it counts one more.
func (c *Controller) actBlocked(ip string, fail bool) bool {
	now := time.Now()
	nt := &c.nt
	nt.actMu.Lock()
	defer nt.actMu.Unlock()
	if nt.actFails == nil {
		nt.actFails = map[string][]time.Time{}
	}
	var keep []time.Time
	for _, at := range nt.actFails[ip] {
		if now.Sub(at) < lockoutWindow {
			keep = append(keep, at)
		}
	}
	if fail {
		keep = append(keep, now)
		if len(nt.actFails) > 10000 { // a flood of addresses cannot grow the map without bound
			nt.actFails = map[string][]time.Time{}
		}
	}
	if len(keep) == 0 {
		delete(nt.actFails, ip)
		return false
	}
	nt.actFails[ip] = keep
	return len(keep) >= lockoutFails
}

type actQuestion struct {
	Field    string
	Question string
	Multi    bool
	Options  []actOption
}

type actOption struct {
	Text    string
	Checked bool
}

type actPageData struct {
	Token, Title, TaskLink string
	// Exactly one of these is set.
	Approve   bool
	Answer    bool
	Done      string // what happened, after the button was pressed
	Gone      string // why the link does nothing
	Summary   string
	Steps     []string
	Commands  []string
	Cap       string
	Note      string
	Questions []actQuestion
}

var actPageTmpl = template.Must(template.New("act").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex, nofollow"><title>{{if .Title}}{{.Title}}{{else}}Outpost{{end}}</title>
<link rel="stylesheet" href="/share.css"></head>
<body><main class="share act">
<header><p class="note">Outpost</p>{{if .Title}}<h1>{{.Title}}</h1>{{end}}</header>
{{if .Gone}}<p class="act-msg">{{.Gone}}</p>
<p><a class="btn" href="/">Open Outpost</a></p>
{{else if .Done}}<p class="act-msg">{{.Done}}</p>
<p><a class="btn" href="{{.TaskLink}}">Open the task</a></p>
{{else if .Approve}}<section><h2>Plan waiting for approval</h2>
{{if .Summary}}<p class="act-text">{{.Summary}}</p>{{end}}
{{if .Steps}}<ol class="act-steps">{{range .Steps}}<li>{{.}}</li>{{end}}</ol>{{end}}
{{if .Note}}<p class="act-text">{{.Note}}</p>{{end}}
{{if .Commands}}<h2>Commands the nodes will run</h2><ul class="files">{{range .Commands}}<li class="mono">{{.}}</li>{{end}}</ul>{{end}}
{{if .Cap}}<p class="note">Spending cap for this task: {{.Cap}}</p>{{end}}
<form method="post" action="/act/{{.Token}}"><button class="btn primary" type="submit">Approve plan</button>
<a class="btn" href="{{.TaskLink}}">Open the task</a></form>
<p class="note">This link works once. To change the plan first, open the task.</p></section>
{{else if .Answer}}<section><h2>The planner has questions</h2>
{{if .Note}}<p class="act-text">{{.Note}}</p>{{end}}
<form method="post" action="/act/{{.Token}}">
{{range .Questions}}{{$q := .}}<fieldset class="act-q"><legend>{{.Question}}</legend>
{{range .Options}}<label><input type="{{if $q.Multi}}checkbox{{else}}radio{{end}}" name="{{$q.Field}}" value="{{.Text}}"{{if .Checked}} checked{{end}}> {{.Text}}</label>
{{end}}</fieldset>
{{end}}<label class="act-note" for="act-note">Anything else (optional)</label>
<textarea id="act-note" name="note" rows="3" maxlength="2000"></textarea>
<p><button class="btn primary" type="submit">Send answers</button>
<a class="btn" href="{{.TaskLink}}">Open the task</a></p></form>
<p class="note">This link works once. A question left blank lets the planner decide.</p></section>
{{end}}
</main></body></html>`))

const actGoneText = "This link was already used, has expired, or the task has moved on. Open Outpost to see where the task stands."

func actRender(w http.ResponseWriter, code int, d actPageData) {
	sharedHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.WriteHeader(code)
	_ = actPageTmpl.Execute(w, d)
}

func actGone(w http.ResponseWriter) {
	actRender(w, http.StatusNotFound, actPageData{Gone: actGoneText})
}

// actOpen is the shared start of both handlers: the setting, the lockout and the code. It answers the request
// itself and returns nil when the link does nothing.
func (c *Controller) actOpen(w http.ResponseWriter, r *http.Request, take bool) (*actLink, *Task) {
	if !c.actionsOn() {
		actGone(w)
		return nil, nil
	}
	ip := clientIP(r)
	if c.actBlocked(ip, false) {
		actRender(w, http.StatusTooManyRequests, actPageData{Gone: "Too many wrong links from this address. Try again in 15 minutes, or open Outpost."})
		return nil, nil
	}
	token := r.PathValue("token")
	l := c.actFind(token, take)
	if l == nil {
		c.actBlocked(ip, true)
		actGone(w)
		return nil, nil
	}
	t := c.getTask(l.taskID)
	if t == nil {
		c.actDrop(token)
		actGone(w)
		return nil, nil
	}
	t.mu.Lock()
	ok := owns(adminID, t.Owner) && actBindLocked(t, l.kind) == l.bind
	t.mu.Unlock()
	if !ok { // the task moved on, the plan changed, or it is now held for a click
		c.actDrop(token)
		actGone(w)
		return nil, nil
	}
	return l, t
}

// handleActPage shows what the link would do. It changes nothing.
func (c *Controller) handleActPage(w http.ResponseWriter, r *http.Request) {
	l, t := c.actOpen(w, r, false)
	if l == nil {
		return
	}
	d := actPageData{Token: r.PathValue("token"), TaskLink: "/#/tasks/" + t.ID}
	t.mu.Lock()
	d.Title = firstLine(t.Title, sharePageTitleLimit)
	switch l.kind {
	case "approve":
		d.Approve = true
		if p := t.Plan; p != nil {
			d.Summary, d.Note = strings.TrimSpace(p.Summary), strings.TrimSpace(p.Note)
			for _, s := range p.Subtasks {
				d.Steps = append(d.Steps, firstLine(s.Title, 200))
			}
			for _, cmd := range []string{p.SetupCommand, p.TestCommand, p.BuildCommand, p.PreviewCommand} {
				if cmd = strings.TrimSpace(cmd); cmd != "" {
					d.Commands = append(d.Commands, cmd)
				}
			}
		}
		if isCloudPlanner(t.Planner) {
			d.Cap = fmtUSD(t.CapUSD)
		}
	case "answer":
		d.Answer = true
		qs, _ := waitingQuestionsLocked(t)
		for i := len(t.Messages) - 1; i >= 0; i-- {
			if t.Messages[i].Kind == "questions" {
				d.Note = strings.TrimSpace(t.Messages[i].Text)
				break
			}
		}
		for i, q := range qs {
			aq := actQuestion{Field: "q" + strconv.Itoa(i), Question: q.Question, Multi: q.Multi}
			for _, o := range q.Options {
				checked := false
				for _, rec := range q.Recommended {
					checked = checked || rec == o
				}
				if checked && !q.Multi { // one radio button at most
					for _, prev := range aq.Options {
						checked = checked && !prev.Checked
					}
				}
				aq.Options = append(aq.Options, actOption{Text: o, Checked: checked})
			}
			d.Questions = append(d.Questions, aq)
		}
	}
	t.mu.Unlock()
	if d.Title == "" {
		d.Title = "Task"
	}
	actRender(w, http.StatusOK, d)
}

// handleActDo uses the link up and does what it stands for.
func (c *Controller) handleActDo(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxActBody)
	if err := r.ParseForm(); err != nil {
		actRender(w, http.StatusBadRequest, actPageData{Gone: "That form was too large. Open Outpost to answer there."})
		return
	}
	l, t := c.actOpen(w, r, true) // the link is gone from here on, whatever happens next
	if l == nil {
		return
	}
	t.mu.Lock()
	title := firstLine(t.Title, sharePageTitleLimit)
	t.mu.Unlock()
	if title == "" {
		title = "Task"
	}
	var code int
	var done, action, logLine string
	switch l.kind {
	case "approve":
		// HeldBlocked: a link never approves a plan that is held for a click. Models and the cap stay as they are.
		code, _ = c.approvePlan(t, approveOpts{HeldBlocked: true, OnlyPlan: l.bind, Via: "from a notification"})
		done, action = "Plan approved. The nodes are starting on it.", "task.approve"
		logLine = "Plan approved from a notification link."
	case "answer":
		t.mu.Lock()
		qs, _ := waitingQuestionsLocked(t)
		t.mu.Unlock()
		answers := map[string][]string{}
		for i, q := range qs {
			for _, v := range r.PostForm["q"+strconv.Itoa(i)] {
				for _, o := range q.Options { // only the options that were offered; free text goes in the note
					if v == o && (q.Multi || len(answers[q.ID]) == 0) {
						answers[q.ID] = append(answers[q.ID], o)
					}
				}
			}
		}
		note := strings.TrimSpace(r.PostForm.Get("note"))
		if len(note) > maxActNote {
			note = strings.ToValidUTF8(note[:maxActNote], "")
		}
		code, _ = c.answerQuestions(t, answers, note, l.bind)
		done, action = "Answers sent. The planner is working on the plan.", "task.answer"
		logLine = "Questions answered from a notification link."
	}
	if code != 200 {
		actGone(w)
		return
	}
	name := "admin"
	if u := c.currentUser(adminID); u != nil && u.Name != "" {
		name = u.Name
	}
	c.auditAs(adminID, name, clientIP(r), action, "from a notification link: "+title)
	t.logf("info", "%s", logLine)
	actRender(w, http.StatusOK, actPageData{Title: title, TaskLink: "/#/tasks/" + t.ID, Done: done})
}
