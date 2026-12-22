package main

import (
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"testing"
)

// routePatterns reads every route pattern the controller registers from the source files.
func routePatterns(t *testing.T) []string {
	t.Helper()
	files, _ := filepath.Glob("*.go")
	re := regexp.MustCompile(`"((?:GET|POST|DELETE|PUT|PATCH) /api/[^"]*)"`)
	seen := map[string]bool{}
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		for _, m := range re.FindAllStringSubmatch(string(b), -1) {
			if !strings.Contains(m[1], "{pre}") {
				seen[m[1]] = true
			}
		}
	}
	var out []string
	for p := range seen {
		out = append(out, p)
	}
	sort.Strings(out)
	return out
}

// userReachable is the complete list of /api routes a plain user may call (besides the ones that need an item of their own,
// which are checked by owner). A new route is admin-only until someone adds it to userAny or puts it under an owned item,
// and this list makes that a visible choice in review.
const userReachable = `DELETE /api/apitokens/{id}
DELETE /api/chats/{id}
DELETE /api/compare/{id}
DELETE /api/groups/{id}
DELETE /api/images/{id}
DELETE /api/cad/{id}
DELETE /api/memory/{id}
DELETE /api/projects/{id}
DELETE /api/projects/{id}/artifacts
DELETE /api/projects/{id}/chat
DELETE /api/sessions/{id}
DELETE /api/stash/{id}
DELETE /api/stash/{id}/resources/{rid}
DELETE /api/tasks/{id}
DELETE /api/tasks/{id}/artifact
DELETE /api/tasks/{id}/queued/{note}
DELETE /api/templates/{id}
DELETE /api/tryouts/{id}`

func TestRouteScopeIsClassifiedAndFailsClosed(t *testing.T) {
	pats := routePatterns(t)
	if len(pats) < 100 {
		t.Fatalf("found only %d routes; the scan is broken", len(pats))
	}
	admin := map[string]bool{}
	for _, p := range pats {
		if scopeRule(p).kind == scopeAdmin {
			admin[p] = true
		}
	}
	// Everything that changes the cluster or reaches secrets must be admin-only.
	for _, p := range []string{
		"POST /api/nodes/{id}/load", "POST /api/nodes/{id}/jobs", "POST /api/models", "DELETE /api/models/{name}",
		"POST /api/releases", "POST /api/controller/update", "POST /api/controller/restart-hold", "POST /api/tls", "POST /api/backup",
		"POST /api/config/import", "GET /api/config/export", "POST /api/storage", "POST /api/spending/cap",
		"GET /api/users", "POST /api/users", "POST /api/users/{id}", "GET /api/audit", "POST /api/placement",
		"POST /api/placement/undo", "POST /api/tokens", "DELETE /api/nodes/{id}", "POST /api/diagnostics",
		"POST /api/schedules/pause", "GET /api/jobs/{id}", "POST /api/runtime/check",
		"GET /api/hf/files", "POST /api/images/models/{id}/install", "POST /api/nodes/{id}/toolchain",
		"POST /api/tasks/{id}/publish", // replaces the stored release, although it sits under a task
	} {
		if !admin[p] && scopeRule(p).kind != scopeAdmin {
			t.Errorf("%s must be admin-only", p)
		}
	}
	// The user-reachable set only changes on purpose.
	var reach []string
	for _, p := range pats {
		if scopeRule(p).kind != scopeAdmin {
			reach = append(reach, p)
		}
	}
	for _, line := range strings.Split(userReachable, "\n") {
		if line == "" {
			continue
		}
		found := false
		for _, p := range reach {
			if p == line {
				found = true
			}
		}
		if !found {
			t.Errorf("expected user-reachable route is gone or became admin-only: %s", line)
		}
	}
	// Every owned route is under a resource the gate can look up.
	for _, p := range reach {
		if s := scopeRule(p); s.kind == scopeOwned {
			if !strings.Contains(p, "/{id}") {
				t.Errorf("owned route without {id}: %s", p)
			}
		}
	}
	t.Logf("%d routes, %d reachable by a plain user", len(pats), len(reach))
}

