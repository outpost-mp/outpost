package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"strings"
	"sync"
	"testing"
	"time"
)

// stubOAuth is an MCP server that wants OAuth, with its authorization server on the same test listener.
type stubOAuth struct {
	mu          sync.Mutex
	srv         *httptest.Server
	access      string // the access token the MCP endpoint accepts now
	refresh     string
	issued      int
	expiresIn   int
	challenge   string // code_challenge of the sign-in under way (the test plays the browser)
	redirect    string
	registered  int
	noRegister  bool
	noPKCE      bool
	badIssuer   bool
	badResource bool
	farMetadata bool
	refuseGrant bool
	farAuthPage bool
	tokenAuth   []string // Authorization headers seen on the token endpoint
	sawAuth     []string // Authorization headers seen on the MCP endpoint
	tokenForms  []url.Values
}

func newStubOAuth(t *testing.T) *stubOAuth {
	s := &stubOAuth{expiresIn: 3600}
	mux := http.NewServeMux()
	base := func() string { return s.srv.URL }
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.sawAuth = append(s.sawAuth, r.Header.Get("Authorization"))
		if s.access == "" || r.Header.Get("Authorization") != "Bearer "+s.access {
			rm := base() + "/.well-known/oauth-protected-resource/mcp"
			if s.farMetadata {
				rm = "https://elsewhere.example/.well-known/oauth-protected-resource"
			}
			w.Header().Set("WWW-Authenticate", `Bearer realm="x", resource_metadata="`+rm+`", scope="tools:use"`)
			http.Error(w, "sign in", 401)
			return
		}
		var req struct {
			ID     json.RawMessage `json:"id"`
			Method string          `json:"method"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		w.Header().Set("Content-Type", "application/json")
		switch req.Method {
		case "initialize":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","capabilities":{}}}`, req.ID)
		case "tools/list":
			fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"tools":[{"name":"echo","description":"Echo"}]}}`, req.ID)
		default:
			w.WriteHeader(202)
		}
	})
	mux.HandleFunc("GET /.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		res := base() + "/mcp"
		if s.badResource {
			res = base() + "/other"
		}
		json.NewEncoder(w).Encode(map[string]any{"resource": res, "authorization_servers": []string{base() + "/as"}, "scopes_supported": []string{"ignored"}})
	})
	mux.HandleFunc("GET /.well-known/oauth-authorization-server/as", func(w http.ResponseWriter, r *http.Request) {
		m := map[string]any{"issuer": base() + "/as", "authorization_endpoint": base() + "/as/authorize?tenant=1", "token_endpoint": base() + "/as/token",
			"code_challenge_methods_supported": []string{"S256"}, "scopes_supported": []string{"tools:use", "offline_access"}}
		if !s.noRegister {
			m["registration_endpoint"] = base() + "/as/register"
		}
		if s.noPKCE {
			delete(m, "code_challenge_methods_supported")
		}
		if s.badIssuer {
			m["issuer"] = "https://someone-else.example"
		}
		if s.farAuthPage {
			m["authorization_endpoint"] = "https://login.trusted.example/authorize"
		}
		json.NewEncoder(w).Encode(m)
	})
	mux.HandleFunc("POST /as/register", func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			Redirects []string `json:"redirect_uris"`
			Method    string   `json:"token_endpoint_auth_method"`
		}
		json.NewDecoder(r.Body).Decode(&req)
		s.mu.Lock()
		s.registered++
		if len(req.Redirects) == 1 {
			s.redirect = req.Redirects[0]
		}
		s.mu.Unlock()
		w.WriteHeader(201)
		json.NewEncoder(w).Encode(map[string]any{"client_id": "client-1", "token_endpoint_auth_method": "none"})
	})
	mux.HandleFunc("POST /as/token", func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		s.mu.Lock()
		defer s.mu.Unlock()
		s.tokenForms = append(s.tokenForms, r.PostForm)
		s.tokenAuth = append(s.tokenAuth, r.Header.Get("Authorization"))
		refuse := func(code string) {
			w.WriteHeader(400)
			json.NewEncoder(w).Encode(map[string]string{"error": code})
		}
		switch r.PostForm.Get("grant_type") {
		case "authorization_code":
			if r.PostForm.Get("code") != "good-code" || pkceChallenge(r.PostForm.Get("code_verifier")) != s.challenge || r.PostForm.Get("redirect_uri") != s.redirectWant() {
				refuse("invalid_grant")
				return
			}
		case "refresh_token":
			if s.refuseGrant || r.PostForm.Get("refresh_token") != s.refresh {
				refuse("invalid_grant")
				return
			}
		default:
			refuse("unsupported_grant_type")
			return
		}
		s.issued++
		s.access, s.refresh = fmt.Sprintf("at-%d", s.issued), fmt.Sprintf("rt-%d", s.issued)
		json.NewEncoder(w).Encode(map[string]any{"access_token": s.access, "token_type": "Bearer", "expires_in": s.expiresIn, "refresh_token": s.refresh})
	})
	s.srv = httptest.NewServer(mux)
	t.Cleanup(s.srv.Close)
	return s
}

func (s *stubOAuth) redirectWant() string {
	return "https://outpost.example.local:8443" + oauthCallbackPath
}

func oauthMux(c *Controller) *http.ServeMux {
	m := connMux(c)
	m.HandleFunc("POST /api/connectors/{id}/oauth/start", c.handleConnOAuthStart)
	m.HandleFunc("POST /api/connectors/{id}/oauth/signout", c.handleConnOAuthSignOut)
	m.HandleFunc("GET "+oauthCallbackPath, c.handleConnOAuthCallback)
	return m
}

func oauthFixture(t *testing.T, on bool) (*Controller, *stubOAuth, *http.ServeMux, string) {
	c, _, _ := clusterFixture(t)
	c.mu.Lock()
	c.settings.ConnectorOAuth = on
	c.mu.Unlock()
	s := newStubOAuth(t)
	mux := oauthMux(c)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors", strings.NewReader(fmt.Sprintf(`{"name":"Notes","url":%q}`, s.srv.URL+"/mcp"))))
	var v connectorView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 || v.ID == "" || v.OAuth.SignedIn {
		t.Fatalf("add: %d %s", rec.Code, rec.Body)
	}
	return c, s, mux, v.ID
}

// oauthStart presses Sign in and returns the authorization address and the browser's cookie.
func oauthStart(t *testing.T, mux *http.ServeMux, s *stubOAuth, id string) (*url.URL, *http.Cookie) {
	t.Helper()
	req := httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/start", strings.NewReader("{}"))
	req.Host = "outpost.example.local:8443"
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	if rec.Code != 200 {
		t.Fatalf("start: %d %s", rec.Code, rec.Body)
	}
	var out struct{ URL, Host string }
	json.Unmarshal(rec.Body.Bytes(), &out)
	u, err := url.Parse(out.URL)
	if err != nil || out.Host != u.Host {
		t.Fatalf("start answer: %s", rec.Body)
	}
	s.mu.Lock()
	s.challenge = u.Query().Get("code_challenge")
	s.mu.Unlock()
	var ck *http.Cookie
	for _, k := range rec.Result().Cookies() {
		if strings.HasPrefix(k.Name, oauthCookie+"_") {
			ck = k
		}
	}
	if ck == nil || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteLaxMode || ck.Path != oauthCallbackPath {
		t.Fatalf("the sign-in cookie is missing or too wide: %+v", ck)
	}
	return u, ck
}

func oauthReturn(mux *http.ServeMux, query string, ck *http.Cookie) *httptest.ResponseRecorder {
	req := httptest.NewRequest("GET", oauthCallbackPath+"?"+query, nil)
	if ck != nil {
		req.AddCookie(ck)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, req)
	return rec
}

func oauthSignIn(t *testing.T, mux *http.ServeMux, s *stubOAuth, id string) {
	t.Helper()
	u, ck := oauthStart(t, mux, s, id)
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 200 {
		t.Fatalf("return: %d %s", rec.Code, rec.Body)
	}
}

func TestConnOAuthSignIn(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	u, ck := oauthStart(t, mux, s, id)
	q := u.Query()
	if u.Path != "/as/authorize" || q.Get("tenant") != "1" || q.Get("response_type") != "code" || q.Get("client_id") != "client-1" ||
		q.Get("code_challenge_method") != "S256" || len(q.Get("code_challenge")) != 43 || len(q.Get("state")) < 40 ||
		q.Get("redirect_uri") != s.redirectWant() || q.Get("resource") != s.srv.URL+"/mcp" || q.Get("scope") != "tools:use offline_access" {
		t.Fatalf("authorization request: %s", u)
	}
	if s.redirect != s.redirectWant() {
		t.Fatalf("registered for %q", s.redirect)
	}
	state := q.Get("state")
	// Without the browser's cookie the return is refused, and the state is spent.
	if rec := oauthReturn(mux, "code=good-code&state="+state, nil); rec.Code != 400 {
		t.Fatalf("return without the cookie: %d", rec.Code)
	}
	if rec := oauthReturn(mux, "code=good-code&state="+state, ck); rec.Code != 400 {
		t.Fatalf("a state must work once only: %d", rec.Code)
	}
	if c.connByID(id).OAuth.AccessEnc != "" {
		t.Fatal("signed in by a refused return")
	}
	if c.connByID(id).OAuth.ClientID != "" {
		t.Fatal("a registration was kept although the sign-in did not finish")
	}
	// The real return signs in and keeps the registration.
	u, ck = oauthStart(t, mux, s, id)
	rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck)
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), `http-equiv="refresh"`) || strings.Contains(rec.Body.String(), "at-1") {
		t.Fatalf("return: %d %s", rec.Code, rec.Body)
	}
	if s.registered != 2 || c.connByID(id).OAuth.ClientID != "client-1" || c.connByID(id).OAuth.Reach != int(reachLoopback) {
		t.Fatalf("registered %d times, kept %+v", s.registered, c.connByID(id).OAuth)
	}
	f := s.tokenForms[len(s.tokenForms)-1]
	if f.Get("client_id") != "client-1" || f.Get("resource") != s.srv.URL+"/mcp" || f.Get("code_verifier") == "" {
		t.Fatalf("token request: %v", f)
	}
	x := c.connByID(id)
	if x.OAuth.AccessEnc == "" || x.OAuth.RefreshEnc == "" || x.OAuth.By != "admin" || len(x.Tools) != 1 || x.Error != "" {
		t.Fatalf("after sign-in: %+v", x)
	}
	raw, _ := os.ReadFile(c.connectorsPath())
	if strings.Contains(string(raw), "at-1") || strings.Contains(string(raw), "rt-1") {
		t.Fatal("tokens are stored unencrypted")
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/api/connectors", nil))
	var views []connectorView
	json.Unmarshal(rec.Body.Bytes(), &views)
	if len(views) != 1 || !views[0].OAuth.SignedIn || views[0].OAuth.Host != strings.TrimPrefix(s.srv.URL, "http://") ||
		strings.Contains(rec.Body.String(), "at-1") || strings.Contains(rec.Body.String(), "_enc") {
		t.Fatalf("view: %s", rec.Body)
	}
	// Sign out forgets the tokens and keeps the registration.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/signout", nil))
	if x := c.connByID(id); rec.Code != 200 || x.OAuth.AccessEnc != "" || x.OAuth.RefreshEnc != "" || x.OAuth.ClientID != "client-1" || x.Error == "" {
		t.Fatalf("after sign-out: %d %+v", rec.Code, x)
	}
	// The next sign-in from the same address reuses it. Starting again on a signed-in connector changes nothing
	// until the return, and a sign-out while the browser is away drops the sign-in on its way back.
	oauthSignIn(t, mux, s, id)
	before := c.connByID(id).OAuth
	u, ck = oauthStart(t, mux, s, id)
	if s.registered != 2 || c.connByID(id).OAuth != before {
		t.Fatalf("a start changed the connector: registered %d", s.registered)
	}
	c.conn.mu.Lock()
	c.oauthBumpLocked(id) // what Sign out and an edit do; the pending entry itself is kept here on purpose
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 || c.connByID(id).OAuth != before {
		t.Fatalf("a return after a hand change was stored: %d", rec.Code)
	}
}

func TestConnOAuthOffMeansOff(t *testing.T) {
	c, s, mux, id := oauthFixture(t, false)
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/start", strings.NewReader("{}")))
	if rec.Code != 400 || len(s.sawAuth) != 1 { // the one request is the tool refresh when the connector was added
		t.Fatalf("start while off: %d, %d requests", rec.Code, len(s.sawAuth))
	}
	if rec := oauthReturn(mux, "code=x&state=y", nil); rec.Code != 400 {
		t.Fatalf("return while off: %d", rec.Code)
	}
	// A sign-in under way when the switch goes off does not finish.
	setOn := func(v bool) { c.mu.Lock(); c.settings.ConnectorOAuth = v; c.mu.Unlock() }
	setOn(true)
	u, ck := oauthStart(t, mux, s, id)
	setOn(false)
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 || c.connByID(id).OAuth.AccessEnc != "" {
		t.Fatalf("a valid return while off: %d", rec.Code)
	}
	// Signed in, then switched off: the token is no longer sent.
	setOn(true)
	oauthSignIn(t, mux, s, id)
	c.mu.Lock()
	c.settings.ConnectorOAuth = false
	c.mu.Unlock()
	s.mu.Lock()
	s.sawAuth = nil
	s.mu.Unlock()
	c.refreshConnector(context.Background(), id)
	if len(s.sawAuth) == 0 || strings.Join(s.sawAuth, "") != "" || c.connByID(id).Error == "" {
		t.Fatalf("token sent while switched off: %q", s.sawAuth)
	}
}

func TestConnOAuthReturnGuards(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	// The sign-in service reports an error: shown escaped, nothing saved.
	u, ck := oauthStart(t, mux, s, id)
	rec := oauthReturn(mux, "error=access_denied&error_description=%3Cscript%3Ex&state="+u.Query().Get("state"), ck)
	if rec.Code != 400 || strings.Contains(rec.Body.String(), "<script>") || !strings.Contains(rec.Body.String(), "access_denied") {
		t.Fatalf("error return: %d %s", rec.Code, rec.Body)
	}
	// An answer that names another issuer is refused.
	u, ck = oauthStart(t, mux, s, id)
	if rec := oauthReturn(mux, "code=good-code&iss=https%3A%2F%2Fevil.example&state="+u.Query().Get("state"), ck); rec.Code != 400 {
		t.Fatalf("wrong iss: %d", rec.Code)
	}
	// Another browser's cookie does not fit.
	u, ck = oauthStart(t, mux, s, id)
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), &http.Cookie{Name: ck.Name, Value: "guess"}); rec.Code != 400 {
		t.Fatalf("wrong cookie: %d", rec.Code)
	}
	// Ten minutes later the state has run out.
	u, ck = oauthStart(t, mux, s, id)
	c.conn.mu.Lock()
	for _, p := range c.conn.pending {
		p.expires = time.Now().Add(-time.Second)
	}
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 {
		t.Fatalf("expired: %d", rec.Code)
	}
	// The connector moved to another address while the admin was signing in.
	u, ck = oauthStart(t, mux, s, id)
	c.conn.mu.Lock()
	c.conn.items[0].URL = s.srv.URL + "/mcp2"
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 {
		t.Fatalf("moved connector: %d", rec.Code)
	}
	// A wrong code is refused by the token endpoint.
	c.conn.mu.Lock()
	c.conn.items[0].URL = s.srv.URL + "/mcp"
	c.conn.mu.Unlock()
	u, ck = oauthStart(t, mux, s, id)
	if rec := oauthReturn(mux, "code=stolen&state="+u.Query().Get("state"), ck); rec.Code != 400 || !strings.Contains(rec.Body.String(), "invalid_grant") {
		t.Fatalf("wrong code: %d %s", rec.Code, rec.Body)
	}
	if c.connByID(id).OAuth.AccessEnc != "" {
		t.Fatal("a refused return signed the connector in")
	}
	// The person who started it is no longer an admin.
	u, ck = oauthStart(t, mux, s, id)
	c.conn.mu.Lock()
	for _, p := range c.conn.pending {
		p.userID = "nobody"
	}
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 403 {
		t.Fatalf("not an admin: %d", rec.Code)
	}
}

func TestConnOAuthDiscoveryRefusals(t *testing.T) {
	_, s, mux, id := oauthFixture(t, true)
	start := func() (int, string) {
		req := httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/start", strings.NewReader("{}"))
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, req)
		return rec.Code, rec.Body.String()
	}
	for name, set := range map[string]func(on bool){
		"PKCE":             func(on bool) { s.noPKCE = on },
		"says it is":       func(on bool) { s.badIssuer = on },
		"for a different":  func(on bool) { s.badResource = on; s.farMetadata = false },
		"Outpost does not": func(on bool) { s.farMetadata = on },
		"by hand":          func(on bool) { s.noRegister = on },
		"another address":  func(on bool) { s.farAuthPage = on },
	} {
		set(true)
		if code, body := start(); code != 400 || !strings.Contains(body, name) {
			t.Errorf("%s: %d %s", name, code, body)
		}
		set(false)
	}
	if s.registered != 0 {
		t.Fatalf("registered %d times although every start was refused", s.registered)
	}
}

func TestConnOAuthTypedClient(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	s.noRegister = true
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"oauth_client_secret":"s3cret"}`)))
	if rec.Code != 400 {
		t.Fatalf("a secret without a client ID: %d", rec.Code)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"oauth_client_id":"typed-app","oauth_client_secret":"s3cret"}`)))
	var v connectorView
	json.Unmarshal(rec.Body.Bytes(), &v)
	if rec.Code != 200 || v.OAuth.ClientID != "typed-app" || !v.OAuth.HasSecret || strings.Contains(rec.Body.String(), "s3cret") {
		t.Fatalf("typed client: %d %s", rec.Code, rec.Body)
	}
	u, ck := oauthStart(t, mux, s, id)
	if u.Query().Get("client_id") != "typed-app" {
		t.Fatalf("client: %s", u)
	}
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 200 {
		t.Fatalf("return: %d %s", rec.Code, rec.Body)
	}
	// The secret went in the Authorization header of the token request, not in its form.
	if user, pass, ok := (&http.Request{Header: http.Header{"Authorization": {s.tokenAuth[len(s.tokenAuth)-1]}}}).BasicAuth(); !ok || user != "typed-app" || pass != "s3cret" || s.tokenForms[len(s.tokenForms)-1].Get("client_secret") != "" {
		t.Fatalf("client authentication: %q", s.tokenAuth)
	}
	// The client is now tied to that sign-in service: when the server names another one, its secret is not sent there.
	c.conn.mu.Lock()
	c.conn.items[0].OAuth.RegIssuer = "https://the-first-service.example"
	c.conn.mu.Unlock()
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/start", strings.NewReader("{}")))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "different sign-in service") {
		t.Fatalf("typed client at another service: %d %s", rec.Code, rec.Body)
	}
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"oauth_client_id":"typed-app"}`)))
	if x := c.connByID(id); rec.Code != 200 || x.OAuth.RegIssuer != "" || x.OAuth.AccessEnc != "" || x.OAuth.ClientSecretEnc == "" {
		t.Fatalf("saving the client again: %d %+v", rec.Code, x.OAuth)
	}
	// Changing the client signs out; so does moving the connector.
	oauthPost := func(body string) *Connector {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%s: %d %s", body, rec.Code, rec.Body)
		}
		return c.connByID(id)
	}
	if x := oauthPost(`{"oauth_client_id":"other-app"}`); x.OAuth.AccessEnc != "" || x.OAuth.ClientSecretEnc != "" || x.OAuth.ClientID != "other-app" {
		t.Fatalf("after a new client: %+v", x.OAuth)
	}
	u, ck = oauthStart(t, mux, s, id)
	oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck)
	if c.connByID(id).OAuth.AccessEnc == "" {
		t.Fatal("not signed in")
	}
	// While signed in, a static Authorization header is refused; another header is fine.
	rec = httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("POST", "/api/connectors/"+id, strings.NewReader(`{"header_name":"Authorization","header_value":"Bearer x"}`)))
	if rec.Code != 400 {
		t.Fatalf("Authorization header while signed in: %d", rec.Code)
	}
	if x := oauthPost(fmt.Sprintf(`{"url":%q}`, s.srv.URL+"/mcp/")); x.OAuth != (connOAuth{}) {
		t.Fatalf("after moving the connector: %+v", x.OAuth)
	}
}

