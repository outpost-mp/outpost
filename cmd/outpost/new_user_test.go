package main

import (
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

// What a first-time user ran into when following the docs on a clean machine (docs/roadmap/new-user-walkthrough.md).

func TestErrGitHubNamesTheHourlyLimit(t *testing.T) {
	limited := &http.Response{StatusCode: 403, Header: http.Header{}}
	limited.Header.Set("X-RateLimit-Remaining", "0")
	limited.Header.Set("X-RateLimit-Reset", strconv.FormatInt(time.Now().Add(10*time.Minute+30*time.Second).Unix(), 10))
	if s := errGitHub(limited).Error(); !strings.Contains(s, "60 requests an hour") || !strings.Contains(s, "in about 11 min") {
		t.Errorf("used-up limit: %q", s)
	}
	limited.Header.Set("X-RateLimit-Reset", "junk")
	if s := errGitHub(limited).Error(); !strings.Contains(s, "within the hour") {
		t.Errorf("limit without a time: %q", s)
	}
	for code, remaining := range map[int]string{403: "12", 500: "0", 404: ""} {
		r := &http.Response{StatusCode: code, Header: http.Header{}}
		r.Header.Set("X-RateLimit-Remaining", remaining)
		if s := errGitHub(r).Error(); s != "GitHub: "+httpSays(code) {
			t.Errorf("%d with %q left: %q", code, remaining, s)
		}
	}
}

func TestCLIAskSaysItWaitsForPipedInput(t *testing.T) {
	s := newMoreStub(t)
	defer s.Close()
	oldIn, oldPiped, oldHint := cliStdin, cliStdinPiped, cliStdinHint
	defer func() { cliStdin, cliStdinPiped, cliStdinHint = oldIn, oldPiped, oldHint }()
	cliStdinPiped = func() bool { return true }
	cliStdinHint = 10 * time.Millisecond
	pr, pw := io.Pipe()
	time.AfterFunc(300*time.Millisecond, func() { pw.Close() })
	cliStdin = pr
	code, out, e := s.run(t, "tok", "ask", "hello")
	if code != 0 || !strings.HasPrefix(out, "echo: hello") || !strings.Contains(e, "--no-stdin") {
		t.Fatalf("%d %q %q", code, out, e)
	}
}

// Typing a new admin password used to write a user list with only the admin in it.
func TestResetPasswordKeepsOtherUsers(t *testing.T) {
	c := freshController(t)
	if w := setupPost(c, "10.0.0.5", "a long enough one"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	c.mu.Lock()
	c.users = append(c.users, &User{ID: "u_sam", Name: "sam", Role: roleUser})
	c.saveUsersLocked()
	c.mu.Unlock()
	if err := os.WriteFile(filepath.Join(c.dataDir, "tls.crt"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	old, answer := askPassword, "a new long password"
	defer func() { askPassword = old }()
	askPassword = func(prompt string) string {
		if strings.Contains(prompt, "blank") {
			t.Errorf("offered a blank password that would be refused: %q", prompt)
		}
		return answer
	}
	if err := runResetPassword([]string{"--data", c.dataDir}); err != nil {
		t.Fatal(err)
	}
	c2 := &Controller{dataDir: c.dataDir}
	if err := c2.loadAdmin(false); err != nil {
		t.Fatal(err)
	}
	if len(c2.users) != 2 || c2.authenticate("", "a new long password") == nil {
		t.Fatalf("%d users after the reset, want 2 and the new password", len(c2.users))
	}
	answer = ""
	if err := runResetPassword([]string{"--data", c.dataDir}); err == nil {
		t.Fatal("a blank password must change nothing when there are other users")
	}
}
