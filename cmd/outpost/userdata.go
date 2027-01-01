package main

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strconv"
	"strings"
)

// Per-user data (1.0.0). Tasks, chats, projects, saved tasks, Artifacts, groups, pictures, 3D models and memory each
// have an owner. Lists show only the viewer's own; a request for somebody else's item by id gets 404 (never 403, so
// ids leak nothing). Admins see their own lists too; they reach another person's item by id only on purpose.
// What a plain user may call is decided in one place, scopeRule below, and everything not listed there is
// admin-only: a new route is closed to users until it is added. users_scope_test.go checks that every route is classified.

// ownerID is the owner of something saved without one (before 1.0.0): the admin.
func ownerID(o string) string {
	if o == "" {
		return adminID
	}
	return o
}

func owns(uid, owner string) bool { return ownerID(owner) == ownerID(uid) }

// identify finds who a request is from without answering it: a session cookie or an API token. Nil if neither.
func (c *Controller) identify(r *http.Request) *User {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.inAppUserLocked(r); u != nil {
		return u
	}
	if u := c.sealedUserLocked(r); u != nil {
		return u
	}
	if k, found := c.liveSessionLocked(r); found {
		// As authWith does: a session whose account is gone or disabled counts for nothing, and the
		// token (if any) is what the handler will go by. The gate must judge the same caller.
		if u := c.sessionUserLocked(k); u != nil {
			return u
		}
	}
	if i := c.bearerAPIToken(r); i >= 0 {
		return c.tokenUserLocked(&c.apiTokens[i])
	}
	return nil
}

// runTokenRoutes are the only /api/ routes a saved-task ("run") token may call: starting a saved task and reading
// its status (authRun in templates.go).
var runTokenRoutes = map[string]bool{
	"GET /api/templates/{id}/status": true,
	"POST /api/templates/{id}/run":   true,
}

// identifyAPI is identify for the web UI's own API under /api/, for the route pattern pat: a limited token is
// nobody there, as it is to every handler (authWith), so the gate answers it nothing about what exists. The
// one exception is a saved-task token on its own two routes, which rely on the gate's owner check.
func (c *Controller) identifyAPI(r *http.Request, pat string) *User {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.inAppUserLocked(r); u != nil { // messaging_acts.go
		return u
	}
	if k, found := c.liveSessionLocked(r); found {
		if u := c.sessionUserLocked(k); u != nil {
			return u
		}
	}
	if i := c.bearerAPIToken(r); i >= 0 {
		if s := c.apiTokens[i].Scope; s == "" || (s == "run" && runTokenRoutes[pat]) {
			return c.tokenUserLocked(&c.apiTokens[i])
		}
	}
	return nil
}

// ---- the rule table ----

type scopeKind int

const (
	scopeAdmin scopeKind = iota // admins only (the default)
	scopeAny                    // any signed-in user, no particular item
	scopeOwned                  // an item that must belong to the user; see scopeRule
)

type scope struct {
	kind  scopeKind
	owned string // what the {id} is: task, chat, project, template, stash, gen, cad, group, memory
}

