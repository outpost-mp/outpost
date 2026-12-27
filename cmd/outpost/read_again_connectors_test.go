package main

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	"outpost/internal/mcppkg"
)

// What a close read of the connectors, SSH servers, HTTP APIs, notifications and the config file found
// (docs/roadmap/read-again-connectors.md). Each test failed before its fix.

// A server may ask something of its own in the stream before it answers. It counts its requests from 1 too.
func TestMCPServersOwnRequestIsNoAnswer(t *testing.T) {
	stream := "event: message\ndata: {\"jsonrpc\":\"2.0\",\"id\":7,\"method\":\"ping\"}\n\n" +
		"data: {\"jsonrpc\":\"2.0\",\"id\":7,\"result\":{\"ok\":true}}\n\n"
	b, err := readSSEReply(strings.NewReader(stream), 7)
	if err != nil || !strings.Contains(string(b), `"ok"`) {
		t.Fatalf("got %s, %v", b, err)
	}
}

type endsWith struct{ err error }

func (e endsWith) Read([]byte) (int, error) { return 0, e.err }

func TestMCPReplySaysWhyItIsNotWhole(t *testing.T) {
	big := "data: " + strings.Repeat("x", mcpClientMaxReply+10)
	many := strings.Repeat("data: "+strings.Repeat("x", 1000)+"\n\n", mcpClientMaxReply/1000+5)
	for want, r := range map[string]io.Reader{
		"larger than 2 MB: ask for less": strings.NewReader(big),
		"larger than 2 MB: ask":          strings.NewReader(many),
		"in time":                        io.MultiReader(strings.NewReader("data: {\n"), endsWith{context.DeadlineExceeded}),
		"cut before":                     io.MultiReader(strings.NewReader("data: {\n"), endsWith{io.ErrUnexpectedEOF}),
		"ended without an answer":        strings.NewReader(": hello\n\n"),
	} {
		if _, err := readSSEReply(r, 1); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("want %q, got %v", want, err)
		}
	}
}

// Services that do not keep to the letter of RFC 6749: a lifetime as text or with a fraction, and GitHub, which refuses
// with HTTP 200.
func TestOAuthTokenAnswersInTheWild(t *testing.T) {
	d := newOAuthDocs(t, map[string]string{})
	call := func(body string) (*oauthTokens, error) {
		d.docs["/token"] = body
		return oauthTokenCall(t.Context(), fixedOAuthNet(reachLoopback).client(), d.srv.URL+"/token", url.Values{}, "id", "", "none")
	}
	for raw, want := range map[string]oauthSecs{`"3600"`: 3600, `3600.0`: 3600, `3600`: 3600, `null`: 0, `""`: 0, `"soon"`: 0, `1e300`: 1e15} {
		tk, err := call(`{"access_token":"a1","token_type":"bearer","expires_in":` + raw + `}`)
		if err != nil || tk.ExpiresIn != want {
			t.Errorf("expires_in %s: %+v, %v", raw, tk, err)
		}
	}
	for code, ended := range map[string]bool{"bad_refresh_token": true, "incorrect_client_credentials": true, "bad_verification_code": false} {
		_, err := call(`{"error":"` + code + `","error_description":"no"}`)
		ref, ok := err.(*oauthRefused)
		if !ok || ref.code != code || ref.ended() != ended {
			t.Errorf("%s: %v", code, err)
		}
	}
}

