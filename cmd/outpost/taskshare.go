package main

// Read-only task share links. The owner of a task (or an admin) makes a link; anyone who has it can read the task's
// conversation, plan and files, and download the finished files, through the controller and without signing in.
// Nothing on the page can change anything.
//
// Safety rules kept here:
//   - A link is 32 random bytes. Only its SHA-256 is stored (task_shares.json), so the link is shown once, like an API token.
//   - Every request re-checks the link: it exists, has not expired, its task exists and its owner is still an active account.
//     Unknown, revoked, expired and orphaned links all answer the same 404.
//   - The page is built on the server with html/template (no script, no form), served no-store and noindex. It shows only
//     messages, plan titles and files: no activity log (it names nodes), no test or build output, no costs, models or nodes.
//   - Files are read through safeJoin (no links out of the repository, no .git) and only regular files; text up to
//     maxShareText is shown escaped, anything else is a download.
//   - shareMu is never held while taking c.mu or a task's lock.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"html/template"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	maxSharesPerTask    = 20
	defaultShareDays    = 7
	maxShareDays        = 365
	maxShareFiles       = 2000    // files listed on the page
	maxShareText        = 1 << 20 // larger files are offered as a download
	shareTokenPrefix    = "ots_"
	sharePageTitleLimit = 200
)

// TaskShare is one read-only link. Hash is the SHA-256 of the token; the token itself is never kept.
type TaskShare struct {
	ID       string     `json:"id"`
	Hash     string     `json:"hash"`
	TaskID   string     `json:"task_id"`
	Owner    string     `json:"owner,omitempty"` // the task's owner when the link was made
	Created  time.Time  `json:"created"`
	Expires  *time.Time `json:"expires,omitempty"` // nil = never
	LastUsed *time.Time `json:"last_used,omitempty"`
	Views    int        `json:"views"`
}

func (c *Controller) taskSharesPath() string { return filepath.Join(c.dataDir, "task_shares.json") }

func (c *Controller) loadTaskShares() {
	if c.dataDir == "" {
		return
	}
	_ = c.loadList("share links", c.taskSharesPath(), "Links made before no longer work.", decodeInto(&c.shares))
}

// saveSharesLocked must be called with c.shareMu held.
func (c *Controller) saveSharesLocked() {
	if c.dataDir == "" {
		return
	}
	c.sharesUnsaved = false
	b, _ := json.MarshalIndent(c.shares, "", "  ")
	c.files.write(c.taskSharesPath(), b, 0o600, keepNoOld)
}

// flushShares saves the views counted since the last save.
func (c *Controller) flushShares() {
	c.shareMu.Lock()
	defer c.shareMu.Unlock()
	if c.sharesUnsaved {
		c.saveSharesLocked()
	}
}

func shareHash(token string) string {
	sum := sha256.Sum256([]byte(token))
	return hex.EncodeToString(sum[:])
}

// dropTaskShares removes every link of a deleted task.
func (c *Controller) dropTaskShares(taskID string) {
	c.shareMu.Lock()
	defer c.shareMu.Unlock()
	kept := c.shares[:0]
	for _, s := range c.shares {
		if s.TaskID != taskID {
			kept = append(kept, s)
		}
	}
	if len(kept) != len(c.shares) {
		c.shares = kept
		c.saveSharesLocked()
	}
}

func (c *Controller) taskShareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/tasks/{id}/shares", c.auth(c.handleListShares))
	mux.HandleFunc("POST /api/tasks/{id}/shares", c.authSession(c.handleCreateShare)) // not with a script token
	mux.HandleFunc("DELETE /api/tasks/{id}/shares/{sid}", c.authSession(c.handleRevokeShare))
	mux.HandleFunc("GET /act/{token}", c.handleActPage) // notify_actions.go: the code in the path is the proof, like a share link
	mux.HandleFunc("POST /act/{token}", c.handleActDo)
	mux.HandleFunc("GET /share/{token}", c.handleSharePage)
	mux.HandleFunc("GET /share/{token}/file", c.handleShareFile)
	mux.HandleFunc("GET /share/{token}/download", c.handleShareDownload)
}

// ---- managing links (the owner, through the signed-in UI) ----

type shareView struct {
	ID       string     `json:"id"`
	Created  time.Time  `json:"created"`
	Expires  *time.Time `json:"expires,omitempty"`
	Expired  bool       `json:"expired,omitempty"`
	LastUsed *time.Time `json:"last_used,omitempty"`
	Views    int        `json:"views"`
}

func (c *Controller) handleListShares(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c.getTask(id) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	out := []shareView{}
	now := time.Now()
	c.shareMu.Lock()
	for _, s := range c.shares {
		if s.TaskID == id {
			out = append(out, shareView{s.ID, s.Created, s.Expires, s.Expires != nil && now.After(*s.Expires), s.LastUsed, s.Views})
		}
	}
	c.shareMu.Unlock()
	writeJSON(w, 200, out)
}

