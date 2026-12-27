package main

// HTTP APIs: web APIs (Gitea, Forgejo, GitHub, Proxmox VE or any other) that an admin's chat may call with a token
// the admin saved. This is what lets a chat inspect a repo, turn on Actions, push a workflow file, start a run, read
// its logs, make a release or take a VM snapshot, the work that otherwise needs a person with curl.
//
// Rules, all enforced here or in http_apis_chat.go:
//   - Admins only. The controller makes every request; nodes and the browser never see a token, and the model never
//     does either: the controller adds the header, and replies are scrubbed of the token before anyone reads them.
//   - A request goes only to the saved address: the model gives a path below the saved base URL, never a host, and
//     a redirect to another host is followed only for reads, without the token.
//   - A certificate no trusted authority signed (Proxmox, a home Gitea) must be trusted by its SHA-256 fingerprint
//     first, like an SSH host key; nothing, not even the token, is sent until then, and a changed certificate blocks
//     the API until an admin trusts the new one.
//   - Reads run at once (or ask, per API); every write asks on a card that shows the whole request (http_apis_chat.go).
//
// See docs/chat-and-api.md ("HTTP APIs").

import (
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"

	"outpost/internal/netguard"
)

const (
	maxHTTPAPIs       = 30
	apiKindGitea      = "gitea"
	apiKindGitHub     = "github"
	apiKindProxmox    = "proxmox"
	apiKindOther      = "other"
	apiDialTimeout    = 15 * time.Second
	apiDefaultTimeout = 60 * time.Second
	apiMaxTimeout     = 5 * time.Minute
	apiMaxPath        = 2000      // characters of a path and query
	apiMaxBody        = 32 << 10  // bytes of a request body before any base64 encoding: the card shows all of it
	apiMaxReply       = 4 << 20   // bytes kept of a reply
	apiMaxTail        = 128 << 20 // bytes read of a reply whose end is wanted
	apiMaxParallel    = 4         // requests at once, over all APIs
	apiMaxRedirects   = 3         // for reads only
	apiMaxToken       = 4096      // characters of a saved token or header value
	apiUserAgent      = "Outpost" // some APIs (GitHub) refuse requests without one
)

