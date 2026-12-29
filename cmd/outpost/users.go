package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

// Users (1.0.0): the controller has named accounts with a role, either "admin" (everything, as before) or
// "user" (their own chats, projects and settings, plus the cluster as a read-only view; see userdata.go).
// users.json holds them with PBKDF2 hashes. A controller upgraded from 0.x gets one admin called "admin" made
// from admin.json, which is left on disk (and kept in step with that account's password) so a rollback still
// signs in. The first admin's id is always "admin", and anything saved without an owner belongs to that id.

const (
	roleAdmin  = "admin"
	roleUser   = "user"
	adminID    = "admin"
	inviteLife = 24 * time.Hour
)

type User struct {
	ID         string      `json:"id"`
	Name       string      `json:"name"`
	Role       string      `json:"role"`
	Pw         adminRecord `json:"pw"`
	Created    time.Time   `json:"created"`
	LastLogin  time.Time   `json:"last_login,omitempty"`
	Disabled   bool        `json:"disabled,omitempty"`
	Paid       bool        `json:"paid,omitempty"` // permission: may use paid cloud models (Claude, OpenRouter)
	InviteHash string      `json:"invite_hash,omitempty"`
	InviteExp  time.Time   `json:"invite_exp,omitempty"`
	Prefs      UserPrefs   `json:"prefs,omitempty"` // per-person defaults (userprefs.go)
}

func (u *User) isAdmin() bool { return u != nil && u.Role == roleAdmin }

// userView is what the API shows: never the hash.
type userView struct {
	ID        string    `json:"id"`
	Name      string    `json:"name"`
	Role      string    `json:"role"`
	Created   time.Time `json:"created"`
	LastLogin time.Time `json:"last_login,omitempty"`
	Disabled  bool      `json:"disabled"`
	Paid      bool      `json:"paid"`
	Pending   bool      `json:"pending"` // invited, no password yet
}

func (u *User) view() userView {
	return userView{ID: u.ID, Name: u.Name, Role: u.Role, Created: u.Created, LastLogin: u.LastLogin, Disabled: u.Disabled, Paid: u.Paid || u.isAdmin(), Pending: u.Pw.Hash == ""}
}

func (c *Controller) usersPath() string { return filepath.Join(c.dataDir, "users.json") }

// loadUsers reads users.json, or makes the admin account from admin.json on the first start of 1.0.0. A file that is
// there but cannot be read is an error, never "no accounts yet": that would replace everyone's account with one admin.
func (c *Controller) loadUsers() error {
	defer c.usersSavedNow() // once c.mu is free: a command that only wanted to read them ends right after this
	c.mu.Lock()
	defer c.mu.Unlock()
	c.users = nil
	if err := c.loadItem(func() string { return "the accounts" }, c.usersPath(), decodeList(&c.users)); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("the accounts in %s cannot be read (%w): put the file back from a backup, or move it and users.json.bak away to start with the first admin only", c.usersPath(), err)
	}
	refreshCopy(c.usersPath())
	if len(c.users) == 0 && c.admin.Hash != "" {
		c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin, Pw: c.admin, Created: time.Now()}}
		c.saveUsersLocked()
	}
	return nil
}

// saveUsersLocked: a caller that answers a person waits with usersSavedNow. c.mu must be held.
func (c *Controller) saveUsersLocked() {
	b, _ := json.MarshalIndent(c.users, "", " ")
	c.files.write(c.usersPath(), b, 0o600, keepNoOld) // a removed account or an old password must not come back with the previous copy
	// Keep admin.json in step with the primary admin so rolling back to 0.x still signs in.
	if u := c.userByIDLocked(adminID); u != nil && u.Pw.Hash != "" {
		c.admin = u.Pw
		ab, _ := json.Marshal(u.Pw)
		c.files.write(c.adminPath(), ab, 0o600, keepPlain)
	}
}

func (c *Controller) userByIDLocked(id string) *User {
	for _, u := range c.users {
		if u.ID == id {
			return u
		}
	}
	return nil
}

func (c *Controller) userByNameLocked(name string) *User {
	name = strings.TrimSpace(name)
	for _, u := range c.users {
		if sameName(u.Name, name) {
			return u
		}
	}
	return nil
}