// userAny are the routes a plain user may call without naming an item (what they return is already filtered).
var userAny = map[string]bool{
	"GET /api/openapi.json": true, // the description of the API: nothing in it belongs to anyone (api_openapi.go)
	// Open to people who are not signed in, so also to a browser that still is, as somebody else: one person signing
	// in, or opening their invite link, where another did before.
	"POST /api/login": true, "GET /api/setup": true, "POST /api/setup": true, "GET /api/invite/{token}": true, "POST /api/invite/{token}": true,
	// Messaging apps: a person's own link; connecting a bot and ending someone else's link are checked in the handlers.
	"GET /api/messaging": true, "POST /api/messaging/{app}/link": true, "POST /api/messaging/{app}/confirm": true, "POST /api/messaging/{app}/unlink": true, "POST /api/messaging/{app}/test": true, "POST /api/messaging/{app}/send": true,
	"GET /api/apps/{app}": true, "POST /api/apps/{app}/restart": true, // their own copy only (sealed.go, view)
	"GET /api/me": true, "POST /api/setting-offer": true, "GET /api/me/connectors": true, "POST /api/me/prefs": true, "GET /api/users/names": true, "GET /api/state": true, "GET /api/state/events": true, "POST /api/logout": true,
	"GET /api/sessions": true, "GET /api/tls/authority.crt": true, // the authority's certificate is public: each person adds it to their own devices
	"DELETE /api/sessions/{id}": true, "POST /api/sessions/logout-all": true,
	"GET /api/apitokens": true, "POST /api/apitokens": true, "DELETE /api/apitokens/{id}": true,
	"POST /api/password": true, "POST /api/lost-chats": true, "GET /api/scorecard": true, "GET /api/node-history": true, "POST /api/chats/doc-url": true, "POST /api/speech/transcribe": true,
	"GET /api/cluster/check": true, "GET /api/search": true, "GET /api/settings": true,
	"GET /api/notifications": true, "GET /api/models": true,
	"GET /api/placement": true, "GET /api/spending": true, "GET /api/openrouter/models": true,
	"GET /api/images/models": true, "GET /api/images/settings": true,
	"GET /api/tasks": true, "POST /api/tasks": true, "GET /api/chats": true, "POST /api/chats": true, "POST /api/chats/task": true, "POST /api/chats/warm": true, "POST /api/chats/archive-older": true,
	"GET /api/projects": true, "POST /api/projects": true, "GET /api/templates": true, "POST /api/templates": true,
	"GET /api/import": true, "POST /api/import": true, "POST /api/import/apply": true, "DELETE /api/import": true, "DELETE /api/import/chats": true,
	"GET /api/groups": true, "POST /api/groups": true, "GET /api/memory": true, "POST /api/memory": true,
	"POST /api/memory/suggestion": true, "GET /api/skills": true, "POST /api/skills": true, "POST /api/skills/upload": true,
	// Skills: reading, turning on or off and duplicating are checked in the handler (built-in and shared skills are
	// readable by everyone; anyone else's private skill answers 404). Editing and deleting are owned below.
	"GET /api/skills/{id}": true, "GET /api/skills/{id}/download": true, "POST /api/skills/{id}/enabled": true, "POST /api/skills/{id}/duplicate": true, "GET /api/stash": true, "POST /api/stash": true,
	"GET /api/images": true, "POST /api/images": true, "GET /api/cad": true, "POST /api/cad": true,
	"POST /api/tryouts": true, "GET /api/tryouts/{id}": true, "DELETE /api/tryouts/{id}": true, "POST /api/compare": true, "GET /api/compare/{id}": true, "DELETE /api/compare/{id}": true,
}

// adminOwned are routes under an owned item that still change the whole cluster, so only an admin may call them
// whoever owns the item. Publishing a task's build outputs replaces the stored Outpost release that every node and
// the controller update to, and that new nodes install.
var adminOwned = map[string]bool{
	"POST /api/tasks/{id}/publish": true,
	// Handing a saved API to a project: the APIs and their tokens are the admin's (handleCIServer checks the owner too).
	"GET /api/projects/{id}/ci-server":  true,
	"POST /api/projects/{id}/ci-server": true,
}

// scopeRule says who may call a route pattern such as "GET /api/tasks/{id}/file".
func scopeRule(pattern string) scope {
	if adminOwned[pattern] {
		return scope{kind: scopeAdmin}
	}
	if userAny[pattern] {
		return scope{kind: scopeAny}
	}
	_, path, _ := strings.Cut(pattern, " ")
	seg := strings.Split(strings.Trim(path, "/"), "/")
	if len(seg) >= 3 && seg[0] == "api" && seg[2] == "{id}" {
		switch seg[1] {
		case "tasks":
			return scope{scopeOwned, "task"}
		case "chats":
			return scope{scopeOwned, "chat"}
		case "projects":
			return scope{scopeOwned, "project"}
		case "templates":
			return scope{scopeOwned, "template"}
		case "stash":
			return scope{scopeOwned, "stash"}
		case "images":
			return scope{scopeOwned, "gen"}
		case "cad":
			return scope{scopeOwned, "cad"}
		case "groups":
			return scope{scopeOwned, "group"}
		case "memory":
			return scope{scopeOwned, "memory"}
		case "skills":
			return scope{scopeOwned, "skill"}
		}
	}
	return scope{kind: scopeAdmin}
}

