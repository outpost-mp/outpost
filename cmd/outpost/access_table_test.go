package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strings"
	"testing"
	"time"
)

// The access table: testdata/access_routes.txt says who may call each route, and this test holds the code to it.
// It reads the routes from the router itself (not from the source text, which misses routes whose pattern is put
// together at run time), so a route cannot be registered without a line, and it calls every route as every kind
// of caller. docs/access.md is the same thing in sentences.

const accessRoutesFile = "testdata/access_routes.txt"

// muxPatterns lists every pattern registered on the router. net/http has no call for that, so this reads the
// router's own index; if a Go release changes it, the test says so and this function is the one place to mend.
func muxPatterns(t *testing.T, mux *http.ServeMux) []string {
	t.Helper()
	seen := map[string]bool{}
	add := func(v reflect.Value) {
		for i := 0; i < v.Len(); i++ {
			seen[v.Index(i).Elem().FieldByName("str").String()] = true
		}
	}
	idx := reflect.ValueOf(mux).Elem().FieldByName("index")
	if !idx.IsValid() || !idx.FieldByName("segments").IsValid() || !idx.FieldByName("multis").IsValid() {
		t.Fatal("net/http's ServeMux is built differently in this Go release: mend muxPatterns in access_table_test.go")
	}
	for it := idx.FieldByName("segments").MapRange(); it.Next(); {
		add(it.Value())
	}
	add(idx.FieldByName("multis"))
	var out []string
	for p := range seen {
		if !strings.HasPrefix(p, "OPTIONS ") { // CORS preflights: they answer with headers only
			out = append(out, p)
		}
	}
	sort.Strings(out)
	return out
}

// accessRule is one line of the table.
type accessRule struct {
	base    string // public, link, node, api, api-images, mcp, account, admin, own, project
	kind    string // own: the kind of item
	level   string // project: use, edit or owner
	session bool   // a browser session only
	run     bool   // also a saved-task token
	need    string // own:task in a project: edit or owner on top
	lost    bool   // still allowed when the project is lost
}

func parseAccessRule(s string) (accessRule, bool) {
	var ru accessRule
	s, ru.session = strings.CutSuffix(s, "/session")
	parts := strings.Split(s, ",")
	for _, mod := range parts[1:] {
		switch mod {
		case "edit", "owner":
			ru.need = mod
		case "lost":
			ru.lost = true
		default:
			return ru, false
		}
	}
	head := parts[0]
	head, ru.run = strings.CutSuffix(head, "+run")
	base, arg, has := strings.Cut(head, ":")
	ru.base = base
	switch base {
	case "public", "link", "node", "api", "api-images", "mcp", "account", "admin":
		return ru, !has && ru.need == "" && !ru.lost && !ru.run && (!ru.session || base == "account" || base == "admin")
	case "own":
		ru.kind = arg
		ok := map[string]bool{"task": true, "chat": true, "template": true, "stash": true, "gen": true, "cad": true, "group": true, "memory": true, "skill": true}[arg]
		return ru, ok && ((ru.need == "" && !ru.lost) || arg == "task" || arg == "chat")
	case "project":
		ru.level = arg
		return ru, (arg == "use" || arg == "edit" || arg == "owner") && ru.need == "" && !ru.lost && !ru.run
	}
	return ru, false
}

func readAccessTable(t *testing.T) map[string]accessRule {
	t.Helper()
	b, err := os.ReadFile(accessRoutesFile)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]accessRule{}
	for n, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		f := strings.Fields(line)
		if len(f) == 0 {
			continue
		}
		if len(f) != 3 {
			t.Fatalf("%s line %d: want a rule, a method and a path", accessRoutesFile, n+1)
		}
		ru, ok := parseAccessRule(f[0])
		if !ok {
			t.Fatalf("%s line %d: no such rule %q (the rules are listed at the top of the file)", accessRoutesFile, n+1, f[0])
		}
		pat := f[1] + " " + f[2]
		if _, dup := out[pat]; dup {
			t.Fatalf("%s line %d: %s is listed twice", accessRoutesFile, n+1, pat)
		}
		out[pat] = ru
	}
	return out
}

