package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for sign-in, sessions, tokens and accounts that mutation testing (testing/mutate) showed were
// missing: each one fails when a check named in it is taken out of the code.

// accountsRig is a controller with an admin and two plain users (Bea, id uB; Cal, id uC), everyone signed in
// (cookies "sA", "sB", "sC"), behind the real routes and the real gate.
type accountsRig struct {
	c *Controller
	h http.Handler
}

func quickPw(pw string) adminRecord {
	return adminRecord{Algo: "pbkdf2-sha256", Iter: 10, Salt: "salt", Hash: hashPassword(pw, "salt", 10)}
}

func newAccountsRig(t *testing.T) *accountsRig {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{}}
	at := time.Now().Add(-time.Hour)
	c.users = []*User{
		{ID: adminID, Name: "admin", Role: roleAdmin, Created: at, Pw: quickPw("admin password")},
		{ID: "uB", Name: "Bea", Role: roleUser, Created: at.Add(time.Minute), Pw: quickPw("beas password")},
		{ID: "uC", Name: "Cal", Role: roleUser, Created: at.Add(2 * time.Minute), Pw: quickPw("cals password")},
	}
	rig := &accountsRig{c: c, h: c.scopeGate(c.controllerRoutes())}
	rig.signIn("sA", "") // saved before 1.0.0: no owner means the admin
	rig.signIn("sB", "uB")
	rig.signIn("sC", "uC")
	return rig
}

func (g *accountsRig) signIn(cookie, user string) {
	g.c.sessions[sessionKey(cookie)] = time.Now().Add(time.Hour)
	g.c.sessMeta[sessionKey(cookie)] = sessionMeta{User: user, Created: time.Now()}
}

func (g *accountsRig) call(method, path, body, cookie string) *httptest.ResponseRecorder {
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	r.RemoteAddr = "192.0.2.5:1"
	if tok, ok := strings.CutPrefix(cookie, "bearer "); ok {
		r.Header.Set("Authorization", "Bearer "+tok)
	} else if cookie != "" {
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cookie})
	}
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	return w
}

// live is which of the rig's cookies still sign in.
func (g *accountsRig) live() string {
	var out []string
	for _, s := range []string{"sA", "sB", "sB2", "sC"} {
		if g.call("GET", "/api/me", "", s).Code == 200 {
			out = append(out, s)
		}
	}
	return strings.Join(out, " ")
}

// savedSessions is how many sessions a restarted controller would find.
func (g *accountsRig) savedSessions(t *testing.T) int {
	t.Helper()
	c := sessionTestController(g.c.dataDir)
	c.loadSessions()
	return len(c.sessions)
}

func auditText(c *Controller) string {
	b, _ := os.ReadFile(filepath.Join(c.dataDir, "audit.log"))
	return string(b)
}

func TestSessionsListShowsOnlyOwnLiveNewestFirst(t *testing.T) {
	g := newAccountsRig(t)
	now := time.Now()
	for i, name := range []string{"old", "new", "mid"} {
		k := sessionKey("b" + name)
		g.c.sessions[k] = now.Add(time.Hour)
		g.c.sessMeta[k] = sessionMeta{User: "uB", UA: name, Created: now.Add([]time.Duration{-3, 1, -1}[i] * time.Hour)}
	}
	gone := sessionKey("bgone")
	g.c.sessions[gone], g.c.sessMeta[gone] = now.Add(-time.Second), sessionMeta{User: "uB", UA: "gone"}
	delete(g.c.sessions, sessionKey("sB"))
	delete(g.c.sessMeta, sessionKey("sB"))
	var list []struct {
		ID      string
		UA      string
		Current bool
	}
	if err := json.Unmarshal(g.call("GET", "/api/sessions", "", "bnew").Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range list {
		got = append(got, fmt.Sprint(s.UA, s.Current))
	}
	if want := []string{"newtrue", "midfalse", "oldfalse"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Bea sees %v, want only her own live sessions, newest first: %v", got, want)
	}
}

func TestRevokeSessionOnlyThatOneAndOnlyOwn(t *testing.T) {
	g := newAccountsRig(t)
	g.signIn("sB2", "uB")
	if w := g.call("DELETE", "/api/sessions/"+sessionID(sessionKey("sC")), "", "sB"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if got := g.live(); got != "sA sB sB2 sC" {
		t.Fatalf("Bea ended somebody else's session: still signed in: %s", got)
	}
	if w := g.call("DELETE", "/api/sessions/"+sessionID(sessionKey("sB2")), "", "sB"); w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := g.live(); got != "sA sB sC" {
		t.Fatalf("after ending one of her two sessions: %s", got)
	}
	if n := g.savedSessions(t); n != 3 || len(g.c.sessMeta) != 3 {
		t.Fatalf("%d sessions on disk and %d records in memory, want 3: an ended session would come back after a restart", n, len(g.c.sessMeta))
	}
}

func TestLogoutEverywhereLeavesOthersSignedIn(t *testing.T) {
	g := newAccountsRig(t)
	g.signIn("sB2", "uB")
	w := g.call("POST", "/api/sessions/logout-all", "", "sB")
	if ck := w.Result().Cookies(); w.Code != 200 || len(ck) != 1 || ck[0].MaxAge >= 0 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %v %s: the browser's cookie should be cleared", w.Code, ck, w.Body)
	}
	if got := g.live(); got != "sA sC" {
		t.Fatalf("still signed in: %s, want everyone but Bea", got)
	}
	if n := g.savedSessions(t); n != 2 || len(g.c.sessMeta) != 2 {
		t.Fatalf("%d sessions on disk, %d records in memory, want 2", n, len(g.c.sessMeta))
	}
}

func TestLogoutEndsThisSession(t *testing.T) {
	g := newAccountsRig(t)
	w := g.call("POST", "/api/logout", "", "sB")
	if ck := w.Result().Cookies(); w.Code != 200 || len(ck) != 1 || ck[0].MaxAge >= 0 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %v %s", w.Code, ck, w.Body)
	}
	if got := g.live(); got != "sA sC" || len(g.c.sessMeta) != 2 {
		t.Fatalf("still signed in: %s (%d records)", got, len(g.c.sessMeta))
	}
	if n := g.savedSessions(t); n != 2 {
		t.Fatalf("%d sessions on disk, want 2", n)
	}
	before, err := os.Stat(g.c.sessionsPath())
	if err != nil {
		t.Fatal(err)
	}
	if w := g.call("POST", "/api/logout", "", ""); w.Code != 200 {
		t.Fatalf("signing out without a session: %d", w.Code)
	}
	if after, err := os.Stat(g.c.sessionsPath()); err != nil || !os.SameFile(before, after) {
		t.Fatal("a sign-out without a session rewrote sessions.json: anyone could make the controller write to disk")
	}
}

