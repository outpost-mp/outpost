// Package gate is the way out of a sealed space (internal/sandbox, sealed_linux.go). A program there has
// an empty network with one listener for each site an admin listed. The node holds the other end: this
// package accepts on those listeners, checks what is asked for and makes the real connection itself, so
// the program can reach the listed host and port pairs and nothing else.
//
// Everything read from a listener is written by a program that is assumed to be hostile.
package gate

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/netip"
	"os"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"outpost/internal/netguard"
)

// Exit is one place the program may connect to.
type Exit struct {
	Name string     // a host name, empty when Addr is set
	Addr netip.Addr // a literal address
	Port uint16
	// Inside holds the addresses in the owner's own network that the admin confirmed for this exit. When
	// set, only these are dialled, whatever the name resolves to later.
	Inside []netip.Addr
}

const (
	maxConns    = 32
	maxPerMin   = 120
	maxQueries  = 1200 // name lookups a minute; more are dropped without an answer
	maxBlocked  = 50
	dialTimeout = 10 * time.Second
	helloTime   = 10 * time.Second
	speakTime   = time.Second // how long a program may take to say something before the server is let speak
)

// Options are the parts of a Gate that depend on the machine.
type Options struct {
	// Never lists addresses that are refused even for a confirmed exit: the cluster's and this machine's.
	Never []netip.Addr
	// Local returns the networks this machine is attached to; nil reads them from its interfaces.
	Local func() ([]netip.Prefix, error)
	// Over is called once, with the reason, when the program goes over a limit. The caller ends the run.
	Over func(reason string)

	Lookup func(ctx context.Context, name string) ([]netip.Addr, error)     // nil: this machine's resolver
	Dial   func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) // tests only
}

// Gate forwards for one run.
type Gate struct {
	exits []Exit
	opt   Options
	ctx   context.Context
	stop  context.CancelFunc
	wg    sync.WaitGroup

	mu       sync.Mutex
	closers  map[io.Closer]bool
	open     int
	minute   time.Time
	started  int // connections in this minute
	queries  int // lookups in this minute
	overOnce sync.Once
	blocked  []string
}

// New makes a gate for the exits. Serve and ServeNames start it.
func New(exits []Exit, opt Options) *Gate {
	if opt.Local == nil {
		opt.Local = localNetworks
	}
	if opt.Lookup == nil {
		opt.Lookup = func(ctx context.Context, name string) ([]netip.Addr, error) {
			return net.DefaultResolver.LookupNetIP(ctx, "ip", name+".") // the dot: never this machine's search domains
		}
	}
	g := &Gate{exits: exits, opt: opt, closers: map[io.Closer]bool{}}
	g.ctx, g.stop = context.WithCancel(context.Background())
	return g
}

// Close ends every connection and waits for the gate's goroutines.
func (g *Gate) Close() {
	g.stop()
	g.mu.Lock()
	for c := range g.closers {
		c.Close()
	}
	g.mu.Unlock()
	g.wg.Wait()
}

// track closes c when the gate closes. It reports false, with c closed, when that has already happened.
func (g *Gate) track(c io.Closer) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.ctx.Err() != nil {
		c.Close()
		return false
	}
	g.closers[c] = true
	return true
}

func (g *Gate) untrack(c io.Closer) {
	c.Close()
	g.mu.Lock()
	delete(g.closers, c)
	g.mu.Unlock()
}

func (g *Gate) over(reason string) {
	g.overOnce.Do(func() {
		if g.opt.Over != nil {
			go g.opt.Over(reason) // it will close this gate, which waits for the caller
		}
	})
}

// tick starts a new minute when the last one is over. Call with mu held.
func (g *Gate) tick() {
	if now := time.Now(); now.Sub(g.minute) >= time.Minute {
		g.minute, g.started, g.queries = now, 0, 0
	}
}

// Serve forwards connections from ln to exit i until the gate closes.
func (g *Gate) Serve(i int, ln net.Listener) {
	if !g.track(ln) {
		return
	}
	e := g.exits[i]
	g.wg.Add(1)
	go func() {
		defer g.wg.Done()
		defer g.untrack(ln)
		for {
			c, err := ln.Accept()
			if errors.Is(err, net.ErrClosed) || g.ctx.Err() != nil {
				return
			}
			if err != nil { // the node is short of descriptors for a moment
				select {
				case <-g.ctx.Done():
				case <-time.After(100 * time.Millisecond):
				}
				continue
			}
			g.mu.Lock()
			g.tick()
			g.started++
			tooFast, tooMany := g.started > maxPerMin, g.open >= maxConns
			if !tooFast && !tooMany {
				g.open++
			}
			g.mu.Unlock()
			if tooFast || tooMany {
				c.Close()
				if tooFast {
					g.over(fmt.Sprintf("it opened more than %d connections in a minute", maxPerMin))
				} else {
					g.over(fmt.Sprintf("it held more than %d connections open", maxConns))
				}
				return
			}
			g.wg.Add(1)
			go func() {
				defer g.wg.Done()
				g.forward(e, c)
				g.mu.Lock()
				g.open--
				g.mu.Unlock()
			}()
		}
	}()
}