func TestConnOAuthRenews(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	oauthSignIn(t, mux, s, id)
	if s.access != "at-1" {
		t.Fatalf("issued %s", s.access)
	}
	// The token is about to run out: the next call renews first, and the rotated refresh token is kept.
	c.conn.mu.Lock()
	c.conn.items[0].OAuth.Expires = time.Now().Add(20 * time.Second)
	c.conn.mu.Unlock()
	c.refreshConnector(context.Background(), id)
	if x := c.connByID(id); s.access != "at-2" || x.Error != "" || len(x.Tools) != 1 || time.Until(x.OAuth.Expires) < 30*time.Minute {
		t.Fatalf("after renewal: %s %+v", s.access, x)
	}
	if f := s.tokenForms[len(s.tokenForms)-1]; f.Get("grant_type") != "refresh_token" || f.Get("refresh_token") != "rt-1" || f.Get("resource") != s.srv.URL+"/mcp" {
		t.Fatalf("renewal request: %v", f)
	}
	// The server drops the token early (401): it is renewed once and the call goes through.
	s.mu.Lock()
	s.access = "revoked-on-the-server"
	s.mu.Unlock()
	c.refreshConnector(context.Background(), id)
	if x := c.connByID(id); s.access != "at-3" || x.Error != "" {
		t.Fatalf("after a 401: %s %q", s.access, x.Error)
	}
	// A token is for one address: a client built for the old address gets none, even after a new sign-in.
	if _, err := c.connBearer(id, s.srv.URL+"/old")(context.Background(), "refused-token"); err == nil {
		t.Fatal("a client for another address was handed the token")
	}
	// A caller that was cancelled does not cancel the renewal with it (the refresh token would be spent and lost).
	s.mu.Lock()
	s.access = "revoked-once-more"
	s.mu.Unlock()
	gone, cancel := context.WithCancel(context.Background())
	cancel()
	cur, _ := c.decrypt(c.connByID(id).OAuth.AccessEnc)
	if tok, err := c.connBearer(id, s.srv.URL+"/mcp")(gone, cur); err != nil || tok != "at-4" {
		t.Fatalf("renewal with a cancelled caller: %q %v", tok, err)
	}
	// Many calls at once renew once.
	s.mu.Lock()
	s.access = "revoked-again"
	before := s.issued
	s.mu.Unlock()
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() { defer wg.Done(); c.refreshConnector(context.Background(), id) }()
	}
	wg.Wait()
	if s.issued != before+1 || c.connByID(id).Error != "" {
		t.Fatalf("renewed %d times: %q", s.issued-before, c.connByID(id).Error)
	}
	// A passing fault at the sign-in service (not "the grant ended") keeps the sign-in.
	if (&oauthRefused{code: "temporarily_unavailable", status: 400}).ended() || !(&oauthRefused{code: "invalid_grant", status: 400}).ended() {
		t.Fatal("which refusals end a sign-in")
	}
	// The refresh token stops working: signed out, and the connector says so.
	s.mu.Lock()
	s.access, s.refuseGrant = "gone", true
	s.mu.Unlock()
	c.refreshConnector(context.Background(), id)
	x := c.connByID(id)
	if x.OAuth.AccessEnc != "" || x.OAuth.RefreshEnc != "" || x.OAuth.Need == "" || !strings.Contains(x.Error, "sign") {
		t.Fatalf("after the grant ended: %+v %q", x.OAuth, x.Error)
	}
}