func TestSweepSavesOnlyWhenASessionEnded(t *testing.T) {
	g := newAccountsRig(t)
	c, now := g.c, time.Now()
	c.loginFails = map[string][]time.Time{
		"none":  {},
		"edge":  {now.Add(-lockoutWindow)},
		"fresh": {now.Add(-lockoutWindow), now.Add(-lockoutWindow + time.Second)},
	}
	c.sweepAuthLocked(now)
	if _, err := os.Stat(c.sessionsPath()); err == nil {
		t.Error("sessions.json written although nothing changed")
	}
	if len(c.loginFails) != 1 || c.loginFails["fresh"] == nil {
		t.Errorf("failures kept: %v, want only the fresh one", c.loginFails)
	}
	c.sessions[sessionKey("sB")] = now.Add(-time.Second)
	c.sweepAuthLocked(now)
	if n := g.savedSessions(t); n != 2 || len(c.sessions) != 2 || len(c.sessMeta) != 2 {
		t.Errorf("%d sessions on disk, %d in memory, %d records, want 2", n, len(c.sessions), len(c.sessMeta))
	}
}

func TestSignInRecordKeepsWhoAndClipsTheBrowser(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), sessions: map[sessKey]time.Time{}} // no records yet: must not panic
	for n, want := range map[int]int{199: 199, 200: 200, 5000: 200} {
		r := httptest.NewRequest("POST", "/", nil)
		r.RemoteAddr = "192.0.2.7:99"
		r.Header.Set("User-Agent", strings.Repeat("x", n))
		m := c.sessMeta[sessionKey(c.newSessionLocked(r, "uB"))]
		if len(m.UA) != want || m.IP != "192.0.2.7" || m.User != "uB" {
			t.Errorf("browser text of %d kept as %d (want %d), ip %q, user %q", n, len(m.UA), want, m.IP, m.User)
		}
	}
	r := httptest.NewRequest("GET", "/", nil)
	r.RemoteAddr = "odd-address"
	if ip := clientIP(r); ip != "odd-address" {
		t.Errorf("an address without a port became %q: every such client would share one lockout count", ip)
	}
}

// The address as a whole locks at lockoutAddrFails, and not one sooner, whatever the names.
func TestAddressLocksAfterItsOwnLimit(t *testing.T) {
	g := newAccountsRig(t)
	now := time.Now()
	fill := func(key string, n int) {
		g.c.loginFails = map[string][]time.Time{}
		for range n {
			g.c.loginFails[key] = append(g.c.loginFails[key], now.Add(-time.Minute))
		}
	}
	good := `{"name":"Bea","password":"beas password"}`
	fill("192.0.2.5", lockoutAddrFails-1)
	if w := g.call("POST", "/api/login", good, ""); w.Code != 200 {
		t.Fatalf("one short of the limit: %d %s", w.Code, w.Body)
	}
	fill("192.0.2.5", lockoutAddrFails)
	w := g.call("POST", "/api/login", good, "")
	if w.Code != 429 || !strings.Contains(w.Body.String(), "from this address") || w.Header().Get("Retry-After") == "" {
		t.Fatalf("at the limit: %d %s", w.Code, w.Body)
	}
	w = g.call("POST", "/api/password", `{"current":"beas password","new":"another password"}`, "sB")
	if w.Code != 429 {
		t.Fatalf("changing a password from a locked address: %d %s", w.Code, w.Body)
	}
	if n := len(g.c.loginFails["192.0.2.5"]); n != lockoutAddrFails {
		t.Fatalf("a refused sign-in was counted (%d): the lock would never end while someone keeps trying", n)
	}
	// Failures count for lockoutWindow and no longer.
	g.c.loginFails = map[string][]time.Time{}
	for range lockoutAddrFails {
		g.c.loginFails["192.0.2.5"] = append(g.c.loginFails["192.0.2.5"], now.Add(-lockoutWindow-time.Second))
	}
	g.c.loginFails["192.0.2.5"] = append(g.c.loginFails["192.0.2.5"], now)
	if locked, _ := g.c.lockedLocked("192.0.2.5", now); locked || len(g.c.loginFails["192.0.2.5"]) != 1 {
		t.Fatalf("old failures still count: locked %v, %d kept", locked, len(g.c.loginFails["192.0.2.5"]))
	}
	g.c.loginFails["192.0.2.5"] = []time.Time{now.Add(-lockoutWindow)}
	if g.c.lockedLocked("192.0.2.5", now); g.c.loginFails["192.0.2.5"] != nil {
		t.Fatal("a failure exactly as old as the window still counts")
	}
}

func TestLockoutStatusNamesWhatIsLocked(t *testing.T) {
	g := newAccountsRig(t)
	now := time.Now()
	many := func(n int) (out []time.Time) {
		for range n {
			out = append(out, now)
		}
		return
	}
	g.c.loginFails = map[string][]time.Time{
		"192.0.2.9":                many(lockoutAddrFails),
		"192.0.2.9\x00uB":          many(lockoutFails),
		"192.0.2.9\x00":            many(lockoutFails),
		"192.0.2.9\x00uGone":       many(lockoutFails),
		attemptKey("192.0.2.9"):    many(lockoutFails),
		"192.0.2.10\x00" + adminID: many(lockoutFails - 1),
	}
	fails, locked := g.c.lockoutStatus()
	want := []string{"Bea at 192.0.2.9", "everyone at 192.0.2.9", "setup and invite links at 192.0.2.9", "unknown names at 192.0.2.9", "unknown names at 192.0.2.9"}
	if !reflect.DeepEqual(locked, want) {
		t.Errorf("locked %q\nwant %q", locked, want)
	}
	if fails != lockoutAddrFails+lockoutFails { // the address and the setup attempts; a name's failures are in the address count
		t.Errorf("failures %d", fails)
	}
}

