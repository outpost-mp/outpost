package transfer

// Raw byte streams over the same pinned TLS port as the file transfers. Memory pooling
// (llama.cpp's RPC) uses one: the helper's loopback-only RPC server is reached through a
// connection that has to present a token the controller granted for the pool, and the
// caller pins the helper's certificate, so nothing else on the network can talk to it.
//
// A stream connection is a TLS connection whose ALPN protocol is StreamProto. The client
// sends the token and a newline, the server answers "OK\n" and from then on both sides
// carry opaque bytes. Every other connection on the port is served as HTTP, as before.

import (
	"bufio"
	"crypto/subtle"
	"crypto/tls"
	"errors"
	"io"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// StreamProto is the ALPN name of a stream connection.
const StreamProto = "outpost-rpc/1"

// GrantStream lets the holder of token open stream connections until ttl passes
// (many connections, not one: the RPC client reconnects). ttl <= 0 revokes it.
func (s *Server) GrantStream(token string, ttl time.Duration) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.streamTok == nil {
		s.streamTok = map[string]time.Time{}
	}
	if ttl <= 0 {
		delete(s.streamTok, token)
		return
	}
	s.streamTok[token] = time.Now().Add(ttl)
	for t, exp := range s.streamTok {
		if time.Now().After(exp) {
			delete(s.streamTok, t)
		}
	}
}

func (s *Server) streamAuthorized(got string) bool {
	if got == "" {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ok := false
	for t, exp := range s.streamTok { // compare all, so timing does not reveal a prefix
		if subtle.ConstantTimeCompare([]byte(t), []byte(got)) == 1 && time.Now().Before(exp) {
			ok = true
		}
	}
	return ok
}

// Serve serves TLS on l until it is closed: files over HTTP, and streams on connections that
// negotiated StreamProto.
func (s *Server) Serve(l net.Listener) error {
	tl := tls.NewListener(l, &tls.Config{
		Certificates: []tls.Certificate{s.Cert},
		MinVersion:   tls.VersionTLS12,
		NextProtos:   []string{"h2", "http/1.1", StreamProto},
	})
	hl := &connListener{addr: l.Addr(), ch: make(chan net.Conn), done: make(chan struct{})}
	srv := &http.Server{
		Handler:           s.Handler(),
		TLSConfig:         &tls.Config{NextProtos: []string{"h2", "http/1.1"}}, // lets Serve set up HTTP/2 itself
		ReadHeaderTimeout: 15 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go srv.Serve(hl)
	defer hl.Close()
	var wait time.Duration
	for {
		c, err := tl.Accept()
		if err != nil {
			// As net/http does: the machine being out of open files for a moment is no reason to stop serving for good.
			if ne, ok := err.(net.Error); ok && ne.Temporary() {
				wait = min(max(2*wait, 5*time.Millisecond), time.Second)
				time.Sleep(wait)
				continue
			}
			return err
		}
		wait = 0
		go s.dispatch(c.(*tls.Conn), hl)
	}
}

func (s *Server) dispatch(c *tls.Conn, hl *connListener) {
	_ = c.SetDeadline(time.Now().Add(15 * time.Second))
	if err := c.Handshake(); err != nil {
		c.Close()
		return
	}
	_ = c.SetDeadline(time.Time{})
	if c.ConnectionState().NegotiatedProtocol != StreamProto {
		hl.push(c)
		return
	}
	if s.Stream == nil {
		c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
	br := bufio.NewReaderSize(c, 512)
	line, err := br.ReadSlice('\n')
	if err != nil || !s.streamAuthorized(strings.TrimSpace(string(line))) {
		c.Close()
		return
	}
	_ = c.SetReadDeadline(time.Time{})
	if _, err := io.WriteString(c, "OK\n"); err != nil {
		c.Close()
		return
	}
	s.Stream(&bufConn{Conn: c, r: br})
}

// bufConn reads through the reader that consumed the token line, so no byte is lost.
type bufConn struct {
	net.Conn
	r *bufio.Reader
}

func (b *bufConn) Read(p []byte) (int, error) { return b.r.Read(p) }

// connListener hands already-accepted TLS connections to an http.Server.
type connListener struct {
	addr net.Addr
	ch   chan net.Conn
	done chan struct{}
	once sync.Once
}

func (l *connListener) push(c net.Conn) {
	select {
	case l.ch <- c:
	case <-l.done:
		c.Close()
	}
}

func (l *connListener) Accept() (net.Conn, error) {
	select {
	case c := <-l.ch:
		return c, nil
	case <-l.done:
		return nil, net.ErrClosed
	}
}

func (l *connListener) Close() error   { l.once.Do(func() { close(l.done) }); return nil }
func (l *connListener) Addr() net.Addr { return l.addr }

// ErrStreamRefused is DialStream's error when the peer answers and does not take the token.
var ErrStreamRefused = errors.New("transfer: the peer refused the stream token")

// DialStream opens a stream connection to addr (host:port): TLS pinned to fingerprint fp,
// authenticated with token. The returned connection carries the helper's bytes.
func DialStream(addr, fp, token string, timeout time.Duration) (net.Conn, error) {
	if token == "" || strings.ContainsAny(token, "\r\n") {
		return nil, errors.New("transfer: bad stream token")
	}
	cfg := PinTLS(fp)
	cfg.NextProtos = []string{StreamProto}
	d := &net.Dialer{Timeout: timeout}
	c, err := tls.DialWithDialer(d, "tcp", addr, cfg)
	if err != nil {
		return nil, err
	}
	if c.ConnectionState().NegotiatedProtocol != StreamProto {
		c.Close()
		return nil, errors.New("transfer: the peer does not support streams (it needs a newer Outpost)")
	}
	_ = c.SetDeadline(time.Now().Add(timeout))
	if _, err := io.WriteString(c, token+"\n"); err != nil {
		c.Close()
		return nil, err
	}
	var ok [3]byte
	if _, err := io.ReadFull(c, ok[:]); err != nil || string(ok[:]) != "OK\n" {
		c.Close()
		return nil, ErrStreamRefused
	}
	_ = c.SetDeadline(time.Time{})
	return c, nil
}