func (g *Gate) forward(e Exit, c net.Conn) {
	if !g.track(c) {
		return
	}
	defer g.untrack(c)
	// TLS is checked on any port: nothing leaves before the greeting names the listed site. Otherwise a listed
	// site behind a shared front (a CDN) would be an easy door to every other site there. What a program says
	// inside TLS, or in plain text on another port, is not looked at.
	first, isTLS, err := g.greeting(e, c)
	if err != nil {
		return
	}
	up, err := g.connect(e)
	if err != nil {
		return
	}
	if !g.track(up) {
		return
	}
	defer g.untrack(up)
	if _, err := up.Write(first); err != nil {
		return
	}
	if isTLS {
		if err := g.checkRetry(e, c, up); err != nil {
			return
		}
	}
	done := make(chan struct{}, 2)
	pipe := func(dst, src net.Conn) {
		_, err := io.Copy(dst, src)
		if t, ok := dst.(interface{ CloseWrite() error }); ok && err == nil {
			_ = t.CloseWrite()
		} else {
			dst.Close()
			src.Close()
		}
		done <- struct{}{}
	}
	var from net.Conn = c
	if first == nil {
		from = &notTLS{Conn: c}
	}
	go pipe(up, from)
	go pipe(c, up)
	<-done
	<-done
}

// greeting reads what the program says first: a whole, checked TLS greeting or one byte of something else. On
// a port other than 443 the server may be the one to speak first (SMTP, SSH); then it returns nothing.
func (g *Gate) greeting(e Exit, c net.Conn) (first []byte, isTLS bool, err error) {
	defer c.SetReadDeadline(time.Time{})
	b := []byte{recShake}
	if e.Port != 443 {
		_ = c.SetReadDeadline(time.Now().Add(speakTime))
		if _, err := io.ReadFull(c, b); errors.Is(err, os.ErrDeadlineExceeded) {
			return nil, false, nil
		} else if err != nil {
			return nil, false, err
		}
		if b[0] != recShake {
			return b, false, nil
		}
	}
	_ = c.SetReadDeadline(time.Now().Add(helloTime))
	var r io.Reader = c
	if e.Port != 443 {
		r = io.MultiReader(bytes.NewReader(b), c)
	}
	first, err = g.checkHello(e, r, false)
	return first, true, err
}

// notTLS is a connection that went on unchecked because the program said nothing at first. A TLS greeting
// that comes after all is refused.
type notTLS struct {
	net.Conn
	begun bool
}

func (c *notTLS) Read(b []byte) (int, error) {
	n, err := c.Conn.Read(b)
	if n > 0 && !c.begun {
		c.begun = true
		if b[0] == recShake {
			return 0, errHello
		}
	}
	return n, err
}

// connect makes the real connection for an exit.
func (g *Gate) connect(e Exit) (net.Conn, error) {
	ctx, cancel := context.WithTimeout(g.ctx, dialTimeout)
	defer cancel()
	addrs := e.Inside
	if len(addrs) == 0 && e.Name == "" {
		addrs = []netip.Addr{e.Addr}
	}
	if len(addrs) == 0 {
		if netguard.On() { // not even a question about the name leaves
			return nil, netguard.ErrBlocked
		}
		var err error
		if addrs, err = g.opt.Lookup(ctx, e.Name); err != nil {
			return nil, err
		}
	}
	err := errors.New("no address")
	for n, a := range addrs {
		if n == 8 {
			break
		}
		// Leave time for the next address: one that never answers must not use up all of it.
		one, done := context.WithTimeout(ctx, dialTimeout/time.Duration(min(len(addrs), 3)))
		var c net.Conn
		c, err = g.dialOne(one, e, a)
		done()
		if err == nil {
			return c, nil
		}
	}
	return nil, err
}