// askingSSH is a server that takes a password only as an answer to a question, as FreeBSD and PAM setups do.
func askingSSH(t *testing.T, ask func(q ssh.KeyboardInteractiveChallenge) error, more ...func(*ssh.ServerConfig)) (*Controller, *SSHServer) {
	t.Helper()
	c, srv, _ := sshFixture(t)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() {
				defer conn.Close()
				cfg := &ssh.ServerConfig{MaxAuthTries: 3, KeyboardInteractiveCallback: func(_ ssh.ConnMetadata, q ssh.KeyboardInteractiveChallenge) (*ssh.Permissions, error) {
					return nil, ask(q)
				}}
				for _, f := range more {
					f(cfg)
				}
				cfg.AddHostKey(srv.hostKey)
				sc, chans, reqs, err := ssh.NewServerConn(conn, cfg)
				if err != nil {
					return
				}
				go ssh.DiscardRequests(reqs)
				for nc := range chans {
					nc.Reject(ssh.Prohibited, "no")
				}
				sc.Close()
			}()
		}
	}()
	pw, err := c.encrypt("hunter22")
	if err != nil {
		t.Fatal(err)
	}
	return c, &SSHServer{ID: "s", Name: "s", Host: "127.0.0.1", Port: ln.Addr().(*net.TCPAddr).Port, User: "admin", Auth: sshAuthPassword, PasswordEnc: pw, HostKey: sshKeyLine(srv.hostKey.PublicKey())}
}

func TestSSHPasswordAsAQuestion(t *testing.T) {
	one := func(q ssh.KeyboardInteractiveChallenge, text string, want string) error {
		a, err := q("", "", []string{text}, []bool{false})
		if err != nil {
			return err
		}
		if len(a) != 1 || a[0] != want {
			return fmt.Errorf("wrong")
		}
		return nil
	}
	for name, tc := range map[string]struct {
		ask  func(q ssh.KeyboardInteractiveChallenge) error
		want string
	}{
		"right": {func(q ssh.KeyboardInteractiveChallenge) error { return one(q, "Password: ", "hunter22") }, ""},
		"right, then a message": {func(q ssh.KeyboardInteractiveChallenge) error {
			if err := one(q, "Password: ", "hunter22"); err != nil {
				return err
			}
			_, err := q("", "Your password runs out in 5 days", nil, nil)
			return err
		}, ""},
		"wrong": {func(q ssh.KeyboardInteractiveChallenge) error { return one(q, "Password: ", "other") }, "refused the password"},
		"wrong, asked again": {func(q ssh.KeyboardInteractiveChallenge) error {
			_ = one(q, "Password: ", "other")
			return one(q, "Password: ", "other")
		}, "refused the password"},
		"a code too": {func(q ssh.KeyboardInteractiveChallenge) error {
			if err := one(q, "Password: ", "hunter22"); err != nil {
				return err
			}
			return one(q, "Verification code: ", "123456")
		}, "one-time code"},
		"only a code": {func(q ssh.KeyboardInteractiveChallenge) error {
			if a, err := q("", "", []string{"Verification code: "}, []bool{false}); err == nil && len(a) > 0 {
				t.Error("the password was given as the one-time code")
			}
			return fmt.Errorf("no")
		}, "one-time code"},
		"not a password": {func(q ssh.KeyboardInteractiveChallenge) error {
			a, err := q("", "", []string{"Favourite colour: "}, []bool{true})
			if err == nil && len(a) > 0 && a[0] == "hunter22" {
				t.Error("the password was given to a question whose answer is shown")
			}
			return fmt.Errorf("no")
		}, "one-time code"},
	} {
		t.Run(name, func(t *testing.T) {
			c, s := askingSSH(t, tc.ask)
			cl, err := c.sshConnect(t.Context(), s)
			if cl != nil {
				cl.Close()
			}
			if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Errorf("want %q, got %v", tc.want, err)
			}
		})
	}
}

// A wrong password counted twice at a server that takes it both ways, so the account was locked after half the tries.
func TestSSHWrongPasswordIsSentOnce(t *testing.T) {
	var plain, asked atomic.Int32
	c, s := askingSSH(t, func(q ssh.KeyboardInteractiveChallenge) error {
		if a, err := q("", "", []string{"Password: "}, []bool{false}); err == nil && len(a) > 0 {
			asked.Add(1)
		}
		return fmt.Errorf("no")
	}, func(cfg *ssh.ServerConfig) {
		cfg.PasswordCallback = func(ssh.ConnMetadata, []byte) (*ssh.Permissions, error) {
			plain.Add(1)
			return nil, fmt.Errorf("no")
		}
	})
	if _, err := c.sshConnect(t.Context(), s); !errors.Is(err, errSSHPassword) || plain.Load() != 1 || asked.Load() != 0 {
		t.Errorf("%v; sent %d times plain and %d times as an answer", err, plain.Load(), asked.Load())
	}
}

