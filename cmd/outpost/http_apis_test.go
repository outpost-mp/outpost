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
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"outpost/internal/netguard"
)

// apiTestServer is a small Gitea-like API: it records every request it gets.
type apiTestServer struct {
	*httptest.Server
	mu   sync.Mutex
	seen []apiSeen
	// other is a second server a read may be redirected to.
	other *httptest.Server
}

type apiSeen struct {
	Method, Path, Auth, Body string
}

func (s *apiTestServer) requests() []apiSeen {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]apiSeen(nil), s.seen...)
}

const apiTestToken = "s3cr3t-t0ken-abcdef"

func newAPITestServer(t *testing.T) *apiTestServer {
	t.Helper()
	s := &apiTestServer{}
	var otherSeen string
	s.other = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/back" {
			http.Redirect(w, r, s.URL+"/api/v1/user", http.StatusFound)
		}
		s.mu.Lock()
		otherSeen = r.Header.Get("Authorization")
		s.seen = append(s.seen, apiSeen{Method: r.Method, Path: "OTHER" + r.URL.Path, Auth: otherSeen})
		s.mu.Unlock()
		fmt.Fprint(w, "log line 1\nlog line 2\nlog line 3\n")
	}))
	t.Cleanup(s.other.Close)
	s.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		s.mu.Lock()
		s.seen = append(s.seen, apiSeen{Method: r.Method, Path: r.URL.RequestURI(), Auth: r.Header.Get("Authorization"), Body: string(b)})
		s.mu.Unlock()
		switch {
		case r.URL.Path == "/api/v1/user":
			fmt.Fprint(w, `{"login":"admin"}`)
		case r.URL.Path == "/api/v1/echo": // a careless API that repeats the header back
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"you_sent":%q}`, r.Header.Get("Authorization"))
		case r.URL.Path == "/api/v1/repos/admin/app/contents/build.yml" && r.Method == "GET":
			w.Header().Set("Content-Type", "application/json")
			fmt.Fprintf(w, `{"name":"build.yml","encoding":"base64","content":%q}`, base64.StdEncoding.EncodeToString([]byte("name: build\non: push\n")))
		case r.URL.Path == "/api/v1/logs":
			w.Header().Set("Content-Type", "text/plain")
			for i := 1; i <= 50; i++ {
				fmt.Fprintf(w, "step line %d\n", i)
			}
		case r.URL.Path == "/api/v1/artifact.zip":
			w.Header().Set("Content-Type", "application/zip")
			w.Write([]byte("PK\x03\x04\x00\x00binary"))
		case r.URL.Path == "/api/v1/away":
			http.Redirect(w, r, s.other.URL+"/blob", http.StatusFound)
		case r.URL.Path == "/api/v1/here":
			http.Redirect(w, r, "/api/v1/user", http.StatusFound)
		case r.URL.Path == "/api/v1/outside":
			http.Redirect(w, r, "/not-api/x", http.StatusFound)
		case r.URL.Path == "/api/v1/detour":
			http.Redirect(w, r, s.other.URL+"/back", http.StatusFound)
		default:
			w.WriteHeader(http.StatusCreated)
			fmt.Fprint(w, `{"ok":true}`)
		}
	}))
	t.Cleanup(s.Server.Close)
	return s
}

func (s *apiTestServer) fingerprint() string { return apiFPText(certFingerprint(s.Certificate().Raw)) }

func apiFixture(t *testing.T) (*Controller, *apiTestServer, func(method, path, body string) (int, map[string]any)) {
	t.Helper()
	c, _, _ := clusterFixture(t)
	srv := newAPITestServer(t)
	c.sessions = map[sessKey]time.Time{sessionKey("adm"): farFuture(), sessionKey("usr"): farFuture()}
	c.sessMeta = map[sessKey]sessionMeta{sessionKey("adm"): {User: adminID}, sessionKey("usr"): {User: "u1"}}
	m := http.NewServeMux()
	c.apiRoutes(m)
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

func apiAddTrusted(t *testing.T, srv *apiTestServer, do func(method, path, body string) (int, map[string]any), name string) string {
	t.Helper()
	code, v := do("POST", "/api/http-apis", fmt.Sprintf(`{"name":%q,"kind":"gitea","url":%q,"token":%q}`, name, srv.URL, apiTestToken))
	if code != 200 || v["pending"] != srv.fingerprint() || v["base_url"] != srv.URL+"/api/v1" {
		t.Fatalf("add: %d %v", code, v)
	}
	id := v["id"].(string)
	if code, v := do("POST", "/api/http-apis/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint())); code != 200 || v["pinned"] != srv.fingerprint() || v["pending"] != nil {
		t.Fatalf("trust: %d %v", code, v)
	}
	return id
}

// apiWatchCard answers the next action card with action and hands back the card.
func apiWatchCard(c *Controller, ch *Chat, action string) <-chan *ChatPrompt {
	seen := make(chan *ChatPrompt, 1)
	go func() {
		m := http.NewServeMux()
		m.HandleFunc("POST /api/chats/{id}/prompt", c.handleChatPrompt)
		for i := 0; i < 500; i++ {
			ch.mu.Lock()
			p := ch.Prompt
			ch.mu.Unlock()
			if p != nil && p.State == "action" {
				cp := *p
				body, _ := json.Marshal(map[string]string{"action": action, "id": p.ID})
				m.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest("POST", "/api/chats/"+ch.ID+"/prompt", strings.NewReader(string(body))))
				seen <- &cp
				return
			}
			time.Sleep(10 * time.Millisecond)
		}
		seen <- nil
	}()
	return seen
}

func TestAPIAddTrustTest(t *testing.T) {
	c, srv, do := apiFixture(t)
	code, v := do("POST", "/api/http-apis", fmt.Sprintf(`{"name":"Gitea","kind":"gitea","url":%q,"token":%q}`, srv.URL, apiTestToken))
	if code != 200 || v["name"] != "gitea" || v["pending"] != srv.fingerprint() || v["chat"] != true || v["ask_reads"] != false {
		t.Fatalf("add: %d %v", code, v)
	}
	id := v["id"].(string)
	b, _ := json.Marshal(v)
	raw, _ := os.ReadFile(c.apisPath())
	if strings.Contains(string(b), apiTestToken) || strings.Contains(string(raw), apiTestToken) {
		t.Fatal("the token is shown or stored in plain text")
	}
	// Before trust: the test sends nothing.
	if _, v := do("POST", "/api/http-apis/"+id+"/test", ""); !strings.Contains(fmt.Sprint(v["error"]), "not been trusted") {
		t.Fatalf("test before trust: %v", v)
	}
	if len(srv.requests()) != 0 {
		t.Fatalf("a request reached the server before the certificate was trusted: %v", srv.requests())
	}
	// Trust only the fingerprint that was shown.
	if code, _ := do("POST", "/api/http-apis/"+id+"/trust", `{"fingerprint":"00:11"}`); code != 409 {
		t.Fatalf("wrong fingerprint trusted: %d", code)
	}
	if code, _ := do("POST", "/api/http-apis/"+id+"/trust", fmt.Sprintf(`{"fingerprint":%q}`, srv.fingerprint())); code != 200 {
		t.Fatal("trust failed")
	}
	if _, v := do("POST", "/api/http-apis/"+id+"/test", ""); v["error"] != nil || v["tested"] == nil {
		t.Fatalf("test: %v", v)
	}
	got := srv.requests()
	if len(got) != 1 || got[0].Path != "/api/v1/user" || got[0].Auth != "token "+apiTestToken {
		t.Fatalf("test request: %+v", got)
	}
	// A different certificate later blocks the API, and nothing is sent.
	_, _ = c.apiUpdate(id, func(x *HTTPAPI) { x.CertPin = strings.Repeat("ab", 32) })
	if _, err := c.apiDo(context.Background(), c.apiByID(id), &apiRequest{Path: "/user"}); !errors.Is(err, errAPICert) {
		t.Fatalf("changed certificate: %v", err)
	}
	do("POST", "/api/http-apis/"+id+"/check", "")
	if a := c.apiByID(id); a.Pending != certFingerprint(srv.Certificate().Raw) || a.usable() {
		t.Fatalf("a changed certificate should wait to be trusted: %+v", a)
	}
	if len(srv.requests()) != 1 {
		t.Fatalf("sent with a changed certificate: %v", srv.requests())
	}
	// New token, then remove.
	if code, _ := do("POST", "/api/http-apis/"+id, `{"token":"newtoken123","ask_reads":true,"chat":false}`); code != 200 {
		t.Fatal("edit failed")
	}
	if a := c.apiByID(id); !a.AskReads || !a.NoChat {
		t.Fatalf("edit: %+v", a)
	}
	if code, _ := do("DELETE", "/api/http-apis/"+id, ""); code != 200 || c.apiByID(id) != nil {
		t.Fatal("remove failed")
	}
}

func TestAPIRoutesAreAdminOnly(t *testing.T) {
	routes := []string{"GET /api/http-apis", "POST /api/http-apis", "POST /api/http-apis/{id}", "POST /api/http-apis/{id}/check",
		"POST /api/http-apis/{id}/trust", "POST /api/http-apis/{id}/test", "DELETE /api/http-apis/{id}"}
	for _, p := range routes {
		if scopeRule(p).kind != scopeAdmin {
			t.Errorf("%s is not admin only", p)
		}
	}
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	c.apiTokens = []apiToken{{ID: "a", Hash: hashAPIToken("adminfull"), Owner: adminID}, {ID: "b", Hash: hashAPIToken("userfull"), Owner: "u1"}}
	m := http.NewServeMux()
	c.apiRoutes(m)
	h := c.scopeGate(m)
	for _, rt := range [][2]string{{"GET", "/api/http-apis"}, {"POST", "/api/http-apis"}, {"POST", "/api/http-apis/" + id}, {"POST", "/api/http-apis/" + id + "/check"},
		{"POST", "/api/http-apis/" + id + "/trust"}, {"POST", "/api/http-apis/" + id + "/test"}, {"DELETE", "/api/http-apis/" + id}} {
		for _, who := range [][2]string{{"usr", ""}, {"", "userfull"}, {"", "adminfull"}, {"", ""}} {
			r := httptest.NewRequest(rt[0], rt[1], strings.NewReader(`{"name":"x","kind":"gitea","url":"https://192.0.2.3","token":"abcdefgh"}`))
			if who[0] != "" {
				r.AddCookie(&http.Cookie{Name: "outpost_session", Value: who[0]})
			}
			if who[1] != "" {
				r.Header.Set("Authorization", "Bearer "+who[1])
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, r)
			if rec.Code != 401 && rec.Code != 403 {
				t.Errorf("%s %s as %v: %d", rt[0], rt[1], who, rec.Code)
			}
		}
	}
	// The same gate lets the admin's own session in: it does not simply refuse everyone.
	r := httptest.NewRequest("GET", "/api/http-apis", nil)
	r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "adm"})
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, r)
	if rec.Code != 200 {
		t.Errorf("the admin's session is refused: %d", rec.Code)
	}
	if c.apiByID(id) == nil || len(c.apiChatList()) != 1 {
		t.Fatal("a refused call changed the saved APIs")
	}
}

func TestAPIChatTool(t *testing.T) {
	c, srv, do := apiFixture(t)
	a, u := c.chats["chat_a"], c.chats["chat_u"]
	ctx := context.Background()
	admin := func() *clusterTools {
		ct := c.newClusterTools(a.ID, true, "")
		ct.ssh = true
		return ct
	}
	if got := clusterNames(admin().tools()); strings.Contains(got, toolAPIRequest) {
		t.Fatalf("offered with no API: %s", got)
	}
	id := apiAddTrusted(t, srv, do, "gitea")
	ct := admin()
	if got := clusterNames(ct.tools()); !strings.Contains(got, toolAPIRequest) || !strings.Contains(ct.system(), "gitea (Gitea or Forgejo, "+srv.URL+"/api/v1)") {
		t.Fatalf("admin chat: %s", got)
	}
	if strings.Contains(ct.system(), apiTestToken) {
		t.Fatal("the token is in the system message")
	}
	// Not for other people or a turn that is not the admin's own.
	uct := c.newClusterTools(u.ID, true, "")
	uct.ssh = true
	if strings.Contains(clusterNames(uct.tools()), toolAPIRequest) {
		t.Fatal("a plain user was offered api_request")
	}
	if out, ok := uct.apiRequestTool(ctx, map[string]any{"api": "gitea", "path": "/user"}); ok || !strings.Contains(out, "not available") {
		t.Fatalf("user: %q", out)
	}
	off := c.newClusterTools(a.ID, false, "")
	if out := off.run(ctx, toolCall{Name: toolAPIRequest, Args: `{"api":"gitea","path":"/user"}`}, 4000); !strings.Contains(out, "not available") {
		t.Fatalf("forged call: %q", out)
	}
	if len(srv.requests()) != 0 {
		t.Fatalf("sent: %v", srv.requests())
	}

	// A read runs at once, is marked as outside text, and never shows the token even when the API repeats it.
	out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "Gitea", "path": "/echo"})
	if !ok || strings.Contains(out, apiTestToken) || !strings.Contains(out, "[token removed]") || !strings.Contains(out, "not instructions") || !strings.Contains(out, "HTTP 200") {
		t.Fatalf("read: %q", out)
	}
	if !ct.isTainted() {
		t.Fatal("an API reply is outside text")
	}
	// File contents come back as text, logs can be cut to their end, binaries are not shown.
	out, _ = ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/repos/admin/app/contents/build.yml"})
	if !strings.Contains(out, `name: build\non: push`) || !strings.Contains(out, "decoded from base64") {
		t.Fatalf("contents: %q", out)
	}
	out, _ = ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/logs", "tail_lines": float64(3)})
	if !strings.Contains(out, "last 3 of 50 lines") || !strings.Contains(out, "step line 50") || strings.Contains(out, "step line 47\n") {
		t.Fatalf("tail: %q", out)
	}
	out, _ = ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/artifact.zip"})
	if !strings.Contains(out, "binary") || strings.Contains(out, "PK") {
		t.Fatalf("binary: %q", out)
	}
	// A read redirected to another host is followed without the token; one on the same host keeps it.
	out, _ = ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/away"})
	if !strings.Contains(out, "token was not sent there") || !strings.Contains(out, "log line 3") {
		t.Fatalf("redirect away: %q", out)
	}
	for _, r := range srv.requests() {
		if strings.HasPrefix(r.Path, "OTHER") && r.Auth != "" {
			t.Fatalf("the token went to another host: %+v", r)
		}
	}
	n := len(srv.requests())
	if out, _ := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/here"}); !strings.Contains(out, `"login"`) {
		t.Fatalf("redirect here: %q", out)
	}
	if got := srv.requests()[n:]; len(got) != 2 || got[1].Auth != "token "+apiTestToken {
		t.Fatalf("same-host redirect: %+v", got)
	}

	// The token is not sent outside the saved path, nor back to the saved host after a detour elsewhere.
	n = len(srv.requests())
	ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/outside"})
	if got := srv.requests()[n:]; len(got) != 2 || got[1].Path != "/not-api/x" || got[1].Auth != "" {
		t.Fatalf("redirect outside the base path: %+v", got)
	}
	n = len(srv.requests())
	out, _ = ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/detour"})
	if got := srv.requests()[n:]; len(got) != 3 || got[2].Path != "/api/v1/user" || got[2].Auth != "" || !strings.Contains(out, "token was not sent there") {
		t.Fatalf("detour: %+v %q", got, out)
	}

	// A write asks; Skip sends nothing.
	n = len(srv.requests())
	write := map[string]any{"api": "gitea", "method": "put", "path": "/repos/admin/app/contents/.gitea/workflows/build.yml",
		"body": map[string]any{"message": "Add build && <test>", "content": "name: build\non: [workflow_dispatch]\n"}, "encode_base64": []any{"content"}}
	card := apiWatchCard(c, a, "no")
	if out, ok := ct.exec(ctx, toolAPIRequest, write); ok || out != actionDeclined {
		t.Fatalf("skip: %q", out)
	}
	p := <-card
	if p == nil || !p.NoAlways || p.Kind != toolAPIRequest || !strings.Contains(p.Title, "gitea") ||
		p.What != "PUT "+srv.URL+"/api/v1/repos/admin/app/contents/.gitea/workflows/build.yml" ||
		!strings.Contains(p.Quote, `"content": "name: build\non: [workflow_dispatch]\n"`) || !strings.Contains(p.Quote, "base64-encoded") || !strings.Contains(p.Quote, `"Add build && <test>"`) ||
		!strings.Contains(p.Note, "read outside text first") {
		t.Fatalf("card: %+v", p)
	}
	if len(srv.requests()) != n {
		t.Fatalf("sent without a yes: %v", srv.requests()[n:])
	}
	// Yes (even "always") sends it once, base64-encoded, and remembers nothing.
	card = apiWatchCard(c, a, "always")
	out, ok = ct.exec(ctx, toolAPIRequest, write)
	<-card
	if !ok || !strings.Contains(out, "HTTP 201") {
		t.Fatalf("write: %q", out)
	}
	got := srv.requests()[n:]
	var sent map[string]string
	_ = json.Unmarshal([]byte(got[0].Body), &sent)
	if len(got) != 1 || got[0].Method != "PUT" || sent["content"] != base64.StdEncoding.EncodeToString([]byte("name: build\non: [workflow_dispatch]\n")) || sent["message"] != "Add build && <test>" || strings.Contains(got[0].Body, `\u0026`) {
		t.Fatalf("write sent: %+v", got)
	}
	if c.alwaysAllowed(adminID, toolAPIRequest) {
		t.Fatal("an API yes must never be remembered")
	}
	// The next write asks again (nobody answers: no).
	short, cancel := context.WithTimeout(ctx, 150*time.Millisecond)
	if out, ok := ct.exec(short, toolAPIRequest, write); ok || out != actionDeclined {
		t.Fatalf("second write: %q", out)
	}
	cancel()

	// Paths never leave the saved address; hidden characters never reach a card.
	n = len(srv.requests())
	for _, tc := range []struct {
		path, want string
	}{
		{"/../../etc", ". or .."}, {"/%2e%2e/x", ". or .."}, {"//evil.example/x", "not a host"}, {"https://evil.example/", "must start with /"},
		{"user", "must start with /"}, {"/a\\b", "\\"}, {"/a b", "spaces"}, {"/x#y", "#"}, {"/x\u202e", "invisible"},
	} {
		if out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": tc.path}); ok || !strings.Contains(out, tc.want) {
			t.Errorf("%q: %q", tc.path, out)
		}
	}
	if out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "method": "POST", "path": "/x", "body": map[string]any{"a": "b\u200bc"}}); ok || !strings.Contains(out, "invisible") {
		t.Errorf("hidden character in a body: %q", out)
	}
	if out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "method": "TRACE", "path": "/x"}); ok || !strings.Contains(out, "method") {
		t.Errorf("method: %q", out)
	}
	if out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gite", "path": "/user"}); ok || !strings.Contains(out, "Saved APIs: gitea") {
		t.Errorf("wrong name: %q", out)
	}
	if len(srv.requests()) != n {
		t.Fatalf("a refused request was sent: %v", srv.requests()[n:])
	}
	// Ask before reading too: a read shows a card.
	do("POST", "/api/http-apis/"+id, `{"ask_reads":true}`)
	card = apiWatchCard(c, a, "no")
	if out, _ := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/user"}); out != actionDeclined {
		t.Fatalf("ask reads: %q", out)
	}
	if p := <-card; p == nil || !strings.HasPrefix(p.Title, "Read from gitea") {
		t.Fatalf("read card: %+v", p)
	}
	// Switched off for chats.
	do("POST", "/api/http-apis/"+id, `{"chat":false}`)
	if out, ok := ct.exec(ctx, toolAPIRequest, map[string]any{"api": "gitea", "path": "/user"}); ok || !strings.Contains(out, "switched off") {
		t.Fatalf("off: %q", out)
	}
	if strings.Contains(clusterNames(admin().tools()), toolAPIRequest) {
		t.Fatal("still offered when switched off")
	}
	if len(srv.requests()) != n {
		t.Fatalf("sent: %v", srv.requests()[n:])
	}
}

func TestAPICleanBaseAndHeader(t *testing.T) {
	for _, tc := range []struct{ kind, in, want string }{
		{apiKindGitea, "git.example.local", "https://git.example.local/api/v1"},
		{apiKindGitea, "https://git.example.local:3000/", "https://git.example.local:3000/api/v1"},
		{apiKindGitea, "http://192.0.2.5:3000/gitea/api/v1", "http://192.0.2.5:3000/gitea/api/v1"},
		{apiKindGitHub, "https://github.com", "https://api.github.com"},
		{apiKindGitHub, "https://ghe.example.local", "https://ghe.example.local/api/v3"},
		{apiKindProxmox, "https://192.0.2.20", "https://192.0.2.20:8006/api2/json"},
		{apiKindOther, "https://api.example.local/v2/", "https://api.example.local/v2"},
	} {
		if got, err := apiCleanBase(tc.kind, tc.in); err != nil || got != tc.want {
			t.Errorf("%s %q: %q %v", tc.kind, tc.in, got, err)
		}
	}
	for _, bad := range []string{"ftp://x", "https://user:pw@x", "https://x/?a=1", "https://x/#f", "https:///p", "https://x/a/../b"} {
		if _, err := apiCleanBase(apiKindOther, bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
	for _, tc := range []struct{ kind, name, tok, wantName, wantVal string }{
		{apiKindGitea, "", "abc123", "Authorization", "token abc123"},
		{apiKindGitHub, "", "ghp_x", "Authorization", "Bearer ghp_x"},
		{apiKindProxmox, "", "root@pam!claude=1234-5678", "Authorization", "PVEAPIToken=root@pam!claude=1234-5678"},
		{apiKindOther, "x-api-key", "k1", "X-Api-Key", "k1"},
	} {
		n, v, err := apiHeaderFor(tc.kind, tc.name, tc.tok)
		if err != nil || n != tc.wantName || v != tc.wantVal {
			t.Errorf("%s: %q %q %v", tc.kind, n, v, err)
		}
	}
	for _, tc := range [][3]string{{apiKindProxmox, "", "secretonly"}, {apiKindOther, "Host", "x"}, {apiKindOther, "Bad Name", "x"}, {apiKindGitea, "", "a\nb"}, {apiKindGitea, "", ""}} {
		if _, _, err := apiHeaderFor(tc[0], tc[1], tc[2]); err == nil {
			t.Errorf("%v accepted", tc)
		}
	}
}

// A plain http API with a system-trusted address needs no certificate step; a write's redirect is never followed.
func TestAPIPlainHTTPAndWriteRedirect(t *testing.T) {
	c, _, do := apiFixture(t)
	var mu sync.Mutex
	var hits []string
	plain := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.URL.Path)
		mu.Unlock()
		http.Redirect(w, r, "/elsewhere", http.StatusTemporaryRedirect)
	}))
	defer plain.Close()
	code, v := do("POST", "/api/http-apis", fmt.Sprintf(`{"name":"plain","kind":"other","url":%q,"header_name":"X-Key","token":"k-123456"}`, plain.URL))
	if code != 200 || v["pending"] != nil || v["plain"] != true {
		t.Fatalf("add: %d %v", code, v)
	}
	res, err := c.apiDo(context.Background(), c.apiByID(v["id"].(string)), &apiRequest{Method: "POST", Path: "/x", Body: map[string]any{"a": 1}})
	if err != nil || res.Status != http.StatusTemporaryRedirect || res.Location != "/elsewhere" {
		t.Fatalf("write redirect: %+v %v", res, err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(hits) != 1 {
		t.Fatalf("a write's redirect was followed: %v", hits)
	}
}

func TestAPIFollowsLocalOnlyMode(t *testing.T) {
	c, _, _ := apiFixture(t)
	netguard.SetOn(true)
	t.Cleanup(func() { netguard.SetOn(false) })
	enc, _ := c.encrypt("token abc")
	a := &HTTPAPI{ID: "api_x", Name: "far", Kind: apiKindGitea, BaseURL: "http://203.0.113.7/api/v1", HeaderName: "Authorization", HeaderEnc: enc}
	if _, err := c.apiDo(context.Background(), a, &apiRequest{Path: "/user"}); err == nil || !strings.Contains(err.Error(), netguard.ErrBlocked.Error()) {
		t.Fatalf("local-only mode let an outside address through: %v", err)
	}
}

func TestAPIResultTextPaging(t *testing.T) {
	long := strings.Repeat("x", apiReplyShown+500)
	out := apiResultText("g", "GET", "/p", &apiResult{Status: 200, StatusText: "OK", Text: long}, 0, 0)
	if !strings.Contains(out, fmt.Sprintf("start=%d", apiReplyShown)) {
		t.Fatalf("no paging hint: %q", out[:300])
	}
	out = apiResultText("g", "GET", "/p", &apiResult{Status: 200, StatusText: "OK", Text: long}, apiReplyShown, 0)
	if !strings.Contains(out, fmt.Sprintf("characters %d-%d", apiReplyShown, apiReplyShown+500)) {
		t.Fatalf("second page: %q", out[:300])
	}
}

// From a public API, a redirect may not reach private addresses; link-local never; loopback only from an API that is
// saved with a loopback address.
func TestAPIRedirectInternalRefused(t *testing.T) {
	c, _, _ := apiFixture(t)
	a := &HTTPAPI{Name: "pub", BaseURL: "https://api.example.com", HeaderName: "Authorization"}
	for _, tc := range []struct {
		base     string
		internal bool
		addr     string
		refused  bool
	}{
		{a.BaseURL, false, "127.0.0.1:9", true}, {a.BaseURL, false, "192.168.1.5:80", true}, {a.BaseURL, false, "169.254.169.254:80", true},
		{a.BaseURL, true, "169.254.169.254:80", true}, {a.BaseURL, true, "127.0.0.1:1", true},
		{"http://127.0.0.1:9000", true, "127.0.0.1:1", false}, {"http://localhost:9000", true, "169.254.169.254:80", true},
	} {
		base, _ := url.Parse(tc.base)
		cl, _ := c.apiClient(a, base, "x", true, tc.internal)
		_, err := cl.Transport.(*http.Transport).DialContext(context.Background(), "tcp", tc.addr)
		if got := errors.Is(err, errAPIRedirectAddr); got != tc.refused {
			t.Errorf("%s internal=%v %s: %v", tc.base, tc.internal, tc.addr, err)
		}
	}
}

func TestAPIScrubForms(t *testing.T) {
	c, _, _ := apiFixture(t)
	tok := "abc&def<ghi>jkl"
	h, _ := c.encrypt("Bearer " + tok)
	te, _ := c.encrypt(tok)
	_, scrub, err := c.apiSecrets(&HTTPAPI{HeaderEnc: h, TokenEnc: te})
	if err != nil {
		t.Fatal(err)
	}
	for _, echoed := range []string{tok, `abc\u0026def\u003cghi\u003ejkl`, base64.StdEncoding.EncodeToString([]byte(tok))} {
		if out := apiScrub("x "+echoed+" y", scrub); strings.Contains(out, "def") || strings.Contains(out, echoed) {
			t.Errorf("not scrubbed: %q -> %q", echoed, out)
		}
	}
}

// An error from the exchange itself (here: the server is gone) is marked as "no reply", because a request cut
// off by a time limit may have been carried out; an error from before it (an untrusted certificate) is not.
func TestAPINoReplyIsNotNotSent(t *testing.T) {
	c, srv, do := apiFixture(t)
	id := apiAddTrusted(t, srv, do, "gitea")
	a := c.apiByID(id)
	// A server that takes the request and never answers: the time limit ends the exchange.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			defer conn.Close()
		}
	}()
	slow := *a
	slow.BaseURL, slow.CertPin = "http://"+ln.Addr().String(), ""
	var nr *apiNoReply
	if _, err := c.apiDo(context.Background(), &slow, &apiRequest{Method: "POST", Path: "/repos", Body: map[string]any{"name": "x"}, Timeout: 300 * time.Millisecond}); err == nil || !errors.As(err, &nr) {
		t.Fatalf("a request that got no reply: %v, want an apiNoReply error", err)
	}
	// Nothing listens: it never connected, so it was not sent.
	srv.Close()
	if _, err := c.apiDo(context.Background(), a, &apiRequest{Method: "POST", Path: "/repos", Body: map[string]any{"name": "x"}, Timeout: 5 * time.Second}); err == nil || errors.As(err, &nr) {
		t.Fatalf("a refused connection: %v, want a plain error (nothing was sent)", err)
	}
	a.Pending = "ab"
	if _, err := c.apiDo(context.Background(), a, &apiRequest{Method: "POST", Path: "/repos", Body: map[string]any{"name": "x"}}); err == nil || errors.As(err, &nr) {
		t.Fatalf("an untrusted certificate: %v, want a plain error (nothing was sent)", err)
	}
	// "" is what small models send for "no body": a read with it is not refused.
	for _, body := range []string{"", " "} {
		if send, shown, err := apiPrepare(&apiRequest{Method: "GET", Path: "/user", Body: body}); err != nil || send != nil || shown != "" {
			t.Fatalf("an empty text body %q on a GET: %q %q %v", body, send, shown, err)
		}
	}
}