// What a caller gets from a route.
const (
	getsIn   = "in"   // let in by the sign-in wrapper and the gate
	gets401  = "401"  // nobody
	gets403  = "403"  // known, and refused
	gets404  = "404"  // the same answer as for an id nobody has
	getsDeny = "deny" // 401 or 403
)

// accessCaller is one kind of caller. item says whose task or conversation it uses on own:task and own:chat
// routes: its own one in the shared project for the people the project is (or was) shared with, else the owner's.
type accessCaller struct {
	name    string
	cookie  string
	bearer  string
	user    string // account id; "" for none
	admin   bool
	token   string // "", "full", "chat", "images", "mcp", "run"
	member  string // "", "use", "edit", "lost": people of the shared project
	off     bool   // a switched-off account
	node    bool
	isOwner bool // the plain account that owns every item of the fixture
}

func accessCallers() []accessCaller {
	cs := []accessCaller{
		{name: "signed out"},
		{name: "switched-off account (old cookie)", cookie: "s-off", user: "uOff", off: true},
		{name: "switched-off account (old Full access token)", bearer: "k-off", user: "uOff", off: true, token: "full"},
		{name: "admin", cookie: "s-admin", user: adminID, admin: true},
		{name: "admin's Full access token", bearer: "k-admin", user: adminID, admin: true, token: "full"},
		{name: "admin's Full access token that may approve held plans", bearer: "k-admin-held", user: adminID, admin: true, token: "full"},
		{name: "owner (ordinary account)", cookie: "s-owner", user: "uOwner", isOwner: true},
		{name: "owner's Full access token", bearer: "k-owner", user: "uOwner", isOwner: true, token: "full"},
		{name: "another ordinary account", cookie: "s-str", user: "uStr"},
		{name: "project member, Can use", cookie: "s-use", user: "uUse", member: "use"},
		{name: "project member, Can edit", cookie: "s-edit", user: "uEdit", member: "edit"},
		{name: "removed project member", cookie: "s-lost", user: "uLost", member: "lost"},
		{name: "a node", bearer: "nodekey", node: true},
	}
	for _, sc := range []string{"chat", "images", "mcp", "run"} {
		cs = append(cs, accessCaller{name: "admin's " + sc + " token", bearer: "k-admin-" + sc, user: adminID, admin: true, token: sc})
		cs = append(cs, accessCaller{name: "owner's " + sc + " token", bearer: "k-owner-" + sc, user: "uOwner", isOwner: true, token: sc})
	}
	return cs
}

// wants is what the rule gives the caller.
func (ru accessRule) wants(c accessCaller, api bool) string {
	if c.node {
		if ru.base == "node" {
			return getsIn
		}
		if api || ru.base == "api" {
			return gets401
		}
		return getsDeny
	}
	limited := c.token != "" && c.token != "full"
	switch ru.base {
	case "node":
		return getsDeny
	case "api", "api-images":
		switch {
		case c.user == "" || c.off:
			return gets401
		case c.token == "" || c.token == "full" || c.token == "images" || (c.token == "chat" && ru.base == "api"):
			return getsIn
		case ru.base == "api":
			return gets401
		}
		return getsDeny
	case "mcp":
		switch {
		case c.user == "":
			return gets401
		case c.off:
			return getsDeny
		case limited && c.token != "mcp":
			return gets401
		case !c.admin:
			return gets403
		}
		return getsIn
	}
	// Everything else is under the gate: the web UI's own API.
	if c.user == "" || c.off || (limited && !(ru.run && c.token == "run")) {
		return gets401
	}
	denySession := func(in string) string {
		if ru.session && c.token != "" {
			return gets401
		}
		return in
	}
	switch ru.base {
	case "account":
		return denySession(getsIn)
	case "admin":
		if !c.admin {
			return gets403
		}
		return denySession(getsIn)
	case "own":
		if c.admin {
			return denySession(getsIn)
		}
		if ru.kind == "task" || ru.kind == "chat" {
			switch c.member {
			case "lost":
				if ru.lost {
					return denySession(getsIn)
				}
				return gets403
			case "use", "edit":
				if accessRank[c.member] < accessRank[ru.need] {
					return gets403
				}
				return denySession(getsIn)
			}
		}
		if c.isOwner {
			return denySession(getsIn)
		}
		return gets404
	case "project":
		switch {
		case c.admin, c.isOwner:
			return denySession(getsIn)
		case c.member == "use" || c.member == "edit":
			if accessRank[c.member] < accessRank[ru.level] {
				return gets403
			}
			return denySession(getsIn)
		}
		return gets404
	}
	return ""
}

