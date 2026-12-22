package main

import (
	"net/http"
	"net/url"
	"strings"
)

// The web UI has no inline scripts, inline event handlers or style attributes (web/ keeps to
// that; TestWebHasNoInlineCode checks it), so the policy needs no 'unsafe-inline'. Node WebSockets
// and downloads are not browser pages, so the same policy on them does no harm.
const contentSecurityPolicy = "default-src 'self'; script-src 'self'; style-src 'self'; " +
	"img-src 'self' data: blob:; connect-src 'self'; object-src 'none'; " +
	"frame-ancestors 'self'; base-uri 'none'; form-action 'self'"

// secureHeaders sets browser hardening headers on every controller response. There is no
// Strict-Transport-Security on purpose: the controller serves a self-signed certificate, and HSTS
// would remove the browser's "continue anyway" option and lock the owner out after a cert change.
func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		h := w.Header()
		h.Set("Content-Security-Policy", contentSecurityPolicy)
		// Same origin only: the project page shows a thread in its side pane as the UI in a frame (project.js).
		h.Set("X-Frame-Options", "SAMEORIGIN")
		h.Set("X-Content-Type-Options", "nosniff")
		h.Set("Referrer-Policy", "no-referrer")
		h.Set("Cross-Origin-Opener-Policy", "same-origin")
		// Notifications use the Notification API, which this policy does not cover.
		h.Set("Permissions-Policy", "camera=(), microphone=(self), geolocation=(), payment=(), usb=()")
		if crossSiteSessionWrite(r) {
			w.Header().Set("Content-Type", "application/json")
			w.Header().Set("Cache-Control", "no-store")
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"error":"this request came from another web page, not from Outpost; open Outpost and try again there"}` + "\n"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

// crossSiteSessionWrite reports a request that changes something and that the browser itself says was not made
// by an Outpost page (Sec-Fetch-Site, which a page's script cannot set), when it either carries the sign-in
// cookie or goes to the web UI's own API under /api/ (which includes signing in, first-run setup and invite
// links, where there is no cookie yet). The cookie is SameSite=Strict, which already keeps other sites out; but
// to a browser a "site" is wider than an origin: another program on the same host name or address (a different
// port), or on a sibling name of the same domain, is the same site and its pages' requests carry the cookie. No
// Outpost page makes such a request, so it is refused before any handler sees it. A browser too old to send
// Sec-Fetch-Site is judged by the Origin header instead (foreignOrigin). The model APIs (/v1,
// /anthropic, /ollama, /mcp) stay open to pages of the origins listed in Settings: they send a token, not the
// cookie. Programs that are not browsers send no Sec-Fetch-Site. Reads are left alone (links and reloads are reads).
func crossSiteSessionWrite(r *http.Request) bool {
	switch r.Method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none": // an Outpost page, or typed by the person
		return false
	case "":
		// Not a browser, or a browser from before Sec-Fetch-Site. Such a browser still names the page's
		// origin on a write, so a write that names another origin is refused the same way.
		if !foreignOrigin(r) {
			return false
		}
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	_, err := r.Cookie("outpost_session")
	return err == nil
}

// foreignOrigin reports a request whose Origin header names a page that is not this controller: another host or
// port, plain http (the controller serves only TLS, and anyone on the network can answer for http), or "null" (a
// sandboxed frame, a local file). No Origin header, as programs send, is not foreign. Behind a reverse proxy the
// address the browser used is in X-Forwarded-Host; a page cannot set that header on a request to another
// origin, so matching either is safe.
func foreignOrigin(r *http.Request) bool {
	o := r.Header.Get("Origin")
	if o == "" {
		return false
	}
	u, err := url.Parse(o)
	if err != nil || u.Host == "" || u.Scheme != "https" {
		return true
	}
	// A browser leaves the default port out of Origin; a proxy may or may not pass it on in Host.
	bare := func(h string) string { return strings.ToLower(strings.TrimSuffix(strings.TrimSpace(h), ":443")) }
	for _, own := range append([]string{r.Host}, strings.Split(r.Header.Get("X-Forwarded-Host"), ",")...) {
		if own = bare(own); own != "" && own == bare(u.Host) {
			return false
		}
	}
	return true
}