func (c *Controller) adminCountLocked() int {
	n := 0
	for _, u := range c.users {
		if u.isAdmin() && !u.Disabled && u.Pw.Hash != "" { // an invited admin who has not set a password cannot sign in yet
			n++
		}
	}
	return n
}

// setUserPassword stores a new password for the named user; "" means the primary admin. It creates that admin when no user exists yet.
func (c *Controller) setUserPassword(name, pw string) error {
	rec := adminRecord{Algo: "pbkdf2-sha256", Iter: pbkdf2Iter, Salt: randHex(16)}
	rec.Hash = hashPassword(pw, rec.Salt, rec.Iter)
	defer c.usersSavedNow() // once c.mu is free
	c.mu.Lock()
	defer c.mu.Unlock()
	var u *User
	if name == "" {
		if u = c.userByIDLocked(adminID); u == nil {
			u = &User{ID: adminID, Name: "admin", Role: roleAdmin, Created: time.Now()}
			c.users = append([]*User{u}, c.users...)
		}
	} else if u = c.userByNameLocked(name); u == nil {
		return errors.New("there is no user called " + name)
	}
	u.Pw, u.InviteHash, u.InviteExp = rec, "", time.Time{}
	c.saveUsersLocked()
	return nil
}

// hiddenInName are characters nobody sees: with them two accounts could look the same, or a name read backwards. The two
// joiners stay, because Persian, Hindi and many emoji are written with them.
func hiddenInName(r rune) bool {
	switch r {
	case 0x34F, 0x115F, 0x1160, 0x3164, 0xFFA0: // blanks that count as letters or marks
		return true
	}
	return r != 0x200C && r != 0x200D && !(r >= 0xE0020 && r <= 0xE007F) && (unicode.IsControl(r) || unicode.In(r, unicode.Cf, unicode.Zl, unicode.Zp))
}

// sameName compares account names: without regard to capitals, or to how an accented letter is stored (a Mac can send
// it as two characters).
func sameName(a, b string) bool { return strings.EqualFold(norm.NFC.String(a), norm.NFC.String(b)) }

func validUserName(n string) error {
	n = strings.TrimSpace(n)
	if n == "" || utf8.RuneCountInString(n) > 40 || !utf8.ValidString(n) {
		return errors.New("a name is 1 to 40 characters")
	}
	before := rune(0)
	for _, r := range n {
		// A joiner, a variation selector or a tag means something only after a letter or picture that takes it.
		loose := before < 0x80 && (r == 0x200C || r == 0x200D || r >= 0xFE00 && r <= 0xFE0F || r >= 0xE0000 && r <= 0xE01EF)
		before = r
		if r < 32 || strings.ContainsRune("<>\"'&/\\", r) || hiddenInName(r) || loose {
			return errors.New("that name has a character that is not allowed: use letters, digits, spaces, dots, dashes and underscores")
		}
	}
	return nil
}

// authenticate checks a name and password. An empty name means the primary admin (old sign-in pages send none).
// It always hashes, so a wrong name takes as long as a wrong password.
func (c *Controller) authenticate(name, pw string) *User {
	c.mu.Lock()
	var u *User
	if strings.TrimSpace(name) == "" {
		u = c.userByIDLocked(adminID)
	} else {
		u = c.userByNameLocked(name)
	}
	var rec adminRecord
	if u != nil {
		rec = u.Pw
	}
	c.mu.Unlock()
	if rec.Hash == "" {
		_ = hashPassword(pw, "outpost-unknown-user", pbkdf2Iter)
		return nil
	}
	var got string
	if rec.Algo == "pbkdf2-sha256" {
		got = hashPassword(pw, rec.Salt, rec.Iter)
	} else {
		got = hashSecret(rec.Salt, pw)
	}
	if got == "" || subtle.ConstantTimeCompare([]byte(got), []byte(rec.Hash)) != 1 {
		return nil
	}
	c.mu.Lock()
	if u.Pw != rec { // changed while this one was checked: only the new password counts from here on
		c.mu.Unlock()
		return c.authenticate(name, pw)
	}
	defer c.mu.Unlock()
	if u.Disabled {
		return nil
	}
	u.LastLogin = time.Now()
	if rec.Algo != "pbkdf2-sha256" { // upgrade an old hash
		nr := adminRecord{Algo: "pbkdf2-sha256", Iter: pbkdf2Iter, Salt: randHex(16)}
		nr.Hash = hashPassword(pw, nr.Salt, nr.Iter)
		u.Pw = nr
	}
	c.saveUsersLocked()
	cp := *u
	return &cp
}