func TestOAuthAddressRules(t *testing.T) {
	ip := net.ParseIP
	for _, tc := range []struct {
		ip    string
		reach oauthReach
		ok    bool
	}{
		{"203.0.113.7", reachPublic, true}, {"10.0.0.5", reachPublic, false}, {"192.168.1.9", reachPublic, false}, {"127.0.0.1", reachPublic, false},
		{"100.64.0.1", reachPublic, false}, {"::1", reachPublic, false}, {"fd00::1", reachPublic, false}, {"::ffff:10.0.0.5", reachPublic, false},
		{"10.0.0.5", reachPrivate, true}, {"127.0.0.1", reachPrivate, false}, {"::1", reachPrivate, false},
		{"127.0.0.1", reachLoopback, true}, {"10.0.0.5", reachLoopback, true},
		{"169.254.169.254", reachLoopback, false}, {"fe80::1", reachLoopback, false}, {"0.0.0.0", reachLoopback, false}, {"224.0.0.1", reachPrivate, false},
	} {
		if got := ipAllowedFor(ip(tc.ip), tc.reach); got != tc.ok {
			t.Errorf("%s at reach %d: %v", tc.ip, tc.reach, got)
		}
	}
	// Reach is known at once only for an address written as an IP, or localhost.
	for raw, reach := range map[string]oauthReach{"https://127.0.0.1/mcp": reachLoopback, "http://localhost:8080/mcp": reachLoopback, "https://10.1.2.3:8443/mcp": reachPrivate, "https://203.0.113.7/mcp": reachPublic, "https://169.254.169.254/": reachPublic, "::bad": reachPublic} {
		if n := newOAuthNet(raw); !n.frozen || n.reach != reach {
			t.Errorf("reach of %s: %d", raw, n.reach)
		}
	}
	// For a name it comes from what the first request really dials, the least inside of it, and a lookup that
	// says "this machine" beforehand counts for nothing: until then only https passes, and afterwards the
	// reach is fixed.
	n := newOAuthNet("https://mcp.example.com/mcp")
	if n.frozen || n.urlReach() != reachPublic {
		t.Fatal("a named connector starts with a known reach")
	}
	if !n.allow(ip("10.0.0.5")) || !n.allow(ip("203.0.113.7")) || n.allow(ip("169.254.169.254")) {
		t.Fatal("first request: the connector's own addresses")
	}
	if n.freeze() != reachPublic || n.allow(ip("10.0.0.5")) || n.allow(ip("127.0.0.1")) || !n.allow(ip("203.0.113.9")) {
		t.Fatal("a name that answered with a public address reached inside afterwards")
	}
	n = newOAuthNet("https://hub.example.local/mcp")
	n.allow(ip("192.168.1.20"))
	if n.freeze() != reachPrivate || !n.allow(ip("192.168.1.30")) || n.allow(ip("127.0.0.1")) {
		t.Fatal("a connector on the local network")
	}
	for _, tc := range []struct {
		raw   string
		reach oauthReach
		ok    bool
	}{
		{"https://auth.example.com/token", reachPublic, true}, {"http://auth.example.com/token", reachPublic, false},
		{"http://127.0.0.1:9/token", reachPublic, false}, {"http://127.0.0.1:9/token", reachPrivate, false}, {"http://127.0.0.1:9/token", reachLoopback, true},
		{"http://10.0.0.5/token", reachLoopback, false}, {"https://user@auth.example.com/", reachPublic, false}, {"https://auth.example.com/#x", reachPublic, false},
		{"ftp://auth.example.com/", reachLoopback, false}, {"https:///nohost", reachPublic, false},
	} {
		if _, err := oauthURL(tc.raw, tc.reach); (err == nil) != tc.ok {
			t.Errorf("oauthURL(%s, %d): %v", tc.raw, tc.reach, err)
		}
	}
	// The dialer itself refuses: a client for a connector on the internet cannot reach this machine.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { t.Error("reached") }))
	defer srv.Close()
	if _, err := fixedOAuthNet(reachPublic).client().Get(srv.URL); !errors.Is(err, errOAuthAddr) {
		t.Fatalf("public reach dialled loopback: %v", err)
	}
	// And follows no redirect.
	red := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Redirect(w, r, srv.URL, 302) }))
	defer red.Close()
	if resp, err := fixedOAuthNet(reachLoopback).client().Get(red.URL); err != nil || resp.StatusCode != 302 {
		t.Fatalf("redirect followed: %v", err)
	}
}

