package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Tests for connector sign-in that mutation testing (testing/mutate) showed were missing: servers that publish
// their details in the other allowed ways, answers that must be refused, and what stays after each.

// oauthDocs is a server that answers each path with a fixed document and remembers what it was asked.
type oauthDocs struct {
	mu        sync.Mutex
	srv       *httptest.Server
	challenge []string
	docs      map[string]string // path -> body; $B is the server's own address
	code      map[string]int
	seen      []string
	heads     map[string]http.Header
	bodies    map[string]string
}

func newOAuthDocs(t *testing.T, docs map[string]string) *oauthDocs {
	d := &oauthDocs{docs: docs, code: map[string]int{}, heads: map[string]http.Header{}, bodies: map[string]string{}}
	d.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		d.mu.Lock()
		defer d.mu.Unlock()
		b, _ := io.ReadAll(r.Body)
		k := r.URL.Path
		d.seen = append(d.seen, k)
		d.heads[k], d.bodies[k] = r.Header.Clone(), string(b)
		for _, c := range d.challenge {
			w.Header().Add("WWW-Authenticate", strings.ReplaceAll(c, "$B", d.srv.URL))
		}
		body, ok := d.docs[k]
		if code := d.code[k]; code != 0 {
			w.WriteHeader(code)
		} else if !ok {
			w.WriteHeader(404)
		}
		w.Write([]byte(strings.ReplaceAll(body, "$B", d.srv.URL)))
	}))
	t.Cleanup(d.srv.Close)
	return d
}

func (d *oauthDocs) discover(path string) (*oauthPlan, error) {
	u := d.srv.URL + path
	return oauthDiscover(context.Background(), newOAuthNet(u), u)
}

const oauthAS = `{"issuer":"$B","authorization_endpoint":"$B/auth","token_endpoint":"$B/token","code_challenge_methods_supported":["S256"]`

func TestOAuthDiscoverWaysToPublish(t *testing.T) {
	prm := `{"resource":"$B/mcp","authorization_servers":["$B/as"],"scopes_supported":["read","write"]}`
	as := strings.Replace(oauthAS, `"$B"`, `"$B/as"`, 1) + "}"
	for name, tc := range map[string]struct {
		docs      map[string]string
		challenge []string
		path      string
		issuer    string
		scope     string
		resource  string
	}{
		"an older server, itself the sign-in service": {docs: map[string]string{"/.well-known/oauth-authorization-server": oauthAS + "}"},
			path: "/mcp", issuer: "$B", resource: "$B/mcp"},
		"an older server at the root of its host": {docs: map[string]string{"/.well-known/openid-configuration": oauthAS + "}"},
			path: "/", issuer: "$B", resource: "$B"},
		"details at the path's own place": {docs: map[string]string{"/.well-known/oauth-protected-resource/mcp": prm, "/.well-known/oauth-authorization-server/as": as},
			path: "/mcp/?x=1", issuer: "$B/as", scope: "read write", resource: "$B/mcp"},
		"details at the host's place": {docs: map[string]string{"/.well-known/oauth-protected-resource": `{"authorization_servers":["$B/as"]}`, "/.well-known/openid-configuration/as": as},
			path: "/mcp", issuer: "$B/as", resource: "$B/mcp"},
		"details named by the server": {docs: map[string]string{"/details": prm, "/as/.well-known/openid-configuration": as},
			challenge: []string{`Bearer scope="  one   two ", resource_metadata="$B/details"`}, path: "/mcp", issuer: "$B/as", scope: "one two", resource: "$B/mcp"},
		"a first document without a sign-in service": {docs: map[string]string{"/.well-known/oauth-protected-resource/mcp": `{"resource":"$B/other"}`, "/.well-known/oauth-protected-resource": prm, "/.well-known/oauth-authorization-server/as": as},
			path: "/mcp", issuer: "$B/as", scope: "read write", resource: "$B/mcp"},
		"a first document that is half a service": {docs: map[string]string{"/.well-known/oauth-authorization-server": `{"issuer":"$B/wrong","authorization_endpoint":"$B/auth","scopes_supported":["offline_access"]}`, "/.well-known/openid-configuration": oauthAS + "}"},
			challenge: []string{`Bearer scope="one"`}, path: "/mcp", issuer: "$B", scope: "one", resource: "$B/mcp"},
		"a token kept for later is asked for": {docs: map[string]string{"/.well-known/oauth-authorization-server": oauthAS + `,"scopes_supported":["offline_access"]}`},
			challenge: []string{`Bearer scope="one"`}, path: "/mcp", issuer: "$B", scope: "one offline_access", resource: "$B/mcp"},
		"but not twice": {docs: map[string]string{"/.well-known/oauth-authorization-server": oauthAS + `,"scopes_supported":["offline_access"]}`},
			challenge: []string{`Bearer scope="offline_access one"`}, path: "/mcp", issuer: "$B", scope: "offline_access one", resource: "$B/mcp"},
		"and not alone": {docs: map[string]string{"/.well-known/oauth-authorization-server": oauthAS + `,"scopes_supported":["offline_access"]}`},
			path: "/mcp", issuer: "$B", resource: "$B/mcp"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newOAuthDocs(t, tc.docs)
			d.challenge = tc.challenge
			p, err := d.discover(tc.path)
			if err != nil {
				t.Fatalf("%v (asked %v)", err, d.seen)
			}
			at := func(s string) string { return strings.ReplaceAll(s, "$B", d.srv.URL) }
			if p.issuer != at(tc.issuer) || p.scope != tc.scope || p.resource != at(tc.resource) || p.authEndpoint != at("$B/auth") || p.tokenEndpoint != at("$B/token") || p.regEndpoint != "" || p.issParam {
				t.Fatalf("%+v", p)
			}
			first := strings.Split(tc.path, "?")[0]
			if h := d.heads[first]; d.seen[0] != first || h.Get("Content-Type") != "application/json" || h.Get("Accept") != "application/json, text/event-stream" || h.Get("Authorization") != "" || !strings.Contains(d.bodies[first], `"initialize"`) {
				t.Errorf("the first request: %v %v %s", d.seen, h, d.bodies[first])
			}
		})
	}
	// What the service says about clients and answers is kept for the steps after.
	d := newOAuthDocs(t, map[string]string{"/.well-known/oauth-authorization-server": oauthAS + `,"registration_endpoint":"$B/reg","token_endpoint_auth_methods_supported":["client_secret_post"],"authorization_response_iss_parameter_supported":true}`})
	p, err := d.discover("/mcp")
	if err != nil || p.regEndpoint != d.srv.URL+"/reg" || !slices.Equal(p.authMethods, []string{"client_secret_post"}) || !p.issParam {
		t.Fatalf("%+v %v", p, err)
	}
	if h := d.heads["/.well-known/oauth-authorization-server"]; h.Get("Accept") != "application/json" {
		t.Errorf("asking for a document: %v", h)
	}
	// A place to register at an address Outpost may not use counts as none.
	d = newOAuthDocs(t, map[string]string{"/.well-known/oauth-authorization-server": oauthAS + `,"registration_endpoint":"http://192.0.2.9/reg"}`})
	if p, err := d.discover("/mcp"); err != nil || p.regEndpoint != "" {
		t.Errorf("a far place to register: %+v %v", p, err)
	}
}