func TestSignInAnswersAndRecords(t *testing.T) {
	g := newAccountsRig(t) // loginFails is nil, as on a controller that never saw a failure
	was := g.c.users[1].Pw
	w := g.call("POST", "/api/login", `{"name":" bea ","password":"beas password"}`, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if len(g.c.loginFails) != 0 {
		t.Errorf("a good sign-in left a failure behind: %v", g.c.loginFails)
	}
	if g.c.users[1].LastLogin.IsZero() || g.c.users[1].Pw != was {
		t.Errorf("last sign-in not noted, or a current password hash was replaced: %+v", g.c.users[1])
	}
	// A good sign-in, or a right current password, takes back its own entry under the address, not an earlier failure.
	earlier := time.Now().Add(-time.Minute)
	for path, body := range map[string]string{"login": `{"name":"Bea","password":"beas password"}`, "password": `{"current":"beas password","new":"short"}`} {
		g.c.loginFails = map[string][]time.Time{"192.0.2.5": {earlier}}
		g.call("POST", "/api/"+path, body, "sB")
		if left := g.c.loginFails["192.0.2.5"]; len(left) != 1 || !left[0].Equal(earlier) {
			t.Errorf("%s: failures left %v, want the earlier one", path, left)
		}
	}
	g.c.loginFails = nil
	if w := g.call("POST", "/api/login", `{"name":"Bea","password":"wrong"}`, ""); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	if a := auditText(g.c); !strings.Contains(a, `"action":"login"`) || !strings.Contains(a, `"action":"login.fail"`) {
		t.Errorf("the activity list lacks the sign-in or the failure: %s", a)
	}
	// An invited person has no password yet, and none works, the empty one included.
	g.c.users[2].Pw = adminRecord{}
	for _, pw := range []string{"", "cals password"} {
		if g.c.authenticate("Cal", pw) != nil {
			t.Errorf("signed in without a password being set, using %q", pw)
		}
	}
}

func TestChangePasswordSignsOutOnlyOwnOtherSessions(t *testing.T) {
	g := newAccountsRig(t)
	g.signIn("sB2", "uB")
	for _, bad := range []string{`{`, `{"current":"beas password","new":"short"}`, `{"current":"beas password","new":"` + strings.Repeat("x", 257) + `"}`} {
		if w := g.call("POST", "/api/password", bad, "sB"); w.Code != 400 || w.Body.Len() == 0 {
			t.Errorf("%.60s: %d %s", bad, w.Code, w.Body)
		}
	}
	if got := g.live(); got != "sA sB sB2 sC" {
		t.Fatalf("a refused change signed someone out: %s", got)
	}
	w := g.call("POST", "/api/password", `{"current":"beas password","new":"`+strings.Repeat("x", 256)+`"}`, "sB")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := g.live(); got != "sA sB sC" {
		t.Fatalf("signed in after Bea's change: %s, want this session of hers and everyone else's", got)
	}
	if n := g.savedSessions(t); n != 3 || len(g.c.sessMeta) != 3 {
		t.Errorf("%d sessions on disk, %d records", n, len(g.c.sessMeta))
	}
	if !strings.Contains(auditText(g.c), `"detail":"changed"`) {
		t.Error("not in the activity list")
	}
	// The admin's sessions from before 1.0.0 carry no owner; they are the admin's.
	g.signIn("sB2", "")
	if w := g.call("POST", "/api/password", `{"current":"admin password","new":"12345678"}`, "sA"); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := g.live(); got != "sA sB sC" {
		t.Fatalf("after the admin's change: %s", got)
	}
}

// Tokens: whose they are decides who may see and revoke them, and every change is on disk.
func TestTokensBelongToTheirOwner(t *testing.T) {
	g := newAccountsRig(t)
	saved := func() string {
		c := &Controller{dataDir: g.c.dataDir}
		c.loadAPITokens()
		var ids []string
		for _, x := range c.apiTokens {
			ids = append(ids, x.ID)
		}
		return strings.Join(ids, " ")
	}
	g.c.apiTokens = []apiToken{{ID: "old"}, {ID: "a", Owner: adminID}, {ID: "b", Owner: "uB"}, {ID: "b2", Owner: "uB"}, {ID: "c", Owner: "uC"}}
	list := func(cookie string) string {
		var l []struct {
			ID, Owner string
			Mine      bool
		}
		_ = json.Unmarshal(g.call("GET", "/api/apitokens", "", cookie).Body.Bytes(), &l)
		var out []string
		for _, x := range l {
			out = append(out, fmt.Sprint(x.ID, "/", x.Owner, "/", x.Mine))
		}
		return strings.Join(out, " ")
	}
	if got := list("sB"); got != "b/Bea/true b2/Bea/true" {
		t.Errorf("Bea sees %q", got)
	}
	if got := list("sA"); got != "old/admin/true a/admin/true b/Bea/false b2/Bea/false c/Cal/false" {
		t.Errorf("the admin sees %q", got)
	}
	revoke := func(id, cookie, want string) {
		t.Helper()
		if w := g.call("DELETE", "/api/apitokens/"+id, "", cookie); w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
			t.Errorf("revoke %s: %d %s", id, w.Code, w.Body)
		}
		if got := saved(); got != want {
			t.Errorf("%s revoked %s: tokens on disk %q, want %q", cookie, id, got, want)
		}
	}
	revoke("old", "sB", "old a b b2 c") // the admin's, from before owners were kept
	revoke("c", "sB", "old a b b2 c")
	revoke("b", "sB", "old a b2 c")
	revoke("c", "sA", "old a b2")
	revoke("old", "sA", "a b2")
}

