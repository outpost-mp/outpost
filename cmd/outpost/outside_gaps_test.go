package main

import (
	"bytes"
	"encoding/binary"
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
	"testing"
	"time"
)

// Tests added after breaking what outsiders can reach on purpose (docs/roadmap/mutation-testing.md): share links,
// connector sign-in, workspace names and the encrypted chat caches. Each one covers a break that no other test
// noticed.

// ---------- share links ----------

// The list of links must be right after a restart too: views, the last use, and a link that was revoked.
func TestShareLinksSurviveARestart(t *testing.T) {
	s := newShareRig(t)
	keep, path := s.make(t, `{"expires_days":0}`)
	gone, gonePath := s.make(t, `{}`)
	restart := func() *Controller {
		c := &Controller{dataDir: s.c.dataDir}
		s.c.flushState()
		c.loadTaskShares()
		return c
	}
	if c := restart(); len(c.shares) != 2 || c.shares[0].LastUsed != nil || c.shares[0].Expires != nil || c.shares[1].Expires == nil {
		t.Fatalf("after making two links: %+v", c.shares)
	}
	s.call("GET", path, "", "")
	if c := restart(); c.shares[0].Views != 1 || c.shares[0].LastUsed == nil {
		t.Fatalf("a link that was opened comes back as %d views, last used %v", c.shares[0].Views, c.shares[0].LastUsed)
	}
	// Opened again within the minute: counted, not written each time. A minute later it is, and so it is at a stop.
	s.call("GET", path, "", "")
	s.c.files.flush()
	disk := &Controller{dataDir: s.c.dataDir}
	disk.loadTaskShares()
	if s.c.shares[0].Views != 2 || disk.shares[0].Views != 1 {
		t.Errorf("counted %d, saved %d; want 2 and 1", s.c.shares[0].Views, disk.shares[0].Views)
	}
	if c := restart(); c.shares[0].Views != 2 {
		t.Errorf("after a stop: %d views, want 2", c.shares[0].Views)
	}
	s.c.sharesViewSaved = time.Now().Add(-2 * time.Minute)
	s.call("GET", path, "", "")
	if c := restart(); c.shares[0].Views != 3 || time.Since(*c.shares[0].LastUsed) > time.Minute {
		t.Errorf("a view after two minutes was not saved: %+v", c.shares[0])
	}
	if s.c.shares[1].Views != 0 {
		t.Error("another link's views were counted")
	}

	// The owner's list.
	var list []shareView
	past := time.Now().Add(-time.Minute)
	s.c.shares[1].Expires = &past
	w := s.call("GET", "/api/tasks/tA/shares", "sessA", "")
	json.Unmarshal(w.Body.Bytes(), &list)
	if len(list) != 2 || list[0].ID != keep || list[0].Expired || list[0].Views != 3 || !list[1].Expired {
		t.Fatalf("list: %s", w.Body)
	}
	if strings.Contains(w.Body.String(), "hash") {
		t.Error("the list shows the links' hashes")
	}
	s.c.shares[1].Expires = nil

	// Revoking takes away one link of one task.
	for _, p := range []string{"/api/tasks/tA/shares/nope", "/api/tasks/tB/shares/" + gone} {
		if w := s.call("DELETE", p, "sessA", ""); w.Code != 404 {
			t.Errorf("%s: HTTP %d", p, w.Code)
		}
	}
	if len(s.c.shares) != 2 {
		t.Fatal("a refused revoke took a link away")
	}
	if w := s.call("DELETE", "/api/tasks/tA/shares/"+gone, "sessA", ""); w.Code != 200 {
		t.Fatalf("revoke: HTTP %d", w.Code)
	}
	if a, b := s.call("GET", path, "", "").Code, s.call("GET", gonePath, "", "").Code; a != 200 || b != 404 {
		t.Errorf("after revoking one: kept link HTTP %d, revoked link HTTP %d", a, b)
	}
	if c := restart(); len(c.shares) != 1 || c.shares[0].ID != keep {
		t.Error("the revoked link is back after a restart")
	}
	s.c.shares = append(s.c.shares, &TaskShare{ID: "other", TaskID: "tB"})
	s.c.dropTaskShares("tA")
	if c := restart(); len(c.shares) != 1 || c.shares[0].ID != "other" {
		t.Errorf("deleting a task must drop its links only: %+v", c.shares)
	}
}