func TestOAuthDiscoverRefuses(t *testing.T) {
	const root = "/.well-known/oauth-authorization-server"
	prm := func(as string) map[string]string {
		return map[string]string{"/.well-known/oauth-protected-resource/mcp": `{"authorization_servers":["` + as + `"]}`}
	}
	for name, tc := range map[string]struct {
		docs map[string]string
		code map[string]int
		ch   string
		says string
	}{
		"nothing published":            {says: "publishes no sign-in details"},
		"a service without details":    {docs: prm("$B/as"), says: "publishes no details"},
		"details behind an error":      {docs: map[string]string{root: oauthAS + "}"}, code: map[string]int{root: 500}, says: "publishes no sign-in details"},
		"details that are not JSON":    {docs: map[string]string{root: oauthAS}, says: "publishes no sign-in details"},
		"details too long":             {docs: map[string]string{root: oauthAS + `,"x":"` + strings.Repeat("x", oauthMaxBody) + `"}`}, says: "publishes no sign-in details"},
		"no place for the code":        {docs: map[string]string{root: strings.Replace(oauthAS, "token_endpoint", "other", 1) + "}"}, says: "publishes no sign-in details"},
		"a service on plain http":      {docs: prm("http://192.0.2.9/as"), says: "not https"},
		"a service with a query":       {docs: prm("$B/as?x=1"), says: "cannot use"},
		"a token address on http":      {docs: map[string]string{root: strings.Replace(oauthAS, "$B/token", "http://192.0.2.9/token", 1) + "}"}, says: "not https"},
		"details named somewhere else": {ch: `Bearer resource_metadata="https://192.0.2.9/x"`, says: "different address"},
		"details named by no address":  {ch: `Bearer resource_metadata="$B/x#part"`, says: "different address"},
		"too many scopes":              {docs: map[string]string{root: oauthAS + "}"}, ch: `Bearer scope="` + strings.Repeat("s", 2001) + `"`, says: "more scopes"},
	} {
		t.Run(name, func(t *testing.T) {
			d := newOAuthDocs(t, tc.docs)
			if tc.code != nil {
				d.code = tc.code
			}
			d.challenge = []string{tc.ch}
			if p, err := d.discover("/mcp"); err == nil || !strings.Contains(err.Error(), tc.says) {
				t.Fatalf("%+v %v", p, err)
			}
		})
	}
	d := newOAuthDocs(t, map[string]string{root: oauthAS + "}"})
	d.challenge = []string{`Bearer scope="` + strings.Repeat("s", 2000) + `"`}
	if _, err := d.discover("/mcp"); err != nil {
		t.Errorf("just the limit of scopes: %v", err)
	}
	d.srv.Close()
	if _, err := d.discover("/mcp"); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("a server that is off: %v", err)
	}
	// A server that stops answering after the first request is told as such, not as one without sign-in.
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "GET" {
			panic(http.ErrAbortHandler)
		}
	}))
	defer hang.Close()
	if _, err := oauthDiscover(context.Background(), newOAuthNet(hang.URL+"/mcp"), hang.URL+"/mcp"); err == nil || !strings.Contains(err.Error(), "could not be read") {
		t.Errorf("a server that hangs up: %v", err)
	}
	// Told apart: an address inside the network is refused in plain words.
	if got := oauthErrText(fmt.Errorf("Get x: %w", errOAuthAddr)); got != errOAuthAddr.Error() {
		t.Errorf("inside address: %s", got)
	}
	if got := oauthErrText(errors.New("no route")); got != "no route" {
		t.Errorf("another fault: %s", got)
	}
}

