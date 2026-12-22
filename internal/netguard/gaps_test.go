package netguard

import (
	"context"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"os/exec"
	"strings"
	"testing"
)

// Tests added after breaking this package on purpose (docs/roadmap/mutation-testing.md).

// Go counts an IPv4 address written as IPv6 as the same private address, but not the overlay range, and an
// address that reaches the outside must not slip through in that form either.
func TestAllowedAddressesWrittenAsIPv6(t *testing.T) {
	for s, want := range map[string]bool{"::ffff:100.64.0.1": true, "::ffff:8.8.8.8": false, "100.63.255.255": false, "100.128.0.0": false, "0.0.0.0": false, "::": false} {
		if got := Allowed(netip.MustParseAddr(s)); got != want {
			t.Errorf("%s: got %v want %v", s, got, want)
		}
	}
}

func TestDialTriesEveryLocalAddress(t *testing.T) {
	defer SetOn(false)
	ctx := context.Background()
	refused := errors.New("refused")
	var dialled []string
	ok := false
	d := DialContext(func(ctx context.Context, n, a string) (net.Conn, error) {
		dialled = append(dialled, a)
		if ok {
			c, _ := net.Pipe()
			return c, nil
		}
		return nil, refused
	})

	// Off: the name goes through untouched, whatever it is.
	if _, err := d(ctx, "tcp", "example.com:443"); err != refused || strings.Join(dialled, " ") != "example.com:443" {
		t.Errorf("off: %v, dialled %q", err, dialled)
	}
	SetOn(true)
	dialled = nil
	if _, err := d(ctx, "tcp", "no-port"); err == nil || len(dialled) != 0 {
		t.Errorf("an address without a port: %v, dialled %q", err, dialled)
	}
	// On: a name is looked up here and dialled by address, and a failure is reported as one.
	if c, err := d(ctx, "tcp", "localhost:80"); err != refused || c != nil {
		t.Errorf("nobody there: %v %v", c, err)
	}
	for _, a := range dialled {
		if ap, err := netip.ParseAddrPort(a); err != nil || !ap.Addr().Unmap().IsLoopback() || ap.Port() != 80 {
			t.Errorf("dialled %q", a)
		}
	}
	dialled, ok = nil, true
	if c, err := d(ctx, "tcp", "localhost:80"); err != nil || c == nil || len(dialled) != 1 {
		t.Errorf("the first address that answers is enough: %v, dialled %q", err, dialled)
	}
	// A look-up that fails is an error, not a way out (the stopped context keeps the network out of it).
	stopped, cancel := context.WithCancel(ctx)
	cancel()
	dialled = nil
	if _, err := d(stopped, "tcp", "nothing.invalid:80"); err == nil || errors.Is(err, ErrBlocked) || len(dialled) != 0 {
		t.Errorf("a look-up that fails: %v, dialled %q", err, dialled)
	}
}

// A proxy on the local network would carry a request outside, so it is not used while the mode is on.
func TestProxyOnlyWhileOff(t *testing.T) {
	old := http.DefaultTransport
	defer func() { http.DefaultTransport = old; SetOn(false) }()
	asked := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked++ }))
	defer proxy.Close()
	pu, _ := url.Parse(proxy.URL)
	tr := &http.Transport{Proxy: http.ProxyURL(pu)}
	http.DefaultTransport = tr
	Install()
	get := func() error {
		resp, err := http.Get("http://192.0.2.1:9/")
		if err == nil {
			resp.Body.Close()
		}
		return err
	}
	if err := get(); err != nil || asked != 1 {
		t.Errorf("off: %v, the proxy was asked %d times", err, asked)
	}
	SetOn(true)
	if err := get(); !errors.Is(err, ErrBlocked) || asked != 1 {
		t.Errorf("on: %v, the proxy was asked %d times", err, asked)
	}
	SetOn(false)
	http.DefaultTransport = &http.Transport{}
	Install() // no proxy at all
	if resp, err := http.Get(proxy.URL); err != nil {
		t.Errorf("without a proxy: %v", err)
	} else {
		resp.Body.Close()
	}
}

// OUTPOST_LOCAL_ONLY=1 is read when the program starts and nothing turns it off, so this runs in a second process.
func TestLocalOnlyFromTheEnvironment(t *testing.T) {
	if os.Getenv("NETGUARD_CHILD") != "" {
		before := On()
		SetOn(false)
		if !before || !On() {
			t.Fatalf("on at the start: %v, after SetOn(false): %v", before, On())
		}
		return
	}
	cmd := exec.Command(os.Args[0], "-test.run", "^TestLocalOnlyFromTheEnvironment$")
	cmd.Env = append(os.Environ(), "OUTPOST_LOCAL_ONLY=1", "NETGUARD_CHILD=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
}
