package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A certificate swap must not need every node online (review finding T1-16): the old key hands over
// to the new certificate, and a node with the old pin gets in and is told the new pin.

type testCert struct {
	cert tls.Certificate
	fp   string
	crt  []byte
	key  []byte
}

func newTestCert(t *testing.T) testCert {
	t.Helper()
	dir := t.TempDir()
	c, fp, err := loadOrCreateCert(dir)
	if err != nil {
		t.Fatal(err)
	}
	crt, _ := os.ReadFile(filepath.Join(dir, "tls.crt"))
	key, _ := os.ReadFile(filepath.Join(dir, "tls.key"))
	return testCert{c, fp, crt, key}
}

func (a testCert) handoffTo(t *testing.T, fp string) []byte {
	t.Helper()
	h, err := makeHandoff(a.cert.Certificate[0], a.cert.PrivateKey.(crypto.Signer), fp)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestHandoffLeadsTo(t *testing.T) {
	a, b, c, evil := newTestCert(t), newTestCert(t), newTestCert(t), newTestCert(t)
	A, B, C := a.cert.Certificate[0], b.cert.Certificate[0], c.cert.Certificate[0]
	ab, bc, ba, ac := a.handoffTo(t, b.fp), b.handoffTo(t, c.fp), b.handoffTo(t, a.fp), a.handoffTo(t, c.fp)

	cases := []struct {
		name string
		pin  string
		raw  [][]byte
		want bool
	}{
		{"one swap", a.fp, [][]byte{B, A, ab}, true},
		{"two swaps", a.fp, [][]byte{C, A, ab, B, bc}, true},
		{"two swaps, node only missed the last", b.fp, [][]byte{C, A, ab, B, bc}, true},
		{"there and back and on", a.fp, [][]byte{C, A, ab, B, ba, A, ac}, true},
		{"no handoff sent", a.fp, [][]byte{B}, false},
		{"old certificate missing", a.fp, [][]byte{B, ab, ab}, false},
		{"handoff names another certificate", a.fp, [][]byte{C, A, ab}, false},
		{"handoff signed by someone else", a.fp, [][]byte{evil.cert.Certificate[0], A, evil.handoffTo(t, evil.fp)}, false},
		{"old certificate swapped for another", a.fp, [][]byte{evil.cert.Certificate[0], evil.cert.Certificate[0], evil.handoffTo(t, evil.fp)}, false},
		{"broken chain", a.fp, [][]byte{C, A, B, bc}, false},
		{"an ordinary certificate is not a handoff", a.fp, [][]byte{B, A, A}, false},
		{"garbage", a.fp, [][]byte{B, []byte("x"), []byte("y")}, false},
	}
	for _, tc := range cases {
		if got := handoffLeadsTo(tc.pin, tc.raw); got != tc.want {
			t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
		}
	}
	// The served chain splits back into its own part and the handoff part.
	base, extras := splitHandoff([][]byte{C, A, ab, B, bc})
	if len(base) != 1 || len(extras) != 4 {
		t.Fatalf("split: %d + %d", len(base), len(extras))
	}
	if base, extras := splitHandoff([][]byte{C, B}); len(base) != 2 || extras != nil {
		t.Fatal("a plain chain must stay whole")
	}
}

// dialPinned makes a real TLS connection to the controller's certificate callback.
func dialPinned(t *testing.T, addr string, cfg *tls.Config) error {
	t.Helper()
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 5 * time.Second}, "tcp", addr, cfg)
	if err != nil {
		return err
	}
	return conn.Close()
}

func tlsTestController(t *testing.T) (*Controller, string, string) {
	t.Helper()
	c := authTestController(t)
	cert, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil {
		t.Fatal(err)
	}
	c.cert, c.fingerprint = cert, fp
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1"}}
	setConns(c, nil)
	ln, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{GetCertificate: c.getCertificate})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { ln.Close() })
	go func() {
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			go func() { _ = conn.(*tls.Conn).Handshake(); conn.Close() }()
		}
	}()
	return c, fp, ln.Addr().String()
}

func swapTo(t *testing.T, c *Controller, n testCert) {
	t.Helper()
	body, _ := json.Marshal(map[string]string{"cert": string(n.crt), "key": string(n.key)})
	w := httptest.NewRecorder()
	c.handleSetTLS(w, httptest.NewRequest("POST", "/api/tls", bytes.NewReader(body)))
	if w.Code != 200 || c.fingerprintNow() != n.fp {
		t.Fatalf("swap failed: %d %s", w.Code, w.Body.String())
	}
}