func TestOAuthNeverReachesMulticast(t *testing.T) {
	for _, s := range []string{"ff01::1", "ff02::1", "224.0.0.251", "240.0.0.1", "255.255.255.255", "::"} {
		if !ipNever(net.ParseIP(s)) {
			t.Errorf("%s may be reached", s)
		}
	}
	if _, err := oauthURL("https:auth.example.com/x", reachPublic); err == nil {
		t.Error("an address without // was accepted")
	}
	ch := bearerChallenge([]string{`Digest scope="no"`, `Bearer scope="first", error_description="a \"b\""`, `Bearer scope="second"`})
	if ch["scope"] != "first" || ch["error_description"] != `a "b"` {
		t.Errorf("challenge: %v", ch)
	}
}

func TestOAuthRegisterAnswers(t *testing.T) {
	d := newOAuthDocs(t, map[string]string{"/reg": `{"client_id":"c1","client_secret":"s1"}`})
	plan := &oauthPlan{regEndpoint: d.srv.URL + "/reg", scope: "one two", authMethods: []string{"client_secret_post"}}
	reg := func() (string, string, string, error) {
		return oauthRegister(context.Background(), fixedOAuthNet(reachLoopback).client(), plan, "https://o.example.local/back")
	}
	id, secret, method, err := reg()
	if id != "c1" || secret != "s1" || method != "client_secret_post" || err != nil {
		t.Fatalf("%s %s %s %v", id, secret, method, err)
	}
	var sent map[string]any
	json.Unmarshal([]byte(d.bodies["/reg"]), &sent)
	if h := d.heads["/reg"]; sent["scope"] != "one two" || sent["client_name"] != "Outpost" || fmt.Sprint(sent["redirect_uris"]) != "[https://o.example.local/back]" || h.Get("Content-Type") != "application/json" || h.Get("Accept") != "application/json" {
		t.Errorf("sent %v %v", sent, h)
	}
	plan.scope = ""
	reg()
	if strings.Contains(d.bodies["/reg"], `"scope"`) {
		t.Error("an empty scope was sent")
	}
	long := func(n int) string { return strings.Repeat("c", n) }
	for body, ok := range map[string]bool{`{"client_id":"c1"`: false, `{}`: false, `{"client_id":"` + long(1024) + `"}`: true, `{"client_id":"` + long(1025) + `"}`: false,
		`{"client_id":"c","client_secret":"` + long(1024) + `"}`: true, `{"client_id":"c","client_secret":"` + long(1025) + `"}`: false} {
		d.docs["/reg"] = body
		if _, _, _, err := reg(); (err == nil) != ok {
			t.Errorf("answer %.40s: %v", body, err)
		}
	}
	d.docs["/reg"], d.code["/reg"] = `{"client_id":"c1"}`, 403
	if _, _, _, err := reg(); err == nil || !strings.Contains(err.Error(), "would not register") {
		t.Errorf("refused: %v", err)
	}
	d.srv.Close()
	if _, _, _, err := reg(); err == nil || !strings.Contains(err.Error(), "failed") {
		t.Errorf("off: %v", err)
	}
	for _, tc := range [][4]string{{"", "", "", "none"}, {"client_secret_post", "", "", "none"}, {"client_secret_post", "s", "client_secret_basic", "client_secret_post"},
		{"client_secret_basic", "s", "client_secret_post", "client_secret_basic"}, {"", "s", "", "client_secret_basic"}, {"", "s", "client_secret_post", "client_secret_post"},
		{"", "s", "client_secret_post client_secret_basic", "client_secret_basic"}, {"odd", "s", "private_key_jwt", "client_secret_basic"}} {
		if got := oauthMethod(tc[0], tc[1], strings.Fields(tc[2])); got != tc[3] {
			t.Errorf("oauthMethod(%q, %q, %q) = %s", tc[0], tc[1], tc[2], got)
		}
	}
}