// A link stops with its task's owner: a task that was handed to someone else is not shown through the old link.
func TestShareLinkFollowsTheOwner(t *testing.T) {
	s := newShareRig(t)
	_, path := s.make(t, `{}`)
	s.c.tasks["tA"].Owner = "uB"
	if w := s.call("GET", path, "", ""); w.Code != 404 {
		t.Errorf("a link made by the task's former owner: HTTP %d", w.Code)
	}
	for _, sub := range []string{"/file?path=main.py", "/download"} {
		if w := s.call("GET", path+sub, "", ""); w.Code != 404 || !strings.Contains(w.Header().Get("X-Robots-Tag"), "noindex") {
			t.Errorf("%s: HTTP %d %v", sub, w.Code, w.Header())
		}
	}
	// The token is looked at only when it has the shape of one.
	s.c.tasks["tA"].Owner = adminID
	for _, tok := range []string{"x", "ots_" + strings.Repeat("a", 77)} {
		s.c.shares[0].Hash = shareHash(tok)
		if s.c.shareLookup(tok, false) != nil {
			t.Errorf("%q opened a task", tok)
		}
	}
}

func TestSharePageLeavesOutWhatIsNotForOthers(t *testing.T) {
	s := newShareRig(t)
	task := s.c.tasks["tA"]
	ended := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	task.Title, task.Prompt, task.Status, task.Ended = "", strings.Repeat("é", sharePageTitleLimit+1), "some_new_state", &ended
	task.Messages = []TaskMessage{
		{Role: "user", Kind: "text", Text: "current wording"},
		{Role: "user", Kind: "text", Text: "replaced wording", Superseded: true},
		{Role: "assistant", Kind: "error", Text: "node-secret failed"},
		{Role: "assistant", Kind: "plan"},
		{Role: "assistant", Kind: "result", Text: "all done", Files: []string{"made.txt"}},
		{Role: "assistant", Kind: "questions", Questions: []Question{{Question: "which colour?"}}},
		{Role: "assistant", Kind: "agent_question", Text: "tool traffic"},
	}
	_, path := s.make(t, `{}`)
	w := s.call("GET", path, "", "")
	body := w.Body.String()
	for _, want := range []string{"current wording", "<h3>Request</h3>", "<h3>Assistant</h3>", "all done", "made.txt", "which colour?", "stopped with an error",
		strings.Repeat("é", sharePageTitleLimit) + "…", "2026-01-02 03:04 UTC", ">Working<"} {
		if !strings.Contains(body, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	for _, bad := range []string{"replaced wording", "node-secret", "tool traffic", "Download .zip"} {
		if strings.Contains(body, bad) {
			t.Errorf("the page shows %q", bad)
		}
	}
	if n := strings.Count(body, "<article"); n != 4 {
		t.Errorf("%d messages shown, want 4", n)
	}
	if ct := w.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/html") {
		t.Errorf("content type %q", ct)
	}
	if n := len(shareMessages(&Task{Messages: []TaskMessage{{Role: "user", Kind: "text"}, {Kind: "plan", Plan: &Plan{}}}})); n != 0 {
		t.Errorf("%d empty messages shown", n)
	}
	task.Status = "done"
	if !strings.Contains(s.call("GET", path, "", "").Body.String(), "Download .zip") {
		t.Error("a finished task offers no download")
	}
}

// Only text up to the limit is shown in the browser; all else is a download, so an HTML file never runs there.
func TestShareFileTextOrDownload(t *testing.T) {
	s := newShareRig(t)
	_, path := s.make(t, `{}`)
	big := bytes.Repeat([]byte("a"), maxShareText)
	os.WriteFile(filepath.Join(s.dir, "just.txt"), big, 0o644)
	os.WriteFile(filepath.Join(s.dir, "over.txt"), append(big, 'b'), 0o644)
	os.WriteFile(filepath.Join(s.dir, "latin.txt"), []byte("caf\xe9"), 0o644)
	os.WriteFile(filepath.Join(s.dir, "page.html"), []byte("<script>1</script>"), 0o644)
	os.Mkdir(filepath.Join(s.dir, "folder"), 0o755)
	for rel, shown := range map[string]bool{"just.txt": true, "over.txt": false, "latin.txt": false, "blob.bin": false, "page.html": true, "page.html&raw=1": false} {
		w := s.call("GET", path+"/file?path="+rel, "", "")
		if w.Code != 200 || strings.HasPrefix(w.Header().Get("Content-Type"), "text/html") != shown {
			t.Errorf("%s: HTTP %d %q", rel, w.Code, w.Header().Get("Content-Type"))
		}
		if strings.Contains(w.Body.String(), "<script>1") && shown {
			t.Errorf("%s: shown unescaped", rel)
		}
		if !shown {
			want, _ := os.ReadFile(filepath.Join(s.dir, strings.TrimSuffix(rel, "&raw=1")))
			if !bytes.Equal(w.Body.Bytes(), want) || !strings.HasPrefix(w.Header().Get("Content-Disposition"), "attachment") {
				t.Errorf("%s: %d bytes, %q", rel, w.Body.Len(), w.Header().Get("Content-Disposition"))
			}
		}
	}
	for _, rel := range []string{"folder", ".GIT/config", "git~1/config", ".git./config"} {
		if w := s.call("GET", path+"/file?path="+rel, "", ""); w.Code != 404 {
			t.Errorf("%s: HTTP %d", rel, w.Code)
		}
	}
}

// ---------- connector sign-in ----------

func TestAddressesASignInMayNeverReach(t *testing.T) {
	for _, s := range []string{"0.0.0.0", "0.1.2.3", "240.0.0.1", "255.255.255.255", "169.254.169.254", "224.0.0.1", "239.1.2.3", "::", "fe80::1", "ff02::1", "ff01::1", "::ffff:169.254.169.254"} {
		if ip := net.ParseIP(s); !ipNever(ip) || ipAllowedFor(ip, reachLoopback) {
			t.Errorf("%s may be reached", s)
		}
	}
	for _, s := range []string{"239.255.255.255", "93.184.216.34", "10.0.0.1", "127.0.0.1", "::1", "2606:4700::1"} {
		if ip := net.ParseIP(s); ipNever(ip) != (s == "239.255.255.255") {
			t.Errorf("%s: never = %v", s, ipNever(ip))
		}
	}
	if !hostIsLoopbackName("LocalHost") || !hostIsLoopbackName("127.0.0.1") || hostIsLoopbackName("example.local") || hostIsLoopbackName("192.0.2.1") {
		t.Error("which names are this machine")
	}
	for _, raw := range []string{"http://192.0.2.1/x", "ftp://localhost/x", "https:opaque", "https://", "https://u@example.com", "https://example.com/#f", "%zz"} {
		if _, err := oauthURL(raw, reachLoopback); err == nil {
			t.Errorf("%s was accepted", raw)
		}
	}
	for res, want := range map[string]bool{"https://h/a": true, "https://h/": true, "https://h/a/b": true, "https://h/a/b/c": false, "https://h/aa": false,
		"https://h/a?x=1": false, "https://h/a#f": false, "http://h/a": false, "https://x/a": false, "https://h/%zz": false} {
		if got := resourceCovers(res, mustURL("https://h/a/b")); got != want {
			t.Errorf("%s covers https://h/a/b: %v", res, got)
		}
	}
}

func TestTokensAreCheckedBeforeUse(t *testing.T) {
	for s, want := range map[string]bool{"abc": true, "!~": true, "": false, "a b": false, "a\nb": false, "a\x7f": false, "é": false,
		strings.Repeat("a", oauthMaxToken): true, strings.Repeat("a", oauthMaxToken+1): false} {
		if tokenOK(s) != want {
			t.Errorf("%.20q (%d bytes): %v", s, len(s), !want)
		}
	}
	year := 366 * 24 * time.Hour
	for in, want := range map[int64]time.Duration{60: time.Minute, 366 * 24 * 3600: year, 1 << 60: year} {
		if d := time.Until(oauthExpiry(&oauthTokens{ExpiresIn: oauthSecs(in)})); d > want || d < want-time.Minute/2 {
			t.Errorf("expires in %d s: %v", in, d)
		}
	}
	if !oauthExpiry(&oauthTokens{}).IsZero() || !oauthExpiry(&oauthTokens{ExpiresIn: -5}).IsZero() {
		t.Error("an unknown expiry must stay unknown")
	}
	for _, tc := range []struct {
		told, secret string
		supported    []string
		want         string
	}{
		{"client_secret_post", "", nil, "none"}, {"client_secret_post", "s", nil, "client_secret_post"}, {"", "s", nil, "client_secret_basic"},
		{"", "s", []string{"client_secret_post"}, "client_secret_post"}, {"", "s", []string{"client_secret_post", "client_secret_basic"}, "client_secret_basic"},
		{"", "s", []string{"private_key_jwt"}, "client_secret_basic"},
	} {
		if got := oauthMethod(tc.told, tc.secret, tc.supported); got != tc.want {
			t.Errorf("%+v: %s", tc, got)
		}
	}
}

// answering is a server that gives one answer and keeps the last request.
func answering(t *testing.T, code int, body string) (*httptest.Server, *http.Request) {
	t.Helper()
	last := &http.Request{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		r.ParseForm()
		*last = *r
		w.WriteHeader(code)
		io.WriteString(w, body)
	}))
	t.Cleanup(srv.Close)
	return srv, last
}

