package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"strings"
	"syscall"
	"time"
)

// Time limits of every connection made through the default transport. A connection that is going to work is up in well
// under a second; without the internet each one costs this long when packets are dropped rather than refused.
const (
	dialTimeout      = 10 * time.Second // the name look-up and the TCP connection together
	handshakeTimeout = 10 * time.Second
)

// errProxyGate is a proxy's answer that it could not get to the server.
var errProxyGate = errors.New("the proxy could not reach the server")

// proxyAnswer is the default transport's OnProxyConnectResponse: without it Go's error for a proxy whose own
// connection is down holds nothing to tell it by.
func proxyAnswer(_ context.Context, _ *url.URL, _ *http.Request, res *http.Response) error {
	switch res.StatusCode {
	case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return fmt.Errorf("%w (%s)", errProxyGate, res.Status)
	}
	return nil
}

// NeverSent reports whether err means that the request cannot have arrived: no connection came up. It is the narrower
// Unreachable, for what must not be done twice, such as a message.
func NeverSent(err error) bool {
	if !Unreachable(err) {
		return false
	}
	var dns *net.DNSError
	var op *net.OpError
	return errors.Is(err, errProxyGate) || errors.As(err, &dns) || strings.Contains(err.Error(), "TLS handshake timeout") ||
		errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect")
}

// Unreachable reports whether err means that the other side was not reached or never answered: its name could not be
// looked up, nothing took the connection, or no answer came in time. An answer of any kind (an HTTP error too), a
// request that was cancelled, and a refusal by local-only mode are not that.
func Unreachable(err error) bool {
	if err == nil || errors.Is(err, context.Canceled) || errors.Is(err, ErrBlocked) {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) || errors.Is(err, errProxyGate) {
		return true
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	var op *net.OpError
	if errors.As(err, &op) && (op.Op == "dial" || op.Op == "proxyconnect") {
		var no syscall.Errno // anything else is a dialer's own refusal, such as web look-ups of internal addresses
		return errors.As(op.Err, &no)
	}
	return false
}