func TestOAuthTokenCall(t *testing.T) {
	d := newOAuthDocs(t, map[string]string{"/token": `{"access_token":"a1","token_type":"bearer"}`})
	call := func(secret, method string) (*oauthTokens, error) {
		return oauthTokenCall(context.Background(), fixedOAuthNet(reachLoopback).client(), d.srv.URL+"/token", url.Values{"code": {"x"}}, "my app", secret, method)
	}
	for _, tc := range []struct{ secret, method, form, basic string }{
		{"", "none", "client_id=my+app&code=x", ""}, {"", "client_secret_basic", "client_id=my+app&code=x", ""}, {"", "client_secret_post", "client_id=my+app&code=x", ""},
		{"p:w", "client_secret_post", "client_id=my+app&client_secret=p%3Aw&code=x", ""}, {"p:w", "client_secret_basic", "code=x", "my+app p%3Aw"},
	} {
		if tk, err := call(tc.secret, tc.method); err != nil || tk.Access != "a1" {
			t.Fatalf("%+v: %v", tc, err)
		}
		h := d.heads["/token"]
		u, p, _ := (&http.Request{Header: h}).BasicAuth()
		if d.bodies["/token"] != tc.form || strings.TrimSpace(u+" "+p) != tc.basic || h.Get("Accept") != "application/json" || h.Get("Content-Type") != "application/x-www-form-urlencoded" {
			t.Errorf("%+v: sent %s, %v", tc, d.bodies["/token"], h)
		}
	}
	for body, says := range map[string]string{`{"access_token":"a1"`: "no usable token", `{"access_token":"a b"}`: "no usable token", `{"access_token":"a1","refresh_token":"b\n"}`: "no usable token",
		`{"access_token":"a1","token_type":"mac"}`: `"mac"`} {
		d.docs["/token"] = body
		if _, err := call("", "none"); err == nil || !strings.Contains(err.Error(), says) {
			t.Errorf("%s: %v", body, err)
		}
	}
	d.code["/token"] = 400
	var ref *oauthRefused
	d.docs["/token"] = `{"error":"invalid_client","error_description":"secret p:w is wrong"}`
	if _, err := call("p:w", "client_secret_post"); !errors.As(err, &ref) || ref.code != "invalid_client" || ref.status != 400 || strings.Contains(err.Error(), "p:w") {
		t.Errorf("refused: %v", err)
	}
	for _, body := range []string{`<html>`, `{}`, `{"error":"x"`} {
		d.docs["/token"] = body
		if _, err := call("", "none"); err == nil || errors.As(err, &ref) || !strings.Contains(err.Error(), "answered") {
			t.Errorf("an error page %s: %v", body, err)
		}
	}
	for secs, want := range map[int64]time.Duration{60: time.Minute, 366 * 24 * 3600: 366 * 24 * time.Hour, 1 << 60: 366 * 24 * time.Hour} {
		if got := time.Until(oauthExpiry(&oauthTokens{ExpiresIn: oauthSecs(secs)})); got > want || got < want-time.Minute/2 {
			t.Errorf("a token good for %d s runs out in %v", secs, got)
		}
	}
	for _, secs := range []int64{0, -5} {
		if !oauthExpiry(&oauthTokens{ExpiresIn: oauthSecs(secs)}).IsZero() {
			t.Errorf("expires_in %d is taken for a time", secs)
		}
	}
}

func TestOAuthRedirectHosts(t *testing.T) {
	for host, ok := range map[string]bool{"o.example.local": true, "192.0.2.7:8443": true, "[2001:db8::1]:8443": true, "": false, "a/b": false, "me@o.example.local": false, "a b": false, "o.example.local?x": false, "o.example.local#x": false} {
		if got, err := oauthRedirectFor(&http.Request{Host: host}); (err == nil) != ok || (ok && got != "https://"+host+oauthCallbackPath) {
			t.Errorf("%q: %s %v", host, got, err)
		}
	}
}

// hook answers one path of the stub itself while f says so.
func (s *stubOAuth) hook(path string, f func(w http.ResponseWriter, r *http.Request) bool) {
	next := s.srv.Config.Handler
	s.srv.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != path || !f(w, r) {
			next.ServeHTTP(w, r)
		}
	})
}

func oauthPostTo(c *Controller, path, body string) (int, string) {
	rec := httptest.NewRecorder()
	req := httptest.NewRequest("POST", path, strings.NewReader(body))
	req.Host = "outpost.example.local:8443"
	oauthMux(c).ServeHTTP(rec, req)
	return rec.Code, rec.Body.String()
}

// blockSaves makes connectors.json impossible to write until the returned function is called.
func blockSaves(c *Controller) func() {
	p := c.connectorsPath()
	b, _ := os.ReadFile(p)
	os.Remove(p)
	os.MkdirAll(filepath.Join(p, "in-the-way"), 0o755)
	return func() { os.RemoveAll(p); os.WriteFile(p, b, 0o600) }
}

