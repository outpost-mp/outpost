package main

// The web page of each person's copy of an app, on a port of the app's own. The Outpost sign-in decides whose copy a
// request goes to: the browser sends Outpost's cookie to every port of the controller's address. The app
// itself knows only what is added here (sealedKind.sign).
//
// The page is not Outpost's: a model fills it, and a program in the box can put anything there. So
//   - it gets another port, which to a browser is another origin: its scripts cannot read Outpost's pages, and
//     Outpost refuses what they try to change there (crossSiteSessionWrite);
//   - the app never sees a cookie. Its scripts can set some, because cookies do not know ports, but not the one Outpost
//     goes by (sessionCookie);
//   - only the app's own page may talk to it: anything that changes something, and every WebSocket, must come from it.

import (
	"context"
	"crypto/sha256"
	"crypto/tls"
	"encoding/hex"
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

// keepWeb opens the port while the app is on and closes it when it is off.
func (h *sealedApp) keepWeb() {
	on := h.onNow()
	switch {
	case on && h.web == nil:
		host, _, _ := net.SplitHostPort(h.c.listen)
		ln, err := net.Listen("tcp", net.JoinHostPort(host, strconv.Itoa(h.port())))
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
			Handler:           h.c.crashGuard(http.HandlerFunc(h.serveWeb)),
			TLSConfig:         &tls.Config{GetCertificate: h.c.getCertificate, MinVersion: tls.VersionTLS12},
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

// sealedVisitor is the account that is signed in to Outpost in this browser, and its sign-in. API tokens do not count here.
func (c *Controller) sealedVisitor(r *http.Request) (*User, sessKey) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if k, found := c.liveSessionLocked(r); found {
		return c.sessionUserLocked(k), k
	}
	return nil, ""
}

func (h *sealedApp) serveWeb(w http.ResponseWriter, r *http.Request) {
	if !sealedOwnRequest(r) {
		http.Error(w, "this request came from another web page", http.StatusForbidden)
		return
	}
	if r.Header.Get("Service-Worker") != "" { // one would stay in the browser for the next account, and after its data is deleted
		http.Error(w, "no service workers here", http.StatusForbidden)
		return
	}
	u, signIn := h.c.sealedVisitor(r)
	if u == nil {
		w.Header().Set("Clear-Site-Data", `"storage"`)
		h.page(w, r, http.StatusUnauthorized, "Sign in to Outpost first", "Open Outpost in this browser and sign in. Then open "+h.kind.Name+" again.", false)
		return
	}
	if !h.sameSignIn(w, r, signIn) {
		h.page(w, r, http.StatusUnauthorized, "Open "+h.kind.Name+" from Outpost again", "Somebody signed in to Outpost since this page was opened. Close this tab, then open "+h.kind.Name+" from Outpost's sidebar.", false)
		return
	}
	if sealedNavigation(r) {
		h.noteZone(u.ID, r)
		// A waiting page's own reload must not replace a copy that failed: the person would never read why. A visit by
		// hand tries again at once.
		_, waiting := r.Cookie(h.waitCookie())
		if err := h.open(u.ID, waiting != nil); err != nil {
			h.page(w, r, http.StatusServiceUnavailable, h.kind.Name+" could not be started", explainErr(err), false)
			return
		}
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
		h.proxyWeb(w, r, b)
	case "failed":
		h.page(w, r, http.StatusServiceUnavailable, h.kind.Name+" did not start", why+"\nReload this page to try again. An admin finds "+h.kind.Name+" under Settings → Integrations.", false)
	default:
		h.page(w, r, http.StatusServiceUnavailable, "Starting your "+h.kind.Name+"…", "This takes about half a minute. The page opens by itself.", true)
	}
}

// waitCookie marks a browser whose page is reloading by itself.
func (h *sealedApp) waitCookie() string { return "__Host-outpost_" + h.kind.ID + "_wait" }

// sameSignIn reports whether a request belongs to the sign-in that the app was opened with in this browser. The page of
// the person before may still be open in another tab, and its scripts would otherwise reach the copy of whoever signed
// in since. The first visit of a sign-in must come from outside the app's page; it also empties what the page kept in
// the browser, such as drafts and chats. The cookie is out of a script's reach, and nothing a script sees tells its value.
func (h *sealedApp) sameSignIn(w http.ResponseWriter, r *http.Request, signIn sessKey) bool {
	name, sum := "__Host-outpost_"+h.kind.ID, sha256.Sum256([]byte(h.kind.ID+"/"+string(signIn)))
	mark := hex.EncodeToString(sum[:16])
	if k, err := r.Cookie(name); err == nil && k.Value == mark {
		return true
	}
	if !sealedNavigation(r) || r.Header.Get("Sec-Fetch-Site") == "same-origin" {
		return false
	}
	w.Header().Set("Clear-Site-Data", `"cache", "storage"`)
	http.SetCookie(w, &http.Cookie{Name: name, Value: mark, Path: "/", MaxAge: 400 * 24 * 3600, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode})
	return true
}

// sealedNavigation is a person opening the page in a tab, as opposed to something the page asks for. A script can ask
// for text/html too, but not set the Sec-Fetch headers; only an older browser sends none.
func sealedNavigation(r *http.Request) bool {
	if r.Method != http.MethodGet || r.Header.Get("Upgrade") != "" || !strings.Contains(r.Header.Get("Accept"), "text/html") {
		return false
	}
	return r.Header.Get("Sec-Fetch-Site") == "" || r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document"
}

// sealedOwnRequest reports whether the browser says this came from the app's own page, or is a person opening it. The
// headers are the browser's own: a page's script cannot set them.
func sealedOwnRequest(r *http.Request) bool {
	if r.Header.Get("Origin") != "" && foreignOrigin(r) {
		return false
	}
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return true
	case "": // an older browser, or a program: a change or a WebSocket must at least name its page
		return r.Header.Get("Origin") != "" || (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Upgrade") == ""
	}
	return sealedNavigation(r) // a link, such as the button
}

// proxyWeb passes a request on to the person's copy and its answer back.
func (h *sealedApp) proxyWeb(w http.ResponseWriter, r *http.Request, b *sealedBox) {
	ctx, cancel := context.WithCancel(r.Context())
	defer cancel()
	go h.whileSignedIn(ctx, cancel, r, b)
	p := &httputil.ReverseProxy{
		Transport:     b.web,
		FlushInterval: -1, // answers are streamed
		ErrorLog:      log.New(quietTLS{}, "", 0),
		Rewrite: func(pr *httputil.ProxyRequest) {
			pr.Out.URL.Scheme, pr.Out.URL.Host, pr.Out.Host = "http", h.kind.Host, h.kind.Host
			own := http.CanonicalHeaderKey("x-" + h.kind.ID + "-")
			for k := range pr.Out.Header {
				if k == "Cookie" || k == "Authorization" || k == "Forwarded" || k == "Referer" || strings.HasPrefix(k, "X-Forwarded-") || strings.HasPrefix(k, own) || strings.HasPrefix(k, "X-Outpost-") || k == "X-Real-Ip" {
					delete(pr.Out.Header, k)
				}
			}
			if pr.Out.Header.Get("Origin") != "" { // checked in sealedOwnRequest
				pr.Out.Header.Set("Origin", "https://"+h.kind.Host)
			}
			h.kind.sign(pr.Out.Header, b.token)
		},
		ModifyResponse: func(res *http.Response) error {
			for k := range res.Header {
				if k == "Set-Cookie" || k == "Clear-Site-Data" || k == "Strict-Transport-Security" || k == "Alt-Svc" || k == "Public-Key-Pins" || strings.HasPrefix(k, "Access-Control-") {
					delete(res.Header, k)
				}
			}
			if to, err := url.Parse(res.Header.Get("Location")); err == nil && to.Host == h.kind.Host {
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
				h.page(w, r, http.StatusBadGateway, h.kind.Name+" does not answer", "It may be restarting. The page tries again by itself.", true)
			}
		},
	}
	p.ServeHTTP(w, r.WithContext(ctx))
}

// whileSignedIn cuts a long connection (a WebSocket, a stream) once the person signed out, the account was
// switched off, or the box is gone.
func (h *sealedApp) whileSignedIn(ctx context.Context, cancel func(), r *http.Request, b *sealedBox) {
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
			if u, _ := h.c.sealedVisitor(r); u == nil || u.ID != b.uid {
				cancel()
				return
			}
		}
	}
}

