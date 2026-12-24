package transfer

import (
	"context"
	"net"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"
)

type countingListener struct {
	net.Listener
	made, open atomic.Int32
}

type countedConn struct {
	net.Conn
	l    *countingListener
	done atomic.Bool
}

func (l *countingListener) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.made.Add(1)
	l.open.Add(1)
	return &countedConn{Conn: c, l: l}, nil
}

func (c *countedConn) Close() error {
	if !c.done.Swap(true) {
		c.l.open.Add(-1)
	}
	return c.Conn.Close()
}

// A finished copy leaves no connection open between the two nodes. Each one used to leave some until one of them was
// restarted: found by a simulated year without a restart (testing/year_drill.py).
func TestFetchClosesItsConnections(t *testing.T) {
	src, data, sum := makeFile(t, 5*testChunk)
	p := newPeer(t, "a", src, "tok")
	inner, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	l := &countingListener{Listener: inner}
	defer l.Close()
	go p.srv.Serve(l)
	p.Addr = l.Addr().String()
	if _, err := Fetch(context.Background(), req(filepath.Join(t.TempDir(), "out.gguf"), len(data), sum, p.Peer)); err != nil {
		t.Fatal(err)
	}
	if l.made.Load() == 0 {
		t.Fatal("no connection was made")
	}
	for end := time.Now().Add(10 * time.Second); l.open.Load() > 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d of %d connections are still open", l.open.Load(), l.made.Load())
		}
	}
}