// ---- who is asking ----

type userKey struct{}

// me is the signed-in user of a request. Handlers called without the auth wrappers (tests) act as the admin.
func (c *Controller) me(r *http.Request) *User {
	if u, ok := r.Context().Value(userKey{}).(*User); ok && u != nil {
		return u
	}
	return &User{ID: adminID, Name: "admin", Role: roleAdmin}
}

func (c *Controller) withUser(r *http.Request, u *User) {
	*r = *r.WithContext(context.WithValue(r.Context(), userKey{}, u))
}

// sessionUserLocked is the active user a session belongs to (sessions saved before 1.0.0 belong to the admin).
func (c *Controller) sessionUserLocked(k sessKey) *User {
	return c.activeUserLocked(c.sessions[k].owner())
}

// activeUserLocked is a copy of an enabled user. With no users loaded at all (a bare Controller in a test) the admin is assumed.
func (c *Controller) activeUserLocked(id string) *User {
	if len(c.users) == 0 && id == adminID {
		return &User{ID: adminID, Name: "admin", Role: roleAdmin}
	}
	u := c.userByIDLocked(id)
	if u == nil || u.Disabled {
		return nil
	}
	cp := *u
	return &cp
}

func (c *Controller) tokenUserLocked(t *apiToken) *User {
	id := t.Owner
	if id == "" {
		id = adminID
	}
	return c.activeUserLocked(id)
}

// authAdmin is authSession for routes only admins may use.
func (c *Controller) authAdmin(h http.HandlerFunc) http.HandlerFunc {
	return c.authCheck(h, false, true)
}

// revokeUserLocked signs a user out everywhere and removes their API tokens.
func (c *Controller) revokeUserLocked(id string) {
	c.endSessionsLocked(func(_ sessKey, s savedSession) bool { return s.owner() == id })
	c.msgForgetUser(id, "your access to Outpost was ended or reset")
	keep := c.apiTokens[:0]
	for _, t := range c.apiTokens {
		o := t.Owner
		if o == "" {
			o = adminID
		}
		if o != id {
			keep = append(keep, t)
		}
	}
	c.apiTokens = keep
	c.saveAPITokensLocked()
}

// ---- handlers ----

func (c *Controller) handleMe(w http.ResponseWriter, r *http.Request) {
	u := c.me(r)
	if tok, old := sessionToken(r); old {
		c.mu.Lock()
		s, found := c.sessions[sessionKey(tok)]
		c.mu.Unlock()
		if left := time.Until(s.Expires); found && left > 0 {
			setSessionCookie(w, tok, left)
			http.SetCookie(w, &http.Cookie{Name: oldSessionCookie, Path: "/", MaxAge: -1})
		}
	}
	writeJSON(w, 200, map[string]any{"id": u.ID, "name": u.Name, "role": u.Role, "paid": u.Paid || u.isAdmin(), "prefs": c.prefsView(u.ID), "brand": c.brandView(), "own_net": c.ownNetMode()})
}

func (c *Controller) handleListUsers(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	out := make([]userView, 0, len(c.users))
	for _, u := range c.users {
		out = append(out, u.view())
	}
	c.mu.Unlock()
	sort.SliceStable(out, func(i, j int) bool { return out[i].Created.Before(out[j].Created) })
	writeJSON(w, 200, out)
}

func newInvite() (token, hash string) {
	token = randHex(24)
	return token, hashAPIToken(token)
}

