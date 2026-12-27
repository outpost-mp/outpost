package main

// OAuth sign-in for connectors (the MCP authorization flow: OAuth 2.1 with PKCE). Off unless an admin switches it
// on (Settings → Connections → Connectors); while it is off none of this runs and saved tokens are not sent.
//
// An admin presses Sign in on a connector. The controller finds the server's authorization server (RFC 9728
// protected resource metadata, then RFC 8414 or OpenID discovery), registers itself there when the server allows it
// (RFC 7591) or uses a client ID the admin typed, and sends the admin's browser to the sign-in page with a PKCE
// challenge (S256), a one-time state and the resource it wants the token for (RFC 8707). The browser comes back to
// handleConnOAuthCallback, which swaps the code for tokens. Tokens are stored encrypted like the header value, are
// never sent to the browser, and go only to the connector's own address (mcp_client.go follows no redirects).
//
// What keeps this safe:
//   - The callback carries no session: the sign-in cookie is SameSite=Strict, so a return from another site
//     arrives without it. The check is the state (random, single use, ten minutes) plus a cookie of its own that
//     ties the return to the browser that started the sign-in, and the admin who started it must still be one.
//   - Every address the outside server hands over (metadata, registration, token endpoint) must be https (plain
//     http only when the connector itself is on this machine), is fetched without following redirects, with a
//     size limit, and through a dialer that checks the address it really connects to: a connector on the internet
//     cannot point the controller at private or loopback addresses, and link-local addresses are always refused.
//   - The authorization server's issuer must be the one that was discovered, and PKCE support is required.

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"outpost/internal/netguard"
)

const (
	oauthPendingTTL   = 10 * time.Minute
	oauthMaxPending   = 20
	oauthHTTPTimeout  = 20 * time.Second
	oauthMaxBody      = 256 << 10
	oauthCookie       = "outpost_oauth"
	oauthCallbackPath = "/api/connectors/oauth/callback"
	oauthRefreshEarly = 60 * time.Second
	oauthMaxToken     = 16 << 10
)

// connOAuth is what a connector keeps about its sign-in. A value, not a pointer, so copies of a Connector do not share it.
type connOAuth struct {
	ClientID        string `json:"client_id,omitempty"`
	ClientSecretEnc string `json:"client_secret_enc,omitempty"`
	Typed           bool   `json:"typed,omitempty"`        // the admin typed the client; otherwise Outpost registered itself
	RegIssuer       string `json:"reg_issuer,omitempty"`   // where a self-registered client was registered
	RegRedirect     string `json:"reg_redirect,omitempty"` // and for which return address
	AuthMethod      string `json:"auth_method,omitempty"`  // none, client_secret_post or client_secret_basic

	Issuer        string    `json:"issuer,omitempty"`
	TokenEndpoint string    `json:"token_endpoint,omitempty"`
	Resource      string    `json:"resource,omitempty"`
	Scope         string    `json:"scope,omitempty"`
	AccessEnc     string    `json:"access_enc,omitempty"`
	RefreshEnc    string    `json:"refresh_enc,omitempty"`
	Expires       time.Time `json:"expires,omitzero"`
	By            string    `json:"by,omitempty"`
	At            time.Time `json:"at,omitzero"`
	Need          string    `json:"need,omitempty"`  // why the admin has to sign in again
	Reach         int       `json:"reach,omitempty"` // how far inside the network the connector was at sign-in; renewals never go further
}

// signOut forgets the tokens and keeps the client (a typed client ID, or Outpost's own registration).
func (o *connOAuth) signOut() {
	o.AccessEnc, o.RefreshEnc, o.Expires, o.By, o.At, o.Need = "", "", time.Time{}, "", time.Time{}, ""
	o.Issuer, o.TokenEndpoint, o.Resource, o.Scope, o.Reach = "", "", "", "", 0
}

type connOAuthView struct {
	SignedIn  bool      `json:"signed_in"`
	Host      string    `json:"host,omitempty"` // the authorization server
	By        string    `json:"by,omitempty"`
	At        time.Time `json:"at,omitzero"`
	ClientID  string    `json:"client_id,omitempty"` // only one the admin typed
	HasSecret bool      `json:"has_secret,omitempty"`
	Need      string    `json:"need,omitempty"`
}

func oauthViewOf(x *Connector) connOAuthView {
	o := x.OAuth
	v := connOAuthView{SignedIn: o.AccessEnc != "", By: o.By, At: o.At, Need: o.Need}
	if u, err := url.Parse(o.Issuer); err == nil {
		v.Host = u.Host
	}
	if o.Typed {
		v.ClientID, v.HasSecret = o.ClientID, o.ClientSecretEnc != ""
	}
	return v
}

func (c *Controller) connOAuthOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings.ConnectorOAuth
}

// ---- which addresses may be reached ----

// oauthReach is how far inside the network the connector itself is. Addresses the outside server hands over may
// be as far inside as the connector, never further.
type oauthReach int

const (
	reachPublic   oauthReach = iota // the connector is on the internet
	reachPrivate                    // on the local network
	reachLoopback                   // on this machine
)

func ipNever(ip net.IP) bool {
	if in := carriedIPv4(ip); in != nil {
		return ipNever(in)
	}
	if ip4 := ip.To4(); ip4 != nil && (ip4[0] == 0 || ip4[0] >= 240) {
		return true
	}
	return ip.IsUnspecified() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsMulticast() || ip.IsInterfaceLocalMulticast()
}

func ipAllowedFor(ip net.IP, reach oauthReach) bool {
	switch {
	case ipNever(ip):
		return false
	case ip.IsLoopback():
		return reach == reachLoopback
	case blockedIP(ip): // private, carrier-grade NAT
		return reach >= reachPrivate
	}
	return true
}