// A second person must never see or touch the first person's things: every kind of item, through the real router.
func TestUsersCannotReachEachOthersItems(t *testing.T) {
	c := authTestController(t)
	c.tasks = map[string]*Task{"tA": {ID: "tA", Owner: adminID, Prompt: "secret plan"}, "tB": {ID: "tB", Owner: "uB", Prompt: "mine"}}
	c.chats = map[string]*Chat{"cA": {ID: "cA", Owner: adminID, Title: "A chat"}, "cB": {ID: "cB", Owner: "uB", Title: "B chat"}}
	c.projects = map[string]*Project{"pA": {ID: "pA", Owner: "", Name: "A proj"}, "pB": {ID: "pB", Owner: "uB", Name: "B proj"}}
	c.templates = []*Template{{ID: "xA", Name: "A tpl"}, {ID: "xB", Owner: "uB", Name: "B tpl"}}
	c.groups = []Group{{ID: "gA", Name: "A group"}, {ID: "gB", Owner: "uB", Name: "B group"}}
	c.users = append(c.users, &User{ID: "uB", Name: "Bea", Role: roleUser, Created: c.users[0].Created, Pw: adminRecord{Algo: "pbkdf2-sha256", Iter: 1000, Salt: "s", Hash: "h"}})
	c.mem().list = []Memory{{ID: "mA", Text: "A fact"}, {ID: "mB", Owner: "uB", Text: "B fact"}}
	c.sessions[sessionKey("sessB")] = farFuture()
	c.sessMeta[sessionKey("sessB")] = sessionMeta{User: "uB"}
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	call := func(method, path string) int {
		r := newReq(method, path)
		if _, pat := mux.Handler(r); !strings.Contains(pat, " /api/") {
			return 404 // not a route at all
		}
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sessB"})
		w := newRec()
		h.ServeHTTP(w, r)
		return w.Code
	}
	// Someone else's item by id: 404 whatever the method.
	for _, p := range []string{"/api/tasks/tA", "/api/tasks/tA/events", "/api/tasks/tA/file", "/api/tasks/tA/download", "/api/chats/cA",
		"/api/chats/cA/events", "/api/projects/pA", "/api/projects/pA/overview", "/api/projects/pA/artifacts", "/api/templates/xA/status", "/api/groups/gA",
		"/api/memory/mA"} {
		for _, m := range []string{"GET", "POST", "DELETE"} {
			if code := call(m, p); code != 404 && code != 405 {
				t.Errorf("%s %s by another user: %d, want 404", m, p, code)
			}
		}
	}
	// Their own item gets past the gate (the handler may answer anything but the gate's 404/403).
	for _, p := range []string{"/api/tasks/tB", "/api/chats/cB", "/api/projects/pB"} {
		if code := call("GET", p); code == 403 {
			t.Errorf("GET %s by its owner: %d", p, code)
		}
	}
	// Cluster controls are closed.
	for _, c2 := range [][2]string{{"POST", "/api/nodes/n1/load"}, {"POST", "/api/models"}, {"GET", "/api/users"}, {"POST", "/api/tls"},
		{"POST", "/api/backup"}, {"POST", "/api/releases"}, {"GET", "/api/audit"}, {"POST", "/api/placement"}, {"POST", "/api/nodes/update"}, {"GET", "/api/nodes/n1/events"}} {
		if code := call(c2[0], c2[1]); code != 403 {
			t.Errorf("%s %s by a user: %d, want 403", c2[0], c2[1], code)
		}
	}
}

// Publishing a task's build outputs replaces the stored Outpost release, so a plain user is refused even on a task
// of their own, through the real router and in the handler itself.
func TestPublishReleaseIsAdminOnly(t *testing.T) {
	c := authTestController(t)
	c.tasks = map[string]*Task{"tB": {ID: "tB", Owner: "uB", Prompt: "mine", Artifacts: []Artifact{{Path: "outpost-linux-amd64"}}}}
	c.users = append(c.users, &User{ID: "uB", Name: "Bea", Role: roleUser, Created: c.users[0].Created, Pw: adminRecord{Algo: "pbkdf2-sha256", Iter: 1000, Salt: "s", Hash: "h"}})
	c.sessions[sessionKey("sessB")] = farFuture()
	c.sessMeta[sessionKey("sessB")] = sessionMeta{User: "uB"}
	h := c.scopeGate(c.controllerRoutes())
	req := newReq("POST", "/api/tasks/tB/publish")
	req.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sessB"})
	rec := newRec()
	h.ServeHTTP(rec, req)
	if rec.Code != 403 {
		t.Fatalf("plain user publishing a release through the gate: %d %s, want 403", rec.Code, rec.Body)
	}
	// The handler refuses by itself too.
	req = newReq("POST", "/api/tasks/tB/publish")
	c.withUser(req, c.users[len(c.users)-1])
	rec = newRec()
	c.handlePublishArtifacts(rec, req)
	if rec.Code != 403 {
		t.Fatalf("handler let a plain user publish: %d %s", rec.Code, rec.Body)
	}
	if len(c.releases) != 0 {
		t.Fatalf("a release was stored: %v", c.releases)
	}
}