// accessFixture is a controller with every kind of caller and one of every kind of item, all owned by the
// ordinary account uOwner. Project pS is uOwner's and shared with uUse (Can use) and uEdit (Can edit); uLost
// was removed from it. Each of those three has a task and a conversation of their own in pS.
func accessFixture(t *testing.T) *Controller {
	t.Helper()
	c := authTestController(t)
	retireTasksAtCleanup(t, c)
	pw := adminRecord{Algo: "pbkdf2-sha256", Iter: 1000, Salt: "s", Hash: "h"}
	for _, id := range []string{"uOwner", "uStr", "uUse", "uEdit", "uLost", "uOff"} {
		c.users = append(c.users, &User{ID: id, Name: "Name " + id, Role: roleUser, Created: c.users[0].Created, Pw: pw, Disabled: id == "uOff"})
	}
	for s, u := range map[string]string{"s-admin": adminID, "s-owner": "uOwner", "s-str": "uStr", "s-use": "uUse", "s-edit": "uEdit", "s-lost": "uLost", "s-off": "uOff"} {
		c.sessions[sessionKey(s)] = farFuture()
		c.sessMeta[sessionKey(s)] = sessionMeta{User: u}
	}
	tok := func(secret, owner, scope string) {
		c.apiTokens = append(c.apiTokens, apiToken{ID: "id-" + secret, Name: secret, Hash: hashAPIToken(secret), Scope: scope, Owner: owner, Created: time.Now(), ApproveHeld: secret == "k-admin-held"})
	}
	tok("k-admin", adminID, "")
	tok("k-admin-held", adminID, "")
	tok("k-owner", "uOwner", "")
	tok("k-off", "uOff", "") // switching an account off removes its tokens; this one stands for one that was missed
	for _, sc := range []string{"chat", "images", "mcp", "run"} {
		tok("k-admin-"+sc, adminID, sc)
		tok("k-owner-"+sc, "uOwner", sc)
	}
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "n1", KeyHash: hashSecret("node", "nodekey")}}
	c.projects = map[string]*Project{"pS": {ID: "pS", Owner: "uOwner", Name: "Shared", dir: filepath.Join(c.projectsDir(), "pS"), slot: make(chan struct{}, 1),
		Members: []ProjectMember{{UserID: "uUse", Role: shareUse}, {UserID: "uEdit", Role: shareEdit}}}}
	os.MkdirAll(filepath.Join(c.projectsDir(), "pS", "repo"), 0o755)
	c.tasks = map[string]*Task{"tO": {ID: "tO", Owner: "uOwner", Prompt: "the owner's"}}
	c.chats = map[string]*Chat{"cO": {ID: "cO", Owner: "uOwner", Title: "the owner's"}}
	for _, m := range []string{"Use", "Edit", "Lost"} {
		c.tasks["t"+m] = &Task{ID: "t" + m, Owner: "u" + m, ProjectID: "pS", Prompt: "a member's"}
		c.chats["c"+m] = &Chat{ID: "c" + m, Owner: "u" + m, ProjectID: "pS", Title: "a member's"}
	}
	c.templates = []*Template{{ID: "xO", Owner: "uOwner", Name: "saved", Headless: true}}
	c.groups = []Group{{ID: "gO", Owner: "uOwner", Name: "group"}}
	c.mem().list = []Memory{{ID: "mO", Owner: "uOwner", Text: "a fact"}}
	c.stashAll()["st_o"] = &Stash{ID: "st_o", Owner: "uOwner", Name: "files"}
	c.loadGens()
	c.gens.recs["iO"] = &GenRec{ID: "iO", Owner: "uOwner"}
	c.gens.settings.APIEnabled = true
	c.loadCad()
	c.cad.recs["dO"] = &CadRec{ID: "dO", Owner: "uOwner"}
	s := c.skillDB()
	s.mu.Lock()
	s.list = append(s.list, &Skill{ID: "skO", Owner: "uOwner", Name: "private-skill"})
	s.mu.Unlock()
	return c
}