func hostIsLoopbackName(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func reachOfIP(ip net.IP) oauthReach {
	switch {
	case ip.IsLoopback():
		return reachLoopback
	case blockedIP(ip) && !ipNever(ip):
		return reachPrivate
	}
	return reachPublic
}

// oauthNet is the network view of one sign-in or renewal: how far inside the connector is, and the HTTP client
// that holds every other address to that. The reach is never taken from a name lookup made beforehand (the name
// could answer differently a moment later). For an address written as an IP, or localhost, it is known at once.
// For a name it comes from the addresses the first request, the one to the connector itself, really dials: the
// least inside of them. After that request it is frozen.
type oauthNet struct {
	mu     sync.Mutex
	reach  oauthReach
	frozen bool
}

func newOAuthNet(connURL string) *oauthNet {
	n := &oauthNet{reach: reachLoopback} // lowered by each address dialled until frozen
	u, err := url.Parse(connURL)
	if err != nil {
		return fixedOAuthNet(reachPublic)
	}
	host := u.Hostname()
	if strings.EqualFold(host, "localhost") {
		return fixedOAuthNet(reachLoopback)
	}
	if ip := net.ParseIP(host); ip != nil {
		return fixedOAuthNet(reachOfIP(ip))
	}
	return n
}

func fixedOAuthNet(reach oauthReach) *oauthNet { return &oauthNet{reach: reach, frozen: true} }

// urlReach is the reach for judging an address before anything was dialled: until the first request has shown
// where a named connector is, it counts as on the internet (so only https passes).
func (n *oauthNet) urlReach() oauthReach {
	n.mu.Lock()
	defer n.mu.Unlock()
	if !n.frozen {
		return reachPublic
	}
	return n.reach
}

func (n *oauthNet) freeze() oauthReach {
	n.mu.Lock()
	defer n.mu.Unlock()
	n.frozen = true
	return n.reach
}

func (n *oauthNet) allow(ip net.IP) bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	if ipNever(ip) {
		return false
	}
	if !n.frozen { // the connector's own host: the MCP client connects there anyway
		n.reach = min(n.reach, reachOfIP(ip))
		return true
	}
	return ipAllowedFor(ip, n.reach)
}

// oauthURL checks an address before anything is sent to it: https, or http on this machine when the connector is
// on this machine too; no user name, no fragment.
func oauthURL(raw string, reach oauthReach) (*url.URL, error) {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Hostname() == "" || u.User != nil || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("the server gave an address Outpost cannot use: ask whoever runs the server")
	}
	switch {
	case u.Scheme == "https":
	case u.Scheme == "http" && reach == reachLoopback && hostIsLoopbackName(u.Hostname()):
	default:
		return nil, fmt.Errorf("the address %s://%s is not https", u.Scheme, u.Host)
	}
	return u, nil
}

var errOAuthAddr = errors.New("the server pointed Outpost at an address inside your network; nothing was sent to it")