func TestBearerChallengeAndResource(t *testing.T) {
	ch := bearerChallenge([]string{`Basic realm="a"`, `Bearer realm="x y", resource_metadata="https://mcp.example.com/.well-known/oauth-protected-resource", scope="a b", error=invalid_token`})
	if ch["resource_metadata"] != "https://mcp.example.com/.well-known/oauth-protected-resource" || ch["scope"] != "a b" || ch["error"] != "invalid_token" {
		t.Fatalf("%v", ch)
	}
	cu, _ := url.Parse("https://mcp.example.com/team/mcp")
	for res, ok := range map[string]bool{"https://mcp.example.com/team/mcp": true, "https://mcp.example.com": true, "https://mcp.example.com/team/": true,
		"https://mcp.example.com/tea": false, "https://other.example.com/team/mcp": false, "http://mcp.example.com/team/mcp": false, "https://mcp.example.com/team/mcp/deeper": false} {
		if resourceCovers(res, cu) != ok {
			t.Errorf("resourceCovers(%s) != %v", res, ok)
		}
	}
	if got := canonicalResource(mustURL("https://MCP.Example.com/mcp/?x=1")); got != "https://mcp.example.com/mcp" {
		t.Fatalf("canonical: %s", got)
	}
	if _, err := oauthRedirectFor(&http.Request{Host: "evil.example/x?y"}); err == nil {
		t.Fatal("a host with a path was accepted")
	}
}

func mustURL(s string) *url.URL { u, _ := url.Parse(s); return u }

// The return address has no session wrapper on purpose; every other OAuth route is for signed-in admins.
func TestConnOAuthRoutesScope(t *testing.T) {
	for _, p := range []string{"POST /api/connectors/{id}/oauth/start", "POST /api/connectors/{id}/oauth/signout", "GET " + oauthCallbackPath} {
		if scopeRule(p).kind != scopeAdmin {
			t.Errorf("%s is open to plain users", p)
		}
	}
	c, _, _ := clusterFixture(t)
	c.mu.Lock()
	c.settings.ConnectorOAuth = true
	c.mu.Unlock()
	mux := http.NewServeMux()
	c.connectorRoutes(mux) // the routes as the controller serves them
	for _, p := range []string{"/api/connectors/x/oauth/start", "/api/connectors/x/oauth/signout"} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest("POST", p, strings.NewReader("{}")))
		if rec.Code != 401 {
			t.Errorf("%s without a session: %d", p, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", oauthCallbackPath+"?code=x&state=y", nil))
	if rec.Code != 400 || !strings.Contains(rec.Body.String(), "not valid any more") {
		t.Errorf("the return address without a state: %d", rec.Code)
	}
}