func TestSSHAsksForCode(t *testing.T) {
	for q, code := range map[string]bool{"Password: ": false, "Passwort: ": false, "Mot de passe : ": false, "密码：": false, "Password for opencode@token.example.local:": false,
		"Verification code: ": true, "One-time password (OATH) for `jo': ": true, "Passcode or option (1-3): ": true, "Enter PIN: ": true} {
		if sshAsksForCode(q) != code {
			t.Errorf("%q: %v", q, !code)
		}
	}
}

func TestSSHDomainUsers(t *testing.T) {
	for u, ok := range map[string]bool{"admin": true, "jo@example.local": true, `EXAMPLE\jo`: true, "a b": false, "-oProxy": false, "": false, "a\nb": false, "a;b": false} {
		if sshUserRe.MatchString(u) != ok {
			t.Errorf("%q: %v", u, !ok)
		}
	}
}

// A log or a config file often comes as octet-stream, in an old encoding or with one odd byte. All of that is text.
func TestAPITextIsJudgedByWhatItHolds(t *testing.T) {
	c, _, _ := apiFixture(t)
	for name, tc := range map[string]struct{ ct, body, want string }{
		"octet-stream":  {"application/octet-stream", "key = value\n", "key = value\n"},
		"one odd byte":  {"text/plain", "Übersicht für Größe\nstep ok \xff\n", "step ok \uFFFD"},
		"latin-1":       {"text/plain; charset=ISO-8859-1", "Gr\xf6\xdfe", "Größe"},
		"svg":           {"image/svg+xml", "<svg/>", "<svg/>"},
		"a program":     {"application/octet-stream", "\x7fELF\x02\x01\x01\x00\x00\x00", ""},
		"a zip":         {"application/zip", "PK plain", ""},
		"latin-1 inner": {"application/json", `{"encoding":"base64","content":"` + base64.StdEncoding.EncodeToString([]byte("Gr\xf6\xdfe der Stra\xdfe f\xfcr alle\n")) + `"}`, "Größe der Straße für alle"},
	} {
		a := apiReplies(t, c, func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", tc.ct)
			io.WriteString(w, tc.body)
		})
		res, err := c.apiDo(t.Context(), a, &apiRequest{Path: "/x"})
		if err != nil || res.Binary != (tc.want == "") || !strings.Contains(res.Text, tc.want) {
			t.Errorf("%s: %+v, %v", name, res, err)
		}
	}
}

// The end of a CI log is where the error is. Asked for the last lines of one over 4 MB, the model got the last lines of
// its first 4 MB.
func TestAPITailOfALongLog(t *testing.T) {
	c, _, _ := apiFixture(t)
	a := apiReplies(t, c, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		line := strings.Repeat("ö", 49) + "\n"
		for range 3*apiMaxReply/len(line) + 1 {
			io.WriteString(w, line)
		}
		io.WriteString(w, "FAIL: the reason\n")
	})
	res, err := c.apiDo(t.Context(), a, &apiRequest{Path: "/log", Tail: true})
	if err != nil || !res.FromEnd || len(res.Text) > apiMaxReply || !strings.HasPrefix(res.Text, "ö") || !strings.HasSuffix(res.Text, "FAIL: the reason\n") {
		t.Fatalf("%v, %+v bytes, from its end: %v", err, len(res.Text), res.FromEnd)
	}
	out := apiResultText("r", "GET", "/log", res, 0, 2)
	if !strings.Contains(out, "FAIL: the reason") || !strings.Contains(out, "only its end was read") || strings.Contains(out, " of ") {
		t.Errorf("%.400q", out)
	}
	endless := io.MultiReader(io.LimitReader(zeros{}, apiMaxTail+1<<20), strings.NewReader("the end"))
	if b, over, err := readAPIReply(endless, true); !over || !errors.Is(err, errAPITail) || len(b) > apiMaxReply {
		t.Errorf("a reply with no end in sight: %d bytes, %v, %v", len(b), over, err)
	}
	if res, err := c.apiDo(t.Context(), a, &apiRequest{Path: "/log"}); err != nil || res.FromEnd || !res.Truncated {
		t.Errorf("without a tail the beginning is kept: %+v %v", res.FromEnd, err)
	}
}