func TestSwapLetsAnOfflineNodeBackIn(t *testing.T) {
	c, oldFP, addr := tlsTestController(t)
	next := newTestCert(t)
	swapTo(t, c, next)

	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err != nil {
		t.Fatalf("a node with the old pin must get in through the handoff: %v", err)
	}
	if err := dialPinned(t, addr, pinnedTLS(next.fp)); err != nil {
		t.Fatalf("new pin: %v", err)
	}
	if err := dialPinned(t, addr, pinnedTLS(strings.Repeat("ab", 32))); err == nil {
		t.Fatal("an unrelated pin was accepted")
	}
	// A client that checks the certificate the usual way is not disturbed by the extra certificates.
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(next.crt)
	if err := dialPinned(t, addr, &tls.Config{RootCAs: pool, ServerName: "localhost"}); err != nil {
		t.Fatalf("ordinary verification: %v", err)
	}
	// A restart keeps serving the handoff.
	cert, fp, err := loadOrCreateCert(c.dataDir)
	if err != nil || fp != next.fp {
		t.Fatalf("reload: %v %s", err, fp)
	}
	if _, extras := splitHandoff(cert.Certificate); len(extras) != 2 {
		t.Fatalf("handoff not loaded after a restart: %d", len(extras))
	}
	if again, _, _ := loadOrCreateCert(c.dataDir); len(again.Certificate) != len(cert.Certificate) {
		t.Fatal("loading twice must not add the handoff twice")
	}

	// A second swap while the node is still away: its pin is now two certificates old.
	third := newTestCert(t)
	swapTo(t, c, third)
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err != nil {
		t.Fatalf("two swaps back: %v", err)
	}

	// Once nobody is waiting, the handoff is gone from the chain and from disk.
	c.repinDone("n1")
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err == nil {
		t.Fatal("the handoff is still served after every node has the new pin")
	}
	if err := dialPinned(t, addr, pinnedTLS(third.fp)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(handoffPath(c.dataDir)); err == nil {
		t.Fatal("tls_handoff.pem left behind")
	}
}

func TestSwapKeepsOnlyRecentHandoffs(t *testing.T) {
	c, firstFP, addr := tlsTestController(t)
	var fps []string
	for i := 0; i < maxHandoffs+1; i++ {
		n := newTestCert(t)
		swapTo(t, c, n)
		fps = append(fps, n.fp)
	}
	if _, extras := splitHandoff(c.cert.Certificate); len(extras) != 2*maxHandoffs {
		t.Fatalf("kept %d handoff certificates, want %d", len(extras), 2*maxHandoffs)
	}
	if err := dialPinned(t, addr, pinnedTLS(firstFP)); err == nil {
		t.Fatal("a pin older than the kept handoffs was accepted")
	}
	if err := dialPinned(t, addr, pinnedTLS(fps[0])); err != nil {
		t.Fatalf("the oldest kept handoff: %v", err)
	}
}

// With no nodes there is nobody to hand over to, and nothing extra is sent.
func TestSwapWithoutNodesSendsNoHandoff(t *testing.T) {
	c, _, _ := tlsTestController(t)
	c.nodes = map[string]*NodeRec{}
	swapTo(t, c, newTestCert(t))
	if _, extras := splitHandoff(c.cert.Certificate); len(extras) != 0 {
		t.Fatal("handoff sent with no nodes")
	}
	if _, err := os.Stat(handoffPath(c.dataDir)); err == nil {
		t.Fatal("tls_handoff.pem written with no nodes")
	}
}

// repinTestNode is a websocket "node" that confirms node.repin like a real one and records the pins.
func repinTestNode(t *testing.T, c *Controller, id string, pins chan<- string) *nodeConn {
	t.Helper()
	ready := make(chan *nodeConn, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		nc := &nodeConn{conn: conn}
		ready <- nc
		for {
			_, msg, err := conn.Read(r.Context())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(msg, &env) == nil {
				c.handleNodeMessage(id, &env)
			}
		}
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			var rp struct {
				Fingerprint string `json:"fingerprint"`
			}
			if json.Unmarshal(b, &env) != nil || env.Type != "node.repin" || json.Unmarshal(env.Body, &rp) != nil {
				continue
			}
			pins <- rp.Fingerprint
			ack, _ := newEnvelope("node.repin_ack", rp)
			_ = ws.Write(ctx, websocket.MessageText, ack)
		}
	}()
	return <-ready
}

func quickRepin(t *testing.T) {
	oldSettle, oldWait := repinSettle, repinAckWait
	repinSettle, repinAckWait = 10*time.Millisecond, 3*time.Second
	t.Cleanup(func() { repinSettle, repinAckWait = oldSettle, oldWait })
}

func waitUntil(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(testPatience); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("timed out waiting for " + what)
}

// A node that was offline during the swap connects (through the handoff), is told the new pin,
// confirms, and only then leaves the list; the handoff goes with the last such node.
func TestReconnectedNodeIsToldTheNewPin(t *testing.T) {
	quickRepin(t)
	c, _, _ := tlsTestController(t)
	clearLastSeen(c)
	next := newTestCert(t)
	swapTo(t, c, next)
	if v := c.tlsView()["needs_repin"].([]string); len(v) != 1 {
		t.Fatalf("needs_repin: %v", v)
	}

	pins := make(chan string, 4)
	nc := repinTestNode(t, c, "n1", pins)
	c.mu.Lock()
	c.liveLocked("n1").conn = nc
	c.mu.Unlock()
	c.clearRepin("n1")
	if v := c.tlsView()["needs_repin"].([]string); len(v) != 1 {
		t.Fatal("the node left the list before it confirmed the new pin")
	}
	select {
	case fp := <-pins:
		if fp != next.fp {
			t.Fatalf("told %s, want %s", fp, next.fp)
		}
	case <-time.After(testPatience):
		t.Fatal("the node was never told the new pin")
	}
	waitUntil(t, "the node to leave the list", func() bool { return len(c.tlsView()["needs_repin"].([]string)) == 0 })
	waitUntil(t, "the handoff to be dropped", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		_, extras := splitHandoff(c.cert.Certificate)
		return len(extras) == 0
	})
}

