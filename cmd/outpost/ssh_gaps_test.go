package main

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"errors"
	"golang.org/x/crypto/ssh"
	"net"
	"net/http"
)

// Tests for SSH servers that mutation testing (testing/mutate) showed were missing: what is saved survives, and
// nothing runs on a server other than the one the person said yes to.

// Whatever is asked first after a restart, the saved servers are there. An add that forgot to read them would
// write a file with only the new one, and every other server's key would be gone.
func TestSSHServersSurviveARestart(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	restart := func() { c.sshs = sshStore{} }
	for name, there := range map[string]func() bool{
		"by id":     func() bool { return c.sshByID(id) != nil },
		"by name":   func() bool { s := c.sshByName(" NAS "); return s != nil && s.HostKey != "" && s.KeyEnc != "" },
		"for chats": func() bool { return strings.Join(c.sshChatNames(), ",") == "nas" },
		"a change":  func() bool { s, err := c.sshUpdate(id, func(*SSHServer) {}); return err == nil && s != nil },
		"the list": func() bool {
			rec := httptest.NewRecorder()
			c.handleListSSH(rec, nil)
			return strings.Contains(rec.Body.String(), `"nas"`)
		},
		"an attempt": func() bool { code, _ := do("POST", "/api/ssh-servers/nas/run", `{"command":"id"}`); return code == 200 },
	} {
		restart()
		if !there() {
			t.Errorf("first asked for after a restart, %s: the server is gone", name)
		}
	}
	restart()
	if code, v := do("POST", "/api/ssh-servers", `{"name":"two","host":" [2001:db8::1] ","user":"admin","auth":"password","password":"x"}`); code != 200 || v["host"] != "2001:db8::1" || v["port"] != float64(22) {
		t.Fatalf("add: %d %v", code, v)
	}
	restart()
	if c.sshByName("nas") == nil || c.sshByName("two") == nil {
		t.Fatal("adding a server after a restart lost one")
	}
	restart()
	if code, _ := do("DELETE", "/api/ssh-servers/"+id, ""); code != 200 {
		t.Errorf("delete: %d", code)
	}
	restart()
	if c.sshByName("nas") != nil || c.sshByName("two") == nil {
		t.Error("after a delete and a restart")
	}
}

// A damaged file is set aside, not overwritten, and the page still works.
func TestSSHDamagedFileIsKept(t *testing.T) {
	c, _, do := sshFixture(t)
	bad := `[{"id":"s1","name":"nas","key_enc":"precious"`
	if err := os.WriteFile(c.sshPath(), []byte(bad), 0o600); err != nil {
		t.Fatal(err)
	}
	if code, _ := do("POST", "/api/ssh-servers", `{"name":"two","host":"192.0.2.9","user":"admin","auth":"password","password":"x"}`); code != 200 {
		t.Fatal("cannot add a server")
	}
	if b, _ := os.ReadFile(c.sshPath() + ".bad"); string(b) != bad {
		t.Errorf("the damaged file was not kept: %q", b)
	}
	if n := len(c.sshs.items); n != 1 {
		t.Errorf("%d servers", n)
	}
}

// When a change cannot be written to disk, the person is told: it would be gone after a restart.
func TestSSHSaveFailureIsReported(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	if err := os.Remove(c.sshPath()); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(c.sshPath()+"/x", 0o700); err != nil { // a folder in its place: no write can succeed
		t.Fatal(err)
	}
	for _, r := range [][3]string{
		{"POST", "/api/ssh-servers", `{"name":"two","host":"192.0.2.9","user":"admin","auth":"password","password":"x"}`},
		{"POST", "/api/ssh-servers/" + id, `{"chat":false}`},
		{"DELETE", "/api/ssh-servers/" + id, ``},
	} {
		if code, v := do(r[0], r[1], r[2]); code != 500 || v["error"] == nil {
			t.Errorf("%s %s: %d %v", r[0], r[1], code, v)
		}
	}
}

func TestSSHLoginThatCannotBeUsed(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	before := srv.authCount()
	garbage, err := c.encrypt("not a key")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, want string
		set        func(*SSHServer)
	}{
		{"no key", "the key for this server cannot be read", func(s *SSHServer) { s.KeyEnc = "" }},
		{"another controller's key", "the key for this server cannot be read", func(s *SSHServer) { s.KeyEnc = "AAAA" }},
		{"damaged key", "the key for this server cannot be read", func(s *SSHServer) { s.KeyEnc = garbage }},
		{"no password", "no password is saved", func(s *SSHServer) { s.Auth = sshAuthPassword }},
		{"another controller's password", "no password is saved", func(s *SSHServer) { s.Auth, s.PasswordEnc = sshAuthPassword, "AAAA" }},
	} {
		s := *c.sshByID(id)
		tc.set(&s)
		if _, err := c.sshRun(context.Background(), &s, "id", time.Second); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
	if srv.authCount() != before || len(srv.commands()) != 0 {
		t.Error("a sign-in was tried anyway")
	}
	down := *c.sshByID(id)
	srv.ln.Close()
	if _, err := c.sshRun(context.Background(), &down, "id", time.Second); err == nil {
		t.Error("a server that is down: no error")
	}
}

