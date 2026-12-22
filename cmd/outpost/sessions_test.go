package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func sessionTestController(dir string) *Controller {
	return &Controller{dataDir: dir, sessions: map[sessKey]time.Time{}, sessMeta: map[sessKey]sessionMeta{},
		users: []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u1", Name: "kim", Role: roleUser}}}
}

// userOfCookie is who the controller takes a cookie for ("" when it does not sign in).
func userOfCookie(c *Controller, cookie string) string {
	r := httptest.NewRequest("GET", "/api/state", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cookie})
	if u := c.identify(r); u != nil {
		return u.ID
	}
	return ""
}

func TestSessionsStoredHashed(t *testing.T) {
	dir := t.TempDir()
	c := sessionTestController(dir)
	c.mu.Lock()
	tok := c.newSessionLocked(httptest.NewRequest("POST", "/api/login", nil), "u1")
	c.mu.Unlock()
	b, err := os.ReadFile(c.sessionsPath())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(b), tok) {
		t.Fatal("sessions.json holds the token itself")
	}
	c2 := sessionTestController(dir) // a restart
	c2.loadSessions()
	if got := userOfCookie(c2, tok); got != "u1" {
		t.Fatalf("after a restart the cookie signs in %q, want u1", got)
	}
	hash := string(sessionKey(tok))
	if !strings.Contains(string(b), hash) {
		t.Fatal("sessions.json does not hold the hash")
	}
	if got := userOfCookie(c2, hash); got != "" {
		t.Fatalf("the stored hash signs in as %q", got)
	}

	// What versions before the hashing do with this file (their loadSessions, word for word): nothing may load,
	// or the hash would work as a cookie after a rollback.
	var m map[string]time.Time
	if json.Unmarshal(b, &m) == nil {
		t.Fatal("an older version can parse sessions.json and would take the hashes for tokens")
	}
}

func TestOldSessionsCarryOver(t *testing.T) {
	dir := t.TempDir()
	c := sessionTestController(dir)
	now := time.Now()
	write := func(path string, v any) {
		t.Helper()
		b, _ := json.Marshal(v)
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	admin, kim, expired, noRecord := randHex(32), randHex(32), randHex(32), randHex(32)
	old := map[string]time.Time{admin: now.Add(time.Hour), kim: now.Add(time.Hour), expired: now.Add(-time.Hour), noRecord: now.Add(time.Hour)}
	meta := map[string]sessionMeta{admin: {IP: "192.0.2.1"}, kim: {User: "u1", UA: "Firefox"}, expired: {User: "u1"}}
	copyDir := filepath.Join(c.agentDir(), "state-before-9.9.9")
	for _, d := range []string{dir, copyDir, filepath.Join(dir, ".before-restore-20260101-000000")} {
		write(filepath.Join(d, "sessions.json"), old)
		write(filepath.Join(d, "sessions.json.meta"), meta)
	}
	write(filepath.Join(copyDir, "settings.json"), map[string]string{})

	c.loadSessions()
	for i := 0; i < 2; i++ { // converted, then loaded from the new file
		for tok, want := range map[string]string{admin: adminID, kim: "u1", expired: "", noRecord: ""} {
			if got := userOfCookie(c, tok); got != want {
				t.Errorf("load %d: cookie signs in %q, want %q", i+1, got, want)
			}
		}
		if m := c.sessMeta[sessionKey(kim)]; m.UA != "Firefox" {
			t.Errorf("load %d: the session's record was lost: %+v", i+1, m)
		}
		c = sessionTestController(dir)
		c.loadSessions()
	}
	_ = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		b, _ := os.ReadFile(p)
		for tok := range old {
			if strings.Contains(string(b), tok) {
				t.Errorf("%s still holds a session token", p)
			}
		}
		return nil
	})
	if _, err := os.Stat(filepath.Join(copyDir, "settings.json")); err != nil {
		t.Error("the rest of the state copy must stay:", err)
	}
}

// A start that was cut off after converting the file finishes removing the tokens at the next one.
func TestSessionTokenCleanupResumes(t *testing.T) {
	for _, resetPassword := range []bool{false, true} { // reset-password removes sessions.json but not the record file
		c := sessionTestController(t.TempDir())
		if !resetPassword {
			c.saveSessionsLocked()
		}
		copyDir := filepath.Join(c.agentDir(), "state-before-9.9.9")
		if err := os.MkdirAll(copyDir, 0o700); err != nil {
			t.Fatal(err)
		}
		left := []string{c.oldSessionMetaPath(), filepath.Join(copyDir, "sessions.json")}
		for _, p := range left {
			if err := os.WriteFile(p, []byte(`{"tok":{}}`), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		c.loadSessions()
		for _, p := range left {
			if _, err := os.Stat(p); !os.IsNotExist(err) {
				t.Errorf("reset-password %v: %s is still there: %v", resetPassword, p, err)
			}
		}
	}
}
