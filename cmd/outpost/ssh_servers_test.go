package main

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"outpost/internal/netguard"
)

// sshTestServer is a small SSH server on 127.0.0.1 that runs made-up commands.
type sshTestServer struct {
	t        *testing.T
	ln       net.Listener
	mu       sync.Mutex
	hostKey  ssh.Signer
	allowed  string        // the authorized_keys line that may sign in ("" = none)
	password string        // the password that may sign in ("" = none)
	stuck    bool          // accept the sign-in, then never answer a session
	auths    int           // sign-in attempts seen
	ran      []string      // commands run
	hold     chan struct{} // closed when the test ends: programs left running in the background end then
}

func newSSHTestServer(t *testing.T) *sshTestServer {
	t.Helper()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	s := &sshTestServer{t: t, ln: ln, hold: make(chan struct{})}
	s.newHostKey()
	t.Cleanup(func() { ln.Close(); close(s.hold) })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go s.serve(conn)
		}
	}()
	return s
}

func (s *sshTestServer) newHostKey() {
	_, priv, _ := ed25519.GenerateKey(rand.Reader)
	k, _ := ssh.NewSignerFromKey(priv)
	s.mu.Lock()
	s.hostKey = k
	s.mu.Unlock()
}

func (s *sshTestServer) fingerprint() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return ssh.FingerprintSHA256(s.hostKey.PublicKey())
}

func (s *sshTestServer) port() int { return s.ln.Addr().(*net.TCPAddr).Port }

func (s *sshTestServer) commands() []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.ran...)
}

func (s *sshTestServer) authCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.auths
}

func (s *sshTestServer) serve(conn net.Conn) {
	defer conn.Close()
	cfg := &ssh.ServerConfig{
		PublicKeyCallback: func(_ ssh.ConnMetadata, key ssh.PublicKey) (*ssh.Permissions, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.auths++
			if s.allowed != "" && strings.HasPrefix(s.allowed, sshKeyLine(key)) {
				return nil, nil
			}
			return nil, fmt.Errorf("key not allowed")
		},
		PasswordCallback: func(_ ssh.ConnMetadata, pw []byte) (*ssh.Permissions, error) {
			s.mu.Lock()
			defer s.mu.Unlock()
			s.auths++
			if s.password != "" && string(pw) == s.password {
				return nil, nil
			}
			return nil, fmt.Errorf("wrong password")
		},
	}
	s.mu.Lock()
	cfg.AddHostKey(s.hostKey)
	s.mu.Unlock()
	sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
	if err != nil {
		return
	}
	defer sc.Close()
	go ssh.DiscardRequests(reqs)
	for nc := range chans {
		if nc.ChannelType() != "session" {
			nc.Reject(ssh.Prohibited, "sessions only")
			continue
		}
		s.mu.Lock()
		stuck := s.stuck
		s.mu.Unlock()
		if stuck {
			continue // never confirm the channel
		}
		ch, creqs, err := nc.Accept()
		if err != nil {
			return
		}
		go func() {
			defer ch.Close()
			for req := range creqs {
				if req.Type != "exec" {
					req.Reply(false, nil)
					continue
				}
				var p struct{ Command string }
				ssh.Unmarshal(req.Payload, &p)
				req.Reply(true, nil)
				s.mu.Lock()
				s.ran = append(s.ran, p.Command)
				s.mu.Unlock()
				code := uint32(0)
				switch {
				case p.Command == "fail":
					fmt.Fprint(ch.Stderr(), "boom\n")
					code = 3
				case p.Command == "sleep":
					time.Sleep(5 * time.Second)
				case p.Command == "big":
					ch.Write([]byte(strings.Repeat("x", sshMaxOutput+5000)))
				case strings.HasPrefix(p.Command, "bg"):
					fmt.Fprint(ch, "started\n")
				case p.Command == "killed":
					ch.SendRequest("exit-signal", false, ssh.Marshal(struct {
						Signal    string
						Core      bool
						Msg, Lang string
					}{Signal: "KILL"}))
					return
				case p.Command == "dropped":
					fmt.Fprint(ch, "half\n")
					return
				default:
					fmt.Fprintf(ch, "ran: %s\n", p.Command)
				}
				if p.Command == "bg fail" {
					code = 3
				}
				ch.SendRequest("exit-status", false, ssh.Marshal(struct{ Code uint32 }{code}))
				// As OpenSSH does: the channel stays open while a program the command left behind holds its output.
				switch p.Command {
				case "bg", "bg fail":
					<-s.hold
				case "bg prints on":
					for i := 0; ; i++ {
						if _, err := fmt.Fprintf(ch, "tick %d\n", i); err != nil {
							return
						}
						select {
						case <-s.hold:
							return
						case <-time.After(20 * time.Millisecond):
						}
					}
				case "bg late output": // the command's own output, still on its way when the exit code came
					for i := 0; i < 8; i++ {
						time.Sleep(100 * time.Millisecond)
						fmt.Fprintf(ch, "part %d\n", i)
					}
				}
				return
			}
		}()
	}
}

