package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"testing"
)

func TestAllowed(t *testing.T) {
	for s, want := range map[string]bool{
		"127.0.0.1": true, "10.1.2.3": true, "172.16.0.1": true, "192.168.1.5": true, "100.100.1.1": true,
		"169.254.1.1": true, "::1": true, "fd00::1": true, "fe80::1": true, "::ffff:192.168.0.1": true,
		"8.8.8.8": false, "192.0.2.10": false, "2001:4860::8888": false, "172.32.0.1": false,
	} {
		if got := Allowed(netip.MustParseAddr(s)); got != want {
			t.Errorf("%s: got %v want %v", s, got, want)
		}
	}
}

func TestDialAndCheck(t *testing.T) {
	defer SetOn(false)
	ctx := context.Background()
	SetOn(true)
	if err := CheckHost(ctx, "8.8.8.8"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("public IP not blocked: %v", err)
	}
	if err := CheckHost(ctx, "localhost"); err != nil {
		t.Fatalf("localhost blocked: %v", err)
	}
	called := false
	d := DialContext(func(ctx context.Context, n, a string) (net.Conn, error) { called = true; return nil, errors.New("x") })
	if _, err := d(ctx, "tcp", "1.1.1.1:443"); !errors.Is(err, ErrBlocked) || called {
		t.Fatalf("dial to public IP went through: %v %v", err, called)
	}
	SetOn(false)
	if err := CheckHost(ctx, "8.8.8.8"); err != nil {
		t.Fatalf("off but blocked: %v", err)
	}
}

func TestInstalledTransport(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old; SetOn(false) }()
	Install()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	SetOn(true)
	if _, err := http.Get(srv.URL); err != nil { // loopback stays allowed
		t.Fatalf("loopback refused: %v", err)
	}
	if _, err := http.Get("http://192.0.2.1:9/"); !errors.Is(err, ErrBlocked) {
		t.Fatalf("public address not refused: %v", err)
	}
}
