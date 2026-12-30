package main

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"net"
	"net/http"
	"net/netip"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Login hardening (0.7): failed-login lockout, a list of signed-in
// sessions, and named API tokens for scripts. Tokens are stored hashed.
//
// Lockout: lockoutFails wrong passwords for one name from one address lock only that name
// at that address, so one person's typos (or someone guessing at their name) never lock out
// the others behind the same address, and nobody can lock a person out from elsewhere.
// lockoutAddrFails wrong sign-ins from one address, whatever the names, lock the address,
// so guessing across many names is still stopped.

const (
	lockoutFails     = 10
	lockoutAddrFails = 30
	lockoutWindow    = 15 * time.Minute
	sessionTTL       = 7 * 24 * time.Hour
)

type sessionMeta struct {
	Created time.Time `json:"created"`
	IP      string    `json:"ip"`
	UA      string    `json:"ua"`
	User    string    `json:"user,omitempty"` // user id; empty (saved before 1.0.0) is the admin
}

type apiToken struct {
	ID       string    `json:"id"`
	Name     string    `json:"name"`
	Hash     string    `json:"hash"`
	Created  time.Time `json:"created"`
	LastUsed time.Time `json:"last_used,omitempty"`
	// Scope "chat" limits the token to the OpenAI-compatible /v1 API (and the Anthropic and Ollama ones); "images" adds /v1/images;
	// "mcp" allows only the MCP endpoint (mcp_server.go); "run" only starts headless saved tasks and reads their
	// status (templates.go); "" is full access.
	Scope string `json:"scope,omitempty"`
	Owner string `json:"owner,omitempty"` // user id; empty (saved before 1.0.0) is the admin
	// ApproveHeld lets a full-access token approve a plan that is held for a click (Task.HoldReason: outside
	// text was involved). Off unless chosen when the token was made, so tokens from before it cannot.
	ApproveHeld bool `json:"approve_held,omitempty"`
}

// heldPlanBlocked reports whether this request may NOT approve a plan that is held for a click: it came
// with an API token (no signed-in browser session) and that token was not given the right when it was made.
func (c *Controller) heldPlanBlocked(r *http.Request) bool {
	if r.Context().Value(mcpCallKey{}) != nil {
		return true // made for an MCP client (mcpLocal): never the owner's click
	}
	if r.Context().Value(msgUserKey{}) != nil {
		return true // made for a messaging app (msgCall): a held plan is read and approved in Outpost
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, found := c.liveSessionLocked(r); found && c.sessionUserLocked(k) != nil { // as identify judges it
		return false
	}
	if i := c.bearerAPIToken(r); i >= 0 {
		return !(c.apiTokens[i].ApproveHeld && c.apiTokens[i].Scope == "")
	}
	return false
}

// viaTokenOnly reports whether the request came with an API token and no signed-in browser session.
func (c *Controller) viaTokenOnly(r *http.Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, found := c.liveSessionLocked(r); found && c.sessionUserLocked(k) != nil { // as identify judges it
		return false
	}
	return c.bearerAPIToken(r) >= 0
}

// heldPlanRefusal is what a token without the right is told about a plan held because of outside text; for one that
// waits for the owner's answer (Task.OpenAsk), see heldRefusalLocked.
const (
	heldPlanRefusal = "this plan is held for a click because text from outside was involved; " + heldPlanHow
	heldPlanHow     = "approve it in the web UI, or use a full-access token created with \"May approve held plans\""
)

// heldRefusalLocked names the reason the plan is held for a click (clickHoldLocked). t.mu is held.
func (t *Task) heldRefusalLocked() string {
	if t.HoldReason == "" {
		return "this plan is held for a click: " + t.OpenAsk + "; " + heldPlanHow
	}
	return heldPlanRefusal
}

func clientIP(r *http.Request) string {
	h, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		h = r.RemoteAddr
	}
	// All of them: some proxies (HAProxy) add a line of their own instead of adding to the client's, and reading
	// only the first line would take the client's word for its address.
	return forwardedClient(h, strings.Join(r.Header.Values("X-Forwarded-For"), ","))
}

