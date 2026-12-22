package gate

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"slices"
	"strings"
	"testing"
	"time"

	"outpost/internal/netguard"
)

func ip(s string) netip.Addr { return netip.MustParseAddr(s) }

// hello builds a ClientHello record with the given extensions.
func hello(exts ...[]byte) []byte {
	body := append([]byte{3, 3}, make([]byte, 32)...)
	body = append(body, 0, 0, 2, 0x13, 1, 1, 0)
	all := bytes.Join(exts, nil)
	body = binary.BigEndian.AppendUint16(body, uint16(len(all)))
	body = append(body, all...)
	msg := append([]byte{1, 0, byte(len(body) >> 8), byte(len(body))}, body...)
	return record(msg)
}

func record(msg []byte) []byte {
	return append([]byte{0x16, 3, 1, byte(len(msg) >> 8), byte(len(msg))}, msg...)
}

func ext(kind uint16, data []byte) []byte {
	b := binary.BigEndian.AppendUint16(nil, kind)
	b = binary.BigEndian.AppendUint16(b, uint16(len(data)))
	return append(b, data...)
}

func sni(name string) []byte {
	n := len(name)
	return ext(0, append([]byte{0, byte(n + 3), 0, 0, byte(n)}, name...))
}

func TestHelloMustNameTheListedSite(t *testing.T) {
	named, addr := Exit{Name: "api.example.com", Port: 443}, Exit{Addr: ip("192.0.2.9"), Port: 443}
	good := hello(ext(10, []byte{0, 2, 0, 29}), sni("API.example.com"))
	split := append(record(good[5:20]), record(good[20:])...)
	two := ext(0, append([]byte{0, 30, 0, 0, 15}, "api.example.comx\x00\x00\x0bexample.com"...))
	for name, tc := range map[string]struct {
		e  Exit
		b  []byte
		ok bool
	}{
		"listed, other case":       {named, good, true},
		"split over two records":   {named, split, true},
		"another site":             {named, hello(sni("evil.example.net")), false},
		"no name":                  {named, hello(ext(10, []byte{0, 2, 0, 29})), false},
		"no extensions":            {named, hello(), false},
		"two name extensions":      {named, hello(sni("api.example.com"), sni("api.example.com")), false},
		"two names in one":         {named, hello(two), false},
		"trailing dot":             {named, hello(sni("api.example.com.")), false},
		"zero byte":                {named, hello(sni("api.example.com\x00")), false},
		"hidden name":              {named, hello(sni("api.example.com"), ext(0xfe0d, []byte{0})), false},
		"hidden name, old draft":   {named, hello(sni("api.example.com"), ext(0xffce, nil)), false},
		"plain web request":        {named, []byte("GET / HTTP/1.1\r\nHost: api.example.com\r\n\r\n"), false},
		"SSLv2 style":              {named, []byte{0x80, 0x2e, 1, 3, 1, 0, 3, 0, 0, 0, 0x20}, false},
		"cut short":                {named, good[:40], false},
		"message too long":         {named, record([]byte{1, 0xff, 0, 0, 1}), false},
		"empty record":             {named, []byte{0x16, 3, 1, 0, 0}, false},
		"change-cipher in front":   {named, append([]byte{0x14, 3, 3, 0, 1, 1}, good...), false},
		"second message behind it": {named, record(append(slices.Clone(good[5:]), 1, 0, 0, 0)), false},
		"address, no name":         {addr, hello(ext(10, []byte{0, 2, 0, 29})), true},
		"address, a name":          {addr, hello(sni("evil.example.net")), false},
		"address, hidden name":     {addr, hello(ext(0xfe0d, []byte{0})), false},
	} {
		g := New([]Exit{tc.e}, Options{})
		got, err := g.checkHello(tc.e, bytes.NewReader(tc.b), false)
		if (err == nil) != tc.ok {
			t.Errorf("%s: %v", name, err)
		}
		if tc.ok && !bytes.Equal(got, tc.b) {
			t.Errorf("%s: the bytes were changed", name)
		}
		if name == "another site" && !slices.Equal(g.Blocked(), []string{"evil.example.net"}) {
			t.Errorf("blocked: %v", g.Blocked())
		}
	}
}