// ownerOfItem reports who owns the item and whether it exists.
func (c *Controller) ownerOfItem(kind, id string) (string, bool) {
	switch kind {
	case "task":
		c.mu.Lock()
		defer c.mu.Unlock()
		if t := c.tasks[id]; t != nil {
			return t.Owner, true
		}
	case "chat":
		if ch := c.getChat(id); ch != nil {
			return ch.Owner, true
		}
	case "project":
		if p := c.getProject(id); p != nil {
			return p.Owner, true
		}
	case "template":
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, t := range c.templates {
			if t.ID == id {
				return t.Owner, true
			}
		}
	case "stash":
		if s := c.stashGet(id); s != nil {
			return s.Owner, true
		}
	case "gen":
		if c.gens == nil {
			return "", false
		}
		c.gens.mu.Lock()
		defer c.gens.mu.Unlock()
		if g := c.gens.recs[id]; g != nil {
			return g.Owner, true
		}
	case "cad":
		if c.cad == nil {
			return "", false
		}
		c.cad.mu.Lock()
		defer c.cad.mu.Unlock()
		if g := c.cad.recs[id]; g != nil {
			return g.Owner, true
		}
	case "group":
		c.groupMu.Lock()
		defer c.groupMu.Unlock()
		for _, g := range c.groups {
			if g.ID == id {
				return g.Owner, true
			}
		}
	case "memory":
		for _, m := range c.mem().all() {
			if m.ID == id {
				return m.Owner, true
			}
		}
	case "skill":
		return c.skillOwner(id)
	}
	return "", false
}

// pathParam reads a {name} wildcard out of a request path, given the pattern that matched it.
func pathParam(pattern, path, name string) string {
	_, pp, _ := strings.Cut(pattern, " ")
	ps, rs := strings.Split(strings.Trim(pp, "/"), "/"), strings.Split(strings.Trim(path, "/"), "/")
	for i := range ps {
		if i < len(rs) && ps[i] == "{"+name+"}" {
			// path is the escaped path, split the way the router splits it, so
			// "%2F" inside an id cannot shift which segment is checked.
			if v, err := url.PathUnescape(rs[i]); err == nil {
				return v
			}
			return ""
		}
	}
	return ""
}

// msgNotFound is the gate's one answer for an item that is somebody else's and for an id that is nobody's.
const msgNotFound = "not found: it may have been deleted, or the link is wrong"

// gateLeavesMissing names the ids that are no saved item and still mean something to a handler, so the gate
// lets them through: a built-in skill (it cannot be edited, and the handler says so).
func gateLeavesMissing(kind, id string) bool {
	return kind == "skill" && builtinSkillByID(id) != nil
}

// scopeGate wraps the router: it applies scopeRule to every /api/ request from a plain user before any handler runs.
func (c *Controller) scopeGate(mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/") {
			mux.ServeHTTP(w, r)
			return
		}
		_, pat := mux.Handler(r)
		u := c.identifyAPI(r, pat)
		if u != nil && r.Method == http.MethodPost {
			c.noteChatSender(mux, r, u) // recall.go: whose turn the next answer is
		}
		c.gateRoute(w, r, mux, u, pat)
	})
}