// sweepAuthLocked drops expired sessions and old failed-sign-in records; must hold c.mu. They are otherwise only
// removed when touched, which is harmless but never frees an address that never came back.
func (c *Controller) sweepAuthLocked(now time.Time) {
	changed, settled := false, c.clk.settled(now)
	for k, s := range c.sessions {
		if settled && s.Expires.Sub(now) > sessionTTL+clockFuture { // made while the clock was ahead: it must not last for years
			s.Expires = now.Add(sessionTTL)
			c.sessions[k] = s
			changed = true
		} else if settled && now.After(s.Expires) {
			delete(c.sessions, k)
			changed = true
		}
	}
	if changed {
		c.saveSessionsLocked()
	}
	if settled {
		c.clampInvitesLocked(now)
	}
	for ip, ts := range c.loginFails {
		if len(ts) == 0 || now.Sub(ts[len(ts)-1]) >= lockoutWindow {
			delete(c.loginFails, ip)
		}
	}
}

// Keys of c.loginFails: the bare address counts every failed sign-in from it, loginKeyLocked
// one person's failures from it, and attemptKey the failed setup and invite-link attempts.
//
// loginKeyLocked keys by the account the typed name means (the first admin for no name), so
// spellings that reach the same account share one count; a name that is nobody's is counted
// under a short hash of itself, so typed text is never kept or shown. Must hold c.mu.
func (c *Controller) loginKeyLocked(ip, name string) string {
	var u *User
	if strings.TrimSpace(name) == "" {
		u = c.userByIDLocked(adminID)
	} else {
		u = c.userByNameLocked(name)
	}
	if u == nil {
		// Each name that is nobody's has its own count, as each account has: with one count for all of
		// them, ten wrong guesses locked every made-up name while real names still had their password
		// checked, which told a visitor which names exist. Only a short hash of the name is kept.
		sum := sha256.Sum256([]byte(strings.ToLower(strings.TrimSpace(name))))
		return ip + "\x00?" + hex.EncodeToString(sum[:6])
	}
	return ip + "\x00" + u.ID
}
func attemptKey(ip string) string { return lockAddr(ip) + "\x01" }

// lockAddr is the address failed attempts are counted under. One IPv6 machine has a whole /64 of addresses to
// itself and could take a new one for every guess, so those count together. Link-local ones stay apart: every
// machine on the network shares that /64.
func lockAddr(ip string) string {
	a, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	if a = a.Unmap(); a.Is4() || a.IsLinkLocalUnicast() || a.IsLoopback() {
		return a.String()
	}
	return netip.PrefixFrom(a.WithZone(""), 64).Masked().String()
}

// lockoutLimit is how many failures lock a key of c.loginFails.
func lockoutLimit(key string) int {
	if strings.ContainsAny(key, "\x00\x01") {
		return lockoutFails
	}
	return lockoutAddrFails
}

// lockoutLabelLocked is how a locked key is shown in Settings; must hold c.mu.
func (c *Controller) lockoutLabelLocked(key string) string {
	if ip, id, ok := strings.Cut(key, "\x00"); ok {
		if u := c.userByIDLocked(id); id != "" && u != nil {
			return u.Name + " at " + ip
		}
		return "unknown names at " + ip
	}
	if ip, ok := strings.CutSuffix(key, "\x01"); ok {
		return "setup and invite links at " + ip
	}
	return "everyone at " + key
}

// lockedLocked reports whether a key of c.loginFails is locked out; must hold c.mu.
func (c *Controller) lockedLocked(ip string, now time.Time) (bool, time.Time) {
	var keep []time.Time
	for _, t := range c.loginFails[ip] {
		if now.Sub(t) < lockoutWindow {
			keep = append(keep, t)
		}
	}
	if len(keep) == 0 {
		delete(c.loginFails, ip)
		return false, time.Time{}
	}
	c.loginFails[ip] = keep
	if len(keep) >= lockoutLimit(ip) {
		return true, keep[len(keep)-1].Add(lockoutWindow)
	}
	return false, time.Time{}
}