func (c *Controller) handleCreateShare(w http.ResponseWriter, r *http.Request) {
	t := c.getTask(r.PathValue("id"))
	if t == nil {
		writeJSON(w, 404, map[string]string{"error": gone("task")})
		return
	}
	var req struct {
		Days *int `json:"expires_days"` // 0 = never; left out = the default
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	days := defaultShareDays
	if req.Days != nil {
		days = *req.Days
	}
	if days < 0 || days > maxShareDays {
		writeJSON(w, 400, map[string]string{"error": "the expiry must be 0 (never) or 1 to 365 days"})
		return
	}
	t.mu.Lock()
	owner, pid := t.Owner, t.ProjectID
	t.mu.Unlock()
	if p := c.getProject(pid); p != nil && !owns(ownerID(owner), p.Owner) { // shareLookup would never serve it
		writeJSON(w, 403, map[string]string{"error": msgNeedOwnerPub})
		return
	}
	raw := make([]byte, 32)
	if _, err := rand.Read(raw); err != nil {
		writeJSON(w, 500, map[string]string{"error": "the system gave no random numbers, so nothing safe could be made: try again, and restart the machine if it repeats"})
		return
	}
	token := shareTokenPrefix + base64.RawURLEncoding.EncodeToString(raw)
	s := &TaskShare{ID: newID("shr"), Hash: shareHash(token), TaskID: t.ID, Owner: owner, Created: time.Now()}
	if days > 0 {
		e := s.Created.Add(time.Duration(days) * 24 * time.Hour)
		s.Expires = &e
	}
	c.shareMu.Lock()
	n := 0
	for _, x := range c.shares {
		if x.TaskID == t.ID {
			n++
		}
	}
	if n >= maxSharesPerTask {
		c.shareMu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this task already has the most links allowed; revoke one first"})
		return
	}
	c.shares = append(c.shares, s)
	c.saveSharesLocked()
	c.shareMu.Unlock()
	c.sharesSavedNow()
	c.audit(r, "share.create", t.ID)
	writeJSON(w, 200, map[string]any{"id": s.ID, "path": "/share/" + token, "expires": s.Expires, "created": s.Created})
}

func (c *Controller) handleRevokeShare(w http.ResponseWriter, r *http.Request) {
	taskID, sid := r.PathValue("id"), r.PathValue("sid")
	found := false
	c.shareMu.Lock()
	kept := c.shares[:0]
	for _, s := range c.shares {
		if s.ID == sid && s.TaskID == taskID {
			found = true
			continue
		}
		kept = append(kept, s)
	}
	if found {
		c.shares = kept
		c.saveSharesLocked()
	}
	c.shareMu.Unlock()
	c.sharesSavedNow()
	if !found {
		writeJSON(w, 404, map[string]string{"error": gone("link")})
		return
	}
	c.audit(r, "share.revoke", taskID)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- the public pages ----

// shareLookup finds the task a token opens, or nil. It counts a view when asked to.
func (c *Controller) shareLookup(token string, countView bool) *Task {
	if !strings.HasPrefix(token, shareTokenPrefix) || len(token) > 80 {
		return nil
	}
	want := []byte(shareHash(token))
	now := time.Now()
	var found *TaskShare
	c.shareMu.Lock()
	for _, s := range c.shares {
		if subtle.ConstantTimeCompare([]byte(s.Hash), want) == 1 {
			cp := *s
			found = &cp
		}
	}
	c.shareMu.Unlock()
	if found == nil || (found.Expires != nil && now.After(*found.Expires)) {
		return nil
	}
	t := c.getTask(found.TaskID)
	if t == nil {
		return nil
	}
	t.mu.Lock()
	owner, pid := t.Owner, t.ProjectID
	t.mu.Unlock()
	if !owns(found.Owner, owner) || c.currentUser(ownerID(owner)) == nil { // the owner must still be an active account
		return nil
	}
	// A task in a project shows the project's files, so its link works only while the task's owner owns the project.
	if p := c.getProject(pid); p != nil && c.projectAccess(owner, p) != "owner" {
		return nil
	}
	if c.restoreTree(context.Background(), t) != nil {
		return nil
	}
	if countView {
		c.shareMu.Lock()
		for _, s := range c.shares {
			if s.ID == found.ID {
				s.Views++
				s.LastUsed = &now
				// Views are counted every time but saved at most once a minute, and by flushShares.
				if c.sharesUnsaved = true; isDue(c.sharesViewSaved, now, time.Minute) {
					c.sharesViewSaved = now
					c.saveSharesLocked()
				}
			}
		}
		c.shareMu.Unlock()
	}
	return t
}

func sharedHeaders(w http.ResponseWriter) {
	h := w.Header()
	h.Set("Cache-Control", "no-store")
	h.Set("X-Robots-Tag", "noindex, nofollow")
	h.Set("Referrer-Policy", "no-referrer")
}

func shareNotFound(w http.ResponseWriter) {
	sharedHeaders(w)
	http.Error(w, "This link does not exist or is no longer valid.", http.StatusNotFound)
}

var shareStatusWords = map[string]string{
	"queued": "Queued", "planning": "Planning", "awaiting_answers": "Waiting for answers", "awaiting_approval": "Waiting for approval",
	"running": "Working", "testing": "Testing", "building": "Building", "fixing": "Fixing", "paused_cap": "Paused",
	"done": "Done", "failed": "Failed", "cancelled": "Cancelled", "interrupted": "Interrupted",
}

func shareFinished(status string) bool {
	return status == "done" || status == "failed" || status == "cancelled"
}

type shareMsg struct {
	Who, Text string
	Items     []string
	Files     []string
}

type sharePageData struct {
	Token, Title, Status, Created, Ended string
	Msgs                                 []shareMsg
	Files                                []shareFile
	MoreFiles                            int // files past maxShareFiles
	CanDownload                          bool
}

type shareFile struct{ Path, Size string }

var sharePageTmpl = template.Must(template.New("share").Funcs(template.FuncMap{"urlq": url.QueryEscape}).Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex, nofollow"><title>{{.Title}}</title>
<link rel="stylesheet" href="/share.css"></head>
<body><main class="share">
<header><p class="note">Read-only view shared from Outpost</p><h1>{{.Title}}</h1>
<p class="meta"><span class="chip">{{.Status}}</span> Started {{.Created}}{{if .Ended}} · Ended {{.Ended}}{{end}}</p></header>
{{if .Files}}<section><h2>Files</h2>
<ul class="files">{{range .Files}}<li><a href="/share/{{$.Token}}/file?path={{.Path | urlq}}">{{.Path}}</a> <span class="size">{{.Size}}</span></li>{{end}}</ul>
{{if .MoreFiles}}<p class="note">And {{.MoreFiles}} more{{if .CanDownload}}, in the .zip{{end}}.</p>{{end}}
{{if .CanDownload}}<p><a class="btn" href="/share/{{.Token}}/download">Download .zip</a></p>{{end}}</section>{{end}}
<section><h2>Conversation</h2>
{{range .Msgs}}<article class="msg {{.Who}}"><h3>{{.Who}}</h3>
{{if .Text}}<div class="text">{{.Text}}</div>{{end}}
{{if .Items}}<ol>{{range .Items}}<li>{{.}}</li>{{end}}</ol>{{end}}
{{if .Files}}<p class="size">Files: {{range $i, $f := .Files}}{{if $i}}, {{end}}{{$f}}{{end}}</p>{{end}}</article>
{{else}}<p class="note">Nothing here yet.</p>{{end}}</section>
</main></body></html>`))

func shareTimeStr(t time.Time) string { return t.UTC().Format("2006-01-02 15:04 UTC") }

func humanSize(n int64) string {
	switch {
	case n >= 1<<20:
		return strconv.FormatFloat(float64(n)/(1<<20), 'f', 1, 64) + " MB"
	case n >= 1<<10:
		return strconv.FormatFloat(float64(n)/(1<<10), 'f', 1, 64) + " KB"
	}
	return strconv.FormatInt(n, 10) + " B"
}

// costInResult is the part of a result (resultText) that says what the task cost.
var costInResult = regexp.MustCompile(`( · )?Cloud model cost so far \$[0-9]+(\.[0-9]+)?`)

// shareMessages is what the page shows of the conversation: what people and the assistant wrote, plans as titles,
// results as text. Activity, agent tool traffic and anything about nodes, models or costs stays out.
func shareMessages(t *Task) []shareMsg {
	t.mu.Lock()
	defer t.mu.Unlock()
	var out []shareMsg
	for _, m := range t.Messages {
		if m.Superseded {
			continue
		}
		who := "Assistant"
		if m.Role == "user" {
			who = "Request" // not "You": the page is for other people
		}
		sm := shareMsg{Who: who}
		switch m.Kind {
		case "text", "answers", "steer":
			sm.Text = m.Text
			if m.Role == "user" && m.Kind == "answers" {
				sm.Who = "Answers"
			} else if m.Role == "user" && m.Kind == "steer" {
				sm.Who = "Note"
			}
		case "error":
			sm.Text = "The task stopped with an error." // the detail can name nodes, models and paths
		case "plan":
			if m.Plan == nil {
				continue
			}
			sm.Text = m.Plan.Summary
			for _, st := range m.Plan.Subtasks {
				sm.Items = append(sm.Items, st.Title)
			}
		case "result":
			sm.Text, sm.Files = costInResult.ReplaceAllString(m.Text, ""), m.Files
		case "questions":
			for _, q := range m.Questions {
				sm.Items = append(sm.Items, q.Question)
			}
		default:
			continue // event, agent_question, agent_answer
		}
		if sm.Text == "" && len(sm.Items) == 0 && len(sm.Files) == 0 {
			continue
		}
		out = append(out, sm)
	}
	return out
}

func (c *Controller) handleSharePage(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	t := c.shareLookup(token, true)
	if t == nil {
		shareNotFound(w)
		return
	}
	t.mu.Lock()
	d := sharePageData{Token: token, Title: t.Title, Status: shareStatusWords[t.Status], Created: shareTimeStr(t.Created)}
	if d.Title == "" {
		d.Title = t.Prompt
	}
	if r := []rune(d.Title); len(r) > sharePageTitleLimit {
		d.Title = string(r[:sharePageTitleLimit]) + "…"
	}
	if t.Ended != nil {
		d.Ended = shareTimeStr(*t.Ended)
	}
	d.CanDownload = shareFinished(t.Status)
	t.mu.Unlock()
	if d.Status == "" {
		d.Status = "Working"
	}
	d.Msgs = shareMessages(t)
	for _, f := range listRepo(t.repoDir()) {
		if hasGitSegment(f.Path) {
			continue
		}
		if len(d.Files) >= maxShareFiles {
			d.MoreFiles++
			continue
		}
		d.Files = append(d.Files, shareFile{f.Path, humanSize(f.Bytes)})
	}
	d.CanDownload = d.CanDownload && len(d.Files) > 0
	sharedHeaders(w)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	_ = sharePageTmpl.Execute(w, d)
}

func hasGitSegment(p string) bool {
	for _, s := range strings.Split(filepath.ToSlash(p), "/") {
		if strings.EqualFold(strings.TrimRight(s, ". "), ".git") || strings.EqualFold(s, "git~1") {
			return true
		}
	}
	return false
}

var shareFileTmpl = template.Must(template.New("file").Parse(`<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">
<meta name="robots" content="noindex, nofollow"><title>{{.Path}}</title>
<link rel="stylesheet" href="/share.css"></head>
<body><main class="share">
<p><a href="/share/{{.Token}}">‹ Back to the task</a></p>
<h1 class="mono">{{.Path}}</h1>
<pre class="code">{{.Body}}</pre>
</main></body></html>`))

func (c *Controller) handleShareFile(w http.ResponseWriter, r *http.Request) {
	token := r.PathValue("token")
	t := c.shareLookup(token, false)
	if t == nil {
		shareNotFound(w)
		return
	}
	rel := r.URL.Query().Get("path")
	if hasGitSegment(rel) {
		shareNotFound(w)
		return
	}
	p, err := safeJoin(t.repoDir(), rel)
	if err != nil {
		shareNotFound(w)
		return
	}
	st, err := os.Lstat(p)
	if err != nil || !st.Mode().IsRegular() {
		shareNotFound(w)
		return
	}
	f, err := os.Open(p)
	if err != nil {
		shareNotFound(w)
		return
	}
	defer f.Close()
	sharedHeaders(w)
	if st.Size() <= maxShareText && r.URL.Query().Get("raw") == "" {
		b, err := io.ReadAll(io.LimitReader(f, maxShareText+1))
		if err == nil && utf8.Valid(b) && !strings.ContainsRune(string(b), 0) {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_ = shareFileTmpl.Execute(w, map[string]string{"Token": token, "Path": filepath.ToSlash(rel), "Body": string(b)})
			return
		}
		_, _ = f.Seek(0, io.SeekStart)
	}
	// Anything else is a download, never rendered by the browser.
	w.Header().Set("Content-Type", "application/octet-stream")
	setDownload(w, filepath.Base(p))
	w.Header().Set("Content-Length", strconv.FormatInt(st.Size(), 10))
	_, _ = io.Copy(w, f)
}

func (c *Controller) handleShareDownload(w http.ResponseWriter, r *http.Request) {
	t := c.shareLookup(r.PathValue("token"), false)
	if t == nil {
		shareNotFound(w)
		return
	}
	t.mu.Lock()
	finished := shareFinished(t.Status)
	t.mu.Unlock()
	if !finished {
		sharedHeaders(w)
		http.Error(w, "The files can be downloaded once the task has finished.", http.StatusConflict)
		return
	}
	zp, name, err := taskResultZip(t)
	if err != nil {
		sharedHeaders(w)
		http.Error(w, "could not make the zip", http.StatusInternalServerError)
		return
	}
	sharedHeaders(w)
	w.Header().Set("Content-Type", "application/zip")
	setDownload(w, name+".zip")
	http.ServeFile(w, r, zp)
}