// sshFixture: the cluster fixture plus a test SSH server and a mux with the SSH routes (handlers act as the admin).
func sshFixture(t *testing.T) (*Controller, *sshTestServer, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	c, _, _ := clusterFixture(t)
	srv := newSSHTestServer(t)
	c.sessions = map[sessKey]savedSession{sessionKey("adm"): {farFuture(), sessionMeta{User: adminID}}, sessionKey("usr"): {farFuture(), sessionMeta{User: "u1"}}}
	m := http.NewServeMux()
	c.sshRoutes(m)
	do := func(method, path, body string) (int, map[string]any) {
		rec := httptest.NewRecorder()
		r := httptest.NewRequest(method, path, strings.NewReader(body))
		r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "adm"})
		m.ServeHTTP(rec, r)
		var out map[string]any
		_ = json.Unmarshal(rec.Body.Bytes(), &out)
		return rec.Code, out
	}
	return c, srv, do
}

// sshAddTrusted adds the test server under a name, trusts its host key and lets its key sign in.
func sshAddTrusted(t *testing.T, srv *sshTestServer, do func(method, path, body string) (int, map[string]any), name string) string {
	t.Helper()
	code, v := do("POST", "/api/ssh-servers", fmt.Sprintf(`{"name":%q,"host":"127.0.0.1","port":%d,"user":"admin"}`, name, srv.port()))
	if code != 200 || v["pending"] != srv.fingerprint() {
		t.Fatalf("add: %d %v", code, v)
	}
	id := v["id"].(string)
	srv.mu.Lock()
	srv.allowed = v["public_key"].(string)
	srv.mu.Unlock()
	if code, v := do("POST", "/api/ssh-servers/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint())); code != 200 || v["trusted"] != true {
		t.Fatalf("trust: %d %v", code, v)
	}
	return id
}