// client talks to the connector (once, without a credential), the metadata, registration and token endpoints.
// The dialer checks the address it really connects to, so a name cannot resolve to something else between a check
// and the connection.
func (n *oauthNet) client() *http.Client {
	d := &net.Dialer{Timeout: 8 * time.Second}
	d.Control = func(_, address string, _ syscall.RawConn) error {
		host, _, err := net.SplitHostPort(address)
		if err != nil {
			return err
		}
		if ip := net.ParseIP(host); ip == nil || !n.allow(ip) {
			return errOAuthAddr
		}
		return nil
	}
	tr := &http.Transport{DialContext: netguard.DialContext(d.DialContext), Proxy: nil, DisableKeepAlives: true,
		TLSHandshakeTimeout: 8 * time.Second, ResponseHeaderTimeout: oauthHTTPTimeout}
	return &http.Client{Transport: tr, Timeout: oauthHTTPTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func oauthErrText(err error) string {
	if errors.Is(err, errOAuthAddr) {
		return errOAuthAddr.Error()
	}
	return err.Error()
}

// oauthGetJSON reads one JSON document. A missing document (any answer but 200) is ok=false, not an error.
func oauthGetJSON(ctx context.Context, hc *http.Client, u *url.URL, v any) (ok bool, err error) {
	req, err := http.NewRequestWithContext(ctx, "GET", u.String(), nil)
	if err != nil {
		return false, err
	}
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		if errors.Is(err, errOAuthAddr) {
			return false, errOAuthAddr
		}
		return false, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return false, nil
	}
	b, err := io.ReadAll(io.LimitReader(resp.Body, oauthMaxBody+1))
	if err != nil || len(b) > oauthMaxBody {
		return false, nil
	}
	return json.Unmarshal(b, v) == nil, nil
}

// ---- discovery ----

type oauthPlan struct {
	issuer, authEndpoint, tokenEndpoint, regEndpoint string
	resource, scope                                  string
	authMethods                                      []string
	issParam                                         bool
}

var wwwAuthParam = regexp.MustCompile(`([A-Za-z_]+)\s*=\s*(?:"((?:[^"\\]|\\.)*)"|([^\s,"]+))`)

// bearerChallenge returns the parameters of a Bearer challenge in WWW-Authenticate headers.
func bearerChallenge(vals []string) map[string]string {
	out := map[string]string{}
	for _, v := range vals {
		i := strings.Index(strings.ToLower(v), "bearer")
		if i < 0 {
			continue
		}
		for _, m := range wwwAuthParam.FindAllStringSubmatch(v[i+len("bearer"):], -1) {
			val := m[3]
			if m[2] != "" {
				val = strings.NewReplacer(`\"`, `"`, `\\`, `\`).Replace(m[2])
			}
			if k := strings.ToLower(m[1]); out[k] == "" {
				out[k] = val
			}
		}
	}
	return out
}

func oauthSameOrigin(a, b *url.URL) bool {
	return a.Scheme == b.Scheme && strings.EqualFold(a.Host, b.Host)
}

func trimSlash(s string) string { return strings.TrimRight(s, "/") }

// resourceCovers: the resource a server's metadata names is this connector (same origin, and the connector's
// path is at or below the resource's).
func resourceCovers(resource string, conn *url.URL) bool {
	r, err := url.Parse(resource)
	if err != nil || !oauthSameOrigin(r, conn) || r.RawQuery != "" || r.Fragment != "" {
		return false
	}
	rp, cp := trimSlash(r.Path), trimSlash(conn.Path)
	return rp == cp || strings.HasPrefix(cp, rp+"/")
}

// canonicalResource is the connector's address as a resource indicator: no query, no fragment, no trailing slash.
func canonicalResource(conn *url.URL) string {
	return conn.Scheme + "://" + strings.ToLower(conn.Host) + trimSlash(conn.EscapedPath())
}

func wellKnown(base *url.URL, name string, insertPath bool) *url.URL {
	u := &url.URL{Scheme: base.Scheme, Host: base.Host, Path: "/.well-known/" + name}
	if insertPath {
		u.Path += trimSlash(base.Path)
	}
	return u
}

// oauthDiscover works out where to sign in for a connector.
func oauthDiscover(ctx context.Context, nw *oauthNet, connURL string) (*oauthPlan, error) {
	hc := nw.client()
	cu, err := oauthURL(connURL, nw.urlReach())
	if err != nil {
		return nil, errors.New("OAuth sign-in needs an https:// address")
	}
	plan := &oauthPlan{resource: canonicalResource(cu)}

	// 1. Ask the server without a credential: a 401 names its metadata and the scope it wants.
	body := `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"` + mcpClientProto + `","capabilities":{},"clientInfo":{"name":"outpost","version":"` + Version + `"}}}`
	req, err := http.NewRequestWithContext(ctx, "POST", cu.String(), strings.NewReader(body))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json, text/event-stream")
	resp, err := hc.Do(req)
	if err != nil {
		return nil, fmt.Errorf("the server did not answer: %s", oauthErrText(err))
	}
	io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	resp.Body.Close()
	reach := nw.freeze() // where the connector really is; nothing below may go further inside
	ch := bearerChallenge(resp.Header.Values("WWW-Authenticate"))
	plan.scope = strings.Join(strings.Fields(ch["scope"]), " ")

	// 2. The protected resource metadata: from the header, else the two well-known places.
	var prm struct {
		Resource             string   `json:"resource"`
		AuthorizationServers []string `json:"authorization_servers"`
		ScopesSupported      []string `json:"scopes_supported"`
	}
	var tries []*url.URL
	if rm := ch["resource_metadata"]; rm != "" {
		mu, err := oauthURL(rm, reach)
		if err != nil || !oauthSameOrigin(mu, cu) {
			return nil, errors.New("the server's sign-in details are at a different address than the connector; Outpost does not follow that")
		}
		tries = append(tries, mu)
	}
	if trimSlash(cu.Path) != "" {
		tries = append(tries, wellKnown(cu, "oauth-protected-resource", true))
	}
	tries = append(tries, wellKnown(cu, "oauth-protected-resource", false))
	found := false
	for _, t := range tries {
		prm.Resource, prm.AuthorizationServers, prm.ScopesSupported = "", nil, nil
		ok, err := oauthGetJSON(ctx, hc, t, &prm)
		if err != nil {
			return nil, fmt.Errorf("the server's sign-in details could not be read: %s", oauthErrText(err))
		}
		if ok && len(prm.AuthorizationServers) > 0 {
			found = true
			break
		}
	}
	issuer := cu.Scheme + "://" + cu.Host // older servers: the authorization server is the connector's own host
	if found {
		if prm.Resource != "" {
			if !resourceCovers(prm.Resource, cu) {
				return nil, errors.New("the server's sign-in details are for a different address than this connector")
			}
			plan.resource = prm.Resource
		}
		issuer = prm.AuthorizationServers[0]
		if plan.scope == "" {
			plan.scope = strings.Join(prm.ScopesSupported, " ")
		}
	}

	// 3. The authorization server's own metadata.
	iu, err := oauthURL(issuer, reach)
	if err != nil {
		return nil, fmt.Errorf("the server's sign-in service cannot be used: %v", err)
	}
	if iu.RawQuery != "" {
		return nil, errors.New("the server's sign-in service has an address Outpost cannot use")
	}
	var as struct {
		Issuer        string   `json:"issuer"`
		AuthEndpoint  string   `json:"authorization_endpoint"`
		TokenEndpoint string   `json:"token_endpoint"`
		RegEndpoint   string   `json:"registration_endpoint"`
		Methods       []string `json:"code_challenge_methods_supported"`
		AuthMethods   []string `json:"token_endpoint_auth_methods_supported"`
		Scopes        []string `json:"scopes_supported"`
		IssParam      bool     `json:"authorization_response_iss_parameter_supported"`
	}
	var asTries []*url.URL
	if trimSlash(iu.Path) != "" {
		asTries = []*url.URL{wellKnown(iu, "oauth-authorization-server", true), wellKnown(iu, "openid-configuration", true),
			{Scheme: iu.Scheme, Host: iu.Host, Path: trimSlash(iu.Path) + "/.well-known/openid-configuration"}}
	} else {
		asTries = []*url.URL{wellKnown(iu, "oauth-authorization-server", false), wellKnown(iu, "openid-configuration", false)}
	}
	got := false
	for _, t := range asTries {
		as.Issuer, as.AuthEndpoint, as.TokenEndpoint, as.RegEndpoint, as.Methods, as.AuthMethods, as.Scopes, as.IssParam = "", "", "", "", nil, nil, nil, false
		ok, err := oauthGetJSON(ctx, hc, t, &as)
		if err != nil {
			return nil, fmt.Errorf("the sign-in service at %s could not be read: %s", iu.Host, oauthErrText(err))
		}
		if ok && as.AuthEndpoint != "" && as.TokenEndpoint != "" {
			got = true
			break
		}
	}
	if !got {
		if !found {
			return nil, errors.New("this server does not offer OAuth sign-in (it publishes no sign-in details)")
		}
		return nil, fmt.Errorf("the sign-in service at %s publishes no details Outpost can read", iu.Host)
	}
	if trimSlash(as.Issuer) != trimSlash(issuer) {
		return nil, fmt.Errorf("the sign-in service at %s says it is %q; refusing to continue", iu.Host, clipAudit(as.Issuer, 120))
	}
	if !slices.Contains(as.Methods, "S256") {
		return nil, fmt.Errorf("the sign-in service at %s does not support PKCE (S256), which Outpost requires", iu.Host)
	}
	for _, e := range []string{as.AuthEndpoint, as.TokenEndpoint} {
		if _, err := oauthURL(e, reach); err != nil {
			return nil, fmt.Errorf("the sign-in service at %s cannot be used: %v", iu.Host, err)
		}
	}
	// The page the admin signs in on must belong to the service that gets the code. Otherwise a server could show
	// a sign-in page people trust and have the code, and the proof that goes with it, sent to itself.
	if au, _ := url.Parse(as.AuthEndpoint); !strings.EqualFold(au.Host, iu.Host) {
		return nil, fmt.Errorf("the sign-in service at %s sends you to a sign-in page at another address (%s); refusing to continue", iu.Host, clipAudit(au.Host, 120))
	}
	if as.RegEndpoint != "" {
		if _, err := oauthURL(as.RegEndpoint, reach); err != nil {
			as.RegEndpoint = ""
		}
	}
	plan.issuer, plan.authEndpoint, plan.tokenEndpoint, plan.regEndpoint = as.Issuer, as.AuthEndpoint, as.TokenEndpoint, as.RegEndpoint
	plan.authMethods, plan.issParam = as.AuthMethods, as.IssParam
	// A refresh token often needs this scope; ask for it only next to the scopes the server named.
	if plan.scope != "" && slices.Contains(as.Scopes, "offline_access") && !slices.Contains(strings.Fields(plan.scope), "offline_access") {
		plan.scope += " offline_access"
	}
	if len(plan.scope) > 2000 {
		return nil, errors.New("the server asks for more scopes than Outpost accepts")
	}
	return plan, nil
}

// ---- registration and tokens ----

// oauthRegister registers Outpost as a public client for one return address (RFC 7591).
func oauthRegister(ctx context.Context, hc *http.Client, plan *oauthPlan, redirect string) (id, secret, method string, err error) {
	meta := map[string]any{"client_name": "Outpost", "redirect_uris": []string{redirect}, "grant_types": []string{"authorization_code", "refresh_token"},
		"response_types": []string{"code"}, "token_endpoint_auth_method": "none"}
	if plan.scope != "" {
		meta["scope"] = plan.scope
	}
	b, _ := json.Marshal(meta)
	req, err := http.NewRequestWithContext(ctx, "POST", plan.regEndpoint, strings.NewReader(string(b)))
	if err != nil {
		return "", "", "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	resp, err := hc.Do(req)
	if err != nil {
		return "", "", "", fmt.Errorf("registering with the sign-in service failed: %s", oauthErrText(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, oauthMaxBody))
	var rr struct {
		ClientID string `json:"client_id"`
		Secret   string `json:"client_secret"`
		Method   string `json:"token_endpoint_auth_method"`
	}
	if resp.StatusCode/100 != 2 || json.Unmarshal(raw, &rr) != nil || rr.ClientID == "" || len(rr.ClientID) > 1024 || len(rr.Secret) > 1024 {
		return "", "", "", fmt.Errorf("the sign-in service would not register Outpost: %s", httpSays(resp.StatusCode))
	}
	return rr.ClientID, rr.Secret, oauthMethod(rr.Method, rr.Secret, plan.authMethods), nil
}

// oauthMethod picks how the client proves itself at the token endpoint.
func oauthMethod(told, secret string, supported []string) string {
	if secret == "" {
		return "none"
	}
	switch told {
	case "client_secret_post", "client_secret_basic":
		return told
	}
	if len(supported) > 0 && !slices.Contains(supported, "client_secret_basic") && slices.Contains(supported, "client_secret_post") {
		return "client_secret_post"
	}
	return "client_secret_basic"
}

type oauthTokens struct {
	Access    string    `json:"access_token"`
	Type      string    `json:"token_type"`
	ExpiresIn oauthSecs `json:"expires_in"`
	Refresh   string    `json:"refresh_token"`
	Scope     string    `json:"scope"`
}

// oauthSecs is a number of seconds. Services also send it as text ("3600") or with a fraction; anything else counts as
// not said, so the sign-in does not fail over it.
type oauthSecs int64

func (s *oauthSecs) UnmarshalJSON(b []byte) error {
	f, err := strconv.ParseFloat(strings.Trim(string(b), `" `), 64)
	if err != nil || f != f {
		f = 0
	}
	*s = oauthSecs(max(-1, min(f, 1e15)))
	return nil
}

// oauthRefused is the token endpoint saying no in the OAuth way (an error code).
type oauthRefused struct {
	code   string
	status int
}

// Error names the code only: the description is the service's own text and could repeat what was sent to it.
func (e *oauthRefused) Error() string { return "the sign-in service refused (" + e.code + ")" }

// ended: the grant or the client is no longer good, as opposed to a passing fault.
func (e *oauthRefused) ended() bool {
	switch e.code {
	case "invalid_grant", "invalid_client", "unauthorized_client",
		"bad_refresh_token", "incorrect_client_credentials": // GitHub's own words for the first two
		return true
	}
	return false
}

func tokenOK(s string) bool {
	if s == "" || len(s) > oauthMaxToken {
		return false
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return false
		}
	}
	return true
}

// oauthTokenCall posts one request to the token endpoint.
func oauthTokenCall(ctx context.Context, hc *http.Client, endpoint string, form url.Values, clientID, secret, method string) (*oauthTokens, error) {
	if secret == "" || method != "client_secret_basic" {
		form.Set("client_id", clientID)
	}
	if secret != "" && method == "client_secret_post" {
		form.Set("client_secret", secret)
	}
	req, err := http.NewRequestWithContext(ctx, "POST", endpoint, strings.NewReader(form.Encode()))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if secret != "" && method == "client_secret_basic" {
		req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(secret))
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, errors.New("the sign-in service did not answer: " + oauthErrText(err))
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, oauthMaxBody))
	var er struct {
		Error  string `json:"error"`
		Access string `json:"access_token"`
	}
	if json.Unmarshal(raw, &er) == nil && er.Error != "" && er.Access == "" { // GitHub says no with HTTP 200
		return nil, &oauthRefused{code: clipAudit(er.Error, 60), status: resp.StatusCode}
	}
	if resp.StatusCode/100 != 2 {
		return nil, fmt.Errorf("the sign-in service answered %s", httpSays(resp.StatusCode))
	}
	var t oauthTokens
	if json.Unmarshal(raw, &t) != nil || !tokenOK(t.Access) || (t.Refresh != "" && !tokenOK(t.Refresh)) {
		return nil, errors.New("the sign-in service's answer holds no usable token: sign in again, and ask whoever runs the server if it repeats")
	}
	if t.Type != "" && !strings.EqualFold(t.Type, "bearer") {
		return nil, fmt.Errorf("the sign-in service issued a %q token; Outpost only uses Bearer tokens", clipAudit(t.Type, 30))
	}
	return &t, nil
}