func TestNewTokenRules(t *testing.T) {
	g := newAccountsRig(t)
	for body, code := range map[string]int{
		`{"name":"x","scope":"everything"}`:                    400,
		`{"name":"  "}`:                                        400,
		`{"name":"` + strings.Repeat("n", 61) + `"}`:           400,
		`{"name":"` + strings.Repeat("n", 60) + `"}`:           200,
		`{"name":"c","scope":"chat"}`:                          200,
		`{"name":"i","scope":"images"}`:                        200,
		`{"name":"m","scope":"mcp"}`:                           200,
		`{"name":"r","scope":"run"}`:                           200,
		`{"name":"h","approve_held":true}`:                     200,
		`{"name":"h","scope":"mcp","approve_held":true}`:       400,
		`{"name":"h","scope":"nonsense","approve_held":false}`: 400,
	} {
		if w := g.call("POST", "/api/apitokens", body, "sB"); w.Code != code || w.Body.Len() == 0 {
			t.Errorf("%.70s: %d %s, want %d", body, w.Code, w.Body, code)
		}
	}
	c := &Controller{dataDir: g.c.dataDir}
	c.loadAPITokens()
	if len(c.apiTokens) != 6 || c.apiTokens[0].Owner != "uB" {
		t.Fatalf("on disk: %+v", c.apiTokens)
	}
	if !strings.Contains(auditText(g.c), "token.create") {
		t.Error("not in the activity list")
	}
	// 50 for one person, 500 in all; one person at their limit does not stop the others.
	g.c.apiTokens = nil
	fill := func(owner string, n int) {
		for range n {
			g.c.apiTokens = append(g.c.apiTokens, apiToken{Owner: owner})
		}
	}
	add := func(cookie string) int { return g.call("POST", "/api/apitokens", `{"name":"x"}`, cookie).Code }
	fill("uB", maxTokensPerPerson-1)
	if got := add("sB"); got != 200 {
		t.Errorf("number %d: %d", maxTokensPerPerson, got)
	}
	if got := add("sB"); got != 400 {
		t.Errorf("number %d: %d", maxTokensPerPerson+1, got)
	}
	if got := add("sC"); got != 200 {
		t.Errorf("Cal's first: %d", got)
	}
	fill("others", maxTokensTotal-1-len(g.c.apiTokens))
	if got := add("sC"); got != 200 {
		t.Errorf("number %d in all: %d", maxTokensTotal, got)
	}
	if got := add("sC"); got != 400 {
		t.Errorf("number %d in all: %d", maxTokensTotal+1, got)
	}
}

// Last use is written down, but at most once a minute: a busy script must not rewrite the file on every call.
func TestTokenLastUseIsSavedOncePerMinute(t *testing.T) {
	for _, scope := range []string{"", "run"} {
		g := newAccountsRig(t)
		g.c.apiTokens = []apiToken{{ID: "t", Hash: hashAPIToken("opt_t"), Owner: "uB", Scope: scope}}
		use := func() (time.Time, *User) {
			r := httptest.NewRequest("GET", "/", nil)
			r.Header.Set("Authorization", "Bearer opt_t")
			var who *User
			c := g.c
			c.authRun(func(_ http.ResponseWriter, r *http.Request) { who = c.me(r) })(httptest.NewRecorder(), r)
			c2 := &Controller{dataDir: c.dataDir}
			c2.loadAPITokens()
			if len(c2.apiTokens) == 0 {
				return time.Time{}, who
			}
			return c2.apiTokens[0].LastUsed, who
		}
		first, who := use()
		if time.Since(first) > time.Minute || who == nil || who.ID != "uB" {
			t.Fatalf("scope %q: last use on disk %v, acting as %+v", scope, first, who)
		}
		if again, _ := use(); !again.Equal(first) {
			t.Errorf("scope %q: written again within the minute", scope)
		}
		g.c.users[1].Disabled = true
		if _, who := use(); who != nil {
			t.Errorf("scope %q: the token of a disabled person still works", scope)
		}
	}
}

// A signed-in browser that also sends a token acts as the person signed in, whoever the token belongs to.
func TestSessionWinsOverToken(t *testing.T) {
	g := newAccountsRig(t)
	g.c.apiTokens = []apiToken{{ID: "t", Hash: hashAPIToken("opt_admin"), Owner: adminID}}
	r := httptest.NewRequest("GET", "/api/me", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "sB"})
	r.Header.Set("Authorization", "Bearer opt_admin")
	w := httptest.NewRecorder()
	g.h.ServeHTTP(w, r)
	if !strings.Contains(w.Body.String(), `"id":"uB"`) {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if g.c.heldPlanBlocked(r) {
		t.Error("a click in a signed-in browser was treated as a token")
	}
}

// The gate decides who a request is from on its own; a limited token is nobody there.
func TestGateKnowsLimitedTokens(t *testing.T) {
	g := newAccountsRig(t)
	g.c.apiTokens = []apiToken{
		{ID: "f", Hash: hashAPIToken("full"), Owner: "uB"},
		{ID: "r", Hash: hashAPIToken("run"), Owner: "uB", Scope: "run"},
		{ID: "c", Hash: hashAPIToken("chat"), Owner: "uB", Scope: "chat"},
	}
	run, other := "POST /api/templates/{id}/run", "GET /api/tasks/{id}"
	for _, tc := range []struct {
		tok, pat string
		known    bool
	}{{"full", run, true}, {"full", other, true}, {"run", run, true}, {"run", other, false}, {"chat", run, false}, {"chat", other, false}, {"wrong", run, false}, {"", run, false}} {
		r := httptest.NewRequest("GET", "/", nil)
		if tc.tok != "" {
			r.Header.Set("Authorization", "Bearer "+tc.tok)
		}
		if u := g.c.identifyAPI(r, tc.pat); (u != nil) != tc.known {
			t.Errorf("token %q on %s: known %v, want %v", tc.tok, tc.pat, u != nil, tc.known)
		}
	}
	// An ended session with a valid token goes by the token.
	r := httptest.NewRequest("GET", "/", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "never-existed"})
	if u := g.c.identifyAPI(r, other); u != nil {
		t.Errorf("a made-up cookie is %+v", u)
	}
	r.Header.Set("Authorization", "Bearer full")
	if u := g.c.identifyAPI(r, other); u == nil || u.ID != "uB" {
		t.Errorf("a made-up cookie with a valid token is %+v", u)
	}
}