func (g *Gate) dialOne(ctx context.Context, e Exit, a netip.Addr) (net.Conn, error) {
	if err := g.allowed(e, a); err != nil {
		return nil, err
	}
	to := netip.AddrPortFrom(a.Unmap(), e.Port)
	if g.opt.Dial != nil {
		return g.opt.Dial(ctx, to)
	}
	// Checked again on the address the kernel is given, so nothing between here and there can change it.
	d := net.Dialer{Control: func(_, address string, _ syscall.RawConn) error {
		ap, err := netip.ParseAddrPort(address)
		if err != nil || ap.Port() != e.Port {
			return errors.New("unexpected address")
		}
		return g.allowed(e, ap.Addr())
	}}
	return d.DialContext(ctx, "tcp", to.String())
}

var (
	never = prefixes("0.0.0.0/8", "127.0.0.0/8", "169.254.0.0/16", "224.0.0.0/4", "240.0.0.0/4",
		"::/128", "::1/128", "fe80::/10", "ff00::/8", "::/96", "64:ff9b::/96", "64:ff9b:1::/48", "fec0::/10")
	private = prefixes("10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7")
	// Set aside for documentation, benchmarks, relays and tunnels. A tunnel address (6to4, Teredo) can carry
	// an inside IPv4 address.
	special = prefixes("192.0.0.0/24", "192.0.2.0/24", "192.88.99.0/24", "198.18.0.0/15", "198.51.100.0/24", "203.0.113.0/24",
		"2001::/23", "2001:db8::/32", "2002::/16", "3fff::/20")
	global6 = netip.MustParsePrefix("2000::/3")
)

func prefixes(s ...string) (out []netip.Prefix) {
	for _, p := range s {
		out = append(out, netip.MustParsePrefix(p))
	}
	return out
}

func within(list []netip.Prefix, a netip.Addr) bool {
	return slices.ContainsFunc(list, func(p netip.Prefix) bool { return p.Contains(a) })
}

// IsInside reports an address in a private range or in one of the networks this machine is attached to:
// one that an admin has to confirm before an exit may use it.
func IsInside(a netip.Addr, local []netip.Prefix) bool {
	a = a.Unmap().WithZone("")
	return within(private, a) || within(local, a)
}

// allowed decides whether an exit may connect to an address.
func (g *Gate) allowed(e Exit, a netip.Addr) error {
	if !a.IsValid() || a.Zone() != "" {
		return errors.New("not a usable address")
	}
	a = a.Unmap()
	if within(never, a) || slices.ContainsFunc(g.opt.Never, func(n netip.Addr) bool { return n.Unmap().WithZone("") == a }) {
		return fmt.Errorf("%s is never allowed", a)
	}
	if netguard.On() && !netguard.Allowed(a) {
		return fmt.Errorf("%s: %w", a, netguard.ErrBlocked)
	}
	local, err := g.opt.Local()
	if err != nil {
		return fmt.Errorf("cannot read this machine's networks: %w", err)
	}
	if slices.ContainsFunc(e.Inside, func(n netip.Addr) bool { return n.Unmap() == a }) {
		return nil
	}
	if IsInside(a, local) {
		return fmt.Errorf("%s is inside this network and was not confirmed", a)
	}
	if within(special, a) || a.Is6() && !global6.Contains(a) {
		return fmt.Errorf("%s is not a public address", a)
	}
	return nil
}

// Public says why an address is not one on the public internet: this machine, its networks, private and special ranges, and
// everything while local-only mode is on.
func Public(a netip.Addr) error {
	return (&Gate{opt: Options{Local: localNetworks}}).allowed(Exit{}, a)
}

// localNetworks reads the networks of this machine's interfaces.
func localNetworks() ([]netip.Prefix, error) {
	as, err := net.InterfaceAddrs()
	if err != nil {
		return nil, err
	}
	var out []netip.Prefix
	for _, a := range as {
		if n, ok := a.(*net.IPNet); ok {
			if ip, ok := netip.AddrFromSlice(n.IP); ok {
				ip = ip.Unmap()
				ones, _ := n.Mask.Size()
				if p, err := ip.Prefix(ones); err == nil {
					out = append(out, p)
				}
			}
		}
	}
	return out, nil
}

// block remembers a name the program asked for and did not get, for the admin's page.
func (g *Gate) block(name string) {
	name = strings.ToLower(strings.TrimSuffix(name, "."))
	if name == "" || len(name) > 253 || strings.Trim(name, "abcdefghijklmnopqrstuvwxyz0123456789-_.") != "" {
		return
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	if len(g.blocked) < maxBlocked && !slices.Contains(g.blocked, name) {
		g.blocked = append(g.blocked, name)
	}
}

// Blocked lists the names that were refused, in the order they came. The program chose them: show them as
// text to a person, never to a model.
func (g *Gate) Blocked() []string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.blocked)
}