// A client that names the listed site first and another one in its second hello must not get through.
func TestSecondHelloIsChecked(t *testing.T) {
	e := Exit{Name: "api.example.com", Port: 443}
	retry := record(append([]byte{2, 0, 0, 38, 3, 3}, append(slices.Clone(retryRandom), 0, 0, 0, 0)...))
	change := []byte{0x14, 3, 3, 0, 1, 1}
	for name, tc := range map[string]struct {
		second []byte
		ok     bool
	}{
		"same site":          {append(slices.Clone(change), hello(sni("api.example.com"))...), true},
		"another site":       {hello(sni("evil.example.net")), false},
		"another after CCS":  {append(slices.Clone(change), hello(sni("evil.example.net"))...), false},
		"data without hello": {[]byte{0x17, 3, 3, 0, 1, 9}, false},
	} {
		prog, c := net.Pipe()
		up, server := net.Pipe()
		res := make(chan error, 1)
		g := New([]Exit{e}, Options{})
		go func() { res <- g.checkRetry(e, c, up); up.Close(); c.Close() }()
		go func() { _, _ = prog.Write(tc.second) }()
		go func() { _, _ = io.Copy(io.Discard, prog) }()
		if _, err := server.Write(retry); err != nil {
			t.Fatal(err)
		}
		got, _ := io.ReadAll(server)
		if err := <-res; (err == nil) != tc.ok || tc.ok != bytes.Equal(got, tc.second) || !tc.ok && len(got) > 0 {
			t.Errorf("%s: %v, server got %d bytes", name, err, len(got))
		}
	}
}

// Real TLS on both sides, with and without the server asking for a second hello.
func TestRealTLSPassesThrough(t *testing.T) {
	for _, retry := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, _ = io.Copy(w, r.Body)
		}))
		srv.TLS = &tls.Config{}
		if retry {
			srv.TLS.CurvePreferences = []tls.CurveID{tls.CurveP384}
		}
		srv.StartTLS()
		e := Exit{Name: "example.com", Port: 443} // the test certificate's name
		g := New([]Exit{e}, Options{
			lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{ip("8.8.8.8")}, nil },
			dial: func(ctx context.Context, a netip.AddrPort) (net.Conn, error) {
				if a.String() != "8.8.8.8:443" {
					t.Errorf("dialled %s", a)
				}
				return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Listener.Addr().String())
			},
		})
		ln, err := net.Listen("tcp", "127.0.0.1:0")
		if err != nil {
			t.Fatal(err)
		}
		g.Serve(0, ln)
		cl := srv.Client()
		cl.Transport.(*http.Transport).DialContext = func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", ln.Addr().String())
		}
		body := strings.Repeat("x", 300_000)
		res, err := cl.Post("https://example.com/", "text/plain", strings.NewReader(body))
		if err != nil {
			t.Fatalf("retry %v: %v", retry, err)
		}
		got, _ := io.ReadAll(res.Body)
		res.Body.Close()
		if string(got) != body {
			t.Errorf("retry %v: got %d bytes back", retry, len(got))
		}
		cl.Transport.(*http.Transport).TLSClientConfig.InsecureSkipVerify = true
		cl.CloseIdleConnections()
		if _, err := cl.Get("https://evil.example.net/"); err == nil {
			t.Error("another site's name passed")
		}
		if !slices.Contains(g.Blocked(), "evil.example.net") {
			t.Error("the refused name was not noted")
		}
		g.Close()
		srv.Close()
	}
}