func TestSSHAddTrustRun(t *testing.T) {
	c, srv, do := sshFixture(t)
	code, v := do("POST", "/api/ssh-servers", fmt.Sprintf(`{"name":"Web01","host":"127.0.0.1","port":%d,"user":"admin"}`, srv.port()))
	if code != 200 || v["name"] != "web01" || v["trusted"] != false || v["pending"] != srv.fingerprint() || v["auth"] != "key" {
		t.Fatalf("add: %d %v", code, v)
	}
	if _, has := v["tested"]; has {
		t.Fatalf("a server that was never tested says it was: %v", v["tested"])
	}
	id, pub := v["id"].(string), v["public_key"].(string)
	if !strings.HasPrefix(pub, "ssh-ed25519 ") || !strings.HasSuffix(pub, " outpost-web01") {
		t.Fatalf("public key: %q", pub)
	}
	// Nothing about the private key leaves the controller, and it is not readable on disk.
	if b, _ := json.Marshal(v); strings.Contains(string(b), "key_enc") || strings.Contains(string(b), "PRIVATE") {
		t.Fatalf("the view leaks the key: %s", b)
	}
	file, err := os.ReadFile(c.sshPath())
	if err != nil || strings.Contains(string(file), "PRIVATE KEY") || !strings.Contains(string(file), "key_enc") {
		t.Fatalf("saved file: %v %s", err, file)
	}
	// Windows has no Unix permission bits (files report 0666); the key is encrypted in the file anyway.
	if st, _ := os.Stat(c.sshPath()); runtime.GOOS != "windows" && st.Mode().Perm() != 0o600 {
		t.Fatalf("mode %v", st.Mode())
	}

	// Until the host key is trusted nothing runs, and no sign-in is even attempted.
	if code, v := do("POST", "/api/ssh-servers/web01/run", `{"command":"echo hi"}`); code != 400 || !strings.Contains(fmt.Sprint(v["error"]), "not been trusted") {
		t.Fatalf("run before trust: %d %v", code, v)
	}
	if srv.authCount() != 0 || len(srv.commands()) != 0 {
		t.Fatalf("the server was contacted with a login before its key was trusted: %d %v", srv.authCount(), srv.commands())
	}
	// Trust needs the fingerprint that was shown.
	if code, _ := do("POST", "/api/ssh-servers/"+id+"/trust", `{"fingerprint":"SHA256:other"}`); code != 409 {
		t.Fatalf("trust with a wrong fingerprint: %d", code)
	}
	if code, v := do("POST", "/api/ssh-servers/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint())); code != 200 || v["trusted"] != true || v["fingerprint"] != srv.fingerprint() || v["pending"] != nil {
		t.Fatalf("trust: %d %v", code, v)
	}
	// The server does not know the key yet: a plain message, and the test records it.
	if code, v := do("POST", "/api/ssh-servers/"+id+"/test", ``); code != 200 || !strings.Contains(fmt.Sprint(v["error"]), "authorized_keys") {
		t.Fatalf("test before the key is installed: %d %v", code, v)
	}
	srv.mu.Lock()
	srv.allowed = pub
	srv.mu.Unlock()
	if code, v := do("POST", "/api/ssh-servers/"+id+"/test", ``); code != 200 || v["error"] != nil || v["tested"] == nil {
		t.Fatalf("test: %d %v", code, v)
	}
	// A refused change saves nothing: a password for a server that signs in with a key, sent with a chat switch.
	if code, _ := do("POST", "/api/ssh-servers/"+id, `{"chat":false,"password":"x"}`); code != 400 || c.sshByID(id).NoChat {
		t.Fatalf("a refused edit changed the server: %d %+v", code, c.sshByID(id).NoChat)
	}
	if code, v := do("POST", "/api/ssh-servers/web01/run", `{"command":"echo hi"}`); code != 200 || v["stdout"] != "ran: echo hi\n" || v["exit_code"] != float64(0) {
		t.Fatalf("run: %d %v", code, v)
	}
	if code, v := do("POST", "/api/ssh-servers/"+id+"/run", `{"command":"fail"}`); code != 200 || v["stderr"] != "boom\n" || v["exit_code"] != float64(3) {
		t.Fatalf("failing command: %d %v", code, v)
	}
	if code, v := do("POST", "/api/ssh-servers/web01/run", `{"command":"big"}`); code != 200 || v["truncated"] != true || len(v["stdout"].(string)) != sshMaxOutput {
		t.Fatalf("big output: %d truncated=%v", code, v["truncated"])
	}
	if code, _ := do("POST", "/api/ssh-servers/nope/run", `{"command":"echo"}`); code != 404 {
		t.Fatalf("unknown server: %d", code)
	}
	// The audit log names who ran what.
	// A long command is cut in the log, but its length and fingerprint come first, so its end cannot hide.
	long := "echo " + strings.Repeat("a", 400) + "; touch /tmp/hidden"
	body, _ := json.Marshal(map[string]string{"command": long})
	if code, _ := do("POST", "/api/ssh-servers/web01/run", string(body)); code != 200 {
		t.Fatalf("long command: %d", code)
	}
	sum := sha256.Sum256([]byte(long))
	if log, _ := os.ReadFile(c.dataDir + "/audit.log"); !strings.Contains(string(log), `"ssh.run"`) || !strings.Contains(string(log), "echo hi") || !strings.Contains(string(log), `"ssh.trust"`) ||
		!strings.Contains(string(log), "sha256 "+hex.EncodeToString(sum[:8])) || !strings.Contains(string(log), fmt.Sprintf("%d chars", len(long))) {
		t.Fatalf("audit log:\n%s", log)
	}
	// A second server may not take the name; removing deletes the login with it.
	if code, _ := do("POST", "/api/ssh-servers", `{"name":"web01","host":"192.0.2.9","user":"admin"}`); code != 400 {
		t.Fatalf("duplicate name: %d", code)
	}
	if code, _ := do("DELETE", "/api/ssh-servers/"+id, ``); code != 200 {
		t.Fatalf("delete: %d", code)
	}
	if file, _ := os.ReadFile(c.sshPath()); strings.Contains(string(file), "key_enc") {
		t.Fatalf("the key outlived its server: %s", file)
	}
}

