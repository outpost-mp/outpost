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
	seen := map[string]bool{"GET " + oauthCallbackPath: true} // registered with a built string, which the pattern below cannot see
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") {
			continue
		}
		b, _ := os.ReadFile(f)
		if strings.HasPrefix(string(b), "//go:build e2e\n") {
			continue // routes of test builds only (drill_e2e.go): no shipped program has them
		}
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

// userRoutesFile is the complete list of /api routes a plain user may call: the ones open to every
// signed-in person and the ones under an item of their own (checked by owner). scopeRule opens a new
// route under an owned item (/api/tasks/{id}/anything) to every plain user the moment it is
// registered, so the list is compared both ways: a new reachable route fails the test until
// someone adds its line on purpose, which makes it a visible choice in review (GE-1).
const userRoutesFile = "testdata/user_routes.txt"

func userReachable(t *testing.T) map[string]bool {
	t.Helper()
	b, err := os.ReadFile(userRoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, line := range strings.Split(string(b), "\n") {
		if line = strings.TrimSpace(line); line != "" && !strings.HasPrefix(line, "#") {
			out[line] = true
		}
	}
	return out
}

// routeScopeDrift compares the routes a plain user can reach with the list kept for review.
func routeScopeDrift(reach []string, listed map[string]bool) (unlisted, gone []string) {
	is := map[string]bool{}
	for _, p := range reach {
		is[p] = true
		if !listed[p] {
			unlisted = append(unlisted, p)
		}
	}
	for p := range listed {
		if !is[p] {
			gone = append(gone, p)
		}
	}
	sort.Strings(unlisted)
	sort.Strings(gone)
	return unlisted, gone
}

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
		if !admin[p] {
			// An unknown pattern is admin-only by default, so a route that was renamed would pass unseen.
			t.Errorf("%s must be a registered, admin-only route (renamed or removed? update this list)", p)
		}
	}
	// The user-reachable set only changes on purpose, in either direction.
	var reach []string
	for _, p := range pats {
		if scopeRule(p).kind != scopeAdmin {
			reach = append(reach, p)
		}
	}
	unlisted, gone := routeScopeDrift(reach, userReachable(t))
	for _, p := range unlisted {
		t.Errorf("a plain user can call %s, which is not in %s: make it admin-only (adminOwned in userdata.go), or add the line once you have checked that it only reads or changes the caller's own things", p, userRoutesFile)
	}
	for _, p := range gone {
		t.Errorf("%s lists %s, which is gone or became admin-only: remove the line if that was meant", userRoutesFile, p)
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
	c.stashAll()["st_a"], c.stashAll()["st_b"] = &Stash{ID: "st_a", Name: "A stash"}, &Stash{ID: "st_b", Owner: "uB", Name: "B stash"}
	c.loadGens()
	c.gens.recs["iA"], c.gens.recs["iB"] = &GenRec{ID: "iA"}, &GenRec{ID: "iB", Owner: "uB"}
	c.loadCad()
	c.cad.recs["dA"], c.cad.recs["dB"] = &CadRec{ID: "dA"}, &CadRec{ID: "dB", Owner: "uB"}
	c.sessions[sessionKey("sessB")] = farFuture()
	c.sessMeta[sessionKey("sessB")] = sessionMeta{User: "uB"}
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	call := func(method, path string) int {
		r := newReq(method, path)
		if _, pat := mux.Handler(r); !strings.Contains(pat, " /api/") {
			return 0 // not a route at all
		}
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sessB"})
		w := newRec()
		h.ServeHTTP(w, r)
		return w.Code
	}
	// Someone else's item by id: 404 whatever the method.
	for _, p := range []string{"/api/tasks/tA", "/api/tasks/tA/events", "/api/tasks/tA/file", "/api/tasks/tA/download", "/api/chats/cA",
		"/api/chats/cA/events", "/api/projects/pA", "/api/projects/pA/overview", "/api/projects/pA/artifacts", "/api/templates/xA/status", "/api/groups/gA",
		"/api/memory/mA", "/api/stash/st_a", "/api/images/iA", "/api/cad/dA"} {
		known := false
		for _, m := range []string{"GET", "POST", "DELETE"} {
			code := call(m, p)
			if code == 0 {
				continue // this path has no such method
			}
			known = true
			if code != 404 && code != 405 {
				t.Errorf("%s %s by another user: %d, want 404", m, p, code)
			}
		}
		if !known {
			t.Errorf("%s is no route at all; fix this list", p)
		}
	}
	// Their own item gets past the gate, which answers 404 for someone else's.
	for _, p := range []string{"/api/tasks/tB", "/api/chats/cB", "/api/projects/pB/overview", "/api/stash/st_b", "/api/images/iB", "/api/cad/dB"} {
		if code := call("GET", p); code != 200 {
			t.Errorf("GET %s by its owner: %d, want 200", p, code)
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
