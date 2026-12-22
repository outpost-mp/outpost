package main

import (
	"net/http"
	"net/http/httptest"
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
}

// runTokenRoutes are the only /api routes a token with scope "run" may call (saved-task start and status).
var runTokenRoutes = map[string]bool{
	"GET /api/templates/{id}/status": true,
	"POST /api/templates/{id}/run":   true,
}

func TestEveryAPIRouteNeedsASignIn(t *testing.T) {
	c := authTestController(t)
	for _, scope := range []string{"chat", "images", "mcp", "run"} {
		secret := "tok-" + scope
		c.apiTokens = append(c.apiTokens, apiToken{ID: "t-" + scope, Name: scope, Hash: hashAPIToken(secret), Scope: scope, Created: time.Now()})
	}
	c.apiTokens = append(c.apiTokens, apiToken{ID: "t-full", Name: "full", Hash: hashAPIToken("tok-full"), Created: time.Now()})
	c.users = append(c.users, &User{ID: "u_pat", Name: "Pat", Role: roleUser})
	for _, scope := range []string{"chat", "images", "mcp"} {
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
		for _, scope := range []string{"chat", "images", "mcp"} {
			if code := call(pat, "pat-"+scope); code != http.StatusUnauthorized {
				t.Errorf("%s with a plain account's %q token: %d, want 401", pat, scope, code)
			}
		}
	}
}