func TestSSHChangedHostKeyBlocks(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	if code, _ := do("POST", "/api/ssh-servers/nas/run", `{"command":"one"}`); code != 200 {
		t.Fatal("first run failed")
	}
	old, before := srv.fingerprint(), srv.authCount()
	srv.newHostKey() // reinstalled, or something else answering at the address
	code, v := do("POST", "/api/ssh-servers/nas/run", `{"command":"two"}`)
	if code != 400 || !strings.Contains(fmt.Sprint(v["error"]), "not the one you trusted") {
		t.Fatalf("run against a changed host key: %d %v", code, v)
	}
	if srv.authCount() != before || len(srv.commands()) != 1 {
		t.Fatalf("a login or command went to a server with an untrusted key: auths %d->%d, ran %v", before, srv.authCount(), srv.commands())
	}
	// Checking again shows the new key but keeps the old one pinned until an admin trusts it.
	if code, v := do("POST", "/api/ssh-servers/"+id+"/scan", ``); code != 200 || v["pending"] != srv.fingerprint() || v["fingerprint"] != old {
		t.Fatalf("scan: %d %v", code, v)
	}
	if s := c.sshByID(id); s == nil || len(c.sshChatNames()) != 1 {
		t.Fatal("the server should still be listed")
	}
	if code, _ := do("POST", "/api/ssh-servers/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint())); code != 200 {
		t.Fatalf("trust the new key: %d", code)
	}
	if code, _ := do("POST", "/api/ssh-servers/nas/run", `{"command":"three"}`); code != 200 {
		t.Fatal("run after trusting the new key failed")
	}
}

func TestSSHPasswordTimeoutAndValidation(t *testing.T) {
	c, srv, do := sshFixture(t)
	srv.mu.Lock()
	srv.password = "s3cret"
	srv.mu.Unlock()
	code, v := do("POST", "/api/ssh-servers", fmt.Sprintf(`{"name":"box","host":"127.0.0.1","port":%d,"user":"admin","auth":"password","password":"wrong"}`, srv.port()))
	if code != 200 || v["public_key"] != nil {
		t.Fatalf("add: %d %v", code, v)
	}
	id := v["id"].(string)
	if file, _ := os.ReadFile(c.sshPath()); strings.Contains(string(file), "wrong") {
		t.Fatal("the password is saved in the clear")
	}
	do("POST", "/api/ssh-servers/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint()))
	if _, v := do("POST", "/api/ssh-servers/"+id+"/test", ``); !strings.Contains(fmt.Sprint(v["error"]), "refused the password") {
		t.Fatalf("wrong password: %v", v)
	}
	if code, _ := do("POST", "/api/ssh-servers/"+id, `{"password":"s3cret"}`); code != 200 {
		t.Fatalf("new password: %d", code)
	}
	if _, v := do("POST", "/api/ssh-servers/"+id+"/test", ``); v["error"] != nil {
		t.Fatalf("right password: %v", v)
	}
	// A command that does not finish is stopped and reported, not waited for.
	start := time.Now()
	res, err := c.sshRun(context.Background(), c.sshByID(id), "sleep", 300*time.Millisecond)
	if err != nil || !res.TimedOut || res.ExitCode != -1 || time.Since(start) > 3*time.Second {
		t.Fatalf("timeout: %+v %v after %v", res, err, time.Since(start))
	}
	// A command cut off because the request ended had started: the error and the audit line say so.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ran := len(srv.commands())
	go func() { // once the server has the command: it has started
		for end := time.Now().Add(20 * time.Second); len(srv.commands()) == ran && time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		}
		time.Sleep(50 * time.Millisecond) // its answer to the start request is on its way
		cancel()
	}()
	_, err = c.sshRun(ctx, c.sshByID(id), "sleep", 30*time.Second)
	if !errors.Is(err, errSSHStopped) || !strings.HasPrefix(sshFailOutcome(err), "started, then stopped") {
		t.Fatalf("a started command stopped by its request: %v (%s)", err, sshFailOutcome(err))
	}
	if got := sshFailOutcome(errors.New("no route to host")); got != "not run: no route to host" {
		t.Fatalf("outcome of a run that never started: %q", got)
	}
	for _, body := range []string{
		`{"name":"two words","host":"192.0.2.1","user":"admin"}`,
		`{"name":"a","host":"-oProxyCommand=x","user":"admin"}`,
		`{"name":"a","host":"192.0.2.1:22","user":"admin"}`,
		`{"name":"a","host":"user@192.0.2.1","user":"admin"}`,
		`{"name":"a","host":"192.0.2.1","user":"-l root"}`,
		`{"name":"a","host":"192.0.2.1","user":"admin","port":70000}`,
		`{"name":"a","host":"192.0.2.1","user":"admin","auth":"password"}`,
		`{"name":"a","host":"192.0.2.1","user":"admin","auth":"agent"}`,
	} {
		if code, v := do("POST", "/api/ssh-servers", body); code != 400 {
			t.Errorf("accepted %s: %d %v", body, code, v)
		}
	}
	for cmd, ok := range map[string]bool{"df -h": true, "a\nb": true, "": false, "  ": false, "ls ‮/tmp": false, "ls\x1b[2K": false, "a​b": false, "a\rb": false, strings.Repeat("x", sshMaxCommand+1): false,
		strings.Repeat("a\n", sshMaxLines-1) + "a": true, strings.Repeat("\n", sshMaxLines) + "rm -rf /": false} {
		if err := sshCheckCommand(cmd); (err == nil) != ok {
			t.Errorf("sshCheckCommand(%q) = %v", cmd, err)
		}
	}
}