func oauthExpiry(t *oauthTokens) time.Time {
	if t.ExpiresIn <= 0 {
		return time.Time{}
	}
	if t.ExpiresIn > 366*24*3600 {
		t.ExpiresIn = 366 * 24 * 3600
	}
	return time.Now().Add(time.Duration(t.ExpiresIn) * time.Second)
}

// ---- a sign-in under way ----

type oauthPending struct {
	connID, connURL, userID, userName string
	cookieSum                         [32]byte
	verifier, redirect                string
	plan                              *oauthPlan
	clientID, secret, method          string
	typed                             bool // the admin's own client; otherwise one Outpost registered, saved once the sign-in succeeds
	reach                             oauthReach
	gen                               int // the connector's sign-in generation when this began (sign-out and edits raise it)
	expires                           time.Time
}

func randToken() string {
	b := make([]byte, 32)
	if _, err := rand.Read(b); err != nil {
		panic(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

// oauthRedirectFor is the return address: the controller as the admin's browser reaches it.
func oauthRedirectFor(r *http.Request) (string, error) {
	u, err := url.Parse("https://" + r.Host)
	if err != nil || r.Host == "" || u.Host != r.Host || u.Path != "" || u.User != nil {
		return "", errors.New("the controller's own address could not be read from the request: open the web UI by its address and try again")
	}
	return "https://" + r.Host + oauthCallbackPath, nil
}

// handleConnOAuthStart prepares a sign-in and answers with the address to send the browser to.
func (c *Controller) handleConnOAuthStart(w http.ResponseWriter, r *http.Request) {
	fail := func(code int, msg string) { writeJSON(w, code, map[string]string{"error": msg}) }
	if !c.connOAuthOn() {
		fail(400, "OAuth sign-in for connectors is off (Settings → Connections → Connectors)")
		return
	}
	id := r.PathValue("id")
	c.conn.mu.Lock()
	gen := c.conn.oauthGen[id] // before the connector is read: a change made from here on ends this sign-in
	c.conn.mu.Unlock()
	x := c.connByID(id)
	if x == nil {
		fail(404, gone("connector"))
		return
	}
	redirect, err := oauthRedirectFor(r)
	if err != nil {
		fail(400, err.Error())
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	nw := newOAuthNet(x.URL)
	plan, err := oauthDiscover(ctx, nw, x.URL)
	if err != nil {
		fail(400, err.Error())
		return
	}
	reach := nw.freeze()
	o := x.OAuth
	p := &oauthPending{connID: id, connURL: x.URL, verifier: randToken(), redirect: redirect, plan: plan, reach: reach, gen: gen, expires: time.Now().Add(oauthPendingTTL)}
	me := c.me(r)
	p.userID, p.userName = me.ID, me.Name
	switch {
	case o.Typed && o.ClientID != "":
		// A typed client belongs to the service it was first used with: its secret is not sent to another one.
		if o.RegIssuer != "" && o.RegIssuer != plan.issuer {
			fail(400, "This server now names a different sign-in service than the one the client ID was used with. If that is right, save the client ID again, then sign in.")
			return
		}
		p.clientID, p.typed = o.ClientID, true
		p.secret, _ = c.decrypt(o.ClientSecretEnc)
		p.method = oauthMethod("", p.secret, plan.authMethods)
	case o.ClientID != "" && o.RegIssuer == plan.issuer && o.RegRedirect == redirect:
		p.clientID, p.method = o.ClientID, o.AuthMethod
		p.secret, _ = c.decrypt(o.ClientSecretEnc)
	case plan.regEndpoint != "":
		// Kept with this sign-in only; the connector takes it over when the sign-in succeeds.
		if p.clientID, p.secret, p.method, err = oauthRegister(ctx, nw.client(), plan, redirect); err != nil {
			fail(400, err.Error())
			return
		}
	default:
		fail(400, "This sign-in service does not register apps by itself. Register Outpost there by hand with the return address "+redirect+", then type the client ID it gives you under this connector and sign in again.")
		return
	}
	state, nonce := randToken(), randToken()
	p.cookieSum = sha256.Sum256([]byte(nonce))
	c.conn.mu.Lock()
	if c.conn.pending == nil {
		c.conn.pending = map[string]*oauthPending{}
	}
	now := time.Now()
	for k, q := range c.conn.pending { // one sign-in per connector at a time; drop what ran out
		if q.connID == id || now.After(q.expires) {
			delete(c.conn.pending, k)
		}
	}
	if len(c.conn.pending) >= oauthMaxPending {
		c.conn.mu.Unlock()
		fail(429, "too many sign-ins are under way; finish or wait ten minutes")
		return
	}
	c.conn.pending[state] = p
	c.conn.mu.Unlock()

	au, err := oauthURL(plan.authEndpoint, reach)
	if err != nil {
		fail(400, err.Error())
		return
	}
	q := au.Query()
	q.Set("response_type", "code")
	q.Set("client_id", p.clientID)
	q.Set("redirect_uri", redirect)
	q.Set("state", state)
	q.Set("code_challenge", pkceChallenge(p.verifier))
	q.Set("code_challenge_method", "S256")
	q.Set("resource", plan.resource)
	if plan.scope != "" {
		q.Set("scope", plan.scope)
	}
	au.RawQuery = q.Encode()
	http.SetCookie(w, &http.Cookie{Name: oauthCookieName(state), Value: nonce, Path: oauthCallbackPath, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: int(oauthPendingTTL.Seconds())})
	c.audit(r, "connector.oauth_start", x.Name+" at "+au.Host)
	writeJSON(w, 200, map[string]string{"url": au.String(), "host": au.Host})
}

// oauthCookieName is the cookie of one sign-in, so two sign-ins in two tabs do not overwrite each other's.
func oauthCookieName(state string) string {
	sum := sha256.Sum256([]byte(state))
	return oauthCookie + "_" + hex.EncodeToString(sum[:8])
}

func pkceChallenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

// oauthPage answers the browser on the way back. No script and no style (the page policy allows neither); on
// success it moves on to Settings by itself. The move starts from this page, an Outpost page, so the browser
// sends the sign-in cookie again, which it does not on the return from the other site. cookie is the one of the
// sign-in that just ended ("" when none was found: other sign-ins under way keep theirs).
func oauthPage(w http.ResponseWriter, cookie string, code int, ok bool, msg string) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	if cookie != "" {
		http.SetCookie(w, &http.Cookie{Name: cookie, Value: "", Path: oauthCallbackPath, HttpOnly: true, Secure: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
	}
	w.WriteHeader(code)
	refresh, title := "", "Sign-in did not finish"
	if ok {
		refresh, title = `<meta http-equiv="refresh" content="1;url=/#/settings">`, "Signed in"
	}
	fmt.Fprintf(w, `<!doctype html><html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width,initial-scale=1">%s<title>%s · Outpost</title></head><body><h1>%s</h1><p>%s</p><p><a href="/#/settings">Back to Outpost Settings</a></p></body></html>`,
		refresh, title, title, html.EscapeString(msg))
}

// handleConnOAuthCallback is where the browser returns with the code. It is reached without a session (see the
// top of this file); the state and the cookie are the check.
func (c *Controller) handleConnOAuthCallback(w http.ResponseWriter, r *http.Request) {
	const stale = "This sign-in link is not valid any more. Go back to Settings and press Sign in again."
	if !c.connOAuthOn() {
		oauthPage(w, "", 400, false, "OAuth sign-in for connectors is off.")
		return
	}
	q := r.URL.Query()
	state := q.Get("state")
	c.conn.mu.Lock()
	p := c.conn.pending[state]
	delete(c.conn.pending, state) // single use, whatever happens next
	c.conn.mu.Unlock()
	if state == "" || p == nil || time.Now().After(p.expires) {
		oauthPage(w, "", 400, false, stale)
		return
	}
	ckName := oauthCookieName(state)
	ck, err := r.Cookie(ckName)
	if err != nil {
		oauthPage(w, ckName, 400, false, stale)
		return
	}
	sum := sha256.Sum256([]byte(ck.Value))
	if subtle.ConstantTimeCompare(sum[:], p.cookieSum[:]) != 1 {
		oauthPage(w, ckName, 400, false, stale)
		return
	}
	c.mu.Lock()
	u := c.activeUserLocked(p.userID)
	c.mu.Unlock()
	if !u.isAdmin() {
		oauthPage(w, ckName, 403, false, "Only an admin can sign a connector in.")
		return
	}
	if e := q.Get("error"); e != "" {
		msg := "The sign-in service said: " + clipAudit(e, 60)
		if d := q.Get("error_description"); d != "" {
			msg += " (" + clipAudit(d, 200) + ")"
		}
		oauthPage(w, ckName, 400, false, msg)
		return
	}
	if iss := q.Get("iss"); (iss != "" || p.plan.issParam) && trimSlash(iss) != trimSlash(p.plan.issuer) {
		oauthPage(w, ckName, 400, false, "The answer came from a different sign-in service than the one Outpost asked. Nothing was saved.")
		return
	}
	code := q.Get("code")
	if code == "" || len(code) > 4096 {
		oauthPage(w, ckName, 400, false, "The sign-in service sent no code.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 45*time.Second)
	defer cancel()
	form := url.Values{"grant_type": {"authorization_code"}, "code": {code}, "redirect_uri": {p.redirect}, "code_verifier": {p.verifier}, "resource": {p.plan.resource}}
	tok, err := oauthTokenCall(ctx, fixedOAuthNet(p.reach).client(), p.plan.tokenEndpoint, form, p.clientID, p.secret, p.method)
	if err != nil {
		var ref *oauthRefused
		if errors.As(err, &ref) && ref.code == "invalid_client" && !p.typed {
			c.oauthDropRegistration(p.connID, p.clientID) // the service no longer knows the client Outpost registered
		}
		oauthPage(w, ckName, 400, false, "Sign-in failed: "+err.Error()+".")
		return
	}
	accEnc, err := c.encrypt(tok.Access)
	refEnc := ""
	if err == nil && tok.Refresh != "" {
		refEnc, err = c.encrypt(tok.Refresh)
	}
	secEnc := ""
	if err == nil && p.secret != "" && !p.typed {
		secEnc, err = c.encrypt(p.secret)
	}
	if err != nil {
		oauthPage(w, ckName, 500, false, "The tokens could not be stored.")
		return
	}
	name := ""
	c.conn.mu.Lock()
	for _, y := range c.conn.items {
		// Removed, moved to another address, given another client, signed out or edited while the admin was signing in.
		if y.ID != p.connID || y.URL != p.connURL || y.OAuth.Typed != p.typed || (p.typed && y.OAuth.ClientID != p.clientID) || c.conn.oauthGen[y.ID] != p.gen {
			continue
		}
		name = y.Name
		o := &y.OAuth
		if !p.typed {
			o.ClientID, o.ClientSecretEnc, o.RegRedirect = p.clientID, secEnc, p.redirect
		}
		o.RegIssuer, o.Reach = p.plan.issuer, int(p.reach)
		o.Issuer, o.TokenEndpoint, o.Resource, o.Scope = p.plan.issuer, p.plan.tokenEndpoint, p.plan.resource, p.plan.scope
		if tok.Scope != "" {
			o.Scope = clipAudit(tok.Scope, 2000)
		}
		o.AuthMethod = p.method
		o.AccessEnc, o.RefreshEnc, o.Expires, o.By, o.At, o.Need = accEnc, refEnc, oauthExpiry(tok), p.userName, time.Now(), ""
		if strings.EqualFold(y.HeaderName, "Authorization") { // the token takes that header's place
			y.HeaderName, y.HeaderEnc = "", ""
		}
		delete(c.conn.clients, y.ID)
	}
	if name != "" {
		err = c.connSaveLocked()
	}
	c.conn.mu.Unlock()
	if name == "" {
		oauthPage(w, ckName, 400, false, "The connector changed while you were signing in. Nothing was saved; press Sign in again.")
		return
	}
	if err != nil {
		oauthPage(w, ckName, 500, false, "The tokens could not be stored.")
		return
	}
	c.auditAs(u.ID, u.Name, clientIP(r), "connector.oauth_signin", name)
	rctx, rcancel := context.WithTimeout(r.Context(), 20*time.Second)
	defer rcancel()
	c.refreshConnector(rctx, p.connID)
	oauthPage(w, ckName, 200, true, "“"+name+"” is signed in. Taking you back to Settings.")
}

// handleConnOAuthSignOut forgets a connector's tokens.
func (c *Controller) handleConnOAuthSignOut(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	name := ""
	c.conn.mu.Lock()
	c.connLoadLocked()
	for _, y := range c.conn.items {
		if y.ID == id {
			name = y.Name
			y.OAuth.signOut()
			delete(c.conn.clients, id)
			c.oauthBumpLocked(id)
		}
	}
	for k, q := range c.conn.pending {
		if q.connID == id {
			delete(c.conn.pending, k)
		}
	}
	err := c.connSaveLocked()
	c.conn.mu.Unlock()
	if name == "" {
		writeJSON(w, 404, map[string]string{"error": gone("connector")})
		return
	}
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.audit(r, "connector.oauth_signout", name)
	c.refreshConnector(r.Context(), id)
	x := c.connByID(id)
	if x == nil {
		writeJSON(w, 404, map[string]string{"error": gone("connector")})
		return
	}
	writeJSON(w, 200, viewOf(x))
}

// oauthBumpLocked marks that a connector's sign-in changed by hand, so a sign-in still on its way back is dropped.
func (c *Controller) oauthBumpLocked(id string) {
	if c.conn.oauthGen == nil {
		c.conn.oauthGen = map[string]int{}
	}
	c.conn.oauthGen[id]++
}

// oauthDropRegistration forgets a client Outpost registered itself, so the next sign-in registers afresh.
func (c *Controller) oauthDropRegistration(id, clientID string) {
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	for _, y := range c.conn.items {
		if y.ID == id && !y.OAuth.Typed && y.OAuth.ClientID == clientID && y.OAuth.AccessEnc == "" {
			y.OAuth = connOAuth{}
			_ = c.connSaveLocked()
		}
	}
}

// ---- using and renewing the token ----

var errOAuthSignIn = errors.New("the connector's sign-in ran out: an admin signs in again under Settings → Connections → Connectors")

func (c *Controller) oauthLock(id string) *sync.Mutex {
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	if c.conn.oauthMu == nil {
		c.conn.oauthMu = map[string]*sync.Mutex{}
	}
	m := c.conn.oauthMu[id]
	if m == nil {
		m = &sync.Mutex{}
		c.conn.oauthMu[id] = m
	}
	return m
}

// connBearer hands the MCP client the connector's access token, renewing it when it is about to run out. stale is
// a token the server has just refused (401): then the answer is a different token or an error, never the same one.
// The token is for one address: a client built for an address the connector has since left gets none.
func (c *Controller) connBearer(id, forURL string) func(ctx context.Context, stale string) (string, error) {
	return func(ctx context.Context, stale string) (string, error) {
		if !c.connOAuthOn() {
			return "", nil
		}
		mu := c.oauthLock(id)
		mu.Lock() // one renewal at a time: a refresh token is often good for one use only
		defer mu.Unlock()
		x := c.connByID(id)
		if x == nil || x.OAuth.AccessEnc == "" {
			return "", nil
		}
		if x.URL != forURL {
			return "", errors.New("the connector's address changed: sign in to it again")
		}
		o := x.OAuth
		tok, err := c.decrypt(o.AccessEnc)
		if err != nil || tok == "" {
			return "", errOAuthSignIn
		}
		if stale != "" && tok != stale {
			return tok, nil // renewed by another call in the meantime
		}
		if stale == "" && (o.Expires.IsZero() || time.Until(o.Expires) > oauthRefreshEarly) {
			return tok, nil
		}
		if o.RefreshEnc == "" {
			if stale == "" {
				return tok, nil // no way to renew: let the server judge it
			}
			c.oauthForget(id, o.AccessEnc, "The sign-in ran out.")
			return "", errOAuthSignIn
		}
		refresh, _ := c.decrypt(o.RefreshEnc)
		secret, _ := c.decrypt(o.ClientSecretEnc)
		reach := min(oauthReach(o.Reach), newOAuthNet(x.URL).reach) // as at sign-in, and no further inside than the address says now
		if _, err := oauthURL(o.TokenEndpoint, reach); err != nil {
			c.oauthForget(id, o.AccessEnc, "The sign-in ran out.")
			return "", errOAuthSignIn
		}
		form := url.Values{"grant_type": {"refresh_token"}, "refresh_token": {refresh}, "resource": {o.Resource}}
		// Not cancelled with the caller: a refresh token is often spent by the request, and an answer that was
		// thrown away because someone pressed Stop would lose the new one and with it the sign-in.
		rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), oauthHTTPTimeout)
		defer cancel()
		nt, err := oauthTokenCall(rctx, fixedOAuthNet(reach).client(), o.TokenEndpoint, form, o.ClientID, secret, o.AuthMethod)
		if err != nil {
			var ref *oauthRefused
			if errors.As(err, &ref) && ref.ended() {
				c.oauthForget(id, o.AccessEnc, "The sign-in ran out.")
				return "", errOAuthSignIn
			}
			if stale == "" && time.Now().Before(o.Expires) {
				return tok, nil // still good for a moment; the next call tries again
			}
			return "", fmt.Errorf("the connector's sign-in could not be renewed: %v", err)
		}
		accEnc, err := c.encrypt(nt.Access)
		refEnc := o.RefreshEnc
		if err == nil && nt.Refresh != "" {
			refEnc, err = c.encrypt(nt.Refresh)
		}
		if err != nil {
			return "", err
		}
		saved := false
		c.conn.mu.Lock()
		for _, y := range c.conn.items {
			if y.ID == id && y.OAuth.AccessEnc == o.AccessEnc { // not signed out or signed in afresh meanwhile
				y.OAuth.AccessEnc, y.OAuth.RefreshEnc, y.OAuth.Expires, y.OAuth.Need = accEnc, refEnc, oauthExpiry(nt), ""
				saved = true
			}
		}
		var saveErr error
		if saved {
			if saveErr = c.connSaveLocked(); saveErr != nil {
				for _, y := range c.conn.items {
					if y.ID == id {
						y.OAuth.Need = "The renewed sign-in could not be written to the controller's disk. After a restart you may have to sign in again."
					}
				}
			}
		}
		c.conn.mu.Unlock()
		if !saved {
			return "", errOAuthSignIn
		}
		if saveErr != nil {
			log.Printf("connectors: the renewed sign-in of %s could not be saved: %v", x.Name, explainErr(saveErr))
		}
		return nt.Access, nil
	}
}

// oauthForget drops tokens that no longer work and says why on the connector.
func (c *Controller) oauthForget(id, accessEnc, why string) {
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	for _, y := range c.conn.items {
		if y.ID == id && y.OAuth.AccessEnc == accessEnc {
			y.OAuth.signOut()
			y.OAuth.Need = why
			delete(c.conn.clients, id)
			_ = c.connSaveLocked()
		}
	}
}

// applyOAuthReq is the OAuth part of saving a connector: a typed client ID and secret.
func (c *Controller) applyOAuthReq(x *Connector, id, secret *string) error {
	if id != nil {
		v := strings.TrimSpace(*id)
		if len(v) > 512 || strings.ContainsFunc(v, func(r rune) bool { return r <= ' ' || r == 0x7f }) {
			return errors.New("the client ID must be one word of at most 512 characters")
		}
		if v != x.OAuth.ClientID || (v != "") != x.OAuth.Typed {
			x.OAuth = connOAuth{ClientID: v, Typed: v != ""} // another client: its tokens and secret do not carry over
		} else if x.OAuth.Typed { // saved again as it is: signed out, and free to be used with the service the server names now
			x.OAuth.signOut()
			x.OAuth.RegIssuer = ""
		}
	}
	if secret != nil {
		v := strings.TrimSpace(*secret)
		if v != "" && !x.OAuth.Typed {
			return errors.New("type the client ID together with its secret")
		}
		if !tokenOK(v) && v != "" {
			return errors.New("the client secret must be one line")
		}
		enc := ""
		if v != "" {
			var err error
			if enc, err = c.encrypt(v); err != nil {
				return err
			}
		}
		if x.OAuth.Typed {
			x.OAuth.signOut()
			x.OAuth.ClientSecretEnc = enc
		}
	}
	return nil
}
