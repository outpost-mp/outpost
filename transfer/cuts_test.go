package transfer

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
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
	came  atomic.Int64 // connections that came in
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
			c.came.Add(1)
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

// Two such connections must not start each other's chunks over again.
func TestTwoCutConnectionsDoNotUndoEachOther(t *testing.T) {
	const size = 3 * testChunk
	src, data, sum := makeFile(t, size)
	var peers []Peer
	var cuts []*cutter
	for _, name := range []string{"a", "b"} {
		p := newPeer(t, name, src, "tok")
		c := newCutter(t, p.Addr)
		c.limit.Store(testChunk / 2)
		p.Addr = c.l.Addr().String()
		peers, cuts = append(peers, p.Peer), append(cuts, c)
	}
	dest := filepath.Join(t.TempDir(), "o.gguf")
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if _, err := Fetch(ctx, req(dest, size, sum, peers...)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs from the original")
	}
	if b := cuts[0].back.Load() + cuts[1].back.Load(); b > 2*size {
		t.Errorf("%d bytes came over the network for a file of %d", b, size)
	}
}

// What a peer began and will not finish is left to the others.
func TestChunkOfALostPeerIsTakenOver(t *testing.T) {
	const size = 4 * testChunk
	src, data, sum := makeFile(t, size)
	a, b := newPeer(t, "a", src, "tok"), newPeer(t, "b", src, "tok")
	c := newCutter(t, a.Addr)
	c.limit.Store(testChunk / 2)
	a.Addr = c.l.Addr().String()
	go func() {
		for c.back.Load() < testChunk/4 && t.Context().Err() == nil {
			time.Sleep(time.Millisecond)
		}
		c.down.Store(true)
	}()
	dest := filepath.Join(t.TempDir(), "o.gguf")
	ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
	defer cancel()
	if _, err := Fetch(ctx, req(dest, size, sum, a.Peer, b.Peer)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs from the original")
	}
}

// A peer that goes silent in the middle of a chunk, with its connection still open, costs one stallLimit and not one for
// each try it has left.
func TestSilentPeerLosesItsChunkAtOnce(t *testing.T) {
	old := stallLimit
	stallLimit = 4 * time.Second
	defer func() { stallLimit = old }()
	src, data, sum := makeFile(t, 2*testChunk)
	good := newPeer(t, "good", src, "tok")
	release := make(chan struct{})
	var asked atomic.Int64
	silent := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/v1/file/") {
			http.NotFound(w, r)
			return
		}
		asked.Add(1)
		w.WriteHeader(http.StatusPartialContent)
		if strings.HasPrefix(r.Header.Get("Range"), "bytes=0-") || strings.HasPrefix(r.Header.Get("Range"), "bytes=65536-") {
			w.Write([]byte("x")) // only the first time: later tries bring nothing
		}
		w.(http.Flusher).Flush()
		<-release
	}))
	defer silent.Close()
	defer close(release)
	dest := filepath.Join(t.TempDir(), "o.gguf")
	if _, err := Fetch(t.Context(), req(dest, len(data), sum, Peer{Name: "silent", Addr: silent.Listener.Addr().String(), Fingerprint: Fingerprint(silent.Certificate().Raw)}, good.Peer)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); !bytes.Equal(got, data) {
		t.Fatal("the file differs from the original")
	}
	// Counted and not timed: a busy disk can hold the copy up for longer than the silent peer does.
	if n := asked.Load(); n > 2 {
		t.Errorf("the silent peer was asked %d times", n)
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

	// An answer that says no is not waited out, and neither is another machine in the peer's place: once for the list of
	// hashes and three times for a chunk. Waited out, it would be asked twice as often. Counted and not timed, as above.
	var asked atomic.Int64
	refuses := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		asked.Add(1)
		w.WriteHeader(http.StatusUnauthorized)
	}))
	defer refuses.Close()
	for name, r := range map[string]struct {
		peer  Peer
		asked *atomic.Int64
	}{
		"token":       {Peer{Name: "p", Addr: refuses.Listener.Addr().String(), Fingerprint: Fingerprint(refuses.Certificate().Raw)}, &asked},
		"certificate": {Peer{Name: "p", Addr: p.Addr, Fingerprint: otherFP(p.Fingerprint)}, &c.came},
	} {
		before := r.asked.Load()
		if _, err := Fetch(t.Context(), req(filepath.Join(t.TempDir(), "x.gguf"), size, sum, r.peer)); err == nil {
			t.Errorf("wrong %s: no error", name)
		}
		if n := r.asked.Load() - before; n < 1 || n > 4 {
			t.Errorf("wrong %s: asked %d times", name, n)
		}
	}
	var no refusal
	if err := error(refusal{errors.New("p returned 403")}); !errors.As(err, &no) || !strings.Contains(err.Error(), "403") {
		t.Error("a refusal loses its words")
	}
}