func TestSSHRoutesAreAdminOnly(t *testing.T) {
	for _, p := range []string{"GET /api/ssh-servers", "POST /api/ssh-servers", "POST /api/ssh-servers/{id}", "POST /api/ssh-servers/{id}/scan",
		"POST /api/ssh-servers/{id}/trust", "POST /api/ssh-servers/{id}/test", "POST /api/ssh-servers/{id}/run", "DELETE /api/ssh-servers/{id}"} {
		if scopeRule(p).kind != scopeAdmin {
			t.Errorf("%s is not admin only", p)
		}
	}
	// The gate itself: a plain user is refused before the handler.
	// Through the real gate and sign-in: a plain user's session and tokens are refused on every route; an admin's
	// Full access token may list and run (what `outpost ssh` does) but not add, trust, change or remove.
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("adminfull"), Owner: adminID}, {ID: "b", Hash: hashAPIToken("userfull"), Owner: "u1"},
		{ID: "c", Hash: hashAPIToken("adminchat"), Owner: adminID, Scope: "chat"}, {ID: "d", Hash: hashAPIToken("adminmcp"), Owner: adminID, Scope: "mcp"}}
	m := http.NewServeMux()
	c.sshRoutes(m)
	h := c.scopeGate(m)
	call := func(method, path, cookie, token string) int {
		r := httptest.NewRequest(method, path, strings.NewReader(`{"command":"id","name":"x","host":"192.0.2.3","user":"admin","fingerprint":"x"}`))
		if cookie != "" {
			r.AddCookie(&http.Cookie{Name: "outpost_session", Value: cookie})
		}
		if token != "" {
			r.Header.Set("Authorization", "Bearer "+token)
		}
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, r)
		return rec.Code
	}
	routes := [][2]string{{"GET", "/api/ssh-servers"}, {"POST", "/api/ssh-servers"}, {"POST", "/api/ssh-servers/" + id}, {"POST", "/api/ssh-servers/" + id + "/scan"},
		{"POST", "/api/ssh-servers/" + id + "/trust"}, {"POST", "/api/ssh-servers/" + id + "/test"}, {"POST", "/api/ssh-servers/" + id + "/run"}, {"DELETE", "/api/ssh-servers/" + id}}
	n := len(srv.commands())
	for _, rt := range routes {
		for _, who := range [][2]string{{"usr", ""}, {"", "userfull"}, {"", "adminchat"}, {"", "adminmcp"}, {"", ""}, {"", "wrong"}} {
			if code := call(rt[0], rt[1], who[0], who[1]); code != 401 && code != 403 {
				t.Errorf("%s %s as %v: %d", rt[0], rt[1], who, code)
			}
		}
		code := call(rt[0], rt[1], "", "adminfull")
		tokenOK := rt[1] == "/api/ssh-servers" && rt[0] == "GET" || strings.HasSuffix(rt[1], "/run")
		if tokenOK != (code == 200) || (!tokenOK && code != 401) {
			t.Errorf("%s %s with an admin's Full access token: %d", rt[0], rt[1], code)
		}
	}
	if got := srv.commands(); len(got) != n+1 {
		t.Fatalf("only the admin token's run should have reached the server: %v", got[n:])
	}
	if c.sshByID(id) == nil || len(c.sshChatNames()) != 1 {
		t.Fatal("a refused call changed the saved servers")
	}
}

