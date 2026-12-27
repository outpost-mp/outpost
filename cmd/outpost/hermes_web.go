package main

// The web page of each person's Hermes, on a port of its own (hermesPort). The Outpost sign-in decides whose Hermes a
// request goes to: the browser sends Outpost's cookie to every port of the controller's address. Hermes itself knows
// only the token that is added here.
//
// The page is not Outpost's: a model fills it, and a program in the box can put anything there. So
//   - it gets another port, which to a browser is another origin: its scripts cannot read Outpost's pages, and
//     Outpost refuses what they try to change there (crossSiteSessionWrite);
//   - Hermes never sees a cookie. Its scripts can set some, because cookies do not know ports, but not the one Outpost
//     goes by (sessionCookie);
//   - only Hermes's own page may talk to it: anything that changes something, and every WebSocket, must come from it.

import (
	"context"
	"crypto/tls"
	"fmt"
	"html"
	"log"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strconv"
	"strings"
	"time"
)

var hermesPublic, _ = url.Parse(hermesPublicURL)

// hermesKeepWeb opens the port while Hermes is on and closes it when it is off.
func (c *Controller) hermesKeepWeb() {
	h := &c.herm
	on := h.onNow()
	switch {
	case on && h.web == nil:
		host, _, _ := net.SplitHostPort(c.listen)
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(hermesPort())))
		h.mu.Lock()
		h.webErr = ""
		if err != nil {
			h.webErr = explainErr(err)
		}
		h.mu.Unlock()
		if err != nil {
			return // tried again by the loop
		}
		srv := &http.Server{
			Handler:           c.crashGuard(http.HandlerFunc(c.handleHermesWeb)),
			TLSConfig:         &tls.Config{GetCertificate: c.getCertificate, MinVersion: tls.VersionTLS12},
			ReadHeaderTimeout: 10 * time.Second,
			IdleTimeout:       2 * time.Minute,
			ErrorLog:          log.New(quietTLS{}, "", 0),
		}
		h.web = srv
		go func() { _ = srv.ServeTLS(ln, "", "") }()
	case !on && h.web != nil:
		h.web.Close()
		h.web = nil
	}
}

// quietTLS drops the server's lines about browsers that do not trust the certificate yet.
type quietTLS struct{}

func (quietTLS) Write(b []byte) (int, error) { return len(b), nil }

// hermesVisitor is the account that is signed in to Outpost in this browser. API tokens do not count here.
func (c *Controller) hermesVisitor(r *http.Request) *User {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, found := c.liveSessionLocked(r); found {
		return c.sessionUserLocked(k)
	}
	return nil
}

func (c *Controller) handleHermesWeb(w http.ResponseWriter, r *http.Request) {
	if !hermesOwnRequest(r) {
		http.Error(w, "this request came from another web page", http.StatusForbidden)
		return
	}
	if r.Header.Get("Service-Worker") != "" { // one would stay in the browser for the next account, and after its data is deleted
		http.Error(w, "no service workers here", http.StatusForbidden)
		return
	}
	u := c.hermesVisitor(r)
	if u == nil {
		w.Header().Set("Clear-Site-Data", `"storage"`)
		c.hermesPage(w, r, http.StatusUnauthorized, "Sign in to Outpost first", "Open Outpost in this browser and sign in. Then open Hermes again.", false)
		return
	}
	h := &c.herm
	if hermesNavigation(r) {
		if _, err := c.hermesStart(u.ID, true); err != nil {
			c.hermesPage(w, r, http.StatusServiceUnavailable, "Hermes could not be started", explainErr(err), false)
			return
		}
		h.mu.Lock()
		if a := h.st.Accounts[u.ID]; a != nil && time.Since(a.Opened) > time.Minute {
			a.Opened = time.Now()
			_ = h.saveLocked() // the next visit tries again
		}
		h.mu.Unlock()
	}
	h.mu.Lock()
	b := h.boxes[u.ID]
	h.mu.Unlock()
	state, why := "", ""
	if b != nil {
		state, why = b.stateNow()
	}
	switch state {
	case "running":
		c.hermesProxyWeb(w, r, b)
	case "failed":
		c.hermesPage(w, r, http.StatusServiceUnavailable, "Hermes did not start", why+"\nReload this page to try again. An admin finds Hermes under Settings → Integrations.", false)
	default:
		c.hermesPage(w, r, http.StatusServiceUnavailable, "Starting your Hermes…", "This takes about half a minute. The page opens by itself.", true)
	}
}