func TestOwnerOfEveryKindOfItem(t *testing.T) {
	g := newAccountsRig(t)
	c := g.c
	for _, k := range []string{"gen", "cad"} {
		if o, ok := c.ownerOfItem(k, "x"); ok || o != "" {
			t.Errorf("%s without a store: %q %v", k, o, ok)
		}
	}
	c.tasks = map[string]*Task{"x": {ID: "x", Owner: "uB"}}
	c.chats = map[string]*Chat{"x": {ID: "x", Owner: "uB"}}
	c.projects = map[string]*Project{"x": {ID: "x", Owner: "uB"}}
	c.templates = []*Template{{ID: "w", Owner: "uC"}, {ID: "x", Owner: "uB"}}
	c.groups = []Group{{ID: "w", Owner: "uC"}, {ID: "x", Owner: "uB"}}
	c.mem().list = []Memory{{ID: "w", Owner: "uC"}, {ID: "x", Owner: "uB"}}
	c.gens = &genStore{recs: map[string]*GenRec{"x": {ID: "x", Owner: "uB"}}}
	c.cad = &cadStore{recs: map[string]*CadRec{"x": {ID: "x", Owner: "uB"}}}
	for _, k := range []string{"task", "chat", "project", "template", "group", "memory", "gen", "cad"} {
		if o, ok := c.ownerOfItem(k, "x"); !ok || o != "uB" {
			t.Errorf("%s: owner %q, found %v", k, o, ok)
		}
		if o, ok := c.ownerOfItem(k, "nope"); ok || o != "" {
			t.Errorf("%s that does not exist: owner %q, found %v", k, o, ok)
		}
	}
	if _, ok := c.ownerOfItem("teapot", "x"); ok {
		t.Error("an unknown kind of item was found")
	}
	if w := g.call("GET", "/api/chats/x", "", "sB"); w.Code != 200 {
		t.Errorf("Bea opening her own chat: %d %s", w.Code, w.Body)
	}
	if w := g.call("GET", "/api/chats/x", "", "sC"); w.Code != 404 {
		t.Errorf("Cal opening Bea's chat: %d", w.Code)
	}
	// Through the gate: Cal gets 404 for Bea's pictures and 3D models, Bea does not get the gate's answer.
	for _, p := range []string{"/api/images/x", "/api/cad/x"} {
		if w := g.call("DELETE", p, "", "sC"); w.Code != 404 {
			t.Errorf("Cal deleting Bea's %s: %d", p, w.Code)
		}
	}
	if c.gens.recs["x"] == nil || c.cad.recs["x"] == nil {
		t.Error("Bea's item was deleted")
	}
}

func TestPathParamReadsTheRightSegment(t *testing.T) {
	for _, tc := range []struct{ pat, path, want string }{
		{"GET /api/tasks/{id}/file", "/api/tasks/t1/file", "t1"},
		{"GET /api/tasks/{id}", "/api/tasks/a%2Fb", "a/b"},
		{"GET /api/tasks/{id}", "/api/tasks", ""},
		{"GET /api/tasks/{id}", "/api/tasks/%zz", ""},
	} {
		if got := pathParam(tc.pat, tc.path, "id"); got != tc.want {
			t.Errorf("%s on %s: %q, want %q", tc.pat, tc.path, got, tc.want)
		}
	}
}

func TestStateForAPlainUserIsTrimmed(t *testing.T) {
	g := newAccountsRig(t)
	full := func() map[string]any {
		st := map[string]any{"nodes": "kept", "jobs": []jobSummary{{}}, "releases": []*Release{{}}, "tool_recs": []any{1}, "ops": map[string]any{"a": 1},
			"templates": []templateView{{Template: &Template{ID: "a"}}, {Template: &Template{ID: "b", Owner: "uB"}}}}
		for _, k := range adminStateKeys {
			st[k] = "secret"
		}
		return st
	}
	names := func(st map[string]any) (out []string) {
		for _, x := range st["templates"].([]templateView) {
			out = append(out, x.ID)
		}
		return
	}
	st := g.c.stateFor(g.c.users[1], full())
	for _, k := range adminStateKeys {
		if _, there := st[k]; there {
			t.Errorf("a plain user is sent %s", k)
		}
	}
	if st["nodes"] != "kept" || len(st["jobs"].([]jobSummary)) != 0 || len(st["releases"].([]*Release)) != 0 || len(st["tool_recs"].([]any)) != 0 || len(st["ops"].(map[string]any)) != 0 {
		t.Errorf("state for a plain user: %v", st)
	}
	if got := names(st); !slices.Equal(got, []string{"b"}) {
		t.Errorf("a plain user sees saved tasks %v", got)
	}
	st = g.c.stateFor(g.c.users[0], full())
	if got := names(st); !slices.Equal(got, []string{"a"}) || st["rollout"] != "secret" || len(st["jobs"].([]jobSummary)) != 1 {
		t.Errorf("the admin sees saved tasks %v and state %v", got, st)
	}
	for _, u := range g.c.users[:2] { // before the saved tasks are loaded
		if st := g.c.stateFor(u, map[string]any{}); st["templates"] != nil {
			t.Errorf("%s: %v", u.Name, st)
		}
	}
}