// The yes on the card is for the server as it was shown. One that changed while the card was open gets nothing.
func TestSSHChangedWhileTheCardIsOpen(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	saved := *c.sshByID(id)
	a := c.chats["chat_a"]
	for name, change := range map[string]func(){
		"switched off for chats": func() { c.sshUpdate(id, func(s *SSHServer) { s.NoChat = true }) },
		"no longer trusted":      func() { c.sshUpdate(id, func(s *SSHServer) { s.HostKey = "" }) },
		"another address":        func() { c.sshUpdate(id, func(s *SSHServer) { s.Host = "localhost" }) },
		"another port":           func() { c.sshUpdate(id, func(s *SSHServer) { s.Port++ }) },
		"another user":           func() { c.sshUpdate(id, func(s *SSHServer) { s.User = "root" }) },
		"removed":                func() { c.sshs.mu.Lock(); c.sshs.items = nil; c.sshs.mu.Unlock() },
	} {
		c.sshs.mu.Lock()
		cp := saved
		c.sshs.items = []*SSHServer{&cp}
		c.sshs.mu.Unlock()
		ct := c.newClusterTools(a.ID, true, "")
		ct.ssh = true
		go func() {
			for range 500 { // the card is up: change the server, then say yes
				a.mu.Lock()
				p := a.Prompt
				a.mu.Unlock()
				if p != nil && p.State == "action" {
					change()
					body, _ := json.Marshal(map[string]string{"action": "yes", "id": p.ID})
					r := httptest.NewRequest("POST", "/x", strings.NewReader(string(body)))
					r.SetPathValue("id", a.ID)
					c.handleChatPrompt(httptest.NewRecorder(), r)
					return
				}
				time.Sleep(10 * time.Millisecond)
			}
		}()
		if out, ok := ct.exec(context.Background(), toolSSHRun, map[string]any{"server": "nas", "command": "id"}); ok || !strings.Contains(out, "nothing ran") {
			t.Errorf("%s: %q", name, out)
		}
	}
	if got := srv.commands(); len(got) != 0 {
		t.Errorf("ran %v", got)
	}
}