// hermesNavigation is a person opening the page, as opposed to something the page asks for.
func hermesNavigation(r *http.Request) bool {
	return r.Method == http.MethodGet && r.Header.Get("Upgrade") == "" && strings.Contains(r.Header.Get("Accept"), "text/html")
}

// hermesOwnRequest reports whether the browser says this came from Hermes's own page, or is a person opening it. The
// headers are the browser's own: a page's script cannot set them.
func hermesOwnRequest(r *http.Request) bool {
	if r.Header.Get("Origin") != "" && foreignOrigin(r) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "": // an older browser, or a program: a change or a WebSocket must at least name its page
		return r.Header.Get("Origin") != "" || (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Upgrade") == ""
	}
	return hermesNavigation(r) && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" // a link, such as the button
}

// hermesProxyWeb passes a request on to the person's Hermes and its answer back.
func (c *Controller) hermesProxyWeb(w http.ResponseWriter, r *http.Request, b *hermesBox) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go c.hermesWhileSignedIn(ctx, cancel, r, b)
	p := &httputil.ReverseProxy{
		Transport:     b.web,
		FlushInterval: -1, // answers are streamed
		ErrorLog:      log.New(quietTLS{}, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", hermesPublic.Host, hermesPublic.Host
			for k := range pr.Out.Header {
				if k == "Cookie" || k == "Authorization" || k == "Forwarded" || k == "Referer" || strings.HasPrefix(k, "X-Forwarded-") || strings.HasPrefix(k, "X-Hermes-") || k == "X-Real-Ip" {
					delete(pr.Out.Header, k)
				}
			}
			if pr.Out.Header.Get("Origin") != "" { // checked in hermesOwnRequest
				pr.Out.Header.Set("Origin", hermesPublicURL)
			}
			pr.Out.Header.Set("Authorization", "Bearer "+b.token)
			pr.Out.Header.Set("X-Forwarded-Proto", "https")
			pr.Out.Header.Set("X-Forwarded-Host", hermesPublic.Host)
		},
		ModifyResponse: func(res *http.Response) error {
			for k := range res.Header {
				if k == "Set-Cookie" || k == "Clear-Site-Data" || k == "Strict-Transport-Security" || k == "Alt-Svc" || k == "Public-Key-Pins" || strings.HasPrefix(k, "Access-Control-") {
					delete(res.Header, k)
				}
			}
			if to, err := url.Parse(res.Header.Get("Location")); err == nil && to.Host == hermesPublic.Host {
				to.Scheme, to.Host = "", ""
				res.Header.Set("Location", to.String())
			}
			res.Header.Set("X-Frame-Options", "SAMEORIGIN")
			res.Header.Set("Referrer-Policy", "no-referrer")
			res.Header.Set("Cross-Origin-Opener-Policy", "same-origin")
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			if r.Context().Err() == nil {
				c.hermesPage(w, r, http.StatusBadGateway, "Hermes does not answer", "It may be restarting. The page tries again by itself.", true)
			}
		},
	}
	p.ServeHTTP(w, r.WithContext(ctx))
}

// hermesWhileSignedIn cuts a long connection (a WebSocket, a stream) once the person signed out, the account was
// switched off, or the box is gone.
func (c *Controller) hermesWhileSignedIn(ctx context.Context, cancel func(), r *http.Request, b *hermesBox) {
	t := time.NewTicker(15 * time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-b.quit:
			cancel()
			return
		case <-t.C:
			if u := c.hermesVisitor(r); u == nil || u.ID != b.uid {
				cancel()
				return
			}
		}
	}
}

// hermesPage is one of the few pages Outpost shows in Hermes's place.
func (c *Controller) hermesPage(w http.ResponseWriter, r *http.Request, code int, title, text string, again bool) {
	hd := w.Header()
	hd.Set("Cache-Control", "no-store")
	if !hermesNavigation(r) {
		http.Error(w, title, code)
		return
	}
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	reload := ""
	if again {
		hd.Set("Refresh", "2")
		reload = `<p class="dim">You can leave this page open.</p>`
	}
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>
<style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;margin:18vh auto;max-width:34rem;padding:0 1.5rem}h1{font-size:1.3rem}p{white-space:pre-line}.dim{opacity:.65}</style>
<h1>%s</h1><p>%s</p>%s</html>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text), reload)
}