var accessOwnIDs = map[string]string{"task": "tO", "chat": "cO", "template": "xO", "stash": "st_o", "gen": "iO", "cad": "dO", "group": "gO", "memory": "mO", "skill": "skO"}

var accessWildcard = regexp.MustCompile(`\{[^}]*\}`)

// accessPath fills the pattern's wildcards: {id} with the item the rule and the caller call for, the rest with "x".
func accessPath(pat string, ru accessRule, c accessCaller, madeUp bool) (method, path string) {
	method, path, _ = strings.Cut(pat, " ")
	id := "x"
	switch ru.base {
	case "own":
		id = accessOwnIDs[ru.kind]
		if (ru.kind == "task" || ru.kind == "chat") && c.member != "" {
			id = map[string]string{"task": "t", "chat": "c"}[ru.kind] + strings.ToUpper(c.member[:1]) + c.member[1:]
		}
	case "project":
		id = "pS"
	}
	if madeUp {
		id = "nobody-has-this-id"
	}
	path = strings.Replace(path, "{id}", id, 1)
	path = strings.ReplaceAll(path, "{$}", "")
	return method, accessWildcard.ReplaceAllString(path, "x")
}

func TestAccessTable(t *testing.T) {
	c := accessFixture(t)
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	table := readAccessTable(t)
	pats := muxPatterns(t, mux)
	if len(pats) < 300 {
		t.Fatalf("found only %d routes; muxPatterns is broken", len(pats))
	}
	// Every route has a line, and every line a route.
	is := map[string]bool{}
	for _, p := range pats {
		is[p] = true
		if _, ok := table[p]; !ok {
			t.Errorf("%s has no line in %s: add one that says who may call it (the rules are at the top of the file)", p, accessRoutesFile)
		}
	}
	for p := range table {
		if !is[p] {
			t.Errorf("%s lists %s, which is not a route any more: remove the line", accessRoutesFile, p)
		}
	}
	// The source-text scan the older tests use must not know a route the router does not.
	for _, p := range routePatterns(t) {
		if !is[p] {
			t.Errorf("%s is in the source but not on the router; is muxPatterns missing routes?", p)
		}
	}
	if t.Failed() {
		return
	}
	const admittedCode = 299 // no handler answers with it
	admit := func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(admittedCode) }
	call := func(method, path string, cl accessCaller, probe bool) (int, string) {
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.RemoteAddr = "192.0.2.7:1"
		if cl.cookie != "" {
			r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cl.cookie})
		}
		if cl.bearer != "" {
			r.Header.Set("Authorization", "Bearer "+cl.bearer)
		}
		ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second) // a stream that lets a caller in by mistake must not hang the test
		defer cancel()
		r = r.WithContext(ctx)
		c.admitHook = nil
		if probe {
			c.admitHook = admit
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		c.admitHook = nil
		return w.Code, w.Body.String()
	}
	checked := 0
	for _, pat := range pats {
		ru := table[pat]
		api := strings.Contains(pat, " /api/")
		if ru.base == "public" {
			continue // nothing to hold it to: it answers anyone
		}
		if ru.base == "link" {
			// A wrong code gets nothing, signed in or not.
			for _, cl := range accessCallers() {
				if cl.off || cl.node || cl.token != "" {
					continue
				}
				method, path := accessPath(pat, ru, cl, false)
				if code, body := call(method, path+"?token=x&code=x&state=x", cl, false); code < 300 {
					t.Errorf("%s with a made-up code, as %s: %d %s; a wrong code must get nothing", pat, cl.name, code, clip(body, 120))
				}
				checked++
			}
			continue
		}
		for _, cl := range accessCallers() {
			want := ru.wants(cl, api)
			if want == "" {
				t.Fatalf("%s: no expectation for %s", pat, cl.name)
			}
			method, path := accessPath(pat, ru, cl, false)
			if want == getsIn {
				if ru.base == "node" { // the node's key is checked by the handler itself
					if code, body := call(method, path, cl, false); code == 401 || code == 403 {
						t.Errorf("%s as %s: %d %s; the table says a node may", pat, cl.name, code, clip(body, 120))
					}
					checked++
					continue
				}
				if code, body := call(method, path, cl, true); code != admittedCode {
					t.Errorf("%s as %s: refused with %d %s; the table says this caller may (rule %q)", pat, cl.name, code, clip(body, 120), ruleText(ru))
				}
				checked++
				continue
			}
			code, body := call(method, path, cl, false)
			checked++
			ok := map[string]bool{gets401: code == 401, gets403: code == 403, gets404: code == 404, getsDeny: code == 401 || code == 403}[want]
			if !ok {
				t.Errorf("%s as %s: %d %s; the table says %s (rule %q)", pat, cl.name, code, clip(body, 120), want, ruleText(ru))
				continue
			}
			if want == gets404 {
				// Somebody else's item must read exactly like an id nobody has, or the answer tells which ids exist.
				m2, p2 := accessPath(pat, ru, cl, true)
				if code2, body2 := call(m2, p2, cl, false); code2 != code || body2 != body {
					t.Errorf("%s as %s: somebody else's item answers %d %s, an id nobody has %d %s; they must be the same", pat, cl.name, code, clip(body, 120), code2, clip(body2, 120))
				}
			}
		}
	}
	t.Logf("%d routes, %d calls", len(pats), checked)
}

