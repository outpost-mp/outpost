package main

import (
	"net"
	"strconv"
	"strings"
	"sync/atomic"
)

// Behind a reverse proxy every request arrives from the proxy's address, so the sign-in lockout would
// treat everyone as one client. Settings → Security and tokens can name the proxies to trust (addresses or CIDR
// ranges); a request from one of them is attributed to the address the proxy reports in X-Forwarded-For.
// With the list empty (the default) the header is ignored, so nobody can fake an address.

var trustedProxies atomic.Pointer[[]*net.IPNet]

// parseProxyList reads addresses and CIDR ranges separated by commas, spaces or new lines; entries that
// are neither are left out of kept and named in bad.
func parseProxyList(s string) (nets []*net.IPNet, kept, bad []string) {
	for _, f := range strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\n' || r == '\t' || r == ';' }) {
		if !strings.Contains(f, "/") {
			ip := net.ParseIP(f)
			if ip == nil {
				bad = append(bad, f)
				continue
			}
			bits := 128
			if ip.To4() != nil {
				bits = 32
			}
			f += "/" + strconv.Itoa(bits)
		}
		if _, n, err := net.ParseCIDR(f); err == nil {
			nets = append(nets, n)
			kept = append(kept, f)
		} else {
			bad = append(bad, f)
		}
	}
	return nets, kept, bad
}

// setTrustedProxies installs the list from settings and returns it cleaned up, one entry per line.
func setTrustedProxies(s string) string {
	nets, kept, _ := parseProxyList(s)
	trustedProxies.Store(&nets)
	return strings.Join(kept, "\n")
}

func isTrustedProxy(ip net.IP) bool {
	p := trustedProxies.Load()
	if p == nil {
		return false
	}
	for _, n := range *p {
		if n.Contains(ip) {
			return true
		}
	}
	return false
}

// forwardedClient is the client address for a request from peer: peer itself unless it is a trusted proxy,
// then the right-most X-Forwarded-For entry that is not itself a trusted proxy (entries further left can be
// written by the client). An unreadable header falls back to the peer.
func forwardedClient(peer, xff string) string {
	pip := net.ParseIP(peer)
	if pip == nil || xff == "" || !isTrustedProxy(pip) {
		return peer
	}
	parts := strings.Split(xff, ",")
	for i := len(parts) - 1; i >= 0; i-- {
		ip := net.ParseIP(strings.TrimSpace(parts[i]))
		if ip == nil {
			return peer
		}
		if !isTrustedProxy(ip) {
			return ip.String()
		}
	}
	return peer
}
