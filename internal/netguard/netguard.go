// Package netguard is Outpost's local-only mode: one switch that refuses every
// outbound connection to an address outside the local network. It wraps the
// process-wide http.DefaultTransport (every client built without its own
// Transport uses it) and offers DialContext and CheckHost for the few places
// that dial on their own or start a program that does.
package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"sync/atomic"
	"time"
)

var on atomic.Bool

// envOn is OUTPOST_LOCAL_ONLY=1: the mode stays on whatever the controller says.
var envOn = os.Getenv("OUTPOST_LOCAL_ONLY") == "1"

func init() {
	if envOn {
		on.Store(true)
	}
}

// SetOn turns local-only mode on or off; OUTPOST_LOCAL_ONLY=1 keeps it on.
func SetOn(v bool) { on.Store(v || envOn) }

// On reports whether local-only mode is on.
func On() bool { return on.Load() }

// ErrBlocked is wrapped by every refusal.
var ErrBlocked = errors.New("local-only mode is on")

func blocked(host string) error {
	return fmt.Errorf("%w: %s is outside your network (Settings → Security → Local-only mode)", ErrBlocked, host)
}

var cgnat = netip.MustParsePrefix("100.64.0.0/10") // Tailscale and other overlay networks

// Allowed reports whether an address counts as local: loopback, private
// (10/8, 172.16/12, 192.168/16, fc00::/7), link-local, or 100.64.0.0/10.
func Allowed(a netip.Addr) bool {
	a = a.Unmap()
	return a.IsLoopback() || a.IsPrivate() || a.IsLinkLocalUnicast() || cgnat.Contains(a)
}

// resolve returns the allowed addresses of host (an IP literal or a name).
func resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if a, err := netip.ParseAddr(host); err == nil {
		if Allowed(a) {
			return []netip.Addr{a}, nil
		}
		return nil, blocked(host)
	}
	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return nil, err
	}
	var ok []netip.Addr
	for _, a := range addrs {
		if Allowed(a) {
			ok = append(ok, a)
		}
	}
	if len(ok) == 0 {
		return nil, blocked(host)
	}
	return ok, nil
}

// CheckHost returns an error when local-only mode is on and host is outside the network.
func CheckHost(ctx context.Context, host string) error {
	if !On() {
		return nil
	}
	_, err := resolve(ctx, host)
	return err
}

type dialFunc func(ctx context.Context, network, addr string) (net.Conn, error)

// DialContext wraps next: while the mode is on it resolves the host itself and
// dials only local addresses, by IP, so a name cannot resolve differently later.
func DialContext(next dialFunc) dialFunc {
	return func(ctx context.Context, network, addr string) (net.Conn, error) {
		if !On() {
			return next(ctx, network, addr)
		}
		host, port, err := net.SplitHostPort(addr)
		if err != nil {
			return nil, err
		}
		ips, err := resolve(ctx, host)
		if err != nil {
			return nil, err
		}
		var last error
		for _, ip := range ips {
			c, err := next(ctx, network, net.JoinHostPort(ip.String(), port))
			if err == nil {
				return c, nil
			}
			last = err
		}
		return nil, last
	}
}

// Install replaces http.DefaultTransport with a guarded copy. Call it once at
// start-up, before any request. While the mode is on no proxy is used, so a
// proxy on the local network cannot carry a request out.
func Install() {
	base, ok := http.DefaultTransport.(*http.Transport)
	if !ok {
		return
	}
	t := base.Clone()
	d := &net.Dialer{Timeout: dialTimeout, KeepAlive: 30 * time.Second}
	t.TLSHandshakeTimeout = handshakeTimeout
	t.DialContext = DialContext(d.DialContext)
	t.OnProxyConnectResponse = proxyAnswer
	proxy := t.Proxy
	t.Proxy = func(r *http.Request) (*url.URL, error) {
		if On() || proxy == nil {
			return nil, nil
		}
		return proxy(r)
	}
	http.DefaultTransport = t
}