func TestTokenEndpointAnswers(t *testing.T) {
	hc := fixedOAuthNet(reachLoopback).client()
	call := func(code int, body, secret, method string) (*oauthTokens, *http.Request, error) {
		srv, last := answering(t, code, body)
		tok, err := oauthTokenCall(t.Context(), hc, srv.URL, url.Values{}, "app", secret, method)
		return tok, last, err
	}
	const good = `{"access_token":"at","token_type":"bearer"}`
	for name, tc := range map[string]struct {
		code int
		body string
		want string // "" = accepted
	}{
		"good":                 {200, good, ""},
		"no type":              {200, `{"access_token":"at"}`, ""},
		"another type":         {200, `{"access_token":"at","token_type":"mac"}`, "only uses Bearer"},
		"no token":             {200, `{}`, "no usable token"},
		"a token with a space": {200, `{"access_token":"a t"}`, "no usable token"},
		"a bad refresh token":  {200, `{"access_token":"at","refresh_token":"r\nt"}`, "no usable token"},
		"not JSON":             {200, `<html>`, "no usable token"},
		"refused":              {400, `{"error":"invalid_grant","error_description":"code abc"}`, "refused (invalid_grant)"},
		"down":                 {503, `<html>`, "HTTP 503"},
		"no reason":            {500, `{}`, "HTTP 500"},
	} {
		_, _, err := call(tc.code, tc.body, "", "none")
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
		var ref *oauthRefused
		if errors.As(err, &ref) != (name == "refused") {
			t.Errorf("%s: taken as a refusal: %v", name, err)
		}
	}
	// The secret goes out one way only.
	for _, tc := range []struct{ secret, method, id, formSecret, basic string }{
		{"", "none", "app", "", ""}, {"s&s", "client_secret_post", "app", "s&s", ""}, {"s&s", "client_secret_basic", "", "", "app:s%26s"}, {"", "client_secret_basic", "app", "", ""},
	} {
		_, r, err := call(200, good, tc.secret, tc.method)
		user, pass, _ := r.BasicAuth()
		if basic := strings.Trim(user+":"+pass, ":"); err != nil || r.PostForm.Get("client_id") != tc.id || r.PostForm.Get("client_secret") != tc.formSecret || basic != tc.basic {
			t.Errorf("%+v: form %v, basic %q, %v", tc, r.PostForm, basic, err)
		}
	}
	if _, err := oauthTokenCall(t.Context(), hc, "http://127.0.0.1:1", url.Values{}, "app", "", "none"); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("nobody there: %v", err)
	}
	// A service outside cannot have the controller call an address inside the network.
	srv, last := answering(t, 200, good)
	if _, err := oauthTokenCall(t.Context(), fixedOAuthNet(reachPublic).client(), srv.URL, url.Values{}, "app", "", "none"); err == nil || !strings.Contains(err.Error(), "inside your network") || last.Method != "" {
		t.Errorf("an address inside: %v, asked: %q", err, last.Method)
	}
}