// Long ids are numbers in many APIs. A float64 holds about 16 digits of them.
func TestLongIDsReachTheServiceWhole(t *testing.T) {
	raw := `{"api":"x","tail_lines":5,"body":{"message_id":1234567890123456789,"n":0.1}}`
	var args map[string]any
	if err := json.Unmarshal([]byte(raw), &args); err != nil {
		t.Fatal(err)
	}
	got := exactNumbers(raw, args, true)
	send, shown, err := apiPrepare(&apiRequest{Method: "POST", Path: "/x", Body: got["body"]})
	if err != nil || !strings.Contains(string(send), "1234567890123456789") || !strings.Contains(shown, "1234567890123456789") || intArg(got, "tail_lines") != 5 {
		t.Errorf("sent %s, shown %s, %v", send, shown, err)
	}

	c, a, _, _, id := connFixture(t)
	a.Connectors = []string{id}
	ct := c.newClusterTools(a.ID, true, "")
	ct.conn = c.newConnectorTools(a.ID, ct.user, "")
	answerCard(t, c, a, "yes")
	out := ct.run(t.Context(), toolCall{Name: "mcp_home_tools_echo", Args: `{"text":1234567890123456789}`}, 2000)
	if !strings.Contains(out, "echo: 1234567890123456789") {
		t.Errorf("the connector got %s", out)
	}
}

// http:// typed for a server that answers "moved to https://": Go goes on with a GET, the start page answers 200, and the
// message counted as sent.
func TestNotificationThatWasRedirectedAwayIsNotSent(t *testing.T) {
	got := make(chan string, 4)
	final := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got <- r.Method + " " + string(b)
	}))
	defer final.Close()
	code := http.StatusMovedPermanently
	first := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, final.URL+r.URL.Path, code) }))
	defer first.Close()
	c := &Controller{}
	ns := NotifySettings{NtfyURL: first.URL + "/topic"}
	if err := c.sendChannels(ns, "", Notification{Title: "t", Message: "m"}); err == nil || !strings.Contains(err.Error(), "points to another address") {
		t.Errorf("a lost message counts as sent: %v", err)
	}
	if len(got) > 0 {
		t.Errorf("the other address got %s", <-got)
	}
	code = http.StatusPermanentRedirect // this one keeps the method and the text
	if err := c.sendChannels(ns, "", Notification{Title: "t", Message: "m"}); err != nil {
		t.Error(err)
	}
	if s := <-got; !strings.HasPrefix(s, "POST ") || !strings.Contains(s, `"message":"m"`) {
		t.Errorf("after a 308 the server got %s", s)
	}
}

// Discord refuses a message of more than 2,000 characters, so the news of a failure with a long error never came.
func TestLongNotificationIsShortened(t *testing.T) {
	hook, hits := receiver(t)
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir()}
	c.settings.Notify = NotifySettings{WebhookURL: hook.URL, PublicURL: "https://outpost.example.local"}
	c.deliverNotificationTo("", "failed", strings.Repeat("Tïtle ", 100), "It failed: "+strings.Repeat("Grüße 👩‍👩‍👧 ", 1000), "")
	h := hits(1)
	if len(h) != 1 {
		t.Fatal("nothing came")
	}
	s := h[0].body["content"].(string)
	if n := len([]rune(s)); n > 2000 || !strings.Contains(s, "It failed: ") || !strings.Contains(s, " … https://outpost.example.local/") || strings.Contains(s, "\uFFFD") {
		t.Errorf("%d characters: %q", n, s[len(s)-100:])
	}
}