func TestConnOAuthSignInIsKept(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	c.conn.mu.Lock()
	c.conn.items[0].HeaderName, c.conn.items[0].HeaderEnc = "authorization", "old"
	c.conn.items = append(c.conn.items, &Connector{ID: "other", Name: "Other", URL: s.srv.URL + "/mcp", HeaderName: "Authorization", HeaderEnc: "theirs"})
	c.conn.mu.Unlock()
	s.hook("/as/token", func(w http.ResponseWriter, r *http.Request) bool {
		s.access = "at-x"
		fmt.Fprint(w, `{"access_token":"at-x","expires_in":3600,"scope":"tools:read"}`)
		return true
	})
	oauthSignIn(t, mux, s, id)
	if a := auditText(c); !strings.Contains(a, "connector.oauth_start") || !strings.Contains(a, "connector.oauth_signin") {
		t.Errorf("the audit log: %s", a)
	}
	c.conn = connStore{} // a restart
	x := c.connByID(id)
	if x == nil || x.OAuth.AccessEnc == "" || x.OAuth.RefreshEnc != "" || x.OAuth.Scope != "tools:read" || x.OAuth.AuthMethod != "none" || x.OAuth.ClientSecretEnc != "" || x.OAuth.Typed ||
		x.OAuth.Issuer != s.srv.URL+"/as" || x.OAuth.TokenEndpoint != s.srv.URL+"/as/token" || x.OAuth.Resource != s.srv.URL+"/mcp" || x.OAuth.RegRedirect != s.redirectWant() {
		t.Fatalf("after a restart: %+v", x)
	}
	if x.HeaderName != "" || x.HeaderEnc != "" {
		t.Error("the old Authorization header stayed next to the sign-in")
	}
	if o := c.connByID("other"); o.OAuth != (connOAuth{}) || o.HeaderEnc != "theirs" {
		t.Errorf("signing one connector in changed another: %+v", o)
	}
	if v := oauthViewOf(x); v.ClientID != "" || v.HasSecret {
		t.Errorf("a client Outpost registered is shown as typed: %+v", v)
	}
	// Signing out is kept too, says so in the audit log, and forgets where it was signed in.
	code, out := oauthPostTo(c, "/api/connectors/"+id+"/oauth/signout", "")
	c.conn = connStore{}
	if o := c.connByID(id).OAuth; code != 200 || !strings.Contains(out, `"signed_in":false`) || o.AccessEnc != "" || o.Issuer != "" || o.TokenEndpoint != "" || o.Scope != "" || o.ClientID == "" {
		t.Errorf("signed out: %d %s %+v", code, out, o)
	}
	if !strings.Contains(auditText(c), "connector.oauth_signout") {
		t.Error("a sign-out is not in the audit log")
	}
	if code, _ := oauthPostTo(c, "/api/connectors/none/oauth/signout", ""); code != 404 {
		t.Errorf("signing out a connector that is gone: %d", code)
	}
	if code, _ := oauthPostTo(c, "/api/connectors/none/oauth/start", "{}"); code != 404 {
		t.Errorf("signing in a connector that is gone: %d", code)
	}
}

func TestConnOAuthReturnPages(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	try := func(query string) (*httptest.ResponseRecorder, *http.Cookie) {
		t.Helper()
		u, ck := oauthStart(t, mux, s, id)
		return oauthReturn(mux, query+"&state="+u.Query().Get("state"), ck), ck
	}
	rec, ck := try("error=access_denied&error_description=You+pressed+No")
	body := rec.Body.String()
	if !strings.Contains(body, "access_denied (You pressed No)") || strings.Contains(body, "http-equiv") || !strings.Contains(body, "did not finish") {
		t.Errorf("refused at the service: %s", body)
	}
	if h := rec.Header(); h.Get("Content-Type") != "text/html; charset=utf-8" || h.Get("Cache-Control") != "no-store" {
		t.Errorf("headers: %v", h)
	}
	if cs := rec.Result().Cookies(); len(cs) != 1 || cs[0].Name != ck.Name || cs[0].MaxAge >= 0 {
		t.Errorf("the cookie is not cleared: %v", cs)
	}
	if rec, _ := try("error=server_error"); strings.Contains(rec.Body.String(), "(") {
		t.Errorf("an error without a description: %s", rec.Body)
	}
	if rec := oauthReturn(mux, "code=x&state=never", nil); len(rec.Result().Cookies()) != 0 {
		t.Error("an unknown return cleared a cookie")
	}
	for _, q := range []string{"x=1", "code=" + strings.Repeat("c", 4097)} {
		if rec, _ := try(q); rec.Code != 400 || !strings.Contains(rec.Body.String(), "sent no code") {
			t.Errorf("%.20s: %d", q, rec.Code)
		}
	}
	// The right issuer is fine. When the service promised to name itself and does not, the answer is refused.
	if rec, _ := try("code=good-code&iss=" + url.QueryEscape(s.srv.URL+"/as/")); rec.Code != 200 {
		t.Errorf("the right issuer: %d %s", rec.Code, rec.Body)
	}
	u, ck := oauthStart(t, mux, s, id)
	c.conn.mu.Lock()
	for _, p := range c.conn.pending {
		p.plan.issParam = true
	}
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 || !strings.Contains(rec.Body.String(), "different sign-in service") {
		t.Errorf("no issuer although promised: %d", rec.Code)
	}
	// Tokens that cannot be saved are not reported as a sign-in.
	u, ck = oauthStart(t, mux, s, id)
	undo := blockSaves(c)
	if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 500 || !strings.Contains(rec.Body.String(), "could not be stored") {
		t.Errorf("disk full: %d %s", rec.Code, rec.Body)
	}
	if code, _ := oauthPostTo(c, "/api/connectors/"+id+"/oauth/signout", ""); code != 500 {
		t.Errorf("signing out with the disk full: %d", code)
	}
	undo()
}