func TestRegistrationAnswers(t *testing.T) {
	hc := fixedOAuthNet(reachLoopback).client()
	for body, want := range map[string]string{
		`{"client_id":"c"}`:                     "c none",
		`{"client_id":"c","client_secret":"s"}`: "c client_secret_basic",
		`{"client_id":""}`:                      "",
		`nonsense`:                              "",
		`{"client_id":"` + strings.Repeat("a", 1025) + `"}`:                     "",
		`{"client_id":"c","client_secret":"` + strings.Repeat("a", 1025) + `"}`: "",
	} {
		srv, _ := answering(t, 201, body)
		id, _, method, err := oauthRegister(t.Context(), hc, &oauthPlan{regEndpoint: srv.URL, scope: "x"}, "https://r")
		if got := strings.TrimSpace(id + " " + method); got != want || (err == nil) != (want != "") {
			t.Errorf("%.40s: %q %v", body, got, err)
		}
	}
	srv, _ := answering(t, 403, `{"client_id":"c"}`)
	if _, _, _, err := oauthRegister(t.Context(), hc, &oauthPlan{regEndpoint: srv.URL}, "https://r"); err == nil || !strings.Contains(err.Error(), "HTTP 403") {
		t.Errorf("a refused registration: %v", err)
	}
}

// Servers publish their sign-in details in several places and shapes.
func TestDiscoveryPlaces(t *testing.T) {
	type docs map[string]string
	const as = `{"issuer":"BASE","authorization_endpoint":"BASE/auth","token_endpoint":"BASE/token","code_challenge_methods_supported":["S256"]%s}`
	try := func(path string, d docs) (*oauthPlan, string, error) {
		var srv *httptest.Server
		srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			b, ok := d[r.URL.Path]
			if !ok {
				http.Error(w, "{}", 404)
				return
			}
			io.WriteString(w, strings.ReplaceAll(b, "BASE", srv.URL))
		}))
		defer srv.Close()
		p, err := oauthDiscover(t.Context(), newOAuthNet(srv.URL+path), srv.URL+path)
		return p, srv.URL, err
	}
	plain := fmt.Sprintf(as, "")
	for name, d := range map[string]docs{
		"an older server, its own host":         {"/.well-known/oauth-authorization-server": plain},
		"only an OpenID document":               {"/.well-known/openid-configuration": plain},
		"a first document that lacks the pages": {"/.well-known/oauth-authorization-server": `{"issuer":"BASE","token_endpoint":"BASE/x"}`, "/.well-known/openid-configuration": plain},
		"resource details at the root":          {"/.well-known/oauth-protected-resource": `{"authorization_servers":["BASE"]}`, "/.well-known/oauth-authorization-server": plain},
		"resource details that name no service": {"/.well-known/oauth-protected-resource/mcp": `{"authorization_servers":[]}`, "/.well-known/oauth-authorization-server": plain},
	} {
		p, base, err := try("/mcp", d)
		if err != nil || p.issuer != base || p.tokenEndpoint != base+"/token" || p.resource != base+"/mcp" || p.scope != "" {
			t.Errorf("%s: %+v %v", name, p, err)
		}
	}
	// Scopes come from the resource when the 401 names none; offline_access joins only scopes that were named.
	res := `{"resource":"BASE","authorization_servers":["BASE"],"scopes_supported":["a","b"]}`
	p, base, err := try("/mcp", docs{"/.well-known/oauth-protected-resource/mcp": res, "/.well-known/oauth-authorization-server": fmt.Sprintf(as, `,"scopes_supported":["offline_access"],"registration_endpoint":"ftp://x/reg"`)})
	if err != nil || p.scope != "a b offline_access" || p.resource != base || p.regEndpoint != "" {
		t.Errorf("scopes: %+v %v", p, err)
	}
	p, _, err = try("/mcp", docs{"/.well-known/oauth-authorization-server": fmt.Sprintf(as, `,"scopes_supported":["offline_access"]`)})
	if err != nil || p.scope != "" {
		t.Errorf("no scopes named: %+v %v", p, err)
	}
	long := `{"authorization_servers":["BASE"],"scopes_supported":["` + strings.Repeat("s", 2001) + `"]}`
	for want, d := range map[string]docs{
		"does not offer OAuth":           {},
		"publishes no details":           {"/.well-known/oauth-protected-resource": `{"authorization_servers":["BASE"]}`},
		"sign-in service cannot be used": {"/.well-known/oauth-protected-resource": `{"authorization_servers":["http://192.0.2.1"]}`},
		"an address Outpost cannot use":  {"/.well-known/oauth-protected-resource": `{"authorization_servers":["BASE/?x=1"]}`},
		"cannot be used: the address":    {"/.well-known/oauth-authorization-server": strings.Replace(plain, "BASE/token", "http://192.0.2.1/t", 1)},
		"more scopes":                    {"/.well-known/oauth-protected-resource": long, "/.well-known/oauth-authorization-server": plain},
	} {
		if _, _, err := try("/mcp", d); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v, want %q", err, want)
		}
	}
	if _, err := oauthDiscover(t.Context(), newOAuthNet("http://example.local/mcp"), "http://example.local/mcp"); err == nil || !strings.Contains(err.Error(), "needs an https://") {
		t.Errorf("a plain http connector on another machine: %v", err)
	}
	if _, err := oauthDiscover(t.Context(), newOAuthNet("http://127.0.0.1:1/mcp"), "http://127.0.0.1:1/mcp"); err == nil || !strings.Contains(err.Error(), "did not answer") {
		t.Errorf("nobody there: %v", err)
	}
}

