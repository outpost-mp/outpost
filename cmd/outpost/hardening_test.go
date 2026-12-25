package main

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func authTestController(t *testing.T) *Controller {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{},
		loginFails: map[string][]time.Time{}}
	if err := c.setAdminPassword("correct horse"); err != nil {
		t.Fatal(err)
	}
	return c
}

func login(c *Controller, ip, pw string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"Password":"`+pw+`"}`))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	c.handleLogin(w, r)
	return w
}

func TestLoginLockout(t *testing.T) {
	c := authTestController(t)
	for i := 0; i < lockoutFails; i++ {
		if w := login(c, "10.0.0.9", "nope"); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	// Locked now, even with the right password; another IP is unaffected.
	if w := login(c, "10.0.0.9", "correct horse"); w.Code != 429 {
		t.Fatalf("expected lockout, got %d", w.Code)
	}
	if w := login(c, "10.0.0.10", "correct horse"); w.Code != 200 {
		t.Fatalf("other ip: %d", w.Code)
	}
	fails, locked := c.lockoutStatus()
	if fails != lockoutFails || len(locked) != 1 || !strings.HasSuffix(locked[0], " at 10.0.0.9") || strings.HasPrefix(locked[0], "everyone") {
		t.Fatalf("status %d %v", fails, locked)
	}
	// Failures older than the window stop counting.
	old := []time.Time{time.Now().Add(-lockoutWindow - time.Minute)}
	c.loginFails = map[string][]time.Time{"10.0.0.9": old, "10.0.0.9\x00" + adminID: old}
	if w := login(c, "10.0.0.9", "correct horse"); w.Code != 200 {
		t.Fatalf("after window: %d", w.Code)
	}
}

func loginAs(c *Controller, ip, name, pw string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/login", strings.NewReader(`{"Name":"`+name+`","Password":"`+pw+`"}`))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	c.handleLogin(w, r)
	return w
}

// Ten wrong passwords for one person lock only that person at that address; the address as a
// whole locks after lockoutAddrFails, whatever the names.
func TestLoginLockoutPerName(t *testing.T) {
	c := authTestController(t)
	c.mu.Lock()
	c.users = append(c.users, &User{ID: "u_dana", Name: "Dana", Pw: c.userByIDLocked(adminID).Pw})
	admin := c.userByIDLocked(adminID).Name
	c.mu.Unlock()
	for i := 0; i < lockoutFails; i++ {
		if w := loginAs(c, "10.0.0.9", "Dana", "nope"); w.Code != 401 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	// Other spellings of the name are the same person; the right password does not help now.
	for _, name := range []string{" dana", "DANA"} {
		if w := loginAs(c, "10.0.0.9", name, "correct horse"); w.Code != 429 || !strings.Contains(w.Body.String(), "for this name") {
			t.Fatalf("%q should be locked at this address: %d %s", name, w.Code, w.Body)
		}
	}
	// The admin behind the same address still signs in, and that does not unlock dana
	// or wipe the address count.
	if w := login(c, "10.0.0.9", "correct horse"); w.Code != 200 {
		t.Fatalf("another person at the same address: %d", w.Code)
	}
	if w := loginAs(c, "10.0.0.9", "dana", "correct horse"); w.Code != 429 {
		t.Fatalf("dana unlocked by someone else's sign-in: %d", w.Code)
	}
	if n := len(c.loginFails["10.0.0.9"]); n != lockoutFails {
		t.Fatalf("address count after a good sign-in: %d", n)
	}
	// dana from another address is not locked.
	if w := loginAs(c, "10.0.0.10", "dana", "correct horse"); w.Code != 200 {
		t.Fatalf("dana elsewhere: %d", w.Code)
	}
	if _, locked := c.lockoutStatus(); len(locked) != 1 || locked[0] != "Dana at 10.0.0.9" {
		t.Fatalf("locked %v", locked)
	}
	// The first admin with no name and by name is one person: ten in all, not ten each.
	for i := 0; i < lockoutFails; i++ {
		name := ""
		if i%2 == 1 {
			name = admin
		}
		if w := loginAs(c, "10.0.0.12", name, "nope"); w.Code != 401 {
			t.Fatalf("admin attempt %d: %d", i, w.Code)
		}
	}
	if w := login(c, "10.0.0.12", "correct horse"); w.Code != 429 {
		t.Fatalf("admin should be locked at this address: %d", w.Code)
	}
	// A name that is nobody's is counted like a real one, each by itself, so a lock never tells which names
	// exist: ten wrong tries lock that name (other spellings too), and another made-up name and a real one
	// both still get "wrong name or password". What was typed is not kept.
	for i := 0; i < lockoutFails; i++ {
		if w := loginAs(c, "10.0.0.13", "nobody", "nope"); w.Code != 401 {
			t.Fatalf("unknown %d: %d", i, w.Code)
		}
	}
	if w := loginAs(c, "10.0.0.13", " NoBody", "nope"); w.Code != 429 || !strings.Contains(w.Body.String(), "for this name") {
		t.Fatalf("the unknown name should be locked at this address: %d %s", w.Code, w.Body)
	}
	made, real := loginAs(c, "10.0.0.13", "someone-else", "nope"), loginAs(c, "10.0.0.13", "Dana", "nope")
	if made.Code != 401 || real.Code != 401 || made.Body.String() != real.Body.String() {
		t.Fatalf("a made-up name and a real one must answer alike: %d %s / %d %s", made.Code, made.Body, real.Code, real.Body)
	}
	for k := range c.loginFails {
		if strings.Contains(k, "nobody") {
			t.Fatalf("typed name kept in %q", k)
		}
	}
	if w := loginAs(c, "10.0.0.13", "dana", "correct horse"); w.Code != 200 {
		t.Fatalf("a real person at that address: %d", w.Code)
	}
	// Guessing across people locks the address itself.
	for i := 0; i < lockoutAddrFails; i++ {
		name := []string{"dana", "", "nobody"}[i%3]
		if w := loginAs(c, "10.0.0.11", name, "nope"); w.Code != 401 {
			t.Fatalf("spray %d: %d", i, w.Code)
		}
	}
	if w := loginAs(c, "10.0.0.11", "dana", "correct horse"); w.Code != 429 || !strings.Contains(w.Body.String(), "from this address") {
		t.Fatalf("address should be locked: %d %s", w.Code, w.Body)
	}
	if fails, _ := c.lockoutStatus(); fails != 3*lockoutFails+2+lockoutAddrFails {
		t.Fatalf("failures counted %d", fails)
	}
}

// Failed setup and invite-link attempts keep their own count of ten per address.
func TestAttemptLockoutKey(t *testing.T) {
	c := authTestController(t)
	for i := 0; i < lockoutFails; i++ {
		c.loginFails[attemptKey("10.0.0.9")] = append(c.loginFails[attemptKey("10.0.0.9")], time.Now())
	}
	c.mu.Lock()
	l, _ := c.lockedLocked(attemptKey("10.0.0.9"), time.Now())
	c.mu.Unlock()
	if !l {
		t.Fatal("ten failed attempts should lock setup and invite links")
	}
	if w := login(c, "10.0.0.9", "correct horse"); w.Code != 200 {
		t.Fatalf("sign-in is counted apart from setup and invite links: %d", w.Code)
	}
	if _, locked := c.lockoutStatus(); len(locked) != 1 || locked[0] != "setup and invite links at 10.0.0.9" {
		t.Fatalf("locked %v", locked)
	}
}

func TestAPITokensAndSessions(t *testing.T) {
	c := authTestController(t)
	ok := func(r *http.Request) int {
		w := httptest.NewRecorder()
		c.auth(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })(w, r)
		return w.Code
	}
	sessionOnly := func(r *http.Request) int {
		w := httptest.NewRecorder()
		c.authSession(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(204) })(w, r)
		return w.Code
	}
	w := httptest.NewRecorder()
	c.handleNewAPIToken(w, httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"ci"}`)))
	var tok struct{ ID, Token string }
	_ = json.Unmarshal(w.Body.Bytes(), &tok)
	if !strings.HasPrefix(tok.Token, "opt_") {
		t.Fatalf("token %q", tok.Token)
	}
	if b, _ := os.ReadFile(c.apiTokensPath()); bytes.Contains(b, []byte(tok.Token)) {
		t.Fatal("token stored in plain text")
	}
	req := httptest.NewRequest("GET", "/api/state", nil)
	req.Header.Set("Authorization", "Bearer "+tok.Token)
	if ok(req) != 204 || sessionOnly(req) != 401 {
		t.Fatal("token should pass auth but not authSession")
	}
	if c.apiTokens[0].LastUsed.IsZero() {
		t.Fatal("last used not recorded")
	}
	bad := httptest.NewRequest("GET", "/", nil)
	bad.Header.Set("Authorization", "Bearer opt_wrong")
	if ok(bad) != 401 {
		t.Fatal("wrong token accepted")
	}
	// Revoke.
	rr := httptest.NewRequest("DELETE", "/", nil)
	rr.SetPathValue("id", tok.ID)
	c.handleRevokeAPIToken(httptest.NewRecorder(), rr)
	if ok(req) != 401 {
		t.Fatal("revoked token still works")
	}

	// Sessions: list, revoke one, sign out everywhere.
	lw := login(c, "10.0.0.5", "correct horse")
	cookie := lw.Result().Cookies()[0]
	login(c, "10.0.0.6", "correct horse")
	lr := httptest.NewRequest("GET", "/api/sessions", nil)
	lr.AddCookie(cookie)
	sw := httptest.NewRecorder()
	c.handleListSessions(sw, lr)
	var list []map[string]any
	_ = json.Unmarshal(sw.Body.Bytes(), &list)
	if len(list) != 2 {
		t.Fatalf("sessions: %s", sw.Body.String())
	}
	cur := 0
	for _, s := range list {
		if s["current"] == true {
			cur++
		}
	}
	if cur != 1 {
		t.Fatalf("current flag on %d sessions", cur)
	}
	c.handleLogoutAll(httptest.NewRecorder(), lr)
	cr := httptest.NewRequest("GET", "/", nil)
	cr.AddCookie(cookie)
	if ok(cr) != 401 {
		t.Fatal("session survived sign out everywhere")
	}
}