func (c *Controller) lockoutStatus() (failures int, locked []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	for ip := range c.loginFails {
		if l, _ := c.lockedLocked(ip, now); l {
			locked = append(locked, c.lockoutLabelLocked(ip))
		}
	}
	for k, v := range c.loginFails {
		if !strings.Contains(k, "\x00") { // a failed sign-in is also counted under its address
			failures += len(v)
		}
	}
	sort.Strings(locked)
	locked = slices.Compact(locked) // several unknown names at one address read the same
	return
}

// sessionID names a session in the web UI's list.
func sessionID(k sessKey) string { return hashSecret("session-id", string(k))[:12] }

func hashAPIToken(secret string) string {
	h := sha256.Sum256([]byte(secret))
	return hex.EncodeToString(h[:])
}

// newSessionLocked creates a session for a login and returns the token for the cookie; must hold c.mu.
func (c *Controller) newSessionLocked(r *http.Request, userID string) string {
	tok := randHex(32)
	now := time.Now()
	k := sessionKey(tok)
	ua := r.UserAgent()
	ua = clipBytes(ua, 200)
	c.sessions[k] = savedSession{now.Add(sessionTTL), sessionMeta{Created: now, IP: clientIP(r), UA: ua, User: userID}}
	c.saveSessionsLocked()
	return tok
}

// bearerAPIToken returns the index of the API token in the request, or -1.
func (c *Controller) bearerAPIToken(r *http.Request) int {
	h := r.Header.Get("Authorization")
	tok := ""
	switch {
	case strings.HasPrefix(h, "Bearer "):
		tok = strings.TrimSpace(h[7:])
	case r.Header.Get("X-Api-Key") != "": // Anthropic clients send the key this way
		tok = strings.TrimSpace(r.Header.Get("X-Api-Key"))
	default:
		return -1
	}
	sum := hashAPIToken(tok)
	for i, t := range c.apiTokens {
		if subtle.ConstantTimeCompare([]byte(sum), []byte(t.Hash)) == 1 {
			return i
		}
	}
	return -1
}

// authSession is like auth but accepts only a browser session: managing
// tokens, sessions, TLS and backups is not something a script token may do.
func (c *Controller) authSession(h http.HandlerFunc) http.HandlerFunc {
	return c.authWith(h, false)
}

// authRun is auth that also accepts a token with scope "run" (only the saved-task run and status routes use it).
func (c *Controller) authRun(h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if c.runTokenOK(r) {
			if c.admitted(w, r) {
				return
			}
			h(w, r)
			return
		}
		c.auth(h)(w, r)
	}
}

type runTokenKey struct{}

// runTokenOK accepts a bearer token with scope "run" and remembers that on the request.
func (c *Controller) runTokenOK(r *http.Request) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	i := c.bearerAPIToken(r)
	if i < 0 || c.apiTokens[i].Scope != "run" {
		return false
	}
	owner := c.tokenUserLocked(&c.apiTokens[i])
	if owner == nil {
		return false
	}
	*r = *r.WithContext(context.WithValue(r.Context(), userKey{}, owner))
	if isDue(c.apiTokens[i].LastUsed, time.Now(), time.Minute) {
		c.apiTokens[i].LastUsed = time.Now()
		c.saveAPITokensLocked()
	}
	*r = *r.WithContext(context.WithValue(r.Context(), runTokenKey{}, true))
	return true
}

func viaRunToken(r *http.Request) bool { v, _ := r.Context().Value(runTokenKey{}).(bool); return v }

func (c *Controller) auth(h http.HandlerFunc) http.HandlerFunc { return c.authWith(h, true) }

