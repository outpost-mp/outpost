package main

import (
	"bufio"
	"crypto/pbkdf2"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"time"
)

// The admin password lives in <data>/admin.json as a PBKDF2-SHA256 hash, so it
// persists across restarts, reboots and updates. Records from 0.1–0.2 (a plain
// salted SHA-256) still verify and are upgraded on the next successful sign-in.

const pbkdf2Iter = 600000

type adminRecord struct {
	Algo string `json:"algo,omitempty"` // "" = legacy salted sha256
	Iter int    `json:"iter,omitempty"`
	Salt string `json:"Salt"`
	Hash string `json:"Hash"`
}

func (c *Controller) adminPath() string { return filepath.Join(c.dataDir, "admin.json") }

func hashPassword(pw, salt string, iter int) string {
	k, err := pbkdf2.Key(sha256.New, pw, []byte(salt), iter, 32)
	if err != nil {
		return ""
	}
	return hex.EncodeToString(k)
}

// setAdminPassword stores a new password hash on disk and in memory.
func (c *Controller) setAdminPassword(pw string) error { return c.setUserPassword("", pw) }

// loadAdmin loads admin.json. A controller without one has no password yet: the
// web UI then asks for one on first visit (see setup.go). With reset true the
// stored password is removed first, so the next visitor chooses a new one.
// Outpost never generates a password, so there is nothing to print or log.
func (c *Controller) loadAdmin(reset bool) error {
	if reset {
		if err := c.loadUsers(); err != nil { // admin.json may still be the only record
			return err
		}
		c.mu.Lock()
		n := len(c.users)
		c.mu.Unlock()
		if n > 1 {
			return errors.New("there are other users: reset one password with 'outpost reset-password --user NAME' (clearing everything would lock them out)")
		}
		// Everyone is signed out: the file, what an older version kept beside it, and the sessions
		// "outpost controller --reset-password" loaded before it got here (kept in memory they would go on
		// working as the admin's, and the next save would write them back).
		for _, p := range []string{c.sessionsPath(), c.oldSessionMetaPath()} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		// The password goes last: if the session files could not be removed, the old password still stands.
		for _, p := range []string{c.usersPath() + ".bak", c.adminPath(), c.usersPath()} {
			if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
				return err
			}
		}
		c.mu.Lock()
		c.admin, c.users = adminRecord{}, nil
		clear(c.sessions)
		clear(c.sessMeta)
		c.mu.Unlock()
		return nil
	}
	if b, err := os.ReadFile(c.adminPath()); err == nil {
		var rec adminRecord
		if err := json.Unmarshal(b, &rec); err == nil && rec.Hash != "" {
			c.mu.Lock()
			c.admin = rec
			c.mu.Unlock()
		}
	}
	return c.loadUsers()
}

// needsSetup reports whether no admin password has been chosen yet.
func (c *Controller) needsSetup() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, u := range c.users {
		if u.Pw.Hash != "" {
			return false
		}
	}
	return true
}

func validNewPassword(pw string) error {
	if len(pw) < 8 {
		return errors.New("use at least 8 characters")
	}
	if len(pw) > 256 {
		return errors.New("password is too long")
	}
	return nil
}

// handleChangePassword lets the signed-in user choose a new password. Their other browser sessions are
// signed out; this one stays signed in.
func (c *Controller) handleChangePassword(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Current string `json:"current"`
		New     string `json:"new"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	me := c.me(r)
	// Wrong guesses at the current password count as failed sign-ins for this person at this address
	// (and for the address), so a stolen session or token cannot be used to guess the password without limit.
	ip := lockAddr(clientIP(r))
	c.mu.Lock()
	if c.loginFails == nil {
		c.loginFails = map[string][]time.Time{}
	}
	now := time.Now()
	nameKey := c.loginKeyLocked(ip, me.Name)
	locked, until := c.lockedLocked(nameKey, now)
	if l, u := c.lockedLocked(ip, now); l {
		locked, until = true, u
	}
	if !locked { // counted before the check and taken back on success, as in handleLogin
		c.loginFails[nameKey] = append(c.loginFails[nameKey], now)
		c.loginFails[ip] = append(c.loginFails[ip], now)
	}
	c.mu.Unlock()
	if locked {
		w.Header().Set("Retry-After", strconv.Itoa(int(time.Until(until).Seconds())+1))
		writeJSON(w, 429, map[string]string{"error": "too many wrong passwords; try again in " + time.Until(until).Round(time.Minute).String()})
		return
	}
	if c.authenticate(me.Name, req.Current) == nil {
		c.auditAs(me.ID, me.Name, ip, "user.password", "wrong current password")
		time.Sleep(500 * time.Millisecond)
		writeJSON(w, 403, map[string]string{"error": "the current password is wrong: type it again. An admin can make a reset link, or run outpost reset-password on the controller"})
		return
	}
	c.mu.Lock()
	delete(c.loginFails, nameKey)
	for i, t := range c.loginFails[ip] {
		if t.Equal(now) {
			c.loginFails[ip] = append(c.loginFails[ip][:i:i], c.loginFails[ip][i+1:]...)
			break
		}
	}
	if len(c.loginFails[ip]) == 0 {
		delete(c.loginFails, ip)
	}
	c.mu.Unlock()
	if err := validNewPassword(req.New); err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	if err := c.canSave("a new password"); err != nil {
		writeJSON(w, 507, map[string]string{"error": err.Error()})
		return
	}
	if err := c.setUserPassword(me.Name, req.New); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	keep := cookieSession(r)
	c.mu.Lock()
	for s := range c.sessions {
		m := c.sessMeta[s].User
		if m == "" {
			m = adminID
		}
		if s != keep && m == me.ID {
			delete(c.sessions, s)
			delete(c.sessMeta, s)
		}
	}
	c.saveSessionsLocked()
	c.mu.Unlock()
	c.audit(r, "user.password", "changed")
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// readPassword prompts on the terminal without echo (Linux/macOS).
func readPassword(prompt string) string {
	fmt.Print(prompt)
	echoOff := false
	if st, err := os.Stdin.Stat(); err == nil && st.Mode()&os.ModeCharDevice != 0 && runtime.GOOS != "windows" {
		cmd := exec.Command("stty", "-echo")
		cmd.Stdin = os.Stdin
		echoOff = cmd.Run() == nil
	}
	line, _ := bufio.NewReader(os.Stdin).ReadString('\n')
	if echoOff {
		cmd := exec.Command("stty", "echo")
		cmd.Stdin = os.Stdin
		_ = cmd.Run()
		fmt.Println()
	}
	return strings.TrimRight(line, "\r\n")
}