func TestScheduledBackupPrunes(t *testing.T) {
	c := authTestController(t)
	out := t.TempDir()
	enc, err := c.encrypt("a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c.settings = Settings{BackupEnabled: true, BackupDir: out, BackupPassEnc: enc}
	for i := 1; i <= 9; i++ { // nine old copies
		p := filepath.Join(out, "outpost-backup-2020010"+string(rune('0'+i))+"-000000.opb")
		_ = os.WriteFile(p, []byte("x"), 0o600)
		old := time.Now().Add(-time.Duration(30-i) * 24 * time.Hour)
		_ = os.Chtimes(p, old, old)
	}
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	files, _ := filepath.Glob(filepath.Join(out, "outpost-backup-*.opb"))
	if len(files) != backupKeep {
		t.Fatalf("kept %d files, want %d", len(files), backupKeep)
	}
	// A second run the same day does nothing.
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	if again, _ := filepath.Glob(filepath.Join(out, "outpost-backup-*.opb")); len(again) != backupKeep {
		t.Fatal("ran twice in one day")
	}
}

func TestSetTLSCertificate(t *testing.T) {
	c := authTestController(t)
	cert, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, c.fingerprint = cert, fp
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1"}}
	setConns(c, nil)

	other := t.TempDir()
	_, fp2, _ := loadOrCreateCert(other)
	crt, _ := os.ReadFile(filepath.Join(other, "tls.crt"))
	key, _ := os.ReadFile(filepath.Join(other, "tls.key"))
	body, _ := json.Marshal(map[string]string{"cert": string(crt), "key": string(key)})

	w := httptest.NewRecorder()
	c.handleSetTLS(w, httptest.NewRequest("POST", "/api/tls", bytes.NewReader(body)))
	if w.Code != 200 || c.fingerprint != fp2 {
		t.Fatalf("swap failed: %d %s", w.Code, w.Body.String())
	}
	if b, _ := os.ReadFile(filepath.Join(c.dataDir, "tls.crt")); !bytes.Equal(b, crt) {
		t.Fatal("certificate not saved")
	}
	// The node was offline, so it needs a manual re-pin.
	var v struct {
		NeedsRepin []string `json:"needs_repin"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &v)
	if len(v.NeedsRepin) != 1 {
		t.Fatalf("needs_repin: %s", w.Body.String())
	}
	c.clearRepin("n1")
	if v := c.tlsView()["needs_repin"].([]string); len(v) != 0 {
		t.Fatal("repin not cleared")
	}
	// Mismatched key is refused.
	bad, _ := json.Marshal(map[string]string{"cert": string(crt), "key": "nope"})
	w = httptest.NewRecorder()
	c.handleSetTLS(w, httptest.NewRequest("POST", "/api/tls", bytes.NewReader(bad)))
	if w.Code != 400 {
		t.Fatalf("bad key: %d", w.Code)
	}
}

// A certificate that cannot be saved must not be switched to: the controller would
// come back with the old one after a restart while the nodes pin the new one.
func TestSetTLSCertificateSaveFailureKeepsOld(t *testing.T) {
	c := authTestController(t)
	cert, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, c.fingerprint = cert, fp
	c.nodes = map[string]*NodeRec{}
	setConns(c, nil)
	oldCrt, _ := os.ReadFile(filepath.Join(c.dataDir, "tls.crt"))

	// Make the key path unwritable in a way that also holds for root: a non-empty folder.
	keyPath := filepath.Join(c.dataDir, "tls.key")
	if err := os.Remove(keyPath); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(keyPath, "x"), 0o755); err != nil {
		t.Fatal(err)
	}

	other := t.TempDir()
	_, _, _ = loadOrCreateCert(other)
	crt, _ := os.ReadFile(filepath.Join(other, "tls.crt"))
	key, _ := os.ReadFile(filepath.Join(other, "tls.key"))
	body, _ := json.Marshal(map[string]string{"cert": string(crt), "key": string(key)})

	w := httptest.NewRecorder()
	c.handleSetTLS(w, httptest.NewRequest("POST", "/api/tls", bytes.NewReader(body)))
	if w.Code != 500 {
		t.Fatalf("want 500 when the key cannot be saved, got %d %s", w.Code, w.Body.String())
	}
	if c.fingerprint != fp {
		t.Fatal("switched to a certificate that was not saved")
	}
	if b, _ := os.ReadFile(filepath.Join(c.dataDir, "tls.crt")); !bytes.Equal(b, oldCrt) {
		t.Fatal("tls.crt on disk no longer matches the key the controller will load")
	}
}

func setupPost(c *Controller, ip, pw string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/setup", strings.NewReader(`{"password":"`+pw+`"}`))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	c.handleSetup(w, r)
	return w
}

func freshController(t *testing.T) *Controller {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{},
		loginFails: map[string][]time.Time{}}
	if err := c.loadAdmin(false); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestFirstRunSetup(t *testing.T) {
	c := freshController(t)
	if !c.needsSetup() || c.authenticate("", "") != nil || c.authenticate("", "anything") != nil {
		t.Fatal("a fresh controller must have no password and accept none")
	}
	if w := setupPost(c, "10.0.0.5", "short"); w.Code != 400 {
		t.Fatalf("short password: %d", w.Code)
	}
	w := setupPost(c, "10.0.0.5", "a long enough one")
	if w.Code != 200 || !strings.Contains(w.Header().Get("Set-Cookie"), "outpost_session=") {
		t.Fatalf("setup: %d %v", w.Code, w.Header())
	}
	if c.needsSetup() || c.authenticate("", "a long enough one") == nil {
		t.Fatal("password not stored")
	}
	if u := c.userByIDLocked(adminID); u == nil || u.LastLogin.IsZero() {
		t.Error("choosing the password signs in, so Users must not say the admin never did")
	}
	// Never again once a password exists.
	if w := setupPost(c, "10.0.0.5", "another password"); w.Code != 409 || c.authenticate("", "a long enough one") == nil {
		t.Fatalf("second setup: %d", w.Code)
	}
	// Survives a restart.
	c2 := &Controller{dataDir: c.dataDir}
	c2.loadAdmin(false)
	if c2.needsSetup() || c2.authenticate("", "a long enough one") == nil {
		t.Fatal("password lost on reload")
	}
}

func TestSetupAddressRestriction(t *testing.T) {
	c := freshController(t)
	for ip, want := range map[string]bool{"10.1.2.3": true, "192.168.0.9": true, "127.0.0.1": true, "::1": true, "fd00::1": true, "8.8.8.8": false, "2001:4860::1": false} {
		if c.setupAllowed(ip) != want {
			t.Errorf("default allow %s = %v, want %v", ip, !want, want)
		}
	}
	if w := setupPost(c, "8.8.8.8", "a long enough one"); w.Code != 403 || !c.needsSetup() {
		t.Fatalf("public address: %d", w.Code)
	}
	var err error
	if c.setupAllow, err = parseSetupAllow("203.0.113.0/24, 10.9.9.9"); err != nil {
		t.Fatal(err)
	}
	if !c.setupAllowed("203.0.113.7") || !c.setupAllowed("10.9.9.9") || c.setupAllowed("10.0.0.1") {
		t.Fatal("explicit list not honoured")
	}
	c.setupAllow, _ = parseSetupAllow("any")
	if !c.setupAllowed("8.8.8.8") {
		t.Fatal("any should allow everything")
	}
	if _, err := parseSetupAllow("nonsense"); err == nil {
		t.Fatal("bad CIDR accepted")
	}
}

func TestSetupRateLimitAndReset(t *testing.T) {
	c := freshController(t)
	c.setupAllow, _ = parseSetupAllow("10.0.0.0/8")
	for i := 0; i < lockoutFails; i++ {
		setupPost(c, "8.8.4.4", "a long enough one")
	}
	if w := setupPost(c, "8.8.4.4", "a long enough one"); w.Code != 429 {
		t.Fatalf("expected lockout, got %d", w.Code)
	}
	// Reset removes the password and nothing generated is left behind.
	if w := setupPost(c, "10.0.0.5", "a long enough one"); w.Code != 200 {
		t.Fatal("setup failed")
	}
	if err := c.loadAdmin(true); err != nil {
		t.Fatal(err)
	}
	c2 := &Controller{dataDir: c.dataDir}
	c2.loadAdmin(false)
	if !c2.needsSetup() {
		t.Fatal("reset should return to first-run state")
	}
}

func changePw(c *Controller, ip, cur, next string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", "/api/password", strings.NewReader(`{"current":"`+cur+`","new":"`+next+`"}`))
	r.RemoteAddr = ip + ":1234"
	w := httptest.NewRecorder()
	c.handleChangePassword(w, r)
	return w
}

// Guesses at the current password on the change-password route are counted like failed sign-ins:
// after lockoutFails the route (and sign-in for that person from that address) answers 429, other
// addresses are unaffected, and a right password clears the count.
func TestChangePasswordLockout(t *testing.T) {
	c := authTestController(t)
	for i := 0; i < 3; i++ {
		if w := changePw(c, "10.0.0.9", "nope", "another good one"); w.Code != 403 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := changePw(c, "10.0.0.9", "correct horse", "another good one"); w.Code != 200 {
		t.Fatalf("right password after three wrong: %d %s", w.Code, w.Body)
	}
	// The person's own count is cleared; the address keeps its three (as after a good sign-in).
	if _, kept := c.loginFails["10.0.0.9\x00"+adminID]; kept || len(c.loginFails["10.0.0.9"]) != 3 {
		t.Fatalf("after a good change: %v", c.loginFails)
	}
	c.loginFails = map[string][]time.Time{}
	for i := 0; i < lockoutFails; i++ {
		if w := changePw(c, "10.0.0.9", "nope", "x"); w.Code != 403 {
			t.Fatalf("attempt %d: %d", i, w.Code)
		}
	}
	if w := changePw(c, "10.0.0.9", "another good one", "yet another one"); w.Code != 429 || w.Header().Get("Retry-After") == "" {
		t.Fatalf("expected lockout, got %d", w.Code)
	}
	if w := login(c, "10.0.0.9", "another good one"); w.Code != 429 {
		t.Fatalf("sign-in from the locked address: %d", w.Code)
	}
	if w := login(c, "10.0.0.10", "another good one"); w.Code != 200 {
		t.Fatalf("other address: %d", w.Code)
	}
}

// A session whose account was disabled counts for nothing: the gate goes by the token the handler
// will use, and the model APIs refuse a session or token of a disabled account.
func TestDisabledAccountCredentials(t *testing.T) {
	c := authTestController(t)
	c.users = append(c.users, &User{ID: "u1", Name: "sam", Role: roleUser}, &User{ID: "u2", Name: "kim", Role: roleUser, Disabled: true})
	c.sessions[sessionKey("s-kim")] = time.Now().Add(time.Hour)
	c.sessMeta[sessionKey("s-kim")] = sessionMeta{User: "u2"}
	c.apiTokens = []apiToken{{ID: "t1", Hash: hashAPIToken("opt_sam"), Owner: "u1"}, {ID: "t2", Hash: hashAPIToken("opt_kim"), Owner: "u2", Scope: "chat"}}
	r := httptest.NewRequest("GET", "/api/tasks", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "s-kim"})
	r.Header.Set("Authorization", "Bearer opt_sam")
	if u := c.identify(r); u == nil || u.ID != "u1" {
		t.Fatalf("identify = %+v, want the token's owner (the one the handler goes by)", u)
	}
	called := false
	h := c.authAPI(func(http.ResponseWriter, *http.Request) { called = true })
	for _, set := range []func(*http.Request){
		func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "s-kim"}) },
		func(r *http.Request) { r.Header.Set("Authorization", "Bearer opt_kim") },
	} {
		r := httptest.NewRequest("GET", "/v1/models", nil)
		set(r)
		w := httptest.NewRecorder()
		h(w, r)
		if w.Code != 401 || called {
			t.Fatalf("a disabled account reached the model API: %d", w.Code)
		}
		r = httptest.NewRequest("POST", "/v1/images/generations", nil)
		set(r)
		w = httptest.NewRecorder()
		c.authImages(func(http.ResponseWriter, *http.Request) { called = true })(w, r)
		if w.Code != 401 || called {
			t.Fatalf("a disabled account reached the image API: %d", w.Code)
		}
	}
	// A node cannot hide files from the size limit with a negative size, or wrap the total.
	for _, files := range [][]FileEntry{{{Path: "a", Bytes: -1}}, {{Path: "a", Bytes: 1 << 62}, {Path: "b", Bytes: 1 << 62}, {Path: "c", Bytes: 1 << 62}}} {
		if _, err := c.fetchJobFiles(context.Background(), "nd", "job", files, t.TempDir(), nil); err == nil {
			t.Fatalf("sizes %+v were accepted", files)
		}
	}
}

// A controller that ended in the middle of a backup left the part file in the backup folder for good. The next backup
// removes it, and nothing that may be somebody else's or still being written.
func TestScheduledBackupRemovesOldParts(t *testing.T) {
	c := authTestController(t)
	out := t.TempDir()
	enc, err := c.encrypt("a long passphrase")
	if err != nil {
		t.Fatal(err)
	}
	c.settings = Settings{BackupEnabled: true, BackupDir: out, BackupPassEnc: enc}
	put := func(name string, age time.Duration) {
		p := filepath.Join(out, name)
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		at := time.Now().Add(-age)
		os.Chtimes(p, at, at)
	}
	const week = 7 * 24 * time.Hour
	keep := []string{"photos.part", "outpost-backup-mine.opb.part", "my-outpost-backup-20260101-030000.opb.part", "outpost-backup-20260101-030000.opb.part.txt"}
	for _, n := range keep {
		put(n, week)
	}
	put("outpost-backup-20260101-030000.opb.part", week)
	put("outpost-backup-20260102-030000.opb.part", time.Hour) // another controller's, still being written
	os.Mkdir(filepath.Join(out, "outpost-backup-20260103-030000.opb.part"), 0o700)
	os.Chtimes(filepath.Join(out, "outpost-backup-20260103-030000.opb.part"), time.Now().Add(-week), time.Now().Add(-week))
	if err := c.runScheduledBackup(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(out, "outpost-backup-20260101-030000.opb.part")); !os.IsNotExist(err) {
		t.Errorf("the old part file is still there (%v)", err)
	}
	for _, n := range append(keep, "outpost-backup-20260102-030000.opb.part", "outpost-backup-20260103-030000.opb.part") {
		if _, err := os.Stat(filepath.Join(out, n)); err != nil {
			t.Errorf("%s was removed", n)
		}
	}
	if fs, _ := filepath.Glob(filepath.Join(out, "outpost-backup-*.opb")); len(fs) != 1 {
		t.Errorf("backups: %v", fs)
	}
}