func (c *Controller) handleCreateUser(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name string `json:"name"`
		Role string `json:"role"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	req.Name = strings.TrimSpace(req.Name)
	if err := validUserName(req.Name); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if req.Role == "" {
		req.Role = roleUser
	}
	if req.Role != roleUser && req.Role != roleAdmin {
		writeJSON(w, 400, map[string]string{"error": "role must be admin or user"})
		return
	}
	if err := c.canSave("a new account"); err != nil {
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	tok, hash := newInvite()
	c.mu.Lock()
	if c.userByNameLocked(req.Name) != nil {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "there is already a user with that name"})
		return
	}
	u := &User{ID: "u" + randHex(6), Name: req.Name, Role: req.Role, Created: time.Now(), InviteHash: hash, InviteExp: time.Now().Add(inviteLife)}
	c.users = append(c.users, u)
	c.saveUsersLocked()
	v := u.view()
	c.mu.Unlock()
	c.usersSavedNow()
	c.audit(r, "user.create", req.Name+" ("+req.Role+")")
	writeJSON(w, 200, map[string]any{"user": v, "invite": "/#/invite/" + tok, "expires": time.Now().Add(inviteLife)})
}

// userChange is what an admin changes about an account; nil leaves it as it is.
type userChange struct {
	Name     *string `json:"name"`
	Role     *string `json:"role"`
	Disabled *bool   `json:"disabled"`
	Paid     *bool   `json:"paid"`
}

// handleUpdateUser changes a user's role, permission, name or disabled flag. The last admin cannot be demoted or disabled.
func (c *Controller) handleUpdateUser(w http.ResponseWriter, r *http.Request) {
	var req userChange
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	code, out := c.updateUser(r, req)
	c.usersSavedNow()
	if req.Disabled != nil {
		c.signInsSavedNow() // disabling signs the person out and ends their tokens
	}
	writeJSON(w, code, out)
}

func (c *Controller) updateUser(r *http.Request, req userChange) (int, any) {
	code, out, after := c.updateUserLocking(r, req)
	for _, f := range after { // what must wait until c.mu is free
		f()
	}
	return code, out
}

func (c *Controller) updateUserLocking(r *http.Request, req userChange) (code int, out any, after []func()) {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.userByIDLocked(r.PathValue("id"))
	if u == nil {
		return 404, map[string]string{"error": gone("user")}, nil
	}
	was := *u
	if req.Name != nil {
		n := strings.TrimSpace(*req.Name)
		if err := validUserName(n); err != nil {
			return 400, map[string]string{"error": err.Error()}, nil
		}
		if o := c.userByNameLocked(n); o != nil && o != u {
			return 409, map[string]string{"error": "there is already a user with that name"}, nil
		}
		u.Name = n
	}
	if req.Role != nil {
		if *req.Role != roleUser && *req.Role != roleAdmin {
			*u = was // the name above is part of the same refused change
			return 400, map[string]string{"error": "role must be admin or user"}, nil
		}
		u.Role = *req.Role
	}
	if req.Disabled != nil {
		u.Disabled = *req.Disabled
	}
	if req.Paid != nil {
		u.Paid = *req.Paid
	}
	if was.isAdmin() && !was.Disabled && was.Pw.Hash != "" && (!u.isAdmin() || u.Disabled) && c.adminCountLocked() == 0 {
		*u = was
		return 409, map[string]string{"error": "there must always be one active admin"}, nil
	}
	stop := u.Disabled && !was.Disabled
	if stop {
		c.revokeUserLocked(u.ID)
		u.InviteHash, u.InviteExp = "", time.Time{} // a link made before must not work again if the account is switched back on
	}
	c.saveUsersLocked()
	v, id, name := u.view(), u.ID, u.Name
	after = append(after, func() { c.audit(r, "user.update", name) })
	if was.isAdmin() && !u.isAdmin() {
		// Sharing a skill with everyone is an admin's right: it ends with the role.
		after = append(after, func() { c.unshareSkillsOf(id) })
	}
	if stop {
		// Nothing keeps writing files, running commands or pushing for an account that is off.
		after = append(after, func() {
			c.stopWorkOf(id, "", "the account was switched off")
			for _, h := range c.sealed {
				h.wake.fire()
			}
		})
	}
	return 200, v, after
}

// handleUserInvite makes a fresh one-time link: for someone who forgot their password, or whose first link expired.
func (c *Controller) handleUserInvite(w http.ResponseWriter, r *http.Request) {
	if err := c.canSave("a new link"); err != nil {
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	tok, hash := newInvite()
	c.mu.Lock()
	u := c.userByIDLocked(r.PathValue("id"))
	if u == nil {
		c.mu.Unlock()
		writeJSON(w, 404, map[string]string{"error": gone("user")})
		return
	}
	if u.Disabled { // the link would not open, and would come alive when the account is enabled
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "this account is disabled: enable it first, then make a link"})
		return
	}
	u.InviteHash, u.InviteExp = hash, time.Now().Add(inviteLife)
	c.saveUsersLocked()
	name := u.Name
	c.mu.Unlock()
	c.usersSavedNow()
	c.audit(r, "user.invite", name)
	writeJSON(w, 200, map[string]any{"invite": "/#/invite/" + tok, "expires": time.Now().Add(inviteLife)})
}

// inviteOpen: a link made while the clock was ahead does not stay good until then.
func inviteOpen(exp, now time.Time) bool {
	return now.Before(exp) && exp.Sub(now) <= inviteLife+clockFuture
}

// clampInvitesLocked ends links from the future: without it they would work again shortly before the date they carry.
func (c *Controller) clampInvitesLocked(now time.Time) {
	changed := false
	for _, u := range c.users {
		if u.InviteHash != "" && now.Before(u.InviteExp) && !inviteOpen(u.InviteExp, now) {
			u.InviteExp, changed = now.Add(inviteLife), true
		}
	}
	if changed {
		c.saveUsersLocked()
	}
}

func (c *Controller) inviteUserLocked(tok string) *User {
	h := hashAPIToken(tok)
	for _, u := range c.users {
		if u.InviteHash != "" && subtle.ConstantTimeCompare([]byte(u.InviteHash), []byte(h)) == 1 && inviteOpen(u.InviteExp, time.Now()) && !u.Disabled {
			return u
		}
	}
	return nil
}

func (c *Controller) handleInviteInfo(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	u := c.inviteUserLocked(r.PathValue("token"))
	c.mu.Unlock()
	if u == nil {
		writeJSON(w, 404, map[string]string{"error": "this link has expired or was already used; ask an admin for a new one"})
		return
	}
	writeJSON(w, 200, map[string]string{"name": u.Name})
}

// handleInviteAccept sets the password through a one-time link and signs the person in.
func (c *Controller) handleInviteAccept(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r)
	c.mu.Lock()
	if c.loginFails == nil {
		c.loginFails = map[string][]time.Time{}
	}
	locked, until := c.lockedLocked(attemptKey(ip), time.Now())
	c.mu.Unlock()
	if locked {
		writeJSON(w, 429, map[string]string{"error": "too many attempts from this address; try again in " + time.Until(until).Round(time.Minute).String()})
		return
	}
	var req struct {
		Password string `json:"password"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if err := validNewPassword(req.Password); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	// Looked up before the password is hashed, which is slow on purpose: a made-up link must cost next to
	// nothing. The link may be used up meanwhile, so it is looked up again after it.
	find := func() *User { // returns with c.mu held when it finds somebody
		c.mu.Lock()
		u := c.inviteUserLocked(r.PathValue("token"))
		if u == nil {
			c.loginFails[attemptKey(ip)] = append(c.loginFails[attemptKey(ip)], time.Now())
			c.mu.Unlock()
			writeJSON(w, 404, map[string]string{"error": "this link has expired or was already used; ask an admin for a new one"})
		}
		return u
	}
	if find() == nil {
		return
	}
	c.mu.Unlock()
	rec := adminRecord{Algo: "pbkdf2-sha256", Iter: pbkdf2Iter, Salt: randHex(16)}
	rec.Hash = hashPassword(req.Password, rec.Salt, rec.Iter)
	u := find()
	if u == nil {
		return
	}
	u.Pw, u.InviteHash, u.InviteExp, u.LastLogin = rec, "", time.Time{}, time.Now()
	// A password reset through a link also signs the person out everywhere else, and ends their API tokens:
	// a reset made because someone else got in must not leave that someone a token.
	c.revokeUserLocked(u.ID)
	c.saveUsersLocked()
	tok := c.newSessionLocked(r, u.ID)
	name := u.Name
	c.mu.Unlock()
	c.usersSavedNow()
	c.signInsSavedNow()
	c.auditAs(u.ID, name, ip, "user.password", "set through an invite link")
	setSessionCookie(w, tok, sessionTTL)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// ---- audit log ----

const (
	auditMax  = 5 << 20
	auditPage = 200 // entries the page shows
)

type auditEntry struct {
	T      time.Time `json:"t"`
	User   string    `json:"user"`
	UserID string    `json:"user_id,omitempty"`
	IP     string    `json:"ip,omitempty"`
	Action string    `json:"action"`
	Detail string    `json:"detail,omitempty"`
}

func (c *Controller) audit(r *http.Request, action, detail string) {
	u := c.me(r)
	c.auditAs(u.ID, u.Name, clientIP(r), action, detail)
}

const (
	auditNameMax   = 64
	auditDetailMax = 300
)

// clipAudit cuts s to at most n bytes without splitting a character, marking the cut.
func clipAudit(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n] + "…"
}