// page is one of the few pages Outpost shows in the app's place.
func (h *sealedApp) page(w http.ResponseWriter, r *http.Request, code int, title, text string, again bool) {
	hd := w.Header()
	hd.Set("Cache-Control", "no-store")
	if !sealedNavigation(r) {
		http.Error(w, title, code)
		return
	}
	hd.Set("Content-Type", "text/html; charset=utf-8")
	hd.Set("Content-Security-Policy", "default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'")
	reload := ""
	wait := &http.Cookie{Name: h.waitCookie(), Value: "1", Path: "/", MaxAge: -1, Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode}
	_, err := r.Cookie(wait.Name)
	marked := err == nil
	if again {
		wait.MaxAge, marked = 15, true // outlives the reload asked for below
		hd.Set("Refresh", "2")
		reload = `<p class="dim">You can leave this page open.</p>`
	}
	if marked {
		http.SetCookie(w, wait)
	}
	w.WriteHeader(code)
	fmt.Fprintf(w, `<!DOCTYPE html><html lang="en"><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1"><title>%s</title>
<style>:root{color-scheme:light dark}body{font:16px/1.5 system-ui,sans-serif;margin:18vh auto;max-width:34rem;padding:0 1.5rem}h1{font-size:1.3rem}p{white-space:pre-line}.dim{opacity:.65}</style>
<h1>%s</h1><p>%s</p>%s</html>`, html.EscapeString(title), html.EscapeString(title), html.EscapeString(text), reload)
}