// A client Outpost registered itself is used again, and registered afresh when the service forgot it.
func TestConnOAuthRegistrationIsReused(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	secret, tokenSays := "shh", ""
	s.hook("/as/register", func(w http.ResponseWriter, r *http.Request) bool {
		s.registered++
		fmt.Fprintf(w, `{"client_id":"client-%d","client_secret":%q,"token_endpoint_auth_method":"client_secret_post"}`, s.registered, secret)
		return true
	})
	s.hook("/as/token", func(w http.ResponseWriter, r *http.Request) bool {
		if tokenSays == "" {
			return false
		}
		w.WriteHeader(401)
		fmt.Fprintf(w, `{"error":%q}`, tokenSays)
		return true
	})
	lastForm := func() url.Values { return s.tokenForms[len(s.tokenForms)-1] }
	oauthSignIn(t, mux, s, id)
	if o := c.connByID(id).OAuth; o.ClientSecretEnc == "" || o.AuthMethod != "client_secret_post" || lastForm().Get("client_secret") != "shh" {
		t.Fatalf("a registered client with a secret: %+v %v", o, lastForm())
	}
	oauthPostTo(c, "/api/connectors/"+id+"/oauth/signout", "")
	oauthSignIn(t, mux, s, id)
	if s.registered != 1 || lastForm().Get("client_id") != "client-1" || lastForm().Get("client_secret") != "shh" {
		t.Fatalf("the second sign-in: registered %d, %v", s.registered, lastForm())
	}
	// Another address of the controller, or another service, needs its own registration.
	for _, change := range []func(o *connOAuth){func(o *connOAuth) { o.RegRedirect = "https://old.example.local" }, func(o *connOAuth) { o.RegIssuer = "https://old.example.com" }} {
		was := s.registered
		c.conn.mu.Lock()
		change(&c.conn.items[0].OAuth)
		c.conn.mu.Unlock()
		oauthSignIn(t, mux, s, id)
		if s.registered != was+1 {
			t.Errorf("registered %d times more", s.registered-was)
		}
	}
	// The service says it does not know the client: only then, and only when signed out, it is dropped.
	oauthPostTo(c, "/api/connectors/"+id+"/oauth/signout", "")
	for _, tc := range []struct {
		says string
		kept bool
	}{{"invalid_grant", true}, {"invalid_client", false}} {
		tokenSays = tc.says
		u, ck := oauthStart(t, mux, s, id)
		if rec := oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck); rec.Code != 400 {
			t.Fatalf("%s: %d", tc.says, rec.Code)
		}
		if kept := c.connByID(id).OAuth.ClientID != ""; kept != tc.kept {
			t.Errorf("after %s the registration is kept: %v", tc.says, kept)
		}
	}
	tokenSays = ""
	was := s.registered
	oauthSignIn(t, mux, s, id)
	if s.registered != was+1 {
		t.Error("not registered afresh")
	}
	// A client the admin typed stays, whatever the service says.
	oauthPostTo(c, "/api/connectors/"+id, `{"oauth_client_id":"typed"}`)
	tokenSays = "invalid_client"
	u, ck := oauthStart(t, mux, s, id)
	oauthReturn(mux, "code=good-code&state="+u.Query().Get("state"), ck)
	if o := c.connByID(id).OAuth; o.ClientID != "typed" || !o.Typed {
		t.Errorf("a typed client was dropped: %+v", o)
	}
	s.hook("/as/register", func(w http.ResponseWriter, r *http.Request) bool { w.WriteHeader(500); return true })
	oauthPostTo(c, "/api/connectors/"+id, `{"oauth_client_id":""}`)
	if code, out := oauthPostTo(c, "/api/connectors/"+id+"/oauth/start", "{}"); code != 400 || !strings.Contains(out, "would not register") {
		t.Errorf("registration refused: %d %s", code, out)
	}
}