// gateRoute applies the rule of the route pattern pat to a request of u (nil: nobody, whom the handler itself turns
// away) and serves it from mux if they may. A call from an MCP tool comes through here too (mcpLocal).
func (c *Controller) gateRoute(w http.ResponseWriter, r *http.Request, mux *http.ServeMux, u *User, pat string) {
	if u != nil && u.isAdmin() && !c.lostTaskForAdmin(w, r, pat) {
		return
	}
	if u == nil || u.isAdmin() {
		mux.ServeHTTP(w, r)
		return
	}
	if !strings.Contains(pat, " /api/") { // no such API route (the router answers 404 or serves the page)
		mux.ServeHTTP(w, r)
		return
	}
	switch s := scopeRule(pat); s.kind {
	case scopeAdmin:
		writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
		return
	case scopeOwned:
		if s.owned == "project" { // owners and the people it is shared with, by role (projectshare.go)
			if !c.projectGate(w, u, pat, pathParam(pat, r.URL.EscapedPath(), "id")) {
				return
			}
			mux.ServeHTTP(w, r)
			return
		}
		id := pathParam(pat, r.URL.EscapedPath(), "id")
		if s.owned == "stash" && pat == "GET /api/stash/{id}/passages/{n}" {
			// Only by the number an answer gave: places in the list (0, 1, 2 ...) would read out the whole folder.
			if n, _ := strconv.Atoi(pathParam(pat, r.URL.EscapedPath(), "n")); n >= minPassageRef && c.sharedStash(u.ID, id) {
				mux.ServeHTTP(w, r)
				return
			}
		}
		owner, ok := c.ownerOfItem(s.owned, id)
		// An id that is nobody's gets the same answer as somebody else's item, word for word: each handler
		// has its own text for "no such item", and the difference told a person which ids exist.
		if (!ok && !gateLeavesMissing(s.owned, id)) || (ok && !owns(u.ID, owner)) {
			writeJSON(w, 404, map[string]string{"error": msgNotFound})
			return
		}
		// A task or conversation in a project stays the person's own, but the project's files, instructions
		// and searchable files are only theirs to reach while the project is: see projectLost.
		if ok && !c.lostProjectGate(w, u, pat, s.owned, id) {
			return
		}
	}
	mux.ServeHTTP(w, r)
}

// userStateKeys are the parts of /api/state a plain user is not sent: releases, update and rollout details, raw jobs,
// recovery notices and the like. Nodes, models and the placement stay: the cluster is shown read-only.
var adminStateKeys = []string{"github_updates", "recovered", "notices", "rollout", "update_everything",
	"controller_update_to", "controller_rollback_to", "controller_container", "controller_image_to", "fingerprint", "advertise", "default_fix_rounds", "default_test_minutes", "settings_rev", "node_jobs"}

// stateFor returns the state a viewer may see: everything for admins, a trimmed copy with only their saved tasks for users.
func (c *Controller) stateFor(u *User, st map[string]any) map[string]any {
	if prefs, err := json.Marshal(u.Prefs); err == nil {
		st["prefs_rev"] = textRev(prefs) // the person's own defaults changed, here or on another device
	}
	if p := u.Prefs.DefaultPlanner; p != "" {
		st["default_planner"] = p // the person's own goes before the cluster's (prefsFor)
	}
	if u.isAdmin() {
		if tv, ok := st["templates"].([]templateView); ok {
			st["templates"] = filterTemplates(tv, u.ID)
		}
		return st
	}
	out := make(map[string]any, len(st))
	for k, v := range st {
		out[k] = v
	}
	for _, k := range adminStateKeys {
		delete(out, k)
	}
	out["jobs"], out["releases"], out["tool_recs"], out["ops"] = []jobSummary{}, []*Release{}, []any{}, map[string]any{} // the page code expects these to exist
	if tv, ok := out["templates"].([]templateView); ok {
		out["templates"] = filterTemplates(tv, u.ID)
	}
	return out
}

func filterTemplates(tv []templateView, uid string) []templateView {
	out := make([]templateView, 0, len(tv))
	for _, t := range tv {
		if owns(uid, t.Owner) {
			out = append(out, t)
		}
	}
	return out
}

// userMayPay reports whether the user may spend on paid cloud models (Claude, OpenRouter): admins always, others by permission.
// With no users loaded (a bare Controller in a test) everything is allowed.
func (c *Controller) userMayPay(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.users) == 0 {
		return true
	}
	u := c.userByIDLocked(ownerID(uid))
	return u != nil && !u.Disabled && (u.isAdmin() || u.Paid)
}

// currentUser is a fresh copy of an enabled user, or nil when the user is gone or disabled.
func (c *Controller) currentUser(id string) *User {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.activeUserLocked(id)
}

// canUseProject reports whether the user may use the project: it exists and is theirs.
func (c *Controller) canUseProject(u *User, id string) bool {
	p := c.getProject(id)
	return p != nil && c.projectAccess(u.ID, p) != ""
}

// chatOwnerOf is the owner of a chat ("" when it is unknown, which counts as the admin's).
func (c *Controller) chatOwnerOf(id string) string {
	if ch := c.getChat(id); ch != nil {
		return ch.Owner
	}
	return ""
}