// A config file from another cluster: a paused schedule stays paused, and a node that is not here plans nothing.
func TestConfigFileFromAnotherCluster(t *testing.T) {
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{"here": {ID: "here"}}}
	at := time.Now().Add(-time.Hour)
	daily := func() *Schedule { return &Schedule{Every: "daily", At: "02:30"} }
	c.templates = []*Template{{ID: "tpl_b", Name: "b", Paused: &at, Schedule: daily()}}
	e := &configExport{Format: configExportFormat, Settings: map[string]any{"default_cap_usd": 3, "backup_dir": "/elsewhere"}, Templates: []*Template{
		{ID: "tpl_a", Name: "a", Paused: &at, Schedule: daily(), Request: createReq{Prompt: "x", Planner: "node:there"}},
		{ID: "tpl_b", Name: "b", Schedule: daily(), Request: createReq{Prompt: "x", Planner: "node:here"}},
	}}
	n, _, _, err := c.applyConfigImport(e, "")
	if err != nil {
		t.Fatal(err)
	}
	a, b := c.templateLocked("tpl_a"), c.templateLocked("tpl_b")
	if a.Paused == nil {
		t.Error("a paused schedule runs after the import")
	}
	if b.Paused == nil {
		t.Error("the import resumed a schedule that is paused here")
	}
	if a.Request.Planner != "auto" || b.Request.Planner != "node:here" {
		t.Errorf("planners: %q, %q", a.Request.Planner, b.Request.Planner)
	}
	if n != 1 {
		t.Errorf("it says %d settings were taken, and it was one", n)
	}
}

// The default planner was a node that has been removed since: every new task was refused.
type zeros struct{}

func (zeros) Read(p []byte) (int, error) { return len(p), nil }

// A project that planned on its own node must not go to a paid default because that node was removed.
func TestProjectPlannerThatWasRemovedStaysFree(t *testing.T) {
	c, _, _ := clusterFixture(t)
	key, err := c.encrypt("sk-ant-test")
	if err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.nodes, c.lives = map[string]*NodeRec{}, nil
	c.settings.DefaultPlanner, c.settings.AnthropicKeyEnc = "claude", key
	c.projects = map[string]*Project{"p1": {ID: "p1", Name: "p", Owner: adminID, Planner: "node:gone"}}
	c.mu.Unlock()
	_, want := c.resolveAutoPlanner("auto")
	_, _, err = c.createTask(createReq{Prompt: "a dice game", Project: "p1"}, nil, createOpts{Owner: adminID})
	if want == nil || fmt.Sprint(err) != fmt.Sprint(want) {
		t.Errorf("got %v, want %v", err, want)
	}
}

func TestDefaultPlannerThatWasRemoved(t *testing.T) {
	c, _, _ := clusterFixture(t)
	c.mu.Lock()
	c.nodes, c.lives = map[string]*NodeRec{}, nil // so that planning ends in "no node" and no task starts
	c.settings.DefaultPlanner = "auto"
	c.mu.Unlock()
	_, _, want := c.createTask(createReq{Prompt: "a dice game"}, nil, createOpts{Owner: adminID})
	c.mu.Lock()
	c.settings.DefaultPlanner = "node:gone"
	c.mu.Unlock()
	_, _, err := c.createTask(createReq{Prompt: "a dice game"}, nil, createOpts{Owner: adminID})
	if fmt.Sprint(err) != fmt.Sprint(want) {
		t.Errorf("with a removed default: %v; with auto: %v", err, want)
	}
	if _, _, err = c.createTask(createReq{Prompt: "a dice game", Planner: "node:gone"}, nil, createOpts{Owner: adminID}); err == nil || !strings.Contains(err.Error(), "has been removed") {
		t.Errorf("a removed node that was asked for: %v", err)
	}
}

func TestPasteOfALocalServer(t *testing.T) {
	p, err := mcppkg.Parse(`{"mcpServers":{"time":{"type":"local","command":"uvx","args":["mcp-server-time"],"env":{}}}}`)
	if err != nil || p.Package != "mcp-server-time" {
		t.Errorf("%+v, %v", p, err)
	}
}