func TestConnOAuthTooManySignIns(t *testing.T) {
	c, _, _, id := oauthFixture(t, true)
	c.conn.mu.Lock()
	c.conn.pending = map[string]*oauthPending{"mine": {connID: id, expires: time.Now().Add(time.Minute)}}
	for i := range oauthMaxPending - 1 {
		c.conn.pending[fmt.Sprint(i)] = &oauthPending{connID: fmt.Sprint(i), expires: time.Now().Add(time.Minute)}
	}
	c.conn.mu.Unlock()
	if code, out := oauthPostTo(c, "/api/connectors/"+id+"/oauth/start", "{}"); code != 200 || c.conn.pending["mine"] != nil {
		t.Fatalf("starting again takes its own old place: %d %s", code, out)
	}
	c.conn.pending["x"] = &oauthPending{connID: "x", expires: time.Now().Add(time.Minute)}
	for k, p := range c.conn.pending {
		if p.connID == id {
			delete(c.conn.pending, k)
		}
	}
	if code, _ := oauthPostTo(c, "/api/connectors/"+id+"/oauth/start", "{}"); code != 429 {
		t.Fatalf("one too many: %d", code)
	}
	c.conn.pending["x"].expires = time.Now().Add(-time.Second)
	if code, _ := oauthPostTo(c, "/api/connectors/"+id+"/oauth/start", "{}"); code != 200 {
		t.Fatalf("a place that ran out is free again: %d", code)
	}
}

func TestConnOAuthRenewalEdges(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	oauthSignIn(t, mux, s, id)
	set := func(f func(o *connOAuth)) {
		c.conn.mu.Lock()
		f(&c.conn.items[0].OAuth)
		c.conn.mu.Unlock()
	}
	get := func(stale string) (string, error) {
		return c.connBearer(id, s.srv.URL+"/mcp")(context.Background(), stale)
	}
	good := c.connByID(id).OAuth
	issued := s.issued
	// A token without a known end is used as it is; so is one about to end that cannot be renewed.
	set(func(o *connOAuth) { o.Expires = time.Time{} })
	if tok, err := get(""); tok != "at-1" || err != nil {
		t.Errorf("no end: %s %v", tok, err)
	}
	set(func(o *connOAuth) { o.Expires, o.RefreshEnc = time.Now().Add(-time.Hour), "" })
	if tok, err := get(""); tok != "at-1" || err != nil {
		t.Errorf("cannot be renewed: %s %v", tok, err)
	}
	if s.issued != issued {
		t.Error("renewed for nothing")
	}
	// The server refuses that one: signed out, with the reason kept for the page.
	if _, err := get("at-1"); !errors.Is(err, errOAuthSignIn) {
		t.Errorf("refused and cannot be renewed: %v", err)
	}
	c.conn = connStore{}
	if o := c.connByID(id).OAuth; o.AccessEnc != "" || o.Need == "" {
		t.Errorf("after that: %+v", o)
	}
	if tok, err := get(""); tok != "" || err != nil {
		t.Errorf("signed out: %q %v", tok, err)
	}
	// A renewal that fails in passing keeps the sign-in; the old token serves while it still can.
	fail := true
	answer := ""
	s.hook("/as/token", func(w http.ResponseWriter, r *http.Request) bool {
		if fail {
			w.WriteHeader(503)
		} else if answer != "" {
			fmt.Fprint(w, answer)
		} else {
			return false
		}
		return true
	})
	set(func(o *connOAuth) { *o = good; o.Expires = time.Now().Add(20 * time.Second) })
	if tok, err := get(""); tok != "at-1" || err != nil {
		t.Errorf("still good for a moment: %s %v", tok, err)
	}
	if _, err := get("at-1"); err == nil || errors.Is(err, errOAuthSignIn) || !strings.Contains(err.Error(), "could not be renewed") {
		t.Errorf("refused by the server: %v", err)
	}
	set(func(o *connOAuth) { o.Expires = time.Now().Add(-time.Second) })
	if _, err := get(""); err == nil {
		t.Error("a token past its end was used")
	}
	if c.connByID(id).OAuth.AccessEnc == "" {
		t.Fatal("a passing fault signed the connector out")
	}
	// A service that sends no new refresh token means the old one goes on.
	fail, answer = false, `{"access_token":"at-new","expires_in":3600}`
	if tok, err := get(""); tok != "at-new" || err != nil {
		t.Fatalf("renewed: %s %v", tok, err)
	}
	if o := c.connByID(id).OAuth; o.RefreshEnc != good.RefreshEnc || o.Need != "" {
		t.Errorf("the refresh token after a renewal without one: %+v", o)
	}
	// A renewed token that cannot be saved is used all the same, and the page says a restart may lose it.
	answer = `{"access_token":"at-unsaved","expires_in":3600,"refresh_token":"rt-unsaved"}`
	undo := blockSaves(c)
	if tok, err := get("at-new"); tok != "at-unsaved" || err != nil {
		t.Errorf("disk full: %s %v", tok, err)
	}
	undo()
	if o := c.connByID(id).OAuth; !strings.Contains(o.Need, "disk") || o.AccessEnc == "" {
		t.Errorf("disk full: %+v", o)
	}
	// The renewal goes only to an address the connector could reach at sign-in.
	set(func(o *connOAuth) { o.Reach = int(reachPublic) })
	if _, err := get("at-unsaved"); !errors.Is(err, errOAuthSignIn) || c.connByID(id).OAuth.AccessEnc != "" {
		t.Errorf("a renewal further inside: %v", err)
	}
	// Tokens that cannot be decrypted (another controller's key) mean signing in again.
	set(func(o *connOAuth) { *o = good; o.AccessEnc = "garbage" })
	if tok, err := get(""); tok != "" || !errors.Is(err, errOAuthSignIn) {
		t.Errorf("another key: %q %v", tok, err)
	}
	set(func(o *connOAuth) { *o = good })
	c.mu.Lock()
	c.settings.ConnectorOAuth = false
	c.mu.Unlock()
	if tok, err := get(""); tok != "" || err != nil {
		t.Errorf("switched off: %q %v", tok, err)
	}
}