func (c *Controller) authWith(h http.HandlerFunc, allowToken bool) http.HandlerFunc {
	return c.authCheck(h, allowToken, false)
}

// admitted is asked by every sign-in wrapper at the point where it has let a request in. In a running
// controller it says no and the handler runs. The access table test (access_table_test.go) sets admitHook, which
// answers the request there instead: it asks "would this caller get in?" of every route without running one.
func (c *Controller) admitted(w http.ResponseWriter, r *http.Request) bool {
	if c.admitHook == nil {
		return false
	}
	c.admitHook(w, r)
	return true
}

// authCheck is the sign-in wrapper behind auth, authSession, authAdmin and authAdminToken: a browser session,
// or with allowToken a Full access API token; with adminOnly the account must be an admin.
func (c *Controller) authCheck(h http.HandlerFunc, allowToken, adminOnly bool) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		ok := false
		var who *User
		c.mu.Lock()
		if who = c.inAppUserLocked(r); who != nil {
			ok = true // a request the controller made itself for a messaging app (messaging_acts.go)
		} else if k, found := c.liveSessionLocked(r); found {
			if who = c.sessionUserLocked(k); who != nil {
				ok = true
			}
		}
		if !ok && allowToken {
			if i := c.bearerAPIToken(r); i >= 0 && c.apiTokens[i].Scope == "" && c.tokenUserLocked(&c.apiTokens[i]) != nil {
				ok = true
				who = c.tokenUserLocked(&c.apiTokens[i])
				withToken(r, c.apiTokens[i])
				if isDue(c.apiTokens[i].LastUsed, time.Now(), time.Minute) {
					c.apiTokens[i].LastUsed = time.Now()
					c.saveAPITokensLocked()
				}
			}
		}
		c.mu.Unlock()
		if !ok {
			writeJSON(w, 401, map[string]string{"error": msgSignIn})
			return
		}
		c.withUser(r, who)
		if adminOnly && !who.isAdmin() {
			writeJSON(w, 403, map[string]string{"error": msgAdminOnly})
			return
		}
		if c.admitted(w, r) {
			return
		}
		h(w, r)
	}
}

// loginTurn waits until a sign-in may have its password checked, and says so with ok; loginDone must follow. It is
// refused only when wrong passwords have locked the name or the address. Sign-ins that are still being checked are no
// failures, but each could become one, so together with the failures they may not pass the limit either: sign-ins sent
// side by side cannot buy extra guesses, and the ones over it wait a moment. They used to count as failures, and 40
// people signing in at once through one proxy were told "too many failed sign-ins".
func (c *Controller) loginTurn(ctx context.Context, addr, nameKey string) (what string, until time.Time, ok bool) {
	for {
		woke := c.loginWake.wait()
		c.mu.Lock()
		now := time.Now()
		if l, u := c.lockedLocked(addr, now); l {
			c.mu.Unlock()
			return "from this address", u, false
		}
		if l, u := c.lockedLocked(nameKey, now); l {
			c.mu.Unlock()
			return "for this name from this address", u, false
		}
		if len(c.loginFails[addr])+c.loginBusy[addr] < lockoutLimit(addr) && len(c.loginFails[nameKey])+c.loginBusy[nameKey] < lockoutLimit(nameKey) {
			if c.loginBusy == nil {
				c.loginBusy = map[string]int{}
			}
			c.loginBusy[addr]++
			c.loginBusy[nameKey]++
			c.mu.Unlock()
			return "", time.Time{}, true
		}
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", time.Time{}, false
		case <-woke:
		}
	}
}

// loginDone ends a turn from loginTurn. A wrong password counts against the name and the address. A good one clears that
// person's count; the address keeps its own, or one account could reset it between guesses at others.
func (c *Controller) loginDone(addr, nameKey string, good bool) {
	c.mu.Lock()
	for _, k := range []string{addr, nameKey} {
		if c.loginBusy[k]--; c.loginBusy[k] <= 0 {
			delete(c.loginBusy, k)
		}
		if !good {
			if c.loginFails == nil {
				c.loginFails = map[string][]time.Time{}
			}
			c.loginFails[k] = append(c.loginFails[k], time.Now())
		}
	}
	if good {
		delete(c.loginFails, nameKey)
	}
	c.mu.Unlock()
	c.loginWake.fire()
}

