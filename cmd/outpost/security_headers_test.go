package main

import (
	"io/fs"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
)

func TestSecureHeadersOnRoutes(t *testing.T) {
	c := authTestController(t)
	static, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	mux.Handle("GET /", http.FileServer(http.FS(static)))
	mux.HandleFunc("GET /licenses", handleLicenses)
	mux.HandleFunc("POST /api/login", c.handleLogin)
	mux.HandleFunc("GET /api/state", c.auth(func(w http.ResponseWriter, r *http.Request) {}))
	h := secureHeaders(mux)
	for _, rc := range []struct{ method, path string }{
		{"GET", "/"}, {"GET", "/app.js"}, {"GET", "/style.css"}, {"GET", "/licenses"},
		{"POST", "/api/login"}, {"GET", "/api/state"}, {"GET", "/nope"},
	} {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(rc.method, rc.path, strings.NewReader("{}")))
		for k, want := range map[string]string{
			"X-Frame-Options":        "SAMEORIGIN",
			"X-Content-Type-Options": "nosniff",
			"Referrer-Policy":        "no-referrer",
		} {
			if got := w.Header().Get(k); got != want {
				t.Errorf("%s %s: %s = %q, want %q", rc.method, rc.path, k, got, want)
			}
		}
		csp := w.Header().Get("Content-Security-Policy")
		for _, d := range []string{"default-src 'self'", "script-src 'self'", "style-src 'self'", "frame-ancestors 'self'", "base-uri 'none'"} {
			if !strings.Contains(csp, d) {
				t.Errorf("%s %s: CSP lacks %q: %s", rc.method, rc.path, d, csp)
			}
		}
		if strings.Contains(csp, "unsafe-") {
			t.Errorf("CSP must not allow unsafe-*: %s", csp)
		}
		if w.Header().Get("Strict-Transport-Security") != "" {
			t.Errorf("HSTS must stay off for a self-signed controller")
		}
	}
}

// The CSP forbids inline styles, scripts and event handlers, so the UI sources must not contain them.
func TestWebHasNoInlineCode(t *testing.T) {
	bad := regexp.MustCompile(`(?i)\sstyle\s*=|\son[a-z]+\s*=\s*["'\\]|javascript:|setAttribute\(\s*['"]style|cssText|<style|<script(\s[^>]*)?>\s*[^<\s]`)
	names := []string{"web/index.html"}
	files, err := fs.Glob(webFS, "web/*.js")
	if err != nil || len(files) == 0 {
		t.Fatalf("no web scripts found: %v", err)
	}
	names = append(names, files...)
	for _, name := range names {
		b, err := webFS.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(b), "\n") {
			if m := bad.FindString(line); m != "" {
				t.Errorf("%s:%d has inline code %q (the CSP blocks it)", name, i+1, m)
			}
		}
	}
}

// A write that the browser marks as coming from another origin never reaches a handler when it carries the
// sign-in cookie or goes to the web UI's API; everything else does.
func TestCrossSiteSessionWriteRefused(t *testing.T) {
	reached := false
	h := secureHeaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { reached = true }))
	for _, tc := range []struct {
		method, site string
		cookie, want bool
		path         string
	}{
		{"POST", "cross-site", false, false, "/api/setup"}, // no cookie yet: first-run setup, sign-in, invite links
		{"POST", "same-site", false, false, "/api/login"},
		{"POST", "same-origin", false, true, "/api/login"},
		{"POST", "", false, true, "/api/login"},
		{"POST", "cross-site", false, true, "/v1/chat/completions"}, // a page of an allowed origin, with a token
		{"POST", "cross-site", true, false, "/v1/chat/completions"},
		{"PATCH", "cross-site", true, false, "/mcp"},
		{"POST", "cross-site", true, false, ""},
		{"POST", "same-site", true, false, ""}, // another port or a sibling name: the cookie is sent, the page is not Outpost's
		{"DELETE", "same-site", true, false, ""},
		{"PUT", "cross-site", true, false, ""},
		{"POST", "same-origin", true, true, ""},
		{"POST", "none", true, true, ""},
		{"POST", "", true, true, ""},          // curl, the CLI, an old browser
		{"GET", "cross-site", true, true, ""}, // a link from another site only reads
		{"OPTIONS", "cross-site", true, true, ""},
	} {
		reached = false
		if tc.path == "" {
			tc.path = "/api/groups"
		}
		r := httptest.NewRequest(tc.method, tc.path, nil)
		if tc.site != "" {
			r.Header.Set("Sec-Fetch-Site", tc.site)
		}
		if tc.cookie {
			r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "x"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if reached != tc.want {
			t.Errorf("%s %s site=%q cookie=%v: reached handler = %v, want %v", tc.method, tc.path, tc.site, tc.cookie, reached, tc.want)
		}
		if !tc.want && (w.Code != 403 || w.Header().Get("Content-Security-Policy") == "") {
			t.Errorf("%s site=%q: status %d, want 403 with the usual headers", tc.method, tc.site, w.Code)
		}
	}
	// A browser from before Sec-Fetch-Site is judged by the Origin header (found against a running controller, 2026-12-22).
	for _, tc := range []struct {
		method, origin, fwdHost, path string
		cookie, want                  bool
	}{
		{"POST", "https://attacker.example", "", "/api/groups", true, false},
		{"POST", "null", "", "/api/groups", true, false},
		{"POST", "https://example.com:9999", "", "/api/groups", true, false}, // same host, another port
		{"POST", "https://attacker.example", "", "/api/login", false, false},
		{"DELETE", "https://attacker.example", "", "/api/groups/x", true, false},
		{"POST", "https://example.com", "", "/api/groups", true, true},                    // the page's own origin
		{"POST", "https://EXAMPLE.com", "", "/api/groups", true, true},                    // host names ignore case
		{"POST", "https://outpost.example", "outpost.example", "/api/groups", true, true}, // behind a reverse proxy
		{"POST", "https://attacker.example", "outpost.example", "/api/groups", true, false},
		{"POST", "http://example.com", "", "/api/groups", true, false},                // plain http is another origin
		{"POST", "https://example.com", "example.com:443", "/api/groups", true, true}, // a proxy that passes the default port
		{"POST", "https://example.com:443", "", "/api/groups", true, true},
		{"POST", "", "", "/api/groups", true, true},                              // curl, the CLI
		{"POST", "https://app.example", "", "/v1/chat/completions", false, true}, // a page of an allowed origin, with a token
		{"POST", "https://app.example", "", "/v1/chat/completions", true, false}, // ... but never with the cookie
		{"GET", "https://attacker.example", "", "/api/groups", true, true},       // reads are left alone
	} {
		reached = false
		r := httptest.NewRequest(tc.method, tc.path, nil) // Host is example.com
		if tc.origin != "" {
			r.Header.Set("Origin", tc.origin)
		}
		if tc.fwdHost != "" {
			r.Header.Set("X-Forwarded-Host", tc.fwdHost)
		}
		if tc.cookie {
			r.AddCookie(&http.Cookie{Name: "outpost_session", Value: "x"})
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if reached != tc.want {
			t.Errorf("%s %s origin=%q forwarded=%q cookie=%v: reached handler = %v, want %v", tc.method, tc.path, tc.origin, tc.fwdHost, tc.cookie, reached, tc.want)
		}
	}
}
