package transfer

import (
	"bytes"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// cutter carries connections to a peer and cuts them.
type cutter struct {
	l     net.Listener
	to    string
	limit atomic.Int64 // a connection is reset once it has carried this many bytes back; 0 = never
	down  atomic.Bool  // new connections are dropped at once
	back  atomic.Int64 // bytes carried back in all
	mu    sync.Mutex
	open  []net.Conn
}

func newCutter(t *testing.T, to string) *cutter {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	c := &cutter{l: l, to: to}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			go c.carry(in)
		}
	}()
	t.Cleanup(func() { l.Close(); c.cut() })
	return c
}

func (c *cutter) cut() {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, x := range c.open {
		x.Close()
	}
	c.open = nil
}

func (c *cutter) carry(in net.Conn) {
	defer in.Close()
	if c.down.Load() {
		return
	}
	out, err := net.Dial("tcp", c.to)
	if err != nil {
		return
	}
	defer out.Close()
	c.mu.Lock()
	c.open = append(c.open, in, out)
	c.mu.Unlock()
	go io.Copy(out, in)
	var r io.Reader = out
	if k := c.limit.Load(); k > 0 {
		r = io.LimitReader(out, k)
	}
	k, _ := io.Copy(in, r)
	c.back.Add(k)
}

// A connection that never lives long enough for one chunk still gets the file across, without fetching the
// beginning of the chunk again every time.
func TestCutConnectionsGoOnInsideAChunk(t *testing.T) {
	const size = 4*testChunk + 77
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "p", src, "tok")
	c := newCutter(t, p.Addr)
	c.limit.Store(testChunk / 2)
	p.Addr = c.l.Addr().String()
	dest := filepath.Join(t.TempDir(), "o.gguf")
	var last atomic.Int64
	r := req(dest, size, sum, p.Peer)
	r.Progress = func(d int64) { last.Store(d) }
	if _, err := Fetch(t.Context(), r); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs from the original")
	}
	if last.Load() != size {
		t.Errorf("the last progress was %d of %d bytes", last.Load(), size)
	}
	if b := c.back.Load(); b > 2*size {
		t.Errorf("%d bytes came over the network for a file of %d", b, size)
	}
}

func TestLastPeerMayComeBack(t *testing.T) {
	old := giveUpAfter
	giveUpAfter = 20 * time.Second
	defer func() { giveUpAfter = old }()
	const size = 6 * testChunk
	src, data, sum := makeFile(t, size)
	p := newPeer(t, "p", src, "tok")
	c := newCutter(t, p.Addr)
	p.Addr = c.l.Addr().String()
	dest := filepath.Join(t.TempDir(), "o.gguf")
	c.down.Store(true)
	time.AfterFunc(4*time.Second, func() { c.down.Store(false) }) // longer than three tries take
	if _, err := Fetch(t.Context(), req(dest, size, sum, p.Peer)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs from the original")
	}

	// An answer that says no is not waited out, and neither is another machine in the peer's place.
	for name, change := range map[string]func(*Peer, *Request){
		"token":       func(_ *Peer, r *Request) { r.Token = "wrong" },
		"certificate": func(p *Peer, r *Request) { r.Peers[0].Fingerprint = otherFP(p.Fingerprint) },
	} {
		r := req(filepath.Join(t.TempDir(), "x.gguf"), size, sum, p.Peer)
		change(&p.Peer, &r)
		start := time.Now()
		if _, err := Fetch(t.Context(), r); err == nil {
			t.Errorf("wrong %s: no error", name)
		}
		if took := time.Since(start); took > 10*time.Second {
			t.Errorf("wrong %s: failed only after %s", name, took)
		}
	}
	var no refusal
	if err := error(refusal{errors.New("p returned 403")}); !errors.As(err, &no) || !strings.Contains(err.Error(), "403") {
		t.Error("a refusal loses its words")
	}
}