func TestPaidModelsPermission(t *testing.T) {
	g := newAccountsRig(t)
	for _, tc := range []struct {
		name           string
		role           string
		paid, disabled bool
		want           bool
	}{{"admin", roleAdmin, false, false, true}, {"plain", roleUser, false, false, false}, {"allowed", roleUser, true, false, true},
		{"allowed but disabled", roleUser, true, true, false}, {"disabled admin", roleAdmin, false, true, false}} {
		u := g.c.users[1]
		u.Role, u.Paid, u.Disabled = tc.role, tc.paid, tc.disabled
		if got := g.c.userMayPay("uB"); got != tc.want {
			t.Errorf("%s: %v", tc.name, got)
		}
		if tc.disabled {
			continue
		}
		var me struct{ Paid bool }
		_ = json.Unmarshal(g.call("GET", "/api/me", "", "sB").Body.Bytes(), &me)
		if me.Paid != tc.want || u.view().Paid != tc.want {
			t.Errorf("%s: shown as %v and %v, want %v", tc.name, me.Paid, u.view().Paid, tc.want)
		}
	}
	if g.c.userMayPay("nobody") {
		t.Error("an account that is gone may spend")
	}
	if g.c.canUseProject(g.c.users[1], "nope") {
		t.Error("a project that does not exist can be used")
	}
}

func TestUserListAndCreateRules(t *testing.T) {
	g := newAccountsRig(t)
	slices.Reverse(g.c.users)
	var list []userView
	_ = json.Unmarshal(g.call("GET", "/api/users", "", "sA").Body.Bytes(), &list)
	if len(list) != 3 || list[0].ID != adminID || list[1].ID != "uB" || list[2].ID != "uC" {
		t.Fatalf("users %+v, want oldest first", list)
	}
	for body, code := range map[string]int{
		`{`:                        400,
		`{"name":"  "}`:            400,
		`{"name":"a<b"}`:           400,
		"{\"name\":\"a\\u001fb\"}": 400,
		`{"name":"` + strings.Repeat("n", 41) + `"}`: 400,
		`{"name":"` + strings.Repeat("n", 40) + `"}`: 200,
		`{"name":"x","role":"owner"}`:                400,
		`{"name":" Dee  "}`:                          200,
		`{"name":" bea "}`:                           409,
	} {
		w := g.call("POST", "/api/users", body, "sA")
		if w.Code != code || w.Body.Len() == 0 {
			t.Errorf("%.60s: %d %s, want %d", body, w.Code, w.Body, code)
		}
	}
	c := &Controller{dataDir: g.c.dataDir}
	c.loadUsers()
	if c.userByNameLocked("Dee") == nil || len(c.users) != 5 || c.users[4].Name != "Dee" && c.users[3].Name != "Dee" {
		t.Errorf("on disk: %d users", len(c.users))
	}
	if err := validUserName("two words"); err != nil {
		t.Errorf("a space is allowed: %v", err)
	}
	if !strings.Contains(auditText(g.c), "user.create") {
		t.Error("not in the activity list")
	}
}

func TestUpdateUserRules(t *testing.T) {
	g := newAccountsRig(t)
	set := func(id, body string, code int) {
		t.Helper()
		if w := g.call("POST", "/api/users/"+id, body, "sA"); w.Code != code || w.Body.Len() == 0 {
			t.Errorf("%s %s: %d %s, want %d", id, body, w.Code, w.Body, code)
		}
	}
	set("uB", `{`, 400)
	set("nobody", `{"paid":true}`, 404)
	set("uB", `{"name":"a/b"}`, 400)
	set("uB", `{"name":"cal"}`, 409)
	set("uB", `{"role":"owner"}`, 400)
	set("uB", `{"role":"admin"}`, 200)
	set("uB", `{"role":"user"}`, 200)
	set("uB", `{"name":"BEA"}`, 200) // her own name in other letters is not a clash
	set("uB", `{"name":"Beatrix","paid":true}`, 200)
	if got := g.live(); got != "sA sB sC" {
		t.Fatalf("a change that disables nobody signed someone out: %s", got)
	}
	c := &Controller{dataDir: g.c.dataDir}
	c.loadUsers()
	if u := c.userByIDLocked("uB"); u == nil || u.Name != "Beatrix" || !u.Paid || u.Role != roleUser || u.Disabled {
		t.Fatalf("on disk: %+v", u)
	}
	if !strings.Contains(auditText(g.c), "user.update") {
		t.Error("not in the activity list")
	}
	// Disabling signs out that person alone, for good, and takes only their tokens.
	g.c.apiTokens = []apiToken{{ID: "old"}, {ID: "b", Owner: "uB"}, {ID: "c", Owner: "uC"}}
	set("uB", `{"disabled":true}`, 200)
	if got := g.live(); got != "sA sC" {
		t.Fatalf("signed in after disabling Bea: %s", got)
	}
	if n := g.savedSessions(t); n != 2 || len(g.c.sessMeta) != 2 {
		t.Errorf("%d sessions on disk, %d records", n, len(g.c.sessMeta))
	}
	c.loadAPITokens()
	if len(c.apiTokens) != 2 || c.apiTokens[0].ID != "old" || c.apiTokens[1].ID != "c" {
		t.Errorf("tokens on disk: %+v", c.apiTokens)
	}
	g.signIn("sB", "uB") // saying "disabled" again is no change: nothing more to end
	set("uB", `{"disabled":true}`, 200)
	if len(g.c.sessions) != 3 {
		t.Error("a change that is none ended sessions")
	}
	// A plain user can be disabled when the only admin is somebody else, and a pending or disabled admin
	// is not the last one able to sign in.
	set("uC", `{"disabled":true}`, 200)
	g.c.users[0].Pw = adminRecord{} // no admin can sign in at all: nothing left to protect
	set(adminID, `{"paid":true}`, 200)
	g.c.apiTokens = []apiToken{{ID: "old"}, {ID: "c", Owner: "uC"}}
	g.c.revokeUserLocked(adminID)
	if len(g.c.apiTokens) != 1 || g.c.apiTokens[0].ID != "c" {
		t.Errorf("the token without an owner is the admin's: %+v", g.c.apiTokens)
	}
	if g.call("GET", "/api/me", "", "sA").Code == 200 {
		t.Error("the session without an owner is the admin's")
	}
}