// What happens to the sign-in when a renewal does not work: only a real "no" ends it.
func TestRenewalTrouble(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	oauthSignIn(t, mux, s, id)
	bearer := func(stale string) (string, error) { return c.connBearer(id, s.srv.URL+"/mcp")(t.Context(), stale) }
	edit := func(f func(o *connOAuth)) {
		c.conn.mu.Lock()
		defer c.conn.mu.Unlock()
		f(&c.conn.items[0].OAuth)
	}
	endpoint := c.connByID(id).OAuth.TokenEndpoint
	down, _ := answering(t, 503, "")

	if tok, err := bearer(""); tok != "at-1" || err != nil {
		t.Fatalf("%q %v", tok, err)
	}
	if tok, err := bearer("an-older-token"); tok != "at-1" || err != nil {
		t.Errorf("a token renewed meanwhile must be used: %q %v", tok, err)
	}
	// The service is down shortly before the end: the token still works for a moment. After the end: a passing error.
	edit(func(o *connOAuth) { o.TokenEndpoint, o.Expires = down.URL, time.Now().Add(20*time.Second) })
	if tok, err := bearer(""); tok != "at-1" || err != nil {
		t.Errorf("20 s before the end with the service down: %q %v", tok, err)
	}
	edit(func(o *connOAuth) { o.Expires = time.Now().Add(-time.Second) })
	if tok, err := bearer(""); tok != "" || err == nil || errors.Is(err, errOAuthSignIn) || c.connByID(id).OAuth.AccessEnc == "" {
		t.Errorf("a passing fault ended the sign-in: %q %v", tok, err)
	}
	// Nothing to renew with: the server judges the token until it says no.
	refresh := c.connByID(id).OAuth.RefreshEnc
	edit(func(o *connOAuth) { o.TokenEndpoint, o.RefreshEnc = endpoint, "" })
	if tok, err := bearer(""); tok != "at-1" || err != nil {
		t.Errorf("no refresh token: %q %v", tok, err)
	}
	if _, err := bearer("at-1"); !errors.Is(err, errOAuthSignIn) || c.connByID(id).OAuth.AccessEnc != "" || c.connByID(id).OAuth.Need == "" {
		t.Errorf("refused with no refresh token: %v %+v", err, c.connByID(id).OAuth)
	}
	if tok, err := bearer(""); tok != "" || err != nil {
		t.Errorf("signed out: %q %v", tok, err)
	}
	// The service refuses the refresh token for good.
	oauthSignIn(t, mux, s, id)
	s.refuseGrant = true
	edit(func(o *connOAuth) { o.Expires = time.Now().Add(-time.Second) })
	if _, err := bearer(""); !errors.Is(err, errOAuthSignIn) || c.connByID(id).OAuth.AccessEnc != "" {
		t.Errorf("a refused refresh token: %v", err)
	}
	s.refuseGrant = false
	// A token endpoint that is not allowed any more is not asked.
	oauthSignIn(t, mux, s, id)
	edit(func(o *connOAuth) {
		o.TokenEndpoint, o.Expires, o.RefreshEnc = "http://192.0.2.1/token", time.Now().Add(-time.Second), refresh
	})
	if _, err := bearer(""); !errors.Is(err, errOAuthSignIn) {
		t.Errorf("an endpoint that is no longer allowed: %v", err)
	}
	if tok, err := c.connBearer("nope", "x")(t.Context(), ""); tok != "" || err != nil {
		t.Errorf("no such connector: %q %v", tok, err)
	}
}