// TLS on another port is checked too; plain text and servers that speak first work.
func TestOtherPorts(t *testing.T) {
	srv, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer srv.Close()
	got := make(chan string, 1)
	go func() {
		for {
			c, err := srv.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_, _ = c.Write([]byte("220 hi\n"))
				b, _ := io.ReadAll(c)
				got <- string(b)
			}()
		}
	}()
	g := New([]Exit{{Name: "example.com", Port: 8443}}, Options{
		lookup: func(context.Context, string) ([]netip.Addr, error) { return []netip.Addr{ip("8.8.8.8")}, nil },
		dial: func(ctx context.Context, _ netip.AddrPort) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "tcp", srv.Addr().String())
		},
	})
	defer g.Close()
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.Serve(0, ln)
	evil := string(hello(sni("evil.example.net")))
	for name, tc := range map[string]struct {
		send  string
		first bool // the server speaks first
		want  string
	}{
		"plain text":           {"GET / HTTP/1.0\n", false, "GET / HTTP/1.0\n"},
		"server first":         {"EHLO x\n", true, "EHLO x\n"},
		"another site":         {evil, false, "none"},
		"another site, waited": {evil, true, ""},
	} {
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			t.Fatal(err)
		}
		if tc.first {
			b := make([]byte, 7)
			if _, err := io.ReadFull(c, b); err != nil || string(b) != "220 hi\n" {
				t.Errorf("%s: %q %v", name, b, err)
			}
		}
		_, _ = io.WriteString(c, tc.send)
		_ = c.(*net.TCPConn).CloseWrite()
		_, _ = io.Copy(io.Discard, c)
		c.Close()
		r := "none"
		select {
		case r = <-got:
		case <-time.After(300 * time.Millisecond):
		}
		if r != tc.want {
			t.Errorf("%s: the server got %q", name, r)
		}
	}
}

func TestAddressRule(t *testing.T) {
	local := func() ([]netip.Prefix, error) { return prefixes("192.168.7.0/24", "2a02:1234:5::/64"), nil }
	g := New(nil, Options{Local: local, Never: []netip.Addr{ip("10.0.0.5"), ip("8.8.4.4")}})
	inside := Exit{Name: "nas.example.local", Port: 80, Inside: []netip.Addr{ip("10.0.0.7"), ip("10.0.0.5"), ip("127.0.0.1"), ip("2a02:1234:5::9")}}
	for _, tc := range []struct {
		e    Exit
		addr string
		ok   bool
	}{
		{Exit{}, "8.8.8.8", true}, {Exit{}, "2606:4700::1", true}, {Exit{}, "::ffff:8.8.8.8", true},
		{Exit{}, "8.8.4.4", false}, {Exit{}, "::ffff:8.8.4.4", false}, // the controller's public address
		{Exit{}, "127.0.0.1", false}, {Exit{}, "::1", false}, {Exit{}, "::ffff:127.0.0.1", false}, {Exit{}, "0.0.0.0", false}, {Exit{}, "::", false},
		{Exit{}, "169.254.169.254", false}, {Exit{}, "fe80::1", false}, {Exit{}, "224.0.0.1", false}, {Exit{}, "255.255.255.255", false},
		{Exit{}, "10.0.0.7", false}, {Exit{}, "172.20.0.1", false}, {Exit{}, "192.168.7.9", false}, {Exit{}, "100.100.0.1", false}, {Exit{}, "fd00::1", false},
		{Exit{}, "2a02:1234:5::9", false}, {Exit{}, "2a02:1234:6::9", true}, // a public address, but on this machine's own network
		{Exit{}, "2002:0a00:0007::", false}, {Exit{}, "64:ff9b::a00:7", false}, {Exit{}, "2001::1", false}, {Exit{}, "4000::1", false}, {Exit{}, "::a00:7", false},
		{inside, "10.0.0.7", true}, {inside, "::ffff:10.0.0.7", true}, {inside, "2a02:1234:5::9", true}, {inside, "10.0.0.8", false},
		{inside, "10.0.0.5", false}, {inside, "127.0.0.1", false}, // never, confirmed or not
	} {
		if err := g.allowed(tc.e, ip(tc.addr)); (err == nil) != tc.ok {
			t.Errorf("%s (confirmed: %v): %v", tc.addr, tc.e.Inside, err)
		}
	}
	g.opt.Local = func() ([]netip.Prefix, error) { return nil, errors.New("no") }
	if g.allowed(Exit{}, ip("8.8.8.8")) == nil {
		t.Error("allowed without knowing this machine's networks")
	}
}

// The real dialler, against this machine's own loopback: refused although the name was listed.
func TestListedNameThatLeadsHome(t *testing.T) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	port := uint16(ln.Addr().(*net.TCPAddr).Port)
	g := New(nil, Options{lookup: func(context.Context, string) ([]netip.Addr, error) {
		return []netip.Addr{ip("127.0.0.1"), ip("::ffff:127.0.0.1")}, nil
	}})
	if c, err := g.connect(Exit{Name: "rebind.example.com", Port: port}); err == nil {
		c.Close()
		t.Fatal("connected to loopback")
	}
}