// A command that could not run, or was stopped, is in the audit log too, and the chat is told which of the two.
func TestSSHFailuresAreLogged(t *testing.T) {
	c, srv, do := sshFixture(t)
	sshAddTrusted(t, srv, do, "nas")
	tool := func() *clusterTools {
		ct := c.newClusterTools("chat_a", true, "")
		ct.ssh, ct.asked = true, true
		return ct
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(1500*time.Millisecond, cancel)
	ct := tool()
	if out, ok := ct.sshRunTool(ctx, "nas", "sleep", 30); ok || !strings.Contains(out, "may have changed something") {
		t.Errorf("stopped: %v %q", ok, out)
	}
	if n := strings.Join(ct.allNotes(), "\n"); !strings.Contains(n, "Stopped on nas: sleep") {
		t.Errorf("notes: %s", n)
	}
	srv.mu.Lock()
	srv.allowed = ""
	srv.mu.Unlock()
	ct = tool()
	if out, ok := ct.sshRunTool(context.Background(), "nas", "reboot", 5); ok || !strings.Contains(out, "Could not run it on nas") {
		t.Errorf("refused: %v %q", ok, out)
	}
	if n := strings.Join(ct.allNotes(), "\n"); !strings.Contains(n, "Could not run on nas: reboot") {
		t.Errorf("notes: %s", n)
	}
	log, _ := os.ReadFile(c.dataDir + "/audit.log")
	for _, want := range []string{"nas (started, then stopped", "nas (not run: "} {
		if !strings.Contains(string(log), want) {
			t.Errorf("the audit log does not say %q:\n%s", want, log)
		}
	}
}

// The model must not read a stopped, cut-off or silent command as one that worked.
func TestSSHResultText(t *testing.T) {
	for _, tc := range []struct {
		res       sshResult
		has, lack []string
	}{
		{sshResult{Stdout: "ok\n"}, []string{"Exit code: 0", "stdout:\nok"}, []string{"stderr", "cut", "printed nothing"}},
		{sshResult{Stderr: "bad\n", ExitCode: 2}, []string{"Exit code: 2", "stderr:\nbad"}, []string{"stdout", "printed nothing"}},
		{sshResult{ExitCode: -1, TimedOut: true}, []string{"did not finish in time", "printed nothing"}, []string{"Exit code"}},
		{sshResult{ExitCode: -1, Stdout: "x"}, []string{"without an exit code"}, []string{"Exit code:"}},
		{sshResult{Stdout: "x", Truncated: true}, []string{"the end is cut"}, nil},
		{sshResult{Stdout: "x", Background: true}, []string{"Exit code: 0", "still holds its output open", "nohup"}, []string{"did not finish"}},
		{sshResult{Stdout: " \n"}, []string{"It printed nothing."}, []string{"stdout"}},
	} {
		got := sshResultText("nas", &tc.res)
		for _, s := range tc.has {
			if !strings.Contains(got, s) {
				t.Errorf("%+v: %q is missing in %q", tc.res, s, got)
			}
		}
		for _, s := range tc.lack {
			if strings.Contains(got, s) {
				t.Errorf("%+v: %q is in %q", tc.res, s, got)
			}
		}
	}
	w := &capWriter{max: 4}
	fmt.Fprint(w, "ab")
	fmt.Fprint(w, "cd")
	if w.cut() || w.String() != "abcd" {
		t.Errorf("exactly full: %q, cut %v", w.String(), w.cut())
	}
	fmt.Fprint(w, "e")
	if !w.cut() || w.String() != "abcd" {
		t.Errorf("one byte more: %q, cut %v", w.String(), w.cut())
	}
	w = &capWriter{max: 4}
	fmt.Fprint(w, "abcdef")
	if !w.cut() || w.String() != "abcd" {
		t.Errorf("in one piece: %q, cut %v", w.String(), w.cut())
	}
}

// A pinned RSA key is asked for with the signatures servers still accept; "ssh-rsa" itself is refused by most.
func TestSSHHostKeyKinds(t *testing.T) {
	k, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	pub, err := ssh.NewPublicKey(&k.PublicKey)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sshHostKeyAlgos(pub), ","); got != "rsa-sha2-512,rsa-sha2-256" {
		t.Errorf("RSA: %s", got)
	}
	for in, want := range map[string]string{"[2001:db8::1]": "2001:db8::1", "2001:DB8::1": "2001:db8::1", " nas.example.local ": "nas.example.local", "a": "a"} {
		if got, err := sshCleanHost(in); err != nil || got != want {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
	for _, in := range []string{"", "[nas", "nas]", "[]", "nas.example.local:22", "a b"} {
		if got, err := sshCleanHost(in); err == nil {
			t.Errorf("%q was accepted as %q", in, got)
		}
	}
}

// Closing the page while a server is tested says nothing about the server.
func TestSSHTestGoesOnWithoutThePage(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	m := http.NewServeMux()
	c.sshRoutes(m)
	for _, what := range []string{"test", "scan"} {
		ctx, leave := context.WithCancel(context.Background())
		leave()
		r := httptest.NewRequest("POST", "/api/ssh-servers/"+id+"/"+what, strings.NewReader("{}")).WithContext(ctx)
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "adm"})
		m.ServeHTTP(httptest.NewRecorder(), r)
		if e := c.sshByID(id).Error; e != "" {
			t.Errorf("%s: a working server now says %q", what, e)
		}
	}
}

func TestSSHServerRemovedWhileItsKeyIsRead(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	c.sshs.dial = func(ctx context.Context, addr string) (net.Conn, error) {
		c.sshs.mu.Lock()
		c.sshs.items = nil
		c.sshs.mu.Unlock()
		return nil, errors.New("refused")
	}
	if code, v := do("POST", "/api/ssh-servers/"+id+"/scan", "{}"); code != 404 {
		t.Errorf("scan: %d %v", code, v)
	}
	if code, v := do("POST", "/api/ssh-servers", `{"name":"other","host":"192.0.2.7","user":"admin"}`); code != 404 {
		t.Errorf("add: %d %v", code, v)
	}
}

func TestSSHNewPasswordForgetsWhatTheOldOneDid(t *testing.T) {
	c, _, do := sshFixture(t)
	enc, err := c.encrypt("old")
	if err != nil {
		t.Fatal(err)
	}
	c.sshs.mu.Lock()
	c.sshLoadLocked()
	c.sshs.items = append(c.sshs.items, &SSHServer{ID: "s1", Name: "web01", Host: "192.0.2.7", Port: 22, User: "admin", Auth: sshAuthPassword, PasswordEnc: enc, Tested: time.Now(), Error: "the server refused the password"})
	c.sshs.mu.Unlock()
	if code, v := do("POST", "/api/ssh-servers/s1", `{"chat":true}`); code != 200 || c.sshByID("s1").Error == "" {
		t.Errorf("another setting: %d %v", code, v)
	}
	if code, v := do("POST", "/api/ssh-servers/s1", `{"password":"new"}`); code != 200 || c.sshByID("s1").Error != "" || !c.sshByID("s1").Tested.IsZero() {
		t.Errorf("a new password: %d %v", code, v)
	}
}