func TestSignInsUnderWay(t *testing.T) {
	c, s, mux, id := oauthFixture(t, true)
	start := func(id string) (int, string) {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/start", strings.NewReader("{}")))
		return w.Code, w.Body.String()
	}
	if code, body := start("nope"); code != 404 {
		t.Errorf("no such connector: HTTP %d %s", code, body)
	}
	// Two starts leave one sign-in; the first one's return is void.
	u1, ck1 := oauthStart(t, mux, s, id)
	oauthStart(t, mux, s, id)
	c.conn.mu.Lock()
	n := len(c.conn.pending)
	for i := range oauthMaxPending - 2 {
		c.conn.pending[fmt.Sprint(i)] = &oauthPending{connID: fmt.Sprint(i), expires: time.Now().Add(time.Minute)}
	}
	c.conn.mu.Unlock()
	if rec := oauthReturn(mux, "code=good-code&state="+u1.Query().Get("state"), ck1); n != 1 || rec.Code != 400 {
		t.Errorf("%d under way after two starts, the first returned HTTP %d", n, rec.Code)
	}
	fill := func(expires time.Time) {
		c.conn.mu.Lock()
		defer c.conn.mu.Unlock()
		c.conn.pending = map[string]*oauthPending{}
		for i := range oauthMaxPending {
			c.conn.pending[fmt.Sprint(i)] = &oauthPending{connID: fmt.Sprint(i), expires: expires}
		}
	}
	fill(time.Now().Add(time.Minute))
	if code, body := start(id); code != 429 {
		t.Errorf("over the limit: HTTP %d %s", code, body)
	}
	fill(time.Now().Add(-time.Minute))
	if code, body := start(id); code != 200 || len(c.conn.pending) != 1 {
		t.Errorf("old ones must make room: HTTP %d %s, %d kept", code, body, len(c.conn.pending))
	}
	// Signing out drops the one under way, and a return without a code gets nowhere.
	u, ck := oauthStart(t, mux, s, id)
	if rec := oauthReturn(mux, "state="+u.Query().Get("state"), ck); rec.Code != 400 || !strings.Contains(rec.Body.String(), "sent no code") {
		t.Errorf("no code: HTTP %d", rec.Code)
	}
	oauthStart(t, mux, s, id)
	fillOther := &oauthPending{connID: "other", expires: time.Now().Add(time.Minute)}
	c.conn.mu.Lock()
	c.conn.pending["other"] = fillOther
	c.conn.mu.Unlock()
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/connectors/"+id+"/oauth/signout", nil))
	if len(c.conn.pending) != 1 || c.conn.pending["other"] == nil {
		t.Errorf("after signing out: %d under way", len(c.conn.pending))
	}
	w = httptest.NewRecorder()
	mux.ServeHTTP(w, httptest.NewRequest("POST", "/api/connectors/nope/oauth/signout", nil))
	if w.Code != 404 {
		t.Errorf("signing out of nothing: HTTP %d", w.Code)
	}
}

