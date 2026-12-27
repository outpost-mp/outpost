package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// Job spec J-2 (Fable review): walk every /api route as a signed-out client and with every kind of scoped token.
// A new route must answer 401 to both, unless it is on a short list of deliberate exceptions below, so a route
// cannot ship that forgot its auth wrapper.

// publicAPIRoutes answer without a sign-in on purpose (sign-in, first-run setup, invite links, node join).
var publicAPIRoutes = map[string]bool{
	"GET /api/invite/{token}":  true, // an invite link's page asks who it is for
	"POST /api/invite/{token}": true, // accepting an invite sets the first password
	"GET /api/setup":           true, // tells the page whether first-run setup is open
	"POST /api/setup":          true, // first-run password choice; refuses once a password exists
	"POST /api/logout":         true, // signing out needs no proof
	"GET " + oauthCallbackPath: true, // the browser comes back from another site's sign-in; the one-time state in the address is the proof
}

func TestEveryAPIRouteNeedsASignIn(t *testing.T) {
	c := authTestController(t)
	for _, scope := range []string{"chat", "images", "mcp", "run"} {
		secret := "tok-" + scope
		c.apiTokens = append(c.apiTokens, apiToken{ID: "t-" + scope, Name: scope, Hash: hashAPIToken(secret), Scope: scope, Created: time.Now()})
	}
	c.users = append(c.users, &User{ID: "u_pat", Name: "Pat", Role: roleUser})
	for _, scope := range []string{"chat", "images", "mcp", "run"} {
		c.apiTokens = append(c.apiTokens, apiToken{ID: "p-" + scope, Name: scope, Hash: hashAPIToken("pat-" + scope), Scope: scope, Owner: "u_pat", Created: time.Now()})
	}
	mux := c.controllerRoutes()
	h := c.scopeGate(mux)
	fill := regexp.MustCompile(`\{[^}]*\}`)
	call := func(pat, bearer string) int {
		method, path, _ := strings.Cut(pat, " ")
		r := httptest.NewRequest(method, fill.ReplaceAllString(path, "x"), strings.NewReader("{}"))
		r.RemoteAddr = "192.0.2.7:1"
		if bearer != "" {
			r.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		return w.Code
	}
	pats := routePatterns(t)
	if len(pats) < 100 {
		t.Fatalf("found only %d routes; the scan is broken", len(pats))
	}
	for _, pat := range pats {
		if publicAPIRoutes[pat] {
			continue
		}
		if code := call(pat, ""); code != http.StatusUnauthorized {
			t.Errorf("%s signed out: %d, want 401 (new route? wrap it in c.auth, or list it in publicAPIRoutes and say why)", pat, code)
		}
		for _, scope := range []string{"chat", "images", "mcp"} {
			if code := call(pat, "tok-"+scope); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s with a %q token: %d, want 401 or 403", pat, scope, code)
			}
		}
		if !runTokenRoutes[pat] {
			if code := call(pat, "tok-run"); code != http.StatusUnauthorized && code != http.StatusForbidden {
				t.Errorf("%s with a \"run\" token: %d, want 401 or 403", pat, code)
			}
		}
		// A plain account's limited token is nobody under /api/: 401, never the gate's 403 or 404, which
		// would tell its holder which ids exist (found against a running controller, 2026-12-22).
		for _, scope := range []string{"chat", "images", "mcp", "run"} {
			if scope == "run" && runTokenRoutes[pat] {
				continue
			}
			if code := call(pat, "pat-"+scope); code != http.StatusUnauthorized {
				t.Errorf("%s with a plain account's %q token: %d, want 401", pat, scope, code)
			}
		}
	}
}

// publicOtherRoutes are the routes outside /api/ that answer without a sign-in or an API token on purpose.
var publicOtherRoutes = map[string]bool{
	"GET /": true, "GET /licenses": true, "GET /healthz": true, // the page itself, the license text, a health check
	"GET /install.sh": true, "GET /install.ps1": true, "GET /install/sha256/{platform}": true, "GET /install/bin/{platform}": true, // Add node
	"GET /act/{token}": true, "POST /act/{token}": true, // the code in the address is the proof
	"GET /share/{token}": true, "GET /share/{token}/file": true, "GET /share/{token}/download": true,
	"GET /preview/frame": true, "GET /preview/boot.js": true, "GET /preview/mermaid.js": true, // static
	"GET /ollama/{$}": true, "GET /ollama/api/version": true, "GET /mcp": true, "DELETE /mcp": true, // fixed answers that clients probe for
	"GET /start":         true, // hermes_run.go: only on the socket of one account's sealed Hermes, never on a port
	"POST /v1/node/join": true, // the join code in the body is the proof: 403 without one
}

// The same for everything outside /api/: the model APIs, metrics, downloads for nodes and the MCP server.
func TestEveryOtherRouteNeedsProof(t *testing.T) {
	c := authTestController(t)
	c.users = append(c.users, &User{ID: "u_pat", Name: "Pat", Role: roleUser})
	h := c.scopeGate(c.controllerRoutes())
	lit := regexp.MustCompile(`HandleFunc\("((?:GET|POST|PUT|DELETE|PATCH) /[^"]*)"`)
	pre := regexp.MustCompile(`HandleFunc\("((?:GET|POST) )"\+pre\+"(/[^"]*)"`)
	files, _ := filepath.Glob("*.go")
	walked := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || strings.HasPrefix(f, "node") { // node_control.go is the node's own server
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var pats []string
		for _, m := range lit.FindAllStringSubmatch(string(b), -1) {
			pats = append(pats, m[1])
		}
		for _, m := range pre.FindAllStringSubmatch(string(b), -1) {
			pats = append(pats, m[1]+m[2])
		}
		for _, pat := range pats {
			method, path, _ := strings.Cut(pat, " ")
			if strings.HasPrefix(path, "/api/") || publicOtherRoutes[pat] {
				continue
			}
			path = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(path, "x")
			r := httptest.NewRequest(method, path, strings.NewReader("{}"))
			r.RemoteAddr = "192.0.2.7:1"
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			walked++
			if w.Code != http.StatusUnauthorized && w.Code != http.StatusForbidden {
				t.Errorf("%s: %s with no proof: %d, want 401 or 403 (new route? wrap it, or list it in publicOtherRoutes and say why)", f, pat, w.Code)
			}
		}
	}
	if walked < 15 {
		t.Fatalf("walked only %d routes; the scan is broken", walked)
	}
}