type HTTPAPI struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`               // gitea | github | proxmox | other
	BaseURL    string    `json:"base_url"`           // scheme, host, optional port and path; no query
	HeaderName string    `json:"header_name"`        // the header that carries the token, e.g. Authorization
	HeaderEnc  string    `json:"header_enc"`         // the whole header value, encrypted
	TokenEnc   string    `json:"token_enc"`          // the token as typed, encrypted: scrubbed from replies too
	CertPin    string    `json:"cert_pin,omitempty"` // SHA-256 of the trusted certificate; empty = the system's authorities decide
	Pending    string    `json:"pending,omitempty"`  // the fingerprint the server showed last, waiting to be trusted
	NoChat     bool      `json:"no_chat,omitempty"`
	AskReads   bool      `json:"ask_reads,omitempty"` // reads ask on a card too
	Tested     time.Time `json:"tested,omitzero"`
	Error      string    `json:"error,omitempty"`
}

type apiStore struct {
	mu     sync.Mutex // a leaf lock
	loaded bool
	items  []*HTTPAPI
	sem    chan struct{}
	// dial is replaced by tests; nil means a guarded TCP dial.
	dial func(ctx context.Context, network, addr string) (net.Conn, error)
}

func (c *Controller) apisPath() string { return filepath.Join(c.dataDir, "http_apis.json") }

func (c *Controller) apiLoadLocked() {
	if c.apis.loaded {
		return
	}
	c.apis.loaded = true
	_ = c.loadList("HTTP APIs", c.apisPath(), "", decodeList(&c.apis.items))
}

func (c *Controller) apiSaveLocked() error {
	b, _ := json.MarshalIndent(c.apis.items, "", "  ")
	return writeFileAtomicTwice(c.apisPath(), b, 0o600)
}

func (c *Controller) apiByID(id string) *HTTPAPI {
	c.apis.mu.Lock()
	defer c.apis.mu.Unlock()
	c.apiLoadLocked()
	for _, a := range c.apis.items {
		if a.ID == id {
			cp := *a
			return &cp
		}
	}
	return nil
}

// apiByName finds an API by its exact name (case does not matter) or id.
func (c *Controller) apiByName(name string) *HTTPAPI {
	name = strings.ToLower(strings.TrimSpace(name))
	c.apis.mu.Lock()
	defer c.apis.mu.Unlock()
	c.apiLoadLocked()
	for _, a := range c.apis.items {
		if a.Name == name || a.ID == name {
			cp := *a
			return &cp
		}
	}
	return nil
}

func (c *Controller) apiUpdate(id string, f func(*HTTPAPI)) (*HTTPAPI, error) {
	c.apis.mu.Lock()
	defer c.apis.mu.Unlock()
	c.apiLoadLocked()
	for _, a := range c.apis.items {
		if a.ID == id {
			f(a)
			cp := *a
			return &cp, c.apiSaveLocked()
		}
	}
	return nil, nil
}

// usable: chats may call it now (not switched off, and no certificate waiting to be trusted).
func (a *HTTPAPI) usable() bool { return !a.NoChat && a.Pending == "" }

// apiChatList is "name (kind, base URL)" for every API a chat may use now.
func (c *Controller) apiChatList() []string {
	c.apis.mu.Lock()
	defer c.apis.mu.Unlock()
	c.apiLoadLocked()
	var out []string
	for _, a := range c.apis.items {
		if a.usable() {
			out = append(out, fmt.Sprintf("%s (%s, %s)", a.Name, apiKindLabel(a.Kind), a.BaseURL))
		}
	}
	return out
}

func apiKindLabel(k string) string {
	switch k {
	case apiKindGitea:
		return "Gitea or Forgejo"
	case apiKindGitHub:
		return "GitHub"
	case apiKindProxmox:
		return "Proxmox VE"
	}
	return "other"
}

type apiView struct {
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Kind       string    `json:"kind"`
	BaseURL    string    `json:"base_url"`
	HeaderName string    `json:"header_name"`
	Pinned     string    `json:"pinned,omitempty"`  // fingerprint of the trusted certificate
	Pending    string    `json:"pending,omitempty"` // fingerprint waiting to be trusted
	Plain      bool      `json:"plain,omitempty"`   // http://: the token crosses the network unencrypted
	Chat       bool      `json:"chat"`
	AskReads   bool      `json:"ask_reads"`
	Tested     time.Time `json:"tested,omitzero"`
	Error      string    `json:"error,omitempty"`
}

func apiViewOf(a *HTTPAPI) apiView {
	return apiView{ID: a.ID, Name: a.Name, Kind: a.Kind, BaseURL: a.BaseURL, HeaderName: a.HeaderName,
		Pinned: apiFPText(a.CertPin), Pending: apiFPText(a.Pending), Plain: strings.HasPrefix(a.BaseURL, "http://"),
		Chat: !a.NoChat, AskReads: a.AskReads, Tested: a.Tested, Error: a.Error}
}

// apiFPText writes a hex fingerprint as colon-separated pairs, the way browsers and openssl show it.
func apiFPText(fp string) string {
	if fp == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i+1 < len(fp); i += 2 {
		if i > 0 {
			b.WriteByte(':')
		}
		b.WriteString(fp[i : i+2])
	}
	return b.String()
}

func apiFPPlain(fp string) string {
	return strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(strings.TrimSpace(fp)))
}

var (
	apiNameRe   = regexp.MustCompile(`^[a-z0-9][a-z0-9._-]{0,39}$`)
	apiHeaderRe = regexp.MustCompile(`^[A-Za-z0-9-]{1,64}$`)
)

// apiCleanBase checks the address an admin typed and adds the API path the kind uses when none is given.
func apiCleanBase(kind, raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if !strings.Contains(raw, "://") {
		raw = "https://" + raw
	}
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.Hostname() == "" {
		return "", errors.New("give the address, such as https://git.example.local")
	}
	if u.Scheme != "https" && u.Scheme != "http" {
		return "", errors.New("the address must start with https:// or http://")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return "", errors.New("give only the address: no user, password, query or # part (the token has its own field)")
	}
	host := strings.ToLower(u.Hostname())
	path := strings.TrimRight(u.EscapedPath(), "/")
	if strings.Contains(path, "/../") || strings.HasSuffix(path, "/..") || strings.Contains(path, "/./") {
		return "", errors.New("the address path may not contain . or .. parts")
	}
	if path == "" {
		switch kind {
		case apiKindGitea:
			path = "/api/v1"
		case apiKindProxmox:
			path = "/api2/json"
			if u.Port() == "" {
				u.Host = net.JoinHostPort(u.Hostname(), "8006")
			}
		case apiKindGitHub:
			if host == "github.com" || host == "www.github.com" {
				u.Host, host = "api.github.com", "api.github.com"
			} else if host != "api.github.com" {
				path = "/api/v3" // GitHub Enterprise Server
			}
		}
	}
	u.Host = strings.ToLower(u.Host)
	return u.Scheme + "://" + u.Host + path, nil
}

// apiHeaderFor is the header a kind sends the token in.
func apiHeaderFor(kind, name, token string) (string, string, error) {
	token = strings.TrimSpace(token)
	if token == "" || len(token) > apiMaxToken {
		return "", "", errors.New("give the token")
	}
	if strings.ContainsAny(token, "\r\n\x00") {
		return "", "", errors.New("the token may not contain line breaks")
	}
	switch kind {
	case apiKindGitea:
		if strings.HasPrefix(strings.ToLower(token), "token ") || strings.HasPrefix(strings.ToLower(token), "bearer ") {
			return "Authorization", token, nil
		}
		return "Authorization", "token " + token, nil
	case apiKindGitHub:
		if strings.HasPrefix(strings.ToLower(token), "bearer ") || strings.HasPrefix(strings.ToLower(token), "token ") {
			return "Authorization", token, nil
		}
		return "Authorization", "Bearer " + token, nil
	case apiKindProxmox:
		if strings.HasPrefix(token, "PVEAPIToken=") {
			return "Authorization", token, nil
		}
		if !strings.Contains(token, "!") || !strings.Contains(token, "=") {
			return "", "", errors.New("a Proxmox token looks like user@pam!tokenid=secret")
		}
		return "Authorization", "PVEAPIToken=" + token, nil
	}
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Authorization"
	}
	if !apiHeaderRe.MatchString(name) {
		return "", "", errors.New("the header name may hold only letters, digits and dashes")
	}
	switch strings.ToLower(name) {
	case "host", "content-length", "content-type", "transfer-encoding", "connection", "cookie":
		return "", "", errors.New("that header cannot carry a token")
	}
	return http.CanonicalHeaderKey(name), token, nil
}

// apiSecrets are the strings scrubbed from every reply: the header value and the token as typed.
func (c *Controller) apiSecrets(a *HTTPAPI) (header string, scrub []string, err error) {
	header, err = c.decrypt(a.HeaderEnc)
	if err != nil || header == "" {
		return "", nil, errors.New("the token for this API cannot be read: save it again under Settings → Connections")
	}
	tok, _ := c.decrypt(a.TokenEnc)
	for _, s := range []string{header, tok, strings.TrimSpace(strings.TrimPrefix(strings.TrimPrefix(header, "PVEAPIToken="), "token "))} {
		s = strings.TrimSpace(s)
		if len(s) >= 6 {
			scrub = append(scrub, s)
			if i := strings.LastIndexByte(s, '='); i > 0 && len(s)-i > 6 { // a Proxmox secret alone
				scrub = append(scrub, s[i+1:])
			}
			if i := strings.IndexByte(s, ' '); i > 0 && len(s)-i > 6 { // "Bearer xyz": xyz alone
				scrub = append(scrub, s[i+1:])
			}
		}
	}
	// The same secrets as an API might echo them: JSON-escaped and base64-encoded.
	for _, x := range append([]string(nil), scrub...) {
		if j := apiJSONText(x); j != x {
			scrub = append(scrub, j)
		}
		scrub = append(scrub, base64.StdEncoding.EncodeToString([]byte(x)))
	}
	if strings.HasPrefix(header, "Basic ") { // a Basic login: its decoded user:password too
		if raw, err := base64.StdEncoding.DecodeString(strings.TrimPrefix(header, "Basic ")); err == nil && len(raw) >= 6 {
			scrub = append(scrub, string(raw))
			if _, pw, ok := strings.Cut(string(raw), ":"); ok && len(pw) >= 6 {
				scrub = append(scrub, pw)
			}
		}
	}
	return header, scrub, nil
}

// apiJSONText is s as it appears inside a JSON string (both with and without HTML escaping covered by the caller).
func apiJSONText(s string) string {
	b, _ := json.Marshal(s)
	return string(b[1 : len(b)-1])
}

// apiMarshal encodes JSON without HTML escaping, so the card shows && and <> as they are sent.
func apiMarshal(v any, indent bool) ([]byte, error) {
	var buf bytes.Buffer
	e := json.NewEncoder(&buf)
	e.SetEscapeHTML(false)
	if indent {
		e.SetIndent("", "  ")
	}
	if err := e.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func apiScrub(s string, secrets []string) string {
	for _, x := range secrets {
		if x != "" {
			s = strings.ReplaceAll(s, x, "[token removed]")
		}
	}
	return s
}

// ---- connecting ----

func (c *Controller) apiDial(ctx context.Context, network, addr string) (net.Conn, error) {
	if d := c.apis.dial; d != nil {
		return d(ctx, network, addr)
	}
	return netguard.DialContext((&net.Dialer{Timeout: apiDialTimeout}).DialContext)(ctx, network, addr)
}

var errAPICert = errors.New("the server's certificate is not the one you trusted; nothing was sent to it. Check the server, then trust the new certificate under Settings → Connections → HTTP APIs")

// apiTLS: with a pin, exactly that certificate (no name check: the pin is stronger); without, the system's authorities.
func apiTLS(a *HTTPAPI, host string) *tls.Config {
	if a.CertPin == "" {
		return &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	}
	want := a.CertPin
	return &tls.Config{
		ServerName:         host, // a server behind a name-based proxy shows the certificate for this name
		InsecureSkipVerify: true, // replaced by the pin check below
		MinVersion:         tls.VersionTLS12,
		VerifyPeerCertificate: func(raw [][]byte, _ [][]*x509.Certificate) error {
			if len(raw) == 0 || certFingerprint(raw[0]) != want {
				return errAPICert
			}
			return nil
		},
	}
}

// apiHops records what happened on a read's redirects.
type apiHops struct {
	mu      sync.Mutex
	offHost string // the first other host a redirect went to
	reached bool   // a connection was made, certificate and all: before that nothing can have been sent
}

func (h *apiHops) connected() {
	h.mu.Lock()
	h.reached = true
	h.mu.Unlock()
}

// apiInternalHost: the saved host is (or resolves to) an internal address. Then a redirect may go to other internal
// addresses of the same network; from a public API it may not.
func apiInternalHost(ctx context.Context, host string) bool {
	if ip := net.ParseIP(host); ip != nil {
		return blockedIP(ip)
	}
	ips, err := net.DefaultResolver.LookupIP(ctx, "ip", host)
	if err != nil {
		return false
	}
	for _, ip := range ips {
		if blockedIP(ip) {
			return true
		}
	}
	return false
}

var errAPIRedirectAddr = errors.New("the API redirected to an internal address; it was not followed")

// apiClient is a client for one API. Its TLS settings apply to the saved host only: a redirect elsewhere (reads only)
// uses the system's authorities, never carries the token, and may not reach loopback, link-local or (from a public
// API) private addresses. Once a redirect has left the saved host, the token is not sent again on that request.
func (c *Controller) apiClient(a *HTTPAPI, base *url.URL, header string, follow, internal bool) (*http.Client, *apiHops) {
	pinned := apiTLS(a, base.Hostname())
	hops := &apiHops{}
	baseHP := apiHostPort(base)
	loopback := hostIsLoopbackName(base.Hostname()) // only an API on this machine may point back at this machine
	dial := func(ctx context.Context, network, addr string) (net.Conn, error) {
		if strings.EqualFold(addr, baseHP) {
			return c.apiDial(ctx, network, addr)
		}
		h, _, _ := net.SplitHostPort(addr)
		ips := []net.IP{net.ParseIP(h)}
		if ips[0] == nil {
			var err error
			if ips, err = net.DefaultResolver.LookupIP(ctx, "ip", h); err != nil {
				return nil, err
			}
		}
		for _, ip := range ips {
			if ip.IsLoopback() && !loopback || ipNever(ip) || blockedIP(ip) && !internal {
				return nil, errAPIRedirectAddr
			}
		}
		_, port, _ := net.SplitHostPort(addr)
		return c.apiDial(ctx, network, net.JoinHostPort(ips[0].String(), port)) // the address that was checked
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			conn, err := dial(ctx, network, addr)
			if err == nil {
				hops.connected()
			}
			return conn, err
		},
		TLSHandshakeTimeout:   apiDialTimeout,
		ResponseHeaderTimeout: apiMaxTimeout,
		MaxIdleConns:          2,
		IdleConnTimeout:       30 * time.Second,
		Proxy:                 nil, // the token goes straight to the saved host
	}
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		raw, err := dial(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		h, _, _ := net.SplitHostPort(addr)
		cfg := &tls.Config{ServerName: h, MinVersion: tls.VersionTLS12}
		if strings.EqualFold(addr, baseHP) {
			cfg = pinned
		}
		tc := tls.Client(raw, cfg)
		if err := tc.HandshakeContext(ctx); err != nil {
			raw.Close()
			return nil, err
		}
		hops.connected()
		return tc, nil
	}
	basePath := strings.TrimRight(base.EscapedPath(), "/")
	return &http.Client{Transport: tr, CheckRedirect: func(req *http.Request, via []*http.Request) error {
		if !follow || len(via) > apiMaxRedirects {
			return http.ErrUseLastResponse
		}
		sameHost := req.URL.Scheme == base.Scheme && strings.EqualFold(apiHostPort(req.URL), baseHP)
		hops.mu.Lock()
		if !sameHost && hops.offHost == "" {
			hops.offHost = req.URL.Hostname()
		}
		left := hops.offHost != ""
		hops.mu.Unlock()
		below := req.URL.EscapedPath() == basePath || strings.HasPrefix(req.URL.EscapedPath(), basePath+"/")
		if sameHost && below && !left && header != "" {
			req.Header.Set(a.HeaderName, header)
		} else {
			req.Header.Del(a.HeaderName) // never to another host, outside the saved address, or after a detour
			req.Header.Del("Authorization")
		}
		return nil
	}}, hops
}

func apiHostPort(u *url.URL) string {
	if p := u.Port(); p != "" {
		return strings.ToLower(net.JoinHostPort(u.Hostname(), p))
	}
	if u.Scheme == "http" {
		return strings.ToLower(net.JoinHostPort(u.Hostname(), "80"))
	}
	return strings.ToLower(net.JoinHostPort(u.Hostname(), "443"))
}

// apiCheckCert reads the certificate the server shows (no request is sent) and records whether it needs trusting.
// With no pin, a certificate the system's authorities accept for the host needs nothing; with a pin, a different
// certificate is recorded as waiting and blocks the API.
func (c *Controller) apiCheckCert(ctx context.Context, id string) {
	a := c.apiByID(id)
	if a == nil {
		return
	}
	u, err := url.Parse(a.BaseURL)
	if err != nil {
		return
	}
	if u.Scheme != "https" {
		_, _ = c.apiUpdate(id, func(x *HTTPAPI) { x.Pending = "" })
		return
	}
	ctx, cancel := context.WithTimeout(ctx, apiDialTimeout)
	defer cancel()
	raw, err := c.apiDial(ctx, "tcp", apiHostPort(u))
	var certs []*x509.Certificate
	if err == nil {
		tc := tls.Client(raw, &tls.Config{ServerName: u.Hostname(), InsecureSkipVerify: true, MinVersion: tls.VersionTLS12}) // read only; nothing is sent
		if err = tc.HandshakeContext(ctx); err == nil {
			certs = tc.ConnectionState().PeerCertificates
		}
		tc.Close()
	}
	if err == nil && len(certs) == 0 {
		err = errors.New("the server sent no certificate")
	}
	if err != nil {
		_, _ = c.apiUpdate(id, func(x *HTTPAPI) { x.Error = "could not read the certificate: " + explainErr(err) })
		return
	}
	fp := certFingerprint(certs[0].Raw)
	systemOK := false
	if a.CertPin == "" {
		inter := x509.NewCertPool()
		for _, ct := range certs[1:] {
			inter.AddCert(ct)
		}
		_, verr := certs[0].Verify(x509.VerifyOptions{DNSName: u.Hostname(), Intermediates: inter})
		systemOK = verr == nil
	}
	_, _ = c.apiUpdate(id, func(x *HTTPAPI) {
		x.Error = ""
		switch {
		case x.CertPin != "" && x.CertPin == fp, x.CertPin == "" && systemOK:
			x.Pending = ""
		default:
			x.Pending = fp
		}
	})
}

// apiCheckPath accepts a path below the base URL, with an optional query: no scheme or host, no . or .. parts (also
// %-encoded), nothing that could hide part of it on the card.
func apiCheckPath(p string) error {
	if p == "" || p[0] != '/' {
		return errors.New("the path must start with /, e.g. /repos/owner/name")
	}
	if strings.HasPrefix(p, "//") || strings.Contains(p, "://") {
		return errors.New("give only a path below the saved address, not a host")
	}
	if len([]rune(p)) > apiMaxPath {
		return fmt.Errorf("the path is longer than %d characters", apiMaxPath)
	}
	if strings.ContainsAny(p, "\\#") {
		return errors.New("the path may not contain \\ or #")
	}
	for _, r := range p {
		if unicode.IsControl(r) || unicode.Is(unicode.Cf, r) || unicode.IsSpace(r) {
			return errors.New("the path contains spaces, control or invisible characters; %-encode them")
		}
	}
	pathPart, _, _ := strings.Cut(p, "?")
	dec, err := url.PathUnescape(pathPart)
	if err != nil {
		return errors.New("the path has a broken %-escape")
	}
	for _, seg := range strings.Split(dec, "/") {
		if seg == "." || seg == ".." {
			return errors.New("the path may not contain . or .. parts")
		}
	}
	if strings.Contains(dec, "\\") {
		return errors.New("the path may not contain \\")
	}
	return nil
}

// apiURL joins the base URL and a checked path, and makes sure the result is still below the base.
func apiURL(base, p string) (*url.URL, error) {
	if err := apiCheckPath(p); err != nil {
		return nil, err
	}
	b, err := url.Parse(base)
	if err != nil {
		return nil, err
	}
	u, err := url.Parse(base + p)
	if err != nil {
		return nil, errors.New("the path cannot be read as part of a web address")
	}
	if u.Scheme != b.Scheme || u.Host != b.Host || u.User != nil || u.Fragment != "" ||
		!(u.EscapedPath() == b.EscapedPath() || strings.HasPrefix(u.EscapedPath(), strings.TrimRight(b.EscapedPath(), "/")+"/")) {
		return nil, errors.New("the path leaves the saved address")
	}
	return u, nil
}

// apiCheckText: text shown on the card may not hide anything (no invisible or direction-changing characters).
func apiCheckText(s string) error {
	for _, r := range s {
		switch {
		case r == '\n' || r == '\t' || r == '\r':
		case unicode.IsControl(r), unicode.Is(unicode.Cf, r), r == '\u2028', r == '\u2029':
			return errors.New("the request contains control or invisible characters")
		}
	}
	return nil
}

func apiCheckValue(v any) error {
	switch x := v.(type) {
	case string:
		return apiCheckText(x)
	case map[string]any:
		for k, e := range x {
			if err := apiCheckText(k); err != nil {
				return err
			}
			if err := apiCheckValue(e); err != nil {
				return err
			}
		}
	case []any:
		for _, e := range x {
			if err := apiCheckValue(e); err != nil {
				return err
			}
		}
	}
	return nil
}

type apiRequest struct {
	Method  string
	Path    string
	Body    any      // a JSON value, or nil
	Base64  []string // top-level fields of Body to base64-encode before sending
	Accept  string
	Timeout time.Duration
	Tail    bool // the end of a long reply is wanted: of one over apiMaxReply the last part is kept, not the first
}

func apiIsRead(m string) bool { return m == http.MethodGet || m == http.MethodHead }

// apiPrepare checks a request and returns the body to send and the text the card shows (before any encoding).
func apiPrepare(ar *apiRequest) (send []byte, shown string, err error) {
	ar.Method = strings.ToUpper(strings.TrimSpace(ar.Method))
	if ar.Method == "" {
		ar.Method = http.MethodGet
	}
	switch ar.Method {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete:
	default:
		return nil, "", errors.New("the method must be GET, HEAD, POST, PUT, PATCH or DELETE")
	}
	if err := apiCheckPath(ar.Path); err != nil {
		return nil, "", err
	}
	if ar.Accept != "" && (len(ar.Accept) > 200 || apiCheckText(ar.Accept) != nil || strings.ContainsAny(ar.Accept, "\r\n")) {
		return nil, "", errors.New("the accept value is not a media type")
	}
	if s, ok := ar.Body.(string); ok && strings.TrimSpace(s) == "" {
		ar.Body = nil // "" is what small models send for "no body"
	}
	if ar.Body == nil {
		if len(ar.Base64) > 0 {
			return nil, "", errors.New("encode_base64 names fields of a body, but there is no body")
		}
		return nil, "", nil
	}
	if apiIsRead(ar.Method) {
		return nil, "", errors.New("a GET or HEAD request has no body; put values in the path's query")
	}
	if s, ok := ar.Body.(string); ok { // a body given as a JSON string: read it
		var v any
		d := json.NewDecoder(strings.NewReader(s))
		d.UseNumber() // large integers stay exact
		if d.Decode(&v) != nil {
			return nil, "", errors.New("the body must be JSON")
		}
		ar.Body = v
	}
	if err := apiCheckValue(ar.Body); err != nil {
		return nil, "", err
	}
	pretty, err := apiMarshal(ar.Body, true)
	if err != nil {
		return nil, "", errors.New("the body cannot be written as JSON")
	}
	if len(pretty) > apiMaxBody {
		return nil, "", fmt.Errorf("the body is larger than %d KB; the person must be able to read all of it", apiMaxBody>>10)
	}
	shown = string(pretty)
	body := ar.Body
	if len(ar.Base64) > 0 {
		obj, ok := ar.Body.(map[string]any)
		if !ok {
			return nil, "", errors.New("encode_base64 needs a body that is a JSON object")
		}
		cp := make(map[string]any, len(obj))
		for k, v := range obj {
			cp[k] = v
		}
		for _, f := range ar.Base64 {
			s, ok := cp[f].(string)
			if !ok {
				return nil, "", fmt.Errorf("encode_base64: the body has no text field %q", f)
			}
			cp[f] = base64.StdEncoding.EncodeToString([]byte(s))
		}
		body = cp
		shown += "\n\nSent base64-encoded (shown above as text): " + strings.Join(ar.Base64, ", ")
	}
	send, err = apiMarshal(body, false)
	return send, shown, err
}

type apiResult struct {
	Status      int
	StatusText  string
	ContentType string
	Bytes       int
	Text        string // scrubbed; empty for a binary reply
	Binary      bool
	Location    string // a redirect that was not followed
	FinalHost   string // set when a read was redirected to another host
	Truncated   bool   // the reply was longer than apiMaxReply
	FromEnd     bool   // and what was kept is its end
	NoEnd       bool   // the end was wanted, but the reply is longer than apiMaxTail: what was kept is the last part read
	CutShort    bool   // the connection ended before the reply did
}

// apiNoReply is an error from the exchange itself: the connection failed, the time ran out or the reply could
// not be read. The request may have reached the server all the same, so for a write nobody may say (or log)
// that it was not sent.
type apiNoReply struct{ err error }

func (e *apiNoReply) Error() string { return e.err.Error() }
func (e *apiNoReply) Unwrap() error { return e.err }

// apiDo sends one checked request. An error means nothing usable came back; an HTTP error status is a result.
// An *apiNoReply error means the request may have been sent; every other error means it was not.
func (c *Controller) apiDo(ctx context.Context, a *HTTPAPI, ar *apiRequest) (*apiResult, error) {
	send, _, err := apiPrepare(ar)
	if err != nil {
		return nil, err
	}
	if a.Pending != "" {
		if a.CertPin != "" {
			return nil, errAPICert
		}
		return nil, errors.New("the server's certificate has not been trusted yet (Settings → Connections → HTTP APIs)")
	}
	u, err := apiURL(a.BaseURL, ar.Path)
	if err != nil {
		return nil, err
	}
	base, _ := url.Parse(a.BaseURL)
	header, scrub, err := c.apiSecrets(a)
	if err != nil {
		return nil, err
	}
	timeout := ar.Timeout
	if timeout <= 0 {
		timeout = apiDefaultTimeout
	}
	timeout = min(timeout, apiMaxTimeout)
	c.apis.mu.Lock()
	if c.apis.sem == nil {
		c.apis.sem = make(chan struct{}, apiMaxParallel)
	}
	sem := c.apis.sem
	c.apis.mu.Unlock()
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	var rd io.Reader
	if send != nil {
		rd = bytes.NewReader(send)
	}
	req, err := http.NewRequestWithContext(ctx, ar.Method, u.String(), rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set(a.HeaderName, header)
	req.Header.Set("User-Agent", apiUserAgent)
	if send != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	switch {
	case ar.Accept != "":
		req.Header.Set("Accept", ar.Accept)
	case a.Kind == apiKindGitHub:
		req.Header.Set("Accept", "application/vnd.github+json")
	}
	if a.Kind == apiKindGitHub {
		req.Header.Set("X-GitHub-Api-Version", "2022-11-28")
	}
	cl, hops := c.apiClient(a, base, header, apiIsRead(ar.Method), apiInternalHost(ctx, base.Hostname()))
	defer cl.CloseIdleConnections()
	resp, err := cl.Do(req)
	if err != nil {
		if errors.Is(err, errAPIRedirectAddr) {
			return nil, errAPIRedirectAddr
		}
		if errors.Is(err, errAPICert) || strings.Contains(err.Error(), errAPICert.Error()) {
			_, _ = c.apiUpdate(a.ID, func(x *HTTPAPI) { x.Error = "the certificate changed; check it again" })
			return nil, errAPICert
		}
		var ue *url.Error
		if errors.As(err, &ue) {
			err = ue.Err
		}
		hops.mu.Lock()
		reached := hops.reached
		hops.mu.Unlock()
		if !reached {
			return nil, errors.New(apiScrub(err.Error(), scrub)) // no connection, or a refused certificate: nothing was sent
		}
		return nil, &apiNoReply{errors.New(apiScrub(err.Error(), scrub))}
	}
	defer resp.Body.Close()
	tail := ar.Tail && !apiBinaryType(strings.ToLower(resp.Header.Get("Content-Type"))) // no need to fetch all of an image
	body, over, err := readAPIReply(resp.Body, tail)
	noEnd := errors.Is(err, errAPITail)
	if noEnd {
		err = nil
	}
	if err != nil && len(body) == 0 {
		return nil, &apiNoReply{fmt.Errorf("the API answered HTTP %d, but its reply could not be read: %s", resp.StatusCode, apiScrub(err.Error(), scrub))}
	}
	res := &apiResult{Status: resp.StatusCode, StatusText: http.StatusText(resp.StatusCode), ContentType: clipText(apiScrub(resp.Header.Get("Content-Type"), scrub), 200), Bytes: len(body), CutShort: err != nil}
	res.Truncated, res.FromEnd, res.NoEnd = over, over && tail, noEnd
	if res.Truncated || res.CutShort {
		body = body[:len(body)-halfRune(body)] // do not cut a character in half
	}
	if res.FromEnd { // and begin with a whole line, or at least a whole character
		if i := bytes.IndexByte(body[:min(len(body), 64<<10)], '\n'); i >= 0 {
			body = body[i+1:]
		}
		for i := 0; i < utf8.UTFMax && len(body) > 0 && !utf8.RuneStart(body[0]); i++ {
			body = body[1:]
		}
	}
	hops.mu.Lock()
	res.FinalHost = hops.offHost
	hops.mu.Unlock()
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		res.Location = apiScrub(resp.Header.Get("Location"), scrub)
	}
	if text, ok := apiText(res.ContentType, body); ok {
		res.Text = apiScrub(apiDecodeContent(res.ContentType, []byte(apiScrub(text, scrub))), scrub)
	} else if len(body) > 0 {
		res.Binary = true
	}
	return res, nil
}

// errAPITail: the reply went on after apiMaxTail bytes, so its end was not reached.
var errAPITail = errors.New("the reply is too long to read to its end")

// readAPIReply keeps at most apiMaxReply bytes of a reply: its beginning, or with tail its end, for which all of it goes
// by, up to apiMaxTail. over says that there was more.
func readAPIReply(r io.Reader, tail bool) (body []byte, over bool, err error) {
	if !tail {
		body, err = io.ReadAll(io.LimitReader(r, apiMaxReply+1))
		if len(body) > apiMaxReply {
			return body[:apiMaxReply], true, err
		}
		return body, false, err
	}
	buf := make([]byte, 64<<10)
	for read := 0; ; {
		n, rerr := r.Read(buf)
		body = append(body, buf[:n]...)
		if read += n; read > apiMaxTail && rerr == nil {
			rerr = errAPITail
		}
		if len(body) > 2*apiMaxReply {
			body, over = append(body[:0], body[len(body)-apiMaxReply:]...), true
		}
		if rerr != nil {
			if rerr != io.EOF {
				err = rerr
			}
			break
		}
	}
	if len(body) > apiMaxReply {
		body, over = body[len(body)-apiMaxReply:], true
	}
	return body, over, err
}

// apiText is a reply as text, in whatever encoding it came; false for what is none. "octet-stream" says nothing: it is
// what servers call a file whose kind they do not know, a log or a config file among them. One odd byte in a build log
// does not make it a program either.
func apiText(ct string, b []byte) (string, bool) {
	ct = strings.ToLower(ct)
	if apiBinaryType(ct) {
		return "", false
	}
	_, params, _ := mime.ParseMediaType(ct)
	s, _, ok := decodeText(b, params["charset"])
	if ok && strings.Count(s, "\uFFFD")*10 > len(b) {
		return "", false // called UTF-8 by the server, and it is not
	}
	return s, ok
}

// apiBinaryType: a content type (in small letters) that is never text.
func apiBinaryType(ct string) bool {
	return !strings.Contains(ct, "svg") && slices.ContainsFunc([]string{"zip", "x-tar", "image/", "audio/", "video/", "pdf", "x-msdownload"}, func(t string) bool { return strings.Contains(ct, t) })
}

// apiDecodeContent: Gitea's and GitHub's file contents come base64-encoded inside JSON. Small models cannot decode
// base64, so a text file is shown as text (the object's encoding says so). Anything else is left as it came.
func apiDecodeContent(ct string, b []byte) string {
	if !strings.Contains(strings.ToLower(ct), "json") || !bytes.Contains(b, []byte(`"base64"`)) {
		return string(b)
	}
	var v any
	d := json.NewDecoder(bytes.NewReader(b))
	d.UseNumber()                                            // large ids stay exact
	if d.Decode(&v) != nil || d.Decode(new(any)) != io.EOF { // one value and nothing after it, or it is shown as it came
		return string(b)
	}
	changed := false
	var walk func(any)
	walk = func(x any) {
		switch o := x.(type) {
		case map[string]any:
			if enc, _ := o["encoding"].(string); enc == "base64" {
				if s, ok := o["content"].(string); ok {
					if raw, err := base64.StdEncoding.DecodeString(strings.ReplaceAll(s, "\n", "")); err == nil {
						if text, was, ok := decodeText(raw, ""); ok {
							o["content"], o["encoding"] = text, "text (decoded from base64 by Outpost)"
							if was != "" {
								o["encoding"] = "text (decoded from base64 by Outpost; the file itself is in " + was + ")"
							}
							changed = true
						}
					}
				}
			}
			for _, e := range o {
				walk(e)
			}
		case []any:
			for _, e := range o {
				walk(e)
			}
		}
	}
	walk(v)
	if !changed {
		return string(b)
	}
	out, err := apiMarshal(v, true)
	if err != nil {
		return string(b)
	}
	return string(out)
}

// apiAuditText is the audit line of one request: method, API, path, outcome, and the body's length and fingerprint.
func apiAuditText(name, method, path, outcome string, shown string) string {
	if len(path) > 120 { // so that the outcome and the body's fingerprint still fit in auditDetailMax
		h := sha256.Sum256([]byte(path))
		path = fmt.Sprintf("%s (path %d chars, sha256 %s)", clipAudit(path, 120), len([]rune(path)), hex.EncodeToString(h[:8]))
	}
	t := fmt.Sprintf("%s %s %s (%s)", name, method, path, outcome)
	if shown != "" {
		h := sha256.Sum256([]byte(shown))
		t += fmt.Sprintf("; body %d chars, sha256 %s", len([]rune(shown)), hex.EncodeToString(h[:8]))
	}
	return t
}

// ---- routes (admins only, signed in: none is in the user route table, so scopeGate refuses everyone else) ----

func (c *Controller) apiRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/http-apis", c.authAdmin(c.handleListAPIs))
	mux.HandleFunc("POST /api/http-apis", c.authAdmin(c.handleAddAPI))
	mux.HandleFunc("POST /api/http-apis/{id}", c.authAdmin(c.handleEditAPI))
	mux.HandleFunc("POST /api/http-apis/{id}/check", c.authAdmin(c.handleCheckAPI))
	mux.HandleFunc("POST /api/http-apis/{id}/trust", c.authAdmin(c.handleTrustAPI))
	mux.HandleFunc("POST /api/http-apis/{id}/test", c.authAdmin(c.handleTestAPI))
	mux.HandleFunc("DELETE /api/http-apis/{id}", c.authAdmin(c.handleDeleteAPI))
}

func (c *Controller) handleListAPIs(w http.ResponseWriter, r *http.Request) {
	c.apis.mu.Lock()
	c.apiLoadLocked()
	out := make([]apiView, 0, len(c.apis.items))
	for _, a := range c.apis.items {
		out = append(out, apiViewOf(a))
	}
	c.apis.mu.Unlock()
	writeJSON(w, 200, out)
}

func (c *Controller) handleAddAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name       string `json:"name"`
		Kind       string `json:"kind"`
		URL        string `json:"url"`
		HeaderName string `json:"header_name"`
		Token      string `json:"token"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	bad := func(msg string) { writeJSON(w, 400, map[string]string{"error": msg}) }
	a := &HTTPAPI{ID: newID("api"), Name: strings.ToLower(strings.TrimSpace(req.Name)), Kind: req.Kind}
	switch a.Kind {
	case apiKindGitea, apiKindGitHub, apiKindProxmox, apiKindOther:
	default:
		bad("pick the kind of API")
		return
	}
	if !apiNameRe.MatchString(a.Name) {
		bad("the name must be one word of letters, digits, dots and dashes, such as gitea")
		return
	}
	base, err := apiCleanBase(a.Kind, req.URL)
	if err != nil {
		bad(err.Error())
		return
	}
	a.BaseURL = base
	hn, hv, err := apiHeaderFor(a.Kind, req.HeaderName, req.Token)
	if err != nil {
		bad(err.Error())
		return
	}
	a.HeaderName = hn
	if a.HeaderEnc, err = c.encrypt(hv); err == nil {
		a.TokenEnc, err = c.encrypt(strings.TrimSpace(req.Token))
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.apis.mu.Lock()
	c.apiLoadLocked()
	msg := ""
	if len(c.apis.items) >= maxHTTPAPIs {
		msg = fmt.Sprintf("at most %d APIs", maxHTTPAPIs)
	}
	for _, o := range c.apis.items {
		if o.Name == a.Name {
			msg = "there is already an API with that name"
		}
	}
	if msg == "" {
		c.apis.items = append(c.apis.items, a)
		err = c.apiSaveLocked()
	}
	c.apis.mu.Unlock()
	if msg != "" {
		bad(msg)
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "api.add", a.Name+" "+a.BaseURL)
	c.apiCheckCert(context.WithoutCancel(r.Context()), a.ID)
	c.writeAPI(w, a.ID)
}