// A sign-out that lands while a renewal is on its way wins.
func TestConnOAuthSignOutDuringRenewal(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	oauthSignIn(t, mux, s, id)
	s.hook("/as/token", func(w http.ResponseWriter, r *http.Request) bool {
		c.conn.mu.Lock()
		c.conn.items[0].OAuth.signOut()
		c.conn.mu.Unlock()
		return false
	})
	if tok, err := c.connBearer(id, s.srv.URL+"/mcp")(context.Background(), "at-1"); tok != "" || !errors.Is(err, errOAuthSignIn) {
		t.Errorf("%q %v", tok, err)
	}
	if o := c.connByID(id).OAuth; o.AccessEnc != "" || o.RefreshEnc != "" {
		t.Errorf("signed in again by a late renewal: %+v", o)
	}
	// And a late "the grant ended" about an old token leaves a fresh sign-in alone.
	c.conn.items[0].OAuth.AccessEnc = "fresh"
	c.oauthForget(id, "old", "x")
	c.oauthForget("other", "fresh", "x")
	if o := c.connByID(id).OAuth; o.AccessEnc != "fresh" || o.Need != "" {
		t.Errorf("a fresh sign-in was forgotten: %+v", o)
	}
}

func TestConnOAuthTypedClientRules(t *testing.T) {
	c, _, _ := clusterFixture(t)
	p := func(s string) *string { return &s }
	x := &Connector{}
	for _, tc := range []struct {
		id, secret *string
		says       string
	}{
		{p("two words"), nil, "one word"}, {p("a\x7f"), nil, "one word"}, {p(strings.Repeat("c", 513)), nil, "one word"}, {nil, p("s"), "together"}, {p("app"), p("two words"), "one line"},
	} {
		if err := c.applyOAuthReq(&Connector{}, tc.id, tc.secret); err == nil || !strings.Contains(err.Error(), tc.says) {
			t.Errorf("%v: %v", tc.says, err)
		}
	}
	must := func(id, secret *string) connOAuth {
		t.Helper()
		if err := c.applyOAuthReq(x, id, secret); err != nil {
			t.Fatal(err)
		}
		return x.OAuth
	}
	if o := must(p(strings.Repeat("c", 512)), nil); !o.Typed {
		t.Errorf("just the limit: %+v", o)
	}
	o := must(p(" app "), p(" s3 "))
	if got, _ := c.decrypt(o.ClientSecretEnc); o.ClientID != "app" || got != "s3" {
		t.Errorf("typed: %+v, secret %q", o, got)
	}
	if v := oauthViewOf(x); v.ClientID != "app" || !v.HasSecret {
		t.Errorf("shown: %+v", v)
	}
	// Another secret signs out; an empty one takes the secret away; no client, no secret.
	x.OAuth.AccessEnc = "t"
	if o := must(nil, p("s4")); o.AccessEnc != "" || o.ClientSecretEnc == "" {
		t.Errorf("another secret: %+v", o)
	}
	if o := must(nil, p("")); o.ClientSecretEnc != "" || o.ClientID != "app" {
		t.Errorf("no secret: %+v", o)
	}
	if o := must(p(""), p("")); o != (connOAuth{}) {
		t.Errorf("no client: %+v", o)
	}
	// A client Outpost registered is not touched by saving empty boxes.
	x.OAuth = connOAuth{ClientID: "", AccessEnc: "t"}
	if o := must(p(""), p("")); o.AccessEnc != "t" {
		t.Errorf("empty boxes signed out: %+v", o)
	}
	// The same words typed over a registered client make it the admin's.
	x.OAuth = connOAuth{ClientID: "client-1", AccessEnc: "t"}
	if o := must(p("client-1"), nil); !o.Typed || o.AccessEnc != "" {
		t.Errorf("typed over: %+v", o)
	}
}
