package main

// Project sharing. The owner shares a project with people on the same controller, as "use" (chat, run tasks, read and
// download files) or "edit" (also instructions, settings, files, searchable files). Each person's conversations and
// tasks in the project stay their own (a member has their own project chat, and sees only their own threads and
// tasks); what is shared is the project's files, instructions, searchable files and memory. Only the owner renames,
// deletes, shares or touches git, and tasks of other people never push with the owner's git token.

import (
	"encoding/json"
	"net/http"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"
)

const (
	shareUse  = "use"
	shareEdit = "edit"
)

type ProjectMember struct {
	UserID string    `json:"user_id"`
	Role   string    `json:"role"` // use | edit
	Added  time.Time `json:"added"`
}

var accessRank = map[string]int{"": 0, shareUse: 1, shareEdit: 2, "owner": 3}

// projectAccess is what the person may do in the project: "owner", "edit", "use" or "" (nothing). A disabled
// or deleted person has nothing, whatever the project says.
func (c *Controller) projectAccess(uid string, p *Project) string {
	if p == nil {
		return ""
	}
	uid = ownerID(uid)
	if owns(uid, p.Owner) {
		return "owner"
	}
	if c.currentUser(uid) == nil {
		return ""
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	for _, m := range p.Members {
		if m.UserID == uid {
			return m.Role
		}
	}
	return ""
}

// projectRouteNeeds is the least access each /api/projects/{id}... route takes. A route that is not listed needs the
// owner (the gate fails closed); TestProjectRoutesAreGated checks that every registered route has an entry.
var projectRouteNeeds = map[string]string{
	"GET /api/projects/{id}/overview":                 shareUse,
	"GET /api/projects/{id}/suggested-commands":       shareUse,
	"GET /api/projects/{id}/file":                     shareUse,
	"GET /api/projects/{id}/download":                 shareUse,
	"GET /api/projects/{id}/artifacts":                shareUse,
	"GET /api/projects/{id}/artifacts/file":           shareUse,
	"POST /api/projects/{id}/chat":                    shareUse,
	"POST /api/projects/{id}/chat/stop":               shareUse,
	"DELETE /api/projects/{id}/chat":                  shareUse,
	"POST /api/projects/{id}":                         shareEdit, // the handler keeps the name, git and pin to the owner
	"POST /api/projects/{id}/file":                    shareEdit,
	"POST /api/projects/{id}/pause":                   shareEdit,
	"POST /api/projects/{id}/resume":                  shareEdit,
	"POST /api/projects/{id}/artifacts":               shareEdit,
	"DELETE /api/projects/{id}/artifacts":             shareEdit,
	"POST /api/projects/{id}/stash":                   "owner", // it makes the folder, which only the owner can read and fill
	"POST /api/projects/{id}/draft-instructions":      shareEdit,
	"GET /api/projects/{id}/repo-skills":              "owner",
	"POST /api/projects/{id}/repo-skills":             "owner",
	"GET /api/projects/{id}/always":                   "owner",
	"POST /api/projects/{id}/finish":                  "owner",
	"DELETE /api/projects/{id}/always/{grant}":        "owner",
	"GET /api/projects/{id}/ci-server":                "owner",
	"POST /api/projects/{id}/ci-server":               "owner",
	"POST /api/projects/{id}/pr-review":               "owner",
	"POST /api/projects/{id}/pr-review/post":          "owner",
	"POST /api/projects/{id}/suggestions/{sid}/{act}": shareEdit,
	"DELETE /api/projects/{id}":                       "owner",
	"POST /api/projects/{id}/duplicate":               "owner",
	"POST /api/projects/{id}/git":                     "owner",
	"POST /api/projects/{id}/share":                   "owner",
	"GET /api/projects/{id}/share":                    "owner",
	"DELETE /api/projects/{id}/share/{uid}":           "owner",
}

// projectGate answers false (and writes the refusal) when the person's access is below what the route needs.
func (c *Controller) projectGate(w http.ResponseWriter, u *User, pattern, id string) bool {
	p := c.getProject(id)
	if p == nil {
		if id == inboxID {
			return true // the Inbox is no saved project: its handlers know it
		}
		writeJSON(w, 404, map[string]string{"error": msgNotFound}) // the same words as for somebody else's project
		return false
	}
	need := projectRouteNeeds[pattern]
	if need == "" {
		need = "owner"
	}
	have := c.projectAccess(u.ID, p)
	if accessRank[have] >= accessRank[need] {
		return true
	}
	if have == "" {
		writeJSON(w, 404, map[string]string{"error": msgNotFound})
	} else if need == shareEdit {
		writeJSON(w, 403, map[string]string{"error": "you can use this project but not change it; ask its owner for edit access"})
	} else {
		writeJSON(w, 403, map[string]string{"error": "only the project's owner can do this"})
	}
	return false
}

// projectMembersView is the share dialog's list.
type shareRow struct {
	UserID string    `json:"user_id"`
	Name   string    `json:"name"`
	Role   string    `json:"role"`
	Added  time.Time `json:"added,omitempty"`
}

func (c *Controller) shareList(p *Project) []shareRow {
	p.mu.Lock()
	ms := append([]ProjectMember(nil), p.Members...)
	p.mu.Unlock()
	out := make([]shareRow, 0, len(ms))
	for _, m := range ms {
		name := m.UserID
		if u := c.currentUser(m.UserID); u != nil {
			name = u.Name
		}
		out = append(out, shareRow{UserID: m.UserID, Name: name, Role: m.Role, Added: m.Added})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Added.Before(out[j].Added) })
	return out
}

