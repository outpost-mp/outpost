package netguard

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"syscall"
	"testing"
	"time"
)

func TestUnreachable(t *testing.T) {
	wrap := func(err error) error {
		return fmt.Errorf("looking up: %w", &url.Error{Op: "Get", URL: "https://example.com", Err: err})
	}
	dial := func(err error) error { return &net.OpError{Op: "dial", Net: "tcp", Err: err} }
	for _, c := range []struct {
		name string
		err  error
		want bool
	}{
		{"nothing wrong", nil, false},
		{"name not known", wrap(dial(&net.DNSError{Err: "no such host", Name: "example.com", IsNotFound: true})), true},
		{"name server silent", wrap(&net.DNSError{Err: "i/o timeout", IsTimeout: true}), true},
		{"refused", wrap(dial(syscall.ECONNREFUSED)), true},
		{"no route", wrap(dial(syscall.ENETUNREACH)), true},
		{"proxy refused", wrap(&net.OpError{Op: "proxyconnect", Net: "tcp", Err: dial(syscall.ECONNREFUSED)}), true},
		{"deadline", wrap(context.DeadlineExceeded), true},
		{"cancelled", wrap(context.Canceled), false},
		{"local-only mode", wrap(ErrBlocked), false},
		{"a dialer's own refusal", wrap(dial(errors.New("internal address"))), false},
		{"connection lost on the way", wrap(&net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}), false},
		{"an answer", errors.New("503 Service Unavailable"), false},
	} {
		if got := Unreachable(c.err); got != c.want {
			t.Errorf("%s: %v, want %v (%v)", c.name, got, c.want, c.err)
		}
	}
}

// What Go's client really returns, not only what the table above assumes.
func TestUnreachableRealErrors(t *testing.T) {
	block := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { <-block }))
	defer srv.Close()
	defer close(block)
	if _, err := (&http.Client{Timeout: 50 * time.Millisecond}).Get(srv.URL); !Unreachable(err) {
		t.Errorf("a server that never answers: %v", err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", srv.URL, nil)
	if _, err := http.DefaultClient.Do(req); err == nil || Unreachable(err) {
		t.Errorf("a cancelled request: %v", err)
	}
	gone := httptest.NewServer(nil)
	gone.Close()
	if _, err := http.Get(gone.URL); !Unreachable(err) {
		t.Errorf("a closed port: %v", err)
	}
}

// A proxy that is up while its own connection is down answers CONNECT with a gateway error; one that forbids a site answers 403.
func TestUnreachableThroughAProxy(t *testing.T) {
	for code, want := range map[int]bool{502: true, 503: true, 504: true, 403: false, 407: false} {
		proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(code) }))
		pu, _ := url.Parse(proxy.URL)
		client := &http.Client{Transport: &http.Transport{Proxy: http.ProxyURL(pu), OnProxyConnectResponse: proxyAnswer}}
		_, err := client.Get("https://example.invalid/")
		if err == nil || Unreachable(err) != want || NeverSent(err) != want {
			t.Errorf("%d: %v", code, err)
		}
		proxy.Close()
	}
}

func TestNeverSent(t *testing.T) {
	if NeverSent(context.DeadlineExceeded) || NeverSent(nil) || NeverSent(errors.New("dial")) {
		t.Error("after a time-out the request may have arrived")
	}
	if !NeverSent(fmt.Errorf("x: %w", &net.OpError{Op: "dial", Err: syscall.ECONNREFUSED})) || !NeverSent(&net.DNSError{}) {
		t.Error("no connection came up")
	}
	quiet, err := net.Listen("tcp", "127.0.0.1:0") // takes the connection, never speaks TLS
	if err != nil {
		t.Fatal(err)
	}
	defer quiet.Close()
	client := &http.Client{Transport: &http.Transport{TLSHandshakeTimeout: 50 * time.Millisecond}}
	if _, err := client.Get("https://" + quiet.Addr().String()); !NeverSent(err) {
		t.Errorf("no TLS: %v", err)
	}
}