// ---------- names from the controller, and sealed chat caches ----------

// A workspace name becomes a folder on the node, so it must not be able to leave the work folder.
func TestWorkspaceNames(t *testing.T) {
	for id, want := range map[string]bool{"ws_a-Z09": true, strings.Repeat("a", 80): true, strings.Repeat("a", 81): false, "": false,
		"..": false, ".": false, "a/b": false, `a\b`: false, "a.b": false, "a b": false, "a\x00": false, "é": false, "@": false, "[": false, "`": false, "{": false, ":": false, "/": false} {
		if validWSID(id) != want {
			t.Errorf("%q: %v", id, !want)
		}
	}
}

func TestKVFileHeadersAreChecked(t *testing.T) {
	var buf bytes.Buffer
	if err := kvSeal(&buf, strings.NewReader("cache"), kvTestKey(1), kvHeader{Model: "m", Sig: "s"}); err != nil {
		t.Fatal(err)
	}
	good := buf.Bytes()
	lenAt := len(kvMagic) + 32
	hl := int(binary.BigEndian.Uint32(good[lenAt:]))
	first := lenAt + 4 + hl
	with := func(f func(b []byte) []byte) []byte { return f(slices.Clone(good)) }
	put := func(at int, v uint32) func(b []byte) []byte {
		return func(b []byte) []byte { binary.BigEndian.PutUint32(b[at:], v); return b }
	}
	for name, b := range map[string][]byte{
		"another kind of file":           with(func(b []byte) []byte { b[0] = 'X'; return b }),
		"cut in the salt":                good[:20],
		"a header of 4 GB":               with(put(lenAt, 0xffffffff)),
		"a header over the limit":        with(func(b []byte) []byte { return append(put(lenAt, kvHeaderMax+1)(b), make([]byte, kvHeaderMax)...) }),
		"cut in the header":              good[:first-1],
		"a header that is no JSON":       with(func(b []byte) []byte { b[lenAt+4] = 'x'; return b }),
		"a piece of 4 GB":                with(put(first, 0xffffffff)),
		"a piece too short to be sealed": with(put(first, 3)),
		"cut before the first piece":     good[:first],
	} {
		var out bytes.Buffer
		if _, err := kvOpen(&out, bytes.NewReader(b), kvTestKey(1)); !errors.Is(err, errKVFormat) || out.Len() != 0 {
			t.Errorf("%s: %v, %d bytes written", name, err, out.Len())
		}
	}
	if err := kvSeal(io.Discard, strings.NewReader("x"), kvTestKey(1), kvHeader{Model: strings.Repeat("m", kvHeaderMax)}); err == nil {
		t.Error("a header that no node would read was written")
	}
	// A disk that fills up, or a cache that cannot be read to its end, is an error and not a shorter cache.
	full := errors.New("disk full")
	bad := func(n int) io.Writer { return &limitedWriter{n: n, err: full} }
	big := bytes.Repeat([]byte("k"), kvPiece+5)
	for _, n := range []int{0, 70000, kvPiece + 100} {
		if err := kvSeal(bad(n), bytes.NewReader(big), kvTestKey(1), kvHeader{}); !errors.Is(err, full) {
			t.Errorf("disk full after %d bytes: %v", n, err)
		}
	}
	if err := kvSeal(io.Discard, io.MultiReader(bytes.NewReader(big), &brokenReader{full}), kvTestKey(1), kvHeader{}); !errors.Is(err, full) {
		t.Errorf("a read error in the middle: %v", err)
	}
	if err := kvSeal(io.Discard, io.MultiReader(bytes.NewReader(big[:kvPiece]), &brokenReader{full}), kvTestKey(1), kvHeader{}); !errors.Is(err, full) {
		t.Errorf("a read error between two pieces: %v", err)
	}
	if _, err := kvOpen(bad(0), bytes.NewReader(good), kvTestKey(1)); !errors.Is(err, full) {
		t.Errorf("disk full while opening: %v", err)
	}
}

type limitedWriter struct {
	n   int
	err error
}

func (w *limitedWriter) Write(p []byte) (int, error) {
	if len(p) > w.n {
		return 0, w.err
	}
	w.n -= len(p)
	return len(p), nil
}

type brokenReader struct{ err error }

func (r *brokenReader) Read([]byte) (int, error) { return 0, r.err }
