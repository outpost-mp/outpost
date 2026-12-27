package main

// Browser sign-in sessions as the controller keeps them. The browser holds a random token in the
// outpost_session cookie; the controller keeps only its SHA-256, in memory and in sessions.json, so reading
// the data folder does not give a cookie to sign in with (the token is 256 random bits, so a plain hash is
// enough, as for API tokens).
//
// sessions.json up to 1.5.10 was a bare list of tokens with the who and where in sessions.json.meta. loadSessions
// takes those over, so an update signs nobody out. The new shape is deliberately one an older Outpost cannot
// parse: it must not read a hash as if it were a token, because the hash itself would then sign in. A rollback
// therefore signs everyone out; that loses nothing else, so stateSchema stays as it is.

import (
	"encoding/json"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"time"
)

// sessKey is the hash of a session token: what c.sessions is keyed by. It is its own type so
// a cookie value cannot be used as a key without going through sessionKey.
type sessKey string

func sessionKey(token string) sessKey { return sessKey(hashAPIToken(token)) }

// cookieSession is the key of the session cookie a request carries ("" without one). It says nothing about
// whether that session exists; see liveSessionLocked.
func cookieSession(r *http.Request) sessKey {
	tok, _ := sessionToken(r)
	if tok == "" {
		return ""
	}
	return sessionKey(tok)
}

// The session cookie's name starts with __Host- because cookies ignore the port: a script on another port of this host,
// such as Hermes's or OpenClaw's page, could set one of the same name for a longer path, which the browser would then send first.
// With this name a browser takes it for the path "/" only, where the HttpOnly one stands in the way.
const (
	sessionCookie    = "__Host-outpost_session"
	oldSessionCookie = "outpost_session" // set before 2026-12-27, still accepted alone; handleMe replaces it
)

// sessionToken is the token a request's cookie carries, and whether it is under the old name.
func sessionToken(r *http.Request) (tok string, old bool) {
	if ck, err := r.Cookie(sessionCookie); err == nil {
		return ck.Value, false
	}
	if ck, err := r.Cookie(oldSessionCookie); err == nil {
		return ck.Value, true
	}
	return "", false
}

func setSessionCookie(w http.ResponseWriter, tok string, lasts time.Duration) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Value: tok, Path: "/", HttpOnly: true, Secure: true, SameSite: http.SameSiteStrictMode, MaxAge: int(lasts.Seconds())})
}

func clearSessionCookie(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: sessionCookie, Path: "/", HttpOnly: true, Secure: true, MaxAge: -1})
	http.SetCookie(w, &http.Cookie{Name: oldSessionCookie, Path: "/", MaxAge: -1})
}

// liveSessionLocked finds the unexpired session a request's cookie belongs to; must hold c.mu. Whether its
// account may still sign in is for sessionUserLocked.
func (c *Controller) liveSessionLocked(r *http.Request) (sessKey, bool) {
	k := cookieSession(r)
	if k == "" {
		return "", false
	}
	s, found := c.sessions[k]
	return k, found && time.Now().Before(s.Expires)
}

const sessionsFormat = 2

type sessionsFile struct {
	Format   int                      `json:"format"`
	Sessions map[sessKey]savedSession `json:"sessions"`
}

// savedSession is one sign-in, whole: the same record in memory and in sessions.json, so ending it is one delete.
type savedSession struct {
	Expires time.Time `json:"expires"`
	sessionMeta
}

// owner is the user a session belongs to (sessions saved before 1.0.0 belong to the admin).
func (s savedSession) owner() string { return ownerID(s.User) }

// endSessionsLocked ends the sessions end picks and saves; must hold c.mu. Call signInsSavedNow after unlocking.
func (c *Controller) endSessionsLocked(end func(sessKey, savedSession) bool) {
	maps.DeleteFunc(c.sessions, end)
	c.saveSessionsLocked()
}

func (c *Controller) sessionsPath() string { return filepath.Join(c.dataDir, "sessions.json") }

// loadSessions runs once at start-up, before the web server.
func (c *Controller) loadSessions() {
	b, err := os.ReadFile(c.sessionsPath())
	if err != nil {
		if os.IsNotExist(err) { // signed out by reset-password
			c.dropTokenFiles()
		}
		return
	}
	now := time.Now()
	keepOld := !c.clk.settled(now) // refused while they look expired, but there again once the clock is right
	var f sessionsFile
	if json.Unmarshal(b, &f) == nil && f.Format == sessionsFormat {
		for k, s := range f.Sessions {
			if keepOld || now.Before(s.Expires) {
				c.sessions[k] = s
			}
		}
		c.dropTokenFiles() // when the start that converted the file was cut off before it got to this
		return
	}
	var old map[string]time.Time
	var meta map[string]sessionMeta
	if json.Unmarshal(b, &old) != nil {
		return
	}
	if mb, err := os.ReadFile(c.oldSessionMetaPath()); err == nil {
		_ = json.Unmarshal(mb, &meta)
	}
	ownerless := 0
	for tok, exp := range old {
		if !now.Before(exp) {
			continue
		}
		m, ok := meta[tok]
		if !ok { // nobody knows whose session it is, and "nobody's" would mean the admin's: drop it
			ownerless++
			continue
		}
		k := sessionKey(tok)
		c.sessions[k] = savedSession{exp, m}
	}
	if ownerless > 0 {
		log.Printf("sessions: signed out %d browser(s): the older version's record of whose they are is missing", ownerless)
	}
	// Written in place, not in the background: the tokens may only be removed once the hashes are on disk.
	if err := writeFileAtomic(c.sessionsPath(), c.encodeSessionsLocked(), 0o600); err != nil {
		log.Printf("sessions: could not save them hashed, trying again at the next sign-in or start: %v", explainErr(err))
		return
	}
	c.dropTokenFiles()
}

// oldSessionMetaPath was only written before format 2; its keys are session tokens.
func (c *Controller) oldSessionMetaPath() string { return c.sessionsPath() + ".meta" }

// dropTokenFiles removes what an older version left with tokens in it: the record file, and the sessions in
// the state copies it took before updates (saveStateBeforeUpdate) and in what a restore set aside. The record file goes last, because its
// presence is what says there is something to remove.
func (c *Controller) dropTokenFiles() {
	if _, err := os.Lstat(c.oldSessionMetaPath()); err != nil {
		return
	}
	copies, _ := filepath.Glob(filepath.Join(c.agentDir(), "state-before-*", "sessions.json*"))
	aside, _ := filepath.Glob(filepath.Join(c.dataDir, ".before-restore-*", "sessions.json*"))
	for _, p := range append(append(copies, aside...), c.oldSessionMetaPath()) {
		if err := os.Remove(p); err != nil {
			log.Printf("sessions: could not remove %s, which holds sign-ins from an older version: %v", p, explainErr(err))
			return
		}
	}
}

func (c *Controller) encodeSessionsLocked() []byte {
	b, _ := json.Marshal(sessionsFile{Format: sessionsFormat, Sessions: c.sessions})
	return b
}

// saveSessionsLocked must be called with c.mu held.
func (c *Controller) saveSessionsLocked() {
	c.files.write(c.sessionsPath(), c.encodeSessionsLocked(), 0o600, keepPlain) // asyncwrite.go
}