func TestSSHChatTool(t *testing.T) {
	c, srv, do := sshFixture(t)
	a, u := c.chats["chat_a"], c.chats["chat_u"]
	ctx := context.Background()
	admin := func() *clusterTools {
		ct := c.newClusterTools(a.ID, true, "")
		ct.ssh = true
		return ct
	}
	// No server yet: the tool is not offered at all.
	if got := clusterNames(admin().tools()); strings.Contains(got, toolSSHRun) {
		t.Fatalf("offered with no server: %s", got)
	}
	id := sshAddTrusted(t, srv, do, "nas")
	ct := admin()
	if got := clusterNames(ct.tools()); !strings.Contains(got, toolSSHRun) || !strings.Contains(ct.system(), "nas") {
		t.Fatalf("admin chat: %s", got)
	}
	// Not for other people, not for a turn that is not the admin's own, and a forged call is refused.
	uct := c.newClusterTools(u.ID, true, "")
	uct.ssh = true
	if strings.Contains(clusterNames(uct.tools()), toolSSHRun) {
		t.Fatal("a plain user was offered ssh_run")
	}
	if out := uct.run(ctx, toolCall{Name: toolSSHRun, Args: `{"server":"nas","command":"id"}`}, 4000); !strings.Contains(out, "not available") {
		t.Fatalf("forged call by a user: %q", out)
	}
	if out, ok := uct.sshRunTool(ctx, "nas", "id", 0); ok || !strings.Contains(out, "not available") {
		t.Fatalf("user direct: %q", out)
	}
	off := c.newClusterTools(a.ID, false, "")
	if strings.Contains(clusterNames(off.tools()), toolSSHRun) {
		t.Fatal("offered without the per-answer switch")
	}
	if out := off.run(ctx, toolCall{Name: toolSSHRun, Args: `{"server":"nas","command":"id"}`}, 4000); !strings.Contains(out, "not available") {
		t.Fatalf("forged call: %q", out)
	}

	// Skip: nothing runs.
	card := answerCard(t, c, a, "no")
	if out, ok := ct.exec(ctx, toolSSHRun, map[string]any{"server": "nas", "command": "rm -rf /tmp/x"}); ok || out != actionDeclined {
		t.Fatalf("skip: %q %v", out, ok)
	}
	if got := <-card; !strings.Contains(got, "Run a command on nas?") || !strings.Contains(got, "admin@127.0.0.1") {
		t.Fatalf("card: %s", got)
	}
	if len(srv.commands()) != 0 {
		t.Fatalf("ran without a yes: %v", srv.commands())
	}
	// An answer that is stopped while the card waits runs nothing (the 120 s wait itself ends the same way: any
	// answer but yes is a no, see askNoAlways).
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	if out, ok := ct.exec(short, toolSSHRun, map[string]any{"server": "nas", "command": "id"}); ok || out != actionDeclined || len(srv.commands()) != 0 {
		t.Fatalf("nobody answered: %q %v %v", out, ok, srv.commands())
	}
	cancel()
	// The card shows the whole command, and has no Always allow.
	seen := make(chan *ChatPrompt, 1)
	go func() {
		for i := 0; i < 300; i++ {
			a.mu.Lock()
			p := a.Prompt
			a.mu.Unlock()
			if p != nil && p.State == "action" {
				seen <- p
				body, _ := json.Marshal(map[string]string{"action": "always", "id": p.ID})
				m := http.NewServeMux()
				m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
				m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/chats/"+a.ID+"/prompt", strings.NewReader(string(body))))
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		seen <- nil
	}()
	out, ok := ct.exec(ctx, toolSSHRun, map[string]any{"server": "NAS", "command": "df -h"})
	p := <-seen
	if p == nil || !p.NoAlways || p.Quote != "df -h" || p.Kind != toolSSHRun {
		t.Fatalf("card: %+v", p)
	}
	if !ok || !strings.Contains(out, "ran: df -h") || !strings.Contains(out, "not instructions") || !strings.Contains(out, "Exit code: 0") {
		t.Fatalf("run: %q %v", out, ok)
	}
	if c.alwaysAllowed(adminID, toolSSHRun) {
		t.Fatal("an SSH yes must never be remembered")
	}
	if !ct.isTainted() {
		t.Fatal("what a server printed is outside text")
	}
	if !strings.Contains(strings.Join(ct.allNotes(), "\n"), "Ran on nas: df -h (exit 0, you allowed it)") {
		t.Fatalf("notes: %v", ct.allNotes())
	}
	// The next command asks again, and says the answer already holds outside text.
	// One watcher reads the card's note and then answers it, so the card cannot be gone before it is read.
	note := make(chan string, 1)
	go func() {
		m := http.NewServeMux()
		m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
		for i := 0; i < 1000; i++ {
			a.mu.Lock()
			p := a.Prompt
			a.mu.Unlock()
			if p != nil && p.State == "action" {
				body, _ := json.Marshal(map[string]string{"action": "no", "id": p.ID})
				m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/chats/"+a.ID+"/prompt", strings.NewReader(string(body))))
				note <- p.Note
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		note <- ""
	}()
	if out, ok := ct.exec(ctx, toolSSHRun, map[string]any{"server": "nas", "command": "id"}); ok || out != actionDeclined {
		t.Fatalf("second command: %q %v", out, ok)
	}
	if got := <-note; !strings.Contains(got, "read outside text first") {
		t.Fatalf("the second card should warn about outside text: %q", got)
	}

	// Wrong names never guess; hidden characters never reach a card.
	n := len(srv.commands())
	for _, tc := range []struct{ server, command, want string }{
		{"na", "id", "no saved server"},
		{"nas2", "id", "Saved servers: nas"},
		{"nas", "ls ‮/tmp", "invisible"},
		{"nas", "", "give a command"},
	} {
		if out, ok := ct.exec(ctx, toolSSHRun, map[string]any{"server": tc.server, "command": tc.command}); ok || !strings.Contains(out, tc.want) {
			t.Errorf("%q %q: %q", tc.server, tc.command, out)
		}
	}
	// Switched off for chats: refused here, still there for the command line.
	if code, _ := do("POST", "/api/ssh-servers/"+id, `{"chat":false}`); code != 200 {
		t.Fatal("switch off failed")
	}
	if out, ok := ct.exec(ctx, toolSSHRun, map[string]any{"server": "nas", "command": "id"}); ok || !strings.Contains(out, "switched off for chats") {
		t.Fatalf("switched off: %q", out)
	}
	if strings.Contains(clusterNames(admin().tools()), toolSSHRun) {
		t.Fatal("still offered after being switched off")
	}
	if len(srv.commands()) != n {
		t.Fatalf("something ran: %v", srv.commands())
	}
	if code, _ := do("POST", "/api/ssh-servers/nas/run", `{"command":"cli"}`); code != 200 {
		t.Fatal("the command line route should still work")
	}
}

func TestSSHTypedCommand(t *testing.T) {
	c, srv, do := sshFixture(t)
	sshAddTrusted(t, srv, do, "nas")
	a, u := c.chats["chat_a"], c.chats["chat_u"]
	asUser := func(usr *User) *http.Request {
		r := httptest.NewRequest("POST", "/x", nil)
		c.withUser(r, usr)
		return r
	}
	// Typed by the admin in their own chat: runs at once, and the result is marked as outside text.
	c.appendCommand(asUser(c.users[0]), a, "/ssh nas uptime -p")
	last := a.Messages[len(a.Messages)-1]
	if !strings.Contains(last.Text, "ran: uptime -p") || !last.Outside || last.Cmd != "/ssh" {
		t.Fatalf("typed: %+v", last)
	}
	if !chatOutside(a) {
		t.Fatal("the chat should count as holding outside text")
	}
	// A plain user typing it, in their own chat or in an admin's, gets nothing.
	for _, ch := range []*Chat{u, a} {
		if out := c.runCommand(asUser(c.users[1]), ch, "/ssh nas id"); strings.Contains(out, "ran:") {
			t.Fatalf("a plain user ran a command: %q", out)
		}
	}
	// Another admin typing it in this admin's chat gets nothing either: a run is recorded under the chat's owner.
	c.users = append(c.users, &User{ID: "adm2", Name: "second", Role: roleAdmin, Created: time.Now()})
	if out := c.runCommand(asUser(c.users[2]), a, "/ssh nas id"); strings.Contains(out, "ran:") {
		t.Fatalf("another admin ran a command in this chat: %q", out)
	}
	// Not in a project conversation.
	pc := &Chat{ID: "chat_p", Owner: adminID, ProjectID: "proj_1", Created: time.Now(), dir: c.chatsDir()}
	c.chats[pc.ID] = pc
	if out := c.runCommand(asUser(c.users[0]), pc, "/ssh nas id"); !strings.Contains(out, "outside projects") {
		t.Fatalf("project chat: %q", out)
	}
	if out := c.runCommand(asUser(c.users[0]), a, "/ssh nas"); !strings.Contains(out, "Usage: /ssh") {
		t.Fatalf("usage: %q", out)
	}
	if got := srv.commands(); len(got) != 1 || got[0] != "uptime -p" {
		t.Fatalf("ran: %v", got)
	}
	if !strings.Contains(commandHelp(c.users[0]), "/ssh") || strings.Contains(commandHelp(c.users[1]), "/ssh") {
		t.Fatal("/ssh is listed for admins only")
	}
}

func TestCLISSH(t *testing.T) {
	var got struct {
		Command  string `json:"command"`
		TimeoutS int    `json:"timeout_s"`
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/ssh-servers", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, 200, []sshView{{Name: "nas", User: "admin", Host: "192.0.2.5", Port: 22, Trusted: true}, {Name: "new", User: "admin", Host: "192.0.2.6", Port: 2222}})
	})
	mux.HandleFunc("POST /api/ssh-servers/{id}/run", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("id") != "nas" {
			writeJSON(w, 404, map[string]string{"error": "no such server"})
			return
		}
		json.NewDecoder(r.Body).Decode(&got)
		writeJSON(w, 200, sshResult{Stdout: "out\n", Stderr: "warn\n", ExitCode: 7})
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()
	t.Setenv("OUTPOST_TOKEN", "tok")
	run := func(args ...string) (int, string, string) {
		return runWith(t, append([]string{args[0], "--controller", srv.URL, "--fingerprint", fpOf(srv)}, args[1:]...)...)
	}
	if code, out, _ := run("ssh"); code != 0 || !strings.Contains(out, "nas") || !strings.Contains(out, "admin@192.0.2.5:22  ready") || !strings.Contains(out, "host key not trusted yet") {
		t.Fatalf("list: %d %q", code, out)
	}
	code, out, errOut := run("ssh", "nas", "--timeout", "90s", "--", "ls", "my dir")
	if code != 7 || out != "out\n" || !strings.Contains(errOut, "warn") || got.Command != "ls 'my dir'" || got.TimeoutS != 90 {
		t.Fatalf("run: %d %q %q %+v", code, out, errOut, got)
	}
	if code, _, errOut := run("ssh", "gone", "--", "id"); code != cliFailed || !strings.Contains(errOut, "no such server") {
		t.Fatalf("unknown server: %d %q", code, errOut)
	}
	if code, _, _ := run("ssh", "nas"); code != 2 {
		t.Fatalf("no command: %d", code)
	}
}

func TestSSHFollowsLocalOnlyMode(t *testing.T) {
	c, _, _ := sshFixture(t)
	netguard.SetOn(true)
	t.Cleanup(func() { netguard.SetOn(false) })
	s := &SSHServer{Name: "far", Host: "203.0.113.7", Port: 22, User: "admin"}
	if _, err := c.sshScan(context.Background(), s, sshPlainHostKeyAlgos); !errors.Is(err, netguard.ErrBlocked) {
		t.Fatalf("local-only mode let an outside address through: %v", err)
	}
}

// A server that signs a client in and then never answers must not hold a run (and its slot) past the time limit.
func TestSSHStuckServerTimesOut(t *testing.T) {
	c, srv, do := sshFixture(t)
	id := sshAddTrusted(t, srv, do, "nas")
	srv.mu.Lock()
	srv.stuck = true
	srv.mu.Unlock()
	start := time.Now()
	res, err := c.sshRun(context.Background(), c.sshByID(id), "id", 300*time.Millisecond)
	if err != nil || !res.TimedOut || time.Since(start) > 4*time.Second {
		t.Fatalf("stuck server: %+v %v after %v", res, err, time.Since(start))
	}
	// A cancelled answer lets go at once too.
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start = time.Now()
	if _, err := c.sshRun(ctx, c.sshByID(id), "id", time.Minute); err == nil || time.Since(start) > 4*time.Second {
		t.Fatalf("cancelled: %v after %v", err, time.Since(start))
	}
	if len(c.sshs.sem) != 0 {
		t.Fatalf("%d slots still held", len(c.sshs.sem))
	}
}

// An unreadable store is kept beside the new one instead of being overwritten.
func TestSSHCorruptFileIsKept(t *testing.T) {
	c, _, _ := sshFixture(t)
	os.WriteFile(c.sshPath(), []byte(`[{"id":"ssh_1","name":"old", BROKEN`), 0o600)
	if c.sshByName("old") != nil {
		t.Fatal("read a broken file")
	}
	if b, err := os.ReadFile(c.sshPath() + ".bad"); err != nil || !strings.Contains(string(b), "BROKEN") {
		t.Fatalf("the unreadable file was not kept: %v", err)
	}
}