func (c *Controller) handleShareGet(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	writeJSON(w, 200, c.shareList(p))
}

// handleShare adds a person or changes their role (owner only, by the gate).
func (c *Controller) handleShare(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	var req struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil || (req.Role != shareUse && req.Role != shareEdit) {
		writeJSON(w, 400, map[string]string{"error": "pick a person and Can use or Can edit"})
		return
	}
	uid := ownerID(req.UserID)
	u := c.currentUser(uid)
	if u == nil || u.Pw.Hash == "" && u.InviteHash == "" {
		writeJSON(w, 404, map[string]string{"error": gone("person")})
		return
	}
	if owns(uid, p.Owner) {
		writeJSON(w, 400, map[string]string{"error": "that person owns it already: pick someone else"})
		return
	}
	p.mu.Lock()
	old, found := "", false
	for i := range p.Members {
		if p.Members[i].UserID == uid {
			old, p.Members[i].Role, found = p.Members[i].Role, req.Role, true
		}
	}
	if !found {
		p.Members = append(p.Members, ProjectMember{UserID: uid, Role: req.Role, Added: time.Now()})
	}
	p.mu.Unlock()
	if err := p.save(); err != nil {
		p.mu.Lock() // it was not saved, so it does not count now either
		if i := slices.IndexFunc(p.Members, func(m ProjectMember) bool { return m.UserID == uid }); i >= 0 {
			if found {
				p.Members[i].Role = old
			} else {
				p.Members = slices.Delete(slices.Clone(p.Members), i, i+1)
			}
		}
		p.mu.Unlock()
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "project.share", p.Name+": "+u.Name+" can "+req.Role)
	writeJSON(w, 200, c.shareList(p))
}

func (c *Controller) handleUnshare(w http.ResponseWriter, r *http.Request) {
	p := c.getProject(r.PathValue("id"))
	if p == nil {
		writeJSON(w, 404, map[string]string{"error": gone("project")})
		return
	}
	uid := ownerID(r.PathValue("uid"))
	p.mu.Lock()
	before := p.Members
	keep := p.Members[:0:0]
	for _, m := range p.Members {
		if m.UserID != uid {
			keep = append(keep, m)
		}
	}
	p.Members = keep
	p.mu.Unlock()
	if err := p.save(); err != nil {
		p.mu.Lock()
		p.Members = before // not saved: the person would be back after a restart, so they stay now and the owner is told
		p.mu.Unlock()
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.stopWorkOf(uid, p.ID, "the project is no longer shared with you")
	c.audit(r, "project.unshare", p.Name+": "+uid)
	writeJSON(w, 200, c.shareList(p))
}

// handleUserNames lists the enabled people (id and name only) for the share dialog; plain users cannot list accounts.
func (c *Controller) handleUserNames(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	out := []map[string]string{}
	me := c.me(r).ID
	for _, u := range c.users {
		if u.Disabled || u.ID == me || (u.Pw.Hash == "" && u.InviteHash == "") {
			continue
		}
		out = append(out, map[string]string{"id": u.ID, "name": u.Name})
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return strings.ToLower(out[i]["name"]) < strings.ToLower(out[j]["name"]) })
	writeJSON(w, 200, out)
}

func (c *Controller) shareRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/projects/{id}/share", c.auth(c.handleShareGet))
	mux.HandleFunc("POST /api/projects/{id}/share", c.auth(c.handleShare))
	mux.HandleFunc("DELETE /api/projects/{id}/share/{uid}", c.auth(c.handleUnshare))
	mux.HandleFunc("GET /api/users/names", c.auth(c.handleUserNames))
}

// projectRoutePatterns finds every /api/projects/{id}... pattern registered in the source (for the route test).
var projectRoutePattern = regexp.MustCompile(`"((?:GET|POST|DELETE|PUT|PATCH) /api/projects/\{id\}[^"]*)"`)