func TestInviteLinkRules(t *testing.T) {
	g := newAccountsRig(t)
	invite := func(id string) string {
		t.Helper()
		w := g.call("POST", "/api/users/"+id+"/invite", "", "sA")
		var v struct{ Invite string }
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		if w.Code != 200 || v.Invite == "" {
			t.Fatalf("invite %s: %d %s", id, w.Code, w.Body)
		}
		return strings.TrimPrefix(v.Invite, "/#/invite/")
	}
	if w := g.call("POST", "/api/users/nobody/invite", "", "sA"); w.Code != 404 || w.Body.Len() == 0 {
		t.Errorf("a link for nobody: %d", w.Code)
	}
	tok := invite("uB")
	c := &Controller{dataDir: g.c.dataDir}
	c.loadUsers()
	if c.inviteUserLocked(tok) == nil {
		t.Error("the link does not survive a restart")
	}
	if !strings.Contains(auditText(g.c), "user.invite") {
		t.Error("not in the activity list")
	}
	info := func(tok string) *httptest.ResponseRecorder { return g.call("GET", "/api/invite/"+tok, "", "") }
	if w := info(tok); w.Code != 200 || !strings.Contains(w.Body.String(), `"Bea"`) {
		t.Errorf("%d %s", w.Code, w.Body)
	}
	if w := info("0123"); w.Code != 404 || w.Body.Len() == 0 {
		t.Errorf("a made-up link: %d", w.Code)
	}
	bea := g.c.users[1]
	bea.Disabled = true
	if info(tok).Code != 404 {
		t.Error("the link of a disabled person works")
	}
	bea.Disabled, bea.InviteExp = false, time.Now().Add(-time.Second)
	if info(tok).Code != 404 {
		t.Error("an expired link works")
	}

	tok = invite("uB")
	g.signIn("sB2", "uB")
	if w := g.call("POST", "/api/invite/"+tok, `{`, ""); w.Code != 400 || w.Body.Len() == 0 {
		t.Errorf("bad request: %d", w.Code)
	}
	w := g.call("POST", "/api/invite/"+tok, `{"password":"beas new password"}`, "")
	if w.Code != 200 || !strings.Contains(w.Body.String(), "true") {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := g.live(); got != "sA sC" {
		t.Errorf("after a reset through a link: %s still signed in, want everyone but Bea's old sessions", got)
	}
	if g.savedSessions(t) != 3 || len(g.c.sessMeta) != 3 {
		t.Errorf("%d sessions on disk, %d records, want 3 (Bea's new one)", g.savedSessions(t), len(g.c.sessMeta))
	}
	c = &Controller{dataDir: g.c.dataDir}
	c.loadUsers()
	if c.authenticate("Bea", "beas new password") == nil {
		t.Error("the new password does not survive a restart")
	}
	if !strings.Contains(auditText(g.c), "set through an invite link") {
		t.Error("not in the activity list")
	}
	// The admin's own link ends the admin's sessions, those without an owner too, and nobody else's.
	if w := g.call("POST", "/api/invite/"+invite(adminID), `{"password":"admins new password"}`, ""); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if got := g.live(); got != "sC" {
		t.Errorf("after the admin's reset: %q", got)
	}
}

func TestInviteGuessesLockTheAddress(t *testing.T) {
	g := newAccountsRig(t)
	for range lockoutFails - 1 {
		g.c.loginFails = map[string][]time.Time{attemptKey("192.0.2.5"): append(g.c.loginFails[attemptKey("192.0.2.5")], time.Now())}
	}
	guess := func() int { return g.call("POST", "/api/invite/0123", `{"password":"long enough"}`, "").Code }
	if a, b := guess(), guess(); a != 404 || b != 429 {
		t.Fatalf("guess %d: %d, guess %d: %d, want 404 then 429", lockoutFails, a, lockoutFails+1, b)
	}
	if w := g.call("POST", "/api/login", `{"name":"Bea","password":"beas password"}`, ""); w.Code != 200 {
		t.Errorf("guessed links locked ordinary sign-ins: %d", w.Code)
	}
}

func TestSetPasswordForNobody(t *testing.T) {
	g := newAccountsRig(t)
	if err := g.c.setUserPassword("Zed", "long enough"); err == nil {
		t.Error("no error for a name nobody has")
	}
	if err := g.c.setAdminPassword("long enough"); err != nil || len(g.c.users) != 3 {
		t.Errorf("%v, %d users", err, len(g.c.users))
	}
}

func TestResetPasswordRefusesWithOtherUsersAndClearsEverything(t *testing.T) {
	g := newAccountsRig(t)
	g.c.saveUsersLocked()
	c := sessionTestController(g.c.dataDir)
	if err := c.loadAdmin(true); err == nil {
		t.Fatal("a reset would have locked the other users out")
	}
	if c.loadUsers(); len(c.users) != 3 {
		t.Fatalf("the refused reset lost users: %d", len(c.users))
	}
	// With one account: the password, the sessions in memory and on disk are all gone.
	one := newAccountsRig(t)
	one.c.users = one.c.users[:1]
	one.c.saveUsersLocked()
	one.c.saveSessionsLocked()
	if err := one.c.loadAdmin(true); err != nil {
		t.Fatal(err)
	}
	if !one.c.needsSetup() || one.c.admin.Hash != "" || len(one.c.sessions)+len(one.c.sessMeta) != 0 {
		t.Errorf("left after a reset: users %d, sessions %d, records %d", len(one.c.users), len(one.c.sessions), len(one.c.sessMeta))
	}
	for _, p := range []string{one.c.sessionsPath(), one.c.adminPath(), one.c.usersPath()} {
		if _, err := os.Stat(p); err == nil {
			t.Errorf("%s is still there", filepath.Base(p))
		}
	}
	// A file that cannot be removed is reported, and the old password still stands.
	bad := newAccountsRig(t)
	bad.c.users = bad.c.users[:1]
	bad.c.saveUsersLocked()
	if err := os.MkdirAll(filepath.Join(bad.c.sessionsPath(), "x"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := bad.c.loadAdmin(true); err == nil || bad.c.needsSetup() {
		t.Errorf("sessions could not be removed: err %v, password gone %v", err, bad.c.needsSetup())
	}
}

func TestNeedsSetupUntilSomeoneHasAPassword(t *testing.T) {
	c := &Controller{users: []*User{{ID: "x"}}}
	if !c.needsSetup() {
		t.Error("an account without a password is not a finished setup")
	}
	c.users = append(c.users, &User{ID: "y", Pw: quickPw("x")})
	if c.needsSetup() {
		t.Error("setup offered although someone has a password: anyone could take the controller over")
	}
}

func TestBrokenAdminFileIsNoPassword(t *testing.T) {
	for _, body := range []string{`{`, `{}`, ``} {
		c := &Controller{dataDir: t.TempDir()}
		if err := os.WriteFile(c.adminPath(), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		c.admin = adminRecord{Hash: "before"}
		_ = c.loadAdmin(false)
		if c.admin.Hash != "before" {
			t.Errorf("%q replaced the password in use", body)
		}
	}
	// users.json wins over admin.json, and no admin is made up without a password.
	c := &Controller{dataDir: t.TempDir()}
	if c.loadUsers(); len(c.users) != 0 {
		t.Errorf("an account from nowhere: %+v", c.users[0])
	}
	c.users = []*User{{ID: adminID, Name: "root", Role: roleAdmin, Pw: quickPw("a")}, {ID: "p", Name: "pending"}}
	c.saveUsersLocked()
	c.users[0].Pw = adminRecord{}
	c.saveUsersLocked()
	if c.admin.Hash == "" {
		t.Error("admin.json was overwritten with an empty password")
	}
	c.loadUsers()
	if len(c.users) != 2 || c.users[0].Name != "root" {
		t.Errorf("loaded %+v", c.users)
	}
}

func TestAuditLogKeepsRecentAndRolls(t *testing.T) {
	g := newAccountsRig(t)
	p := filepath.Join(g.c.dataDir, "audit.log")
	var b strings.Builder
	b.WriteString("not json\n")
	for i := range 210 {
		fmt.Fprintf(&b, "{\"action\":\"a%d\"}\n", i)
	}
	if err := os.WriteFile(p, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func() (out []auditEntry) {
		_ = json.Unmarshal(g.call("GET", "/api/audit", "", "sA").Body.Bytes(), &out)
		return
	}
	if l := read(); len(l) != 200 || l[0].Action != "a209" || l[199].Action != "a10" {
		t.Fatalf("%d entries, first %+v", len(l), l[0])
	}
	if err := os.WriteFile(p, []byte("{\"action\":\"only\"}\nnot json\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if l := read(); len(l) != 1 || l[0].Action != "only" {
		t.Fatalf("%+v: the oldest entry shows and a broken line does not", l)
	}
	// Long names are cut whole characters at a time, and the file rolls over past its limit.
	g.c.auditAs("", strings.Repeat("é", 100), "192.0.2.1", "x", strings.Repeat("d", 1000))
	if l := read(); len(l[0].User) > auditNameMax+3 || strings.ContainsRune(l[0].User, '\uFFFD') || len(l[0].Detail) > auditDetailMax+3 {
		t.Errorf("kept %d and %d bytes: %q", len(l[0].User), len(l[0].Detail), l[0].User)
	}
	if got := clipAudit("ééé", 3); got != "é…" {
		t.Errorf("cut inside a character: %q", got)
	}
	if got := clipAudit("abc", 3); got != "abc" {
		t.Errorf("cut although it fits: %q", got)
	}
	for size, rolled := range map[int64]bool{auditMax: false, auditMax + 1: true} {
		_ = os.Remove(p + ".1")
		if err := os.Truncate(p, size); err != nil {
			t.Fatal(err)
		}
		g.c.auditAs("", "n", "", "after", "")
		if _, err := os.Stat(p + ".1"); (err == nil) != rolled {
			t.Errorf("at %d bytes rolled %v, want %v", size, err == nil, rolled)
		}
	}
	(&Controller{}).auditAs("", "n", "", "x", "") // no data folder: nothing to write, and nothing left in the working folder
	if _, err := os.Stat("audit.log"); err == nil {
		_ = os.Remove("audit.log")
		t.Error("wrote audit.log into the working folder")
	}
}

// slowPw takes long enough to check that something can happen meanwhile.
func slowPw(pw string) adminRecord {
	r := adminRecord{Algo: "pbkdf2-sha256", Iter: 1500000, Salt: "s"}
	r.Hash = hashPassword(pw, r.Salt, r.Iter)
	return r
}

func TestOldPasswordStopsWorkingAtOnce(t *testing.T) {
	g := newAccountsRig(t)
	bea := g.c.users[1]
	bea.Pw = slowPw("beas password")
	signIn := func(pw string, meanwhile func()) *User {
		got := make(chan *User)
		go func() { got <- g.c.authenticate("Bea", pw) }()
		time.Sleep(50 * time.Millisecond)
		g.c.mu.Lock()
		meanwhile()
		g.c.mu.Unlock()
		return <-got
	}
	if signIn("beas password", func() { bea.Pw = quickPw("a new password") }) != nil {
		t.Error("the old password signed in after it was changed")
	}
	bea.Pw = slowPw("beas password")
	if signIn("beas password", func() { bea.Pw = quickPw("beas password") }) == nil { // as when an old hash is upgraded
		t.Error("the right password was refused")
	}
}

// Checking a password is slow on purpose, so a made-up link must be refused before that.
func TestMadeUpInviteLinkCostsLittle(t *testing.T) {
	g := newAccountsRig(t)
	few := pbkdf2Iter
	pbkdf2Iter = realPBKDF2Iter // the comparison needs the real cost
	t.Cleanup(func() { pbkdf2Iter = few })
	start := time.Now()
	hashPassword("long enough", "s", pbkdf2Iter)
	hash := time.Since(start)
	start = time.Now()
	if w := g.call("POST", "/api/invite/0123", `{"password":"long enough"}`, ""); w.Code != 404 {
		t.Fatal(w.Code)
	}
	if took := time.Since(start); took > hash/2 {
		t.Errorf("a made-up link took %s, a password check %s", took, hash)
	}
}