func (c *Controller) handleEditAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Chat     *bool   `json:"chat"`
		AskReads *bool   `json:"ask_reads"`
		Token    *string `json:"token"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	cur := c.apiByID(r.PathValue("id"))
	if cur == nil {
		writeJSON(w, 404, map[string]string{"error": gone("API")})
		return
	}
	var hEnc, tEnc string
	if req.Token != nil {
		_, hv, err := apiHeaderFor(cur.Kind, cur.HeaderName, *req.Token)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		if hEnc, err = c.encrypt(hv); err == nil {
			tEnc, err = c.encrypt(strings.TrimSpace(*req.Token))
		}
		if err != nil {
			writeJSON(w, 500, map[string]string{"error": err.Error()})
			return
		}
	}
	a, err := c.apiUpdate(cur.ID, func(x *HTTPAPI) {
		if req.Chat != nil {
			x.NoChat = !*req.Chat
		}
		if req.AskReads != nil {
			x.AskReads = *req.AskReads
		}
		if hEnc != "" {
			x.HeaderEnc, x.TokenEnc, x.Tested, x.Error = hEnc, tEnc, time.Time{}, "" // what a test said was about the old one
		}
	})
	switch {
	case a == nil:
		writeJSON(w, 404, map[string]string{"error": gone("API")})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		what := a.Name
		if hEnc != "" {
			what += " (new token)"
		}
		c.audit(r, "api.edit", what)
		writeJSON(w, 200, apiViewOf(a))
	}
}

func (c *Controller) handleCheckAPI(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	if c.apiByID(id) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("API")})
		return
	}
	c.apiCheckCert(context.WithoutCancel(r.Context()), id) // a closed page is not the server's error
	c.writeAPI(w, id)
}

// writeAPI answers with an API as it is now; it may have been removed while its certificate was read.
func (c *Controller) writeAPI(w http.ResponseWriter, id string) {
	a := c.apiByID(id)
	if a == nil {
		writeJSON(w, 404, map[string]string{"error": gone("API")})
		return
	}
	writeJSON(w, 200, apiViewOf(a))
}

// handleTrustAPI pins the waiting certificate, but only if it is the one whose fingerprint the admin was shown.
func (c *Controller) handleTrustAPI(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Fingerprint string `json:"fingerprint"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	want := apiFPPlain(req.Fingerprint)
	ok := false
	a, err := c.apiUpdate(r.PathValue("id"), func(x *HTTPAPI) {
		if x.Pending != "" && x.Pending == want {
			x.CertPin, x.Pending, x.Error, ok = x.Pending, "", "", true
		}
	})
	switch {
	case a == nil:
		writeJSON(w, 404, map[string]string{"error": gone("API")})
	case !ok:
		writeJSON(w, 409, map[string]string{"error": "the server's certificate changed since it was shown; check it again"})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		c.audit(r, "api.trust", a.Name+" "+apiFPText(a.CertPin))
		writeJSON(w, 200, apiViewOf(a))
	}
}

