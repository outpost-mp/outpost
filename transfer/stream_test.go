package transfer

import (
	"io"
	"net"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// streamRig is a peer whose stream handler echoes every byte back.
func streamRig(t *testing.T) *peerRig {
	t.Helper()
	p, _, _ := makeFile(t, 1000)
	r := newPeer(t, "h", p, "tok")
	r.srv.Stream = func(c net.Conn) { defer c.Close(); io.Copy(c, c) }
	return r
}

func TestStreamEchoAndHTTPOnSamePort(t *testing.T) {
	r := streamRig(t)
	r.srv.GrantStream("pool", time.Hour)
	c, err := DialStream(r.Addr, r.Fingerprint, "pool", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	c.Write([]byte("hello rpc"))
	buf := make([]byte, 9)
	if _, err := io.ReadFull(c, buf); err != nil || string(buf) != "hello rpc" {
		t.Fatalf("echo %q %v", buf, err)
	}
	// A second connection with the same token works too (the RPC client reconnects).
	c2, err := DialStream(r.Addr, r.Fingerprint, "pool", 3*time.Second)
	if err != nil {
		t.Fatal(err)
	}
	c2.Close()
	// File transfers on the same listener still work.
	p, _, sum := makeFile(t, 3*testChunk+7)
	r2 := newPeer(t, "f", p, "tok")
	dest := filepath.Join(t.TempDir(), "out.gguf")
	if _, err := Fetch(t.Context(), req(dest, 3*testChunk+7, sum, r2.Peer)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(dest); err != nil {
		t.Fatal(err)
	}
}

func TestStreamRefusals(t *testing.T) {
	r := streamRig(t)
	r.srv.GrantStream("pool", time.Hour)
	if _, err := DialStream(r.Addr, r.Fingerprint, "wrong", 3*time.Second); err == nil {
		t.Fatal("wrong token accepted")
	}
	if _, err := DialStream(r.Addr, otherFP(r.Fingerprint), "pool", 3*time.Second); err == nil {
		t.Fatal("wrong certificate accepted")
	}
	r.srv.GrantStream("pool", 0) // revoked
	if _, err := DialStream(r.Addr, r.Fingerprint, "pool", 3*time.Second); err == nil {
		t.Fatal("revoked token accepted")
	}
	r.srv.GrantStream("old", time.Nanosecond)
	time.Sleep(5 * time.Millisecond)
	if _, err := DialStream(r.Addr, r.Fingerprint, "old", 3*time.Second); err == nil {
		t.Fatal("expired token accepted")
	}
	// A server with no stream handler never speaks the protocol.
	p, _, _ := makeFile(t, 10)
	plain := newPeer(t, "p", p, "tok")
	plain.srv.GrantStream("pool", time.Hour)
	if _, err := DialStream(plain.Addr, plain.Fingerprint, "pool", 3*time.Second); err == nil {
		t.Fatal("stream served without a handler")
	}
	if _, err := DialStream(r.Addr, r.Fingerprint, "bad\ntoken", time.Second); err == nil {
		t.Fatal("newline in token accepted")
	}
}

// otherFP changes the first hex digit, so the result never equals fp.
func otherFP(fp string) string {
	if fp[0] == 'a' {
		return "b" + fp[1:]
	}
	return "a" + fp[1:]
}