func TestLocalOnlyMode(t *testing.T) {
	netguard.SetOn(true)
	defer netguard.SetOn(false)
	g := New(nil, Options{lookup: func(context.Context, string) ([]netip.Addr, error) {
		t.Error("asked for a name")
		return nil, errors.New("no")
	}})
	if _, err := g.connect(Exit{Name: "example.com", Port: 443}); !errors.Is(err, netguard.ErrBlocked) {
		t.Errorf("a name: %v", err)
	}
	pub := Exit{Name: "example.com", Port: 443, Inside: []netip.Addr{ip("8.8.8.8")}} // confirmed as inside, but it is not
	if err := g.allowed(pub, ip("8.8.8.8")); !errors.Is(err, netguard.ErrBlocked) {
		t.Errorf("a public address: %v", err)
	}
	if err := g.allowed(Exit{Inside: []netip.Addr{ip("10.0.0.7")}}, ip("10.0.0.7")); err != nil {
		t.Errorf("a confirmed inside address: %v", err)
	}
}

func TestTooManyConnectionsEndTheRun(t *testing.T) {
	over := make(chan string, 2)
	g := New([]Exit{{Name: "example.com", Port: 443}}, Options{Over: func(r string) { over <- r }})
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	g.Serve(0, ln)
	defer g.Close()
	for range maxConns + 1 { // they say nothing, so each is held until its greeting is due
		c, err := net.Dial("tcp", ln.Addr().String())
		if err != nil {
			break
		}
		defer c.Close()
	}
	select {
	case r := <-over:
		if !strings.Contains(r, "connections open") {
			t.Error(r)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("no limit")
	}
}

func query(name string, kind uint16) []byte {
	q := []byte{7, 7, 1, 0, 0, 1, 0, 0, 0, 0, 0, 0}
	for _, l := range strings.Split(name, ".") {
		q = append(append(q, byte(len(l))), l...)
	}
	return append(q, 0, byte(kind>>8), byte(kind), 0, 1)
}

func TestNames(t *testing.T) {
	g := New(nil, Options{})
	addrs := map[string]netip.Addr{"api.example.com": ip("127.1.0.1")}
	if r := g.answer(query("API.example.com", 1), addrs); r == nil || r[3]&15 != 0 || r[7] != 1 || !bytes.Equal(r[len(r)-4:], []byte{127, 1, 0, 1}) {
		t.Errorf("listed name: %x", r)
	}
	if r := g.answer(query("api.example.com", 28), addrs); r == nil || r[3]&15 != 0 || r[7] != 0 {
		t.Errorf("its IPv6 address: %x", r)
	}
	if r := g.answer(query("telemetry.example.net", 1), addrs); r == nil || r[3]&15 != 3 || r[7] != 0 {
		t.Errorf("other name: %x", r)
	}
	g.answer(query("bad\n<b>name.example", 1), addrs)
	if b := g.Blocked(); !slices.Equal(b, []string{"telemetry.example.net"}) {
		t.Errorf("blocked: %q", b)
	}
	for i := range 200 {
		g.answer(query(strings.Repeat("a", i%60+1)+".x"+string(rune('a'+i%26)), 1), addrs)
	}
	if n := len(g.Blocked()); n != maxBlocked {
		t.Errorf("%d names kept", n)
	}
	good := query("api.example.com", 1)
	for i := range good { // cut anywhere: no answer and no crash
		if g.answer(good[:i], addrs) != nil {
			t.Errorf("answered a query cut at %d", i)
		}
	}
	loop := append(slices.Clone(good[:12]), 0xC0, 12, 0, 1, 0, 1)
	if g.answer(loop, addrs) != nil {
		t.Error("followed a pointer")
	}
}

func FuzzGate(f *testing.F) {
	f.Add(hello(sni("api.example.com")))
	f.Add(query("api.example.com", 1))
	e := Exit{Name: "api.example.com", Port: 443}
	f.Fuzz(func(t *testing.T, b []byte) {
		g := New([]Exit{e}, Options{})
		if raw, err := g.checkHello(e, bytes.NewReader(b), false); err == nil && !bytes.Contains(bytes.ToLower(raw), []byte("example.com")) && len(raw) < 200 {
			t.Fatalf("accepted %x", b)
		}
		g.answer(b, map[string]netip.Addr{"api.example.com": ip("127.1.0.1")})
	})
}