// apiTestPath is a harmless read that needs the token.
func apiTestPath(kind string) string {
	switch kind {
	case apiKindGitea, apiKindGitHub:
		return "/user"
	case apiKindProxmox:
		return "/version"
	}
	return ""
}

func (c *Controller) handleTestAPI(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	a := c.apiByID(id)
	if a == nil {
		writeJSON(w, 404, map[string]string{"error": gone("API")})
		return
	}
	p := apiTestPath(a.Kind)
	var res *apiResult
	var err error
	ctx := context.WithoutCancel(r.Context()) // a closed page is not the server's error; the request has its own time limit
	if p != "" {
		res, err = c.apiDo(ctx, a, &apiRequest{Method: http.MethodGet, Path: p, Timeout: 20 * time.Second})
	} else {
		res, err = c.apiDo(ctx, a, &apiRequest{Method: http.MethodGet, Path: "/", Timeout: 20 * time.Second})
	}
	msg := ""
	switch {
	case err != nil:
		msg = err.Error()
	case p == "" && (res.Status == 400 || res.Status == 404 || res.Status == 405):
		// Most APIs have nothing at their own address.
		msg = fmt.Sprintf("the API answered, but has nothing at the address itself (HTTP %d), so the token could not be tried. Paths below it may still work", res.Status)
	case res.Status == 401 || res.Status == 403:
		msg = fmt.Sprintf("the API refused the token (HTTP %d)", res.Status)
	case res.Status < 200 || res.Status >= 300:
		msg = fmt.Sprintf("the API answered HTTP %d %s; is the address right?", res.Status, res.StatusText)
	}
	outcome := "ok"
	if msg != "" {
		outcome = clipText(msg, 120)
	}
	c.audit(r, "api.test", a.Name+": "+outcome)
	a, _ = c.apiUpdate(id, func(x *HTTPAPI) {
		x.Error = msg
		if msg == "" {
			x.Tested = time.Now()
		}
	})
	if a == nil {
		writeJSON(w, 404, map[string]string{"error": gone("API")})
		return
	}
	writeJSON(w, 200, apiViewOf(a))
}

func (c *Controller) handleDeleteAPI(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.apis.mu.Lock()
	c.apiLoadLocked()
	name := ""
	var err error
	for i, a := range c.apis.items {
		if a.ID == id {
			name = a.Name
			c.apis.items = append(c.apis.items[:i], c.apis.items[i+1:]...) // its token goes with it
			err = c.apiSaveLocked()
			break
		}
	}
	c.apis.mu.Unlock()
	switch {
	case name == "":
		writeJSON(w, 404, map[string]string{"error": gone("API")})
	case err != nil:
		writeJSON(w, 500, map[string]string{"error": err.Error()})
	default:
		c.audit(r, "api.delete", name)
		writeJSON(w, 200, map[string]bool{"ok": true})
	}
}