// auditAs appends one line to audit.log (sign-ins, user and permission changes, tokens). It rolls over at 5 MB.
func (c *Controller) auditAs(id, name, ip, action, detail string) {
	if c.dataDir == "" {
		return
	}
	name, detail = clipAudit(name, auditNameMax), clipAudit(detail, auditDetailMax) // a long name cannot bloat the log
	b, _ := json.Marshal(auditEntry{T: time.Now(), User: name, UserID: id, IP: ip, Action: action, Detail: detail})
	c.auditMu.Lock()
	defer c.auditMu.Unlock()
	p := filepath.Join(c.dataDir, "audit.log")
	if st, err := os.Stat(p); err == nil && st.Size() > auditMax {
		_ = os.Rename(p, p+".1")
	}
	c.writeAuditLocked(p) // what waited goes first, which also makes room for this one
	line := append(b, '\n')
	if len(c.auditHeld)+len(line) > auditHeldMax {
		c.auditDropped++
		return
	}
	c.auditHeld = append(c.auditHeld, line...)
	c.writeAuditLocked(p)
}

// auditHeldMax bounds the entries that wait in memory while the disk takes nothing; later ones are dropped and counted.
const auditHeldMax = 1 << 20

// writeAuditLocked appends the waiting entries, all or none: half a line would swallow the next entry. c.auditMu is held.
func (c *Controller) writeAuditLocked(p string) {
	if len(c.auditHeld) == 0 {
		return
	}
	f, err := os.OpenFile(p, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		return
	}
	defer f.Close()
	st, err := f.Stat()
	if err != nil {
		return
	}
	if c.auditDropped > 0 {
		b, _ := json.Marshal(auditEntry{T: time.Now(), Action: "audit.dropped", Detail: fmt.Sprintf("entries not kept because the disk was full: %d", c.auditDropped)})
		c.auditHeld, c.auditDropped = append(c.auditHeld, append(b, '\n')...), 0
	}
	if n, err := f.Write(c.auditHeld); err != nil {
		if n > 0 && f.Truncate(st.Size()) != nil {
			c.auditHeld = c.auditHeld[n:] // Windows does not shorten a file opened for appending: go on after what was written
		}
		return
	}
	_ = flushFile(f) // who changed an account must be known after a power cut too
	c.auditHeld = nil
}

// flushAudit writes entries that a full disk held back.
func (c *Controller) flushAudit() {
	c.auditMu.Lock()
	defer c.auditMu.Unlock()
	c.writeAuditLocked(filepath.Join(c.dataDir, "audit.log"))
}

func (c *Controller) handleAudit(w http.ResponseWriter, r *http.Request) {
	c.auditMu.Lock()
	p := filepath.Join(c.dataDir, "audit.log")
	b, _ := os.ReadFile(p)
	b = append(b, c.auditHeld...)
	if bytes.Count(b, []byte("\n")) < auditPage { // just rolled over: the page goes on into the file before
		old, _ := os.ReadFile(p + ".1")
		b = append(old, b...)
	}
	c.auditMu.Unlock()
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	out := []auditEntry{}
	for i := len(lines) - 1; i >= 0 && len(out) < auditPage; i-- {
		var e auditEntry
		if json.Unmarshal([]byte(lines[i]), &e) == nil {
			out = append(out, e)
		}
	}
	writeJSON(w, 200, out)
}