// Connected nodes are told after the switch and confirmed nodes need nothing more; a node that is offline stays listed.
func TestSwapTellsConnectedNodesAfterSwitching(t *testing.T) {
	quickRepin(t)
	c, _, _ := tlsTestController(t)
	clearLastSeen(c)
	c.nodes["n2"] = &NodeRec{ID: "n2"}
	pins := make(chan string, 4)
	c.liveLocked("n1").conn = repinTestNode(t, c, "n1", pins)
	next := newTestCert(t)
	swapTo(t, c, next)
	if fp := <-pins; fp != next.fp {
		t.Fatalf("told %s", fp)
	}
	v := c.tlsView()["needs_repin"].([]string)
	if len(v) != 1 || v[0] != displayName(c.nodes["n2"]) {
		t.Fatalf("needs_repin: %v, want only the offline node", v)
	}
	if _, extras := splitHandoff(c.cert.Certificate); len(extras) != 2 {
		t.Fatal("the handoff must stay while a node is still waiting")
	}
}

// A code made before a swap carries the old pin. The node that joins with it must be on the waiting list, or it is locked
// out when the last other node has confirmed.
func TestJoinWithACodeFromBeforeASwap(t *testing.T) {
	c, oldFP, addr := tlsTestController(t) // n1 is known and offline
	c.joinCodes = map[string]joinCode{"s3cret": {Expires: time.Now().Add(time.Hour)}}
	swapTo(t, c, newTestCert(t))
	w := httptest.NewRecorder()
	c.handleJoin(w, httptest.NewRequest("POST", "/v1/node/join", strings.NewReader(`{"secret":"s3cret","hostname":"new"}`)))
	var jr JoinResponse
	if json.Unmarshal(w.Body.Bytes(), &jr) != nil || w.Code != 200 {
		t.Fatalf("join: %d %s", w.Code, w.Body)
	}
	if got := c.readPendingRepin(); !slices.Contains(got, jr.NodeID) || !slices.Contains(got, "n1") {
		t.Errorf("waiting for the new pin: %v, want n1 and %s", got, jr.NodeID)
	}
	c.repinDone("n1")
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err != nil {
		t.Errorf("the new node is locked out before it was told the new pin: %v", err)
	}
	c.repinDone(jr.NodeID)
	if err := dialPinned(t, addr, pinnedTLS(oldFP)); err == nil {
		t.Error("the handoff is still served although nobody waits for it")
	}
	// With no handoff there is nothing to wait for.
	c.awaitRepin(jr.NodeID)
	if got := c.readPendingRepin(); len(got) != 0 {
		t.Errorf("waiting without a handoff: %v", got)
	}
}

func TestCertificateForAnyHostName(t *testing.T) {
	for _, host := range []string{"B\u00fcro-PC", "bad\xff", "", "plain"} {
		cert, _, err := loadOrCreateCertFor(t.TempDir(), host)
		if err != nil {
			t.Errorf("%q: %v", host, err)
			continue
		}
		x, err := x509.ParseCertificate(cert.Certificate[0])
		if err != nil || slices.Contains(x.DNSNames, host) != (host == "plain" || host == "") {
			t.Errorf("%q: names %q, %v", host, x.DNSNames, err)
		}
	}
}

// joinsWhileSigning is a key whose signature takes long enough for something to happen meanwhile.
type joinsWhileSigning struct {
	crypto.Signer
	join func()
}

func (s joinsWhileSigning) Sign(r io.Reader, digest []byte, o crypto.SignerOpts) ([]byte, error) {
	s.join()
	return s.Signer.Sign(r, digest, o)
}

// A node that joins while the old key signs for the new certificate has the old pin, and must be waited for too.
func TestNodeThatJoinsDuringASwapIsWaitedFor(t *testing.T) {
	quickRepin(t)
	c, _, _ := tlsTestController(t)
	c.cert.PrivateKey = joinsWhileSigning{c.cert.PrivateKey.(crypto.Signer), func() {
		c.mu.Lock()
		c.nodes["late"] = &NodeRec{ID: "late"}
		c.mu.Unlock()
		c.awaitRepin("late")
	}}
	swapTo(t, c, newTestCert(t))
	if got := c.readPendingRepin(); !slices.Contains(got, "late") || !slices.Contains(got, "n1") {
		t.Errorf("waiting for the new pin: %v", got)
	}
}