func (c *Controller) handleLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	addr := lockAddr(ip)
	var req struct{ Name, Password string }
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req)
	c.mu.Lock()
	nameKey := c.loginKeyLocked(addr, req.Name)
	c.mu.Unlock()
	if what, until, ok := c.loginTurn(r.Context(), addr, nameKey); !ok {
		if r.Context().Err() != nil {
			return // the browser is gone
		}
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(until).Seconds())+1))
		writeJSON(w, 429, map[string]string{"error": "too many failed sign-ins " + what + "; try again in " + time.Until(until).Round(time.Minute).String()})
		return
	}
	who := c.authenticate(req.Name, req.Password)
	c.loginDone(addr, nameKey, who != nil)
	if who == nil {
		// A name that no account has is not written down: people type their password into the name box by
		// mistake, and the audit log is kept for a long time and goes into support bundles.
		typed := req.Name
		c.mu.Lock()
		if strings.TrimSpace(typed) != "" && c.userByNameLocked(typed) == nil {
			typed = "(a name no account has)"
		}
		c.mu.Unlock()
		c.auditAs("", typed, ip, "login.fail", "")
		time.Sleep(500 * time.Millisecond)
		writeJSON(w, 401, map[string]string{"error": "wrong name or password: check both and try again"})
		return
	}
	c.mu.Lock()
	if u := c.userByIDLocked(who.ID); u == nil || u.Disabled || u.Pw != who.Pw { // changed since the check: that ended every session, and this one must not outlive it
		c.mu.Unlock()
		writeJSON(w, 401, map[string]string{"error": "this account was changed just now: sign in again"})
		return
	}
	tok := c.newSessionLocked(r, who.ID)
	c.mu.Unlock()
	c.signInsSavedNow()
	c.auditAs(who.ID, who.Name, ip, "login", "")
	setSessionCookie(w, tok, sessionTTL)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleLogout(w http.ResponseWriter, r *http.Request) {
	if k := cookieSession(r); k != "" {
		c.mu.Lock()
		delete(c.sessions, k)
		c.saveSessionsLocked()
		c.mu.Unlock()
		c.signInsSavedNow()
	}
	clearSessionCookie(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- sessions list ----

func (c *Controller) handleListSessions(w http.ResponseWriter, r *http.Request) {
	cur := cookieSession(r)
	me := c.me(r)
	c.mu.Lock()
	out := []map[string]any{}
	for k, s := range c.sessions {
		if time.Now().After(s.Expires) || s.owner() != me.ID {
			continue // a person sees only their own sessions
		}
		out = append(out, map[string]any{"id": sessionID(k), "created": s.Created, "expires": s.Expires, "ip": s.IP, "ua": s.UA, "current": k == cur})
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool { return out[i]["created"].(time.Time).After(out[j]["created"].(time.Time)) })
	writeJSON(w, 200, out)
}

func (c *Controller) handleRevokeSession(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	me := c.me(r)
	c.mu.Lock()
	c.endSessionsLocked(func(k sessKey, s savedSession) bool { return sessionID(k) == id && s.owner() == me.ID })
	c.mu.Unlock()
	c.signInsSavedNow()
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleLogoutAll(w http.ResponseWriter, r *http.Request) {
	me := c.me(r)
	c.mu.Lock()
	c.endSessionsLocked(func(_ sessKey, s savedSession) bool { return s.owner() == me.ID })
	c.mu.Unlock()
	c.msgForgetUser(me.ID, "you signed out everywhere")
	c.signInsSavedNow()
	clearSessionCookie(w)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- API tokens ----

func (c *Controller) apiTokensPath() string { return filepath.Join(c.dataDir, "api_tokens.json") }

func (c *Controller) loadAPITokens() {
	_ = c.loadList("API tokens", c.apiTokensPath(), "Programs that use a token need a new one.", decodeInto(&c.apiTokens))
}

// saveAPITokensLocked must be called with c.mu held.
func (c *Controller) saveAPITokensLocked() {
	b, _ := json.MarshalIndent(c.apiTokens, "", "  ")
	c.files.write(c.apiTokensPath(), b, 0o600, keepNoOld) // asyncwrite.go
}

func (c *Controller) handleListAPITokens(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	out := []map[string]any{}
	me := c.me(r)
	for _, t := range c.apiTokens {
		o := t.Owner
		if o == "" {
			o = adminID
		}
		if o != me.ID && !me.isAdmin() {
			continue // a user sees only their own tokens
		}
		ou := ""
		if u := c.userByIDLocked(o); u != nil {
			ou = u.Name
		}
		out = append(out, map[string]any{"id": t.ID, "name": t.Name, "created": t.Created, "last_used": t.LastUsed, "scope": t.Scope, "owner": ou, "mine": o == me.ID, "approve_held": t.ApproveHeld})
	}
	c.mu.Unlock()
	writeJSON(w, 200, out)
}

func (c *Controller) handleNewAPIToken(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name, Scope string
		ApproveHeld bool `json:"approve_held"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	name := strings.TrimSpace(req.Name)
	if req.ApproveHeld && req.Scope != "" {
		writeJSON(w, 400, map[string]string{"error": "only a full-access token can approve held plans"})
		return
	}
	if req.Scope != "" && req.Scope != "chat" && req.Scope != "images" && req.Scope != "mcp" && req.Scope != "run" {
		writeJSON(w, 400, map[string]string{"error": "scope must be empty (full access), chat, images, mcp or run"})
		return
	}
	if name == "" || len(name) > 60 {
		writeJSON(w, 400, map[string]string{"error": "give the token a name (up to 60 characters)"})
		return
	}
	if err := c.canSave("a new token"); err != nil {
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	secret := "opt_" + randHex(24)
	c.mu.Lock()
	// One person cannot use up everyone's room: 50 each, 500 in all.
	mine, owner := 0, c.me(r).ID
	for _, t := range c.apiTokens {
		if t.Owner == owner || t.Owner == "" && owner == adminID { // one from before accounts is the admin's
			mine++
		}
	}
	if mine >= maxTokensPerPerson || len(c.apiTokens) >= maxTokensTotal {
		c.mu.Unlock()
		writeJSON(w, 400, map[string]string{"error": "too many tokens; revoke some first"})
		return
	}
	t := apiToken{ID: randHex(6), Name: name, Hash: hashAPIToken(secret), Created: time.Now(), Scope: req.Scope, Owner: c.me(r).ID, ApproveHeld: req.ApproveHeld}
	c.apiTokens = append(c.apiTokens, t)
	c.saveAPITokensLocked()
	c.mu.Unlock()
	c.signInsSavedNow()
	c.audit(r, "token.create", name)
	writeJSON(w, 200, map[string]any{"id": t.ID, "name": t.Name, "token": secret})
}

// API token limits: per person and for the whole controller.
const (
	maxTokensPerPerson = 50
	maxTokensTotal     = 500
)

func (c *Controller) handleRevokeAPIToken(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	me := c.me(r)
	c.mu.Lock()
	keep := c.apiTokens[:0]
	for _, t := range c.apiTokens {
		o := t.Owner
		if o == "" {
			o = adminID
		}
		if t.ID != id || (o != me.ID && !me.isAdmin()) {
			keep = append(keep, t)
		}
	}
	c.apiTokens = keep
	c.saveAPITokensLocked()
	c.mu.Unlock()
	c.signInsSavedNow()
	writeJSON(w, 200, map[string]bool{"ok": true})
}