func ruleText(ru accessRule) string {
	s := ru.base
	if ru.kind != "" {
		s += ":" + ru.kind
	}
	if ru.level != "" {
		s += ":" + ru.level
	}
	if ru.run {
		s += "+run"
	}
	if ru.need != "" {
		s += "," + ru.need
	}
	if ru.lost {
		s += ",lost"
	}
	if ru.session {
		s += "/session"
	}
	return s
}

// The gate's own lists and the table say the same thing: what a route under a task or conversation takes of its
// project, and which routes stay when the project is lost.
func TestAccessTableMatchesTheGateLists(t *testing.T) {
	table := readAccessTable(t)
	for pat, ru := range table {
		if ru.base == "own" && (ru.kind == "task" || ru.kind == "chat") {
			if itemRouteNeeds[pat] != ru.need {
				t.Errorf("%s: the table says %q of the project, itemRouteNeeds says %q", pat, ru.need, itemRouteNeeds[pat])
			}
			if lostAllowed[pat] != ru.lost {
				t.Errorf("%s: the table says lost=%v, lostAllowed says %v", pat, ru.lost, lostAllowed[pat])
			}
		}
		if ru.base == "project" {
			need := projectRouteNeeds[pat]
			if need == "" {
				need = "owner"
			}
			if need != ru.level {
				t.Errorf("%s: the table says %q, projectRouteNeeds says %q", pat, ru.level, need)
			}
		}
		// The list of what an ordinary account can reach (user_routes.txt) is the same set as the table's
		// account, own and project lines.
		if strings.Contains(pat, " /api/") && ru.base != "public" && ru.base != "link" {
			reach := ru.base == "account" || ru.base == "own" || ru.base == "project"
			if got := scopeRule(pat).kind != scopeAdmin; got != reach {
				t.Errorf("%s: the table's rule is %q, but scopeRule says an ordinary account can reach it: %v", pat, ruleText(ru), got)
			}
		}
	}
	for pat := range itemRouteNeeds {
		if _, ok := table[pat]; !ok {
			t.Errorf("itemRouteNeeds names %s, which is no route", pat)
		}
	}
	for pat := range lostAllowed {
		if _, ok := table[pat]; !ok {
			t.Errorf("lostAllowed names %s, which is no route", pat)
		}
	}
}
