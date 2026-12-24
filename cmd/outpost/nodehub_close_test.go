package main

import (
	"context"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

type countClosed struct {
	net.Listener
	open atomic.Int32
}

type closeNoted struct {
	net.Conn
	l    *countClosed
	done atomic.Bool
}

func (l *countClosed) Accept() (net.Conn, error) {
	conn, err := l.Listener.Accept()
	if err != nil {
		return nil, err
	}
	l.open.Add(1)
	return &closeNoted{Conn: conn, l: l}, nil
}

func (c *closeNoted) Close() error {
	if !c.done.Swap(true) {
		c.l.open.Add(-1)
	}
	return c.Conn.Close()
}

// A node connection that is lost, however it ends, gives its socket back. Each one used to stay open (with about 20 KB)
// until the controller was restarted: found by a simulated year without a restart (testing/year_drill.py).
func TestLostNodeConnectionsAreClosed(t *testing.T) {
	c, key := hubController(t)
	var running atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		running.Add(1)
		defer running.Add(-1)
		c.handleNodeWS(w, r)
	}))
	l := &countClosed{Listener: srv.Listener}
	srv.Listener = l
	srv.Start()
	defer srv.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	hello, _ := newEnvelope("node.hello", Hello{Protocol: []int{ProtocolVersion}, Hostname: "n1", AgentVersion: Version})
	for i := range 6 {
		conn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
		if err != nil {
			t.Fatal(err)
		}
		if i%3 > 0 { // 0 is cut before the node said anything
			if err := conn.Write(ctx, websocket.MessageText, hello); err != nil {
				t.Fatal(err)
			}
			if _, _, err := conn.Read(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if i%3 == 2 {
			_ = conn.Close(websocket.StatusNormalClosure, "bye")
		} else {
			conn.CloseNow() // cut, without a word
		}
	}
	for l.open.Load() > 0 || running.Load() > 0 {
		if ctx.Err() != nil {
			t.Fatalf("%d of 6 lost connections still hold their socket", l.open.Load())
		}
		time.Sleep(20 * time.Millisecond)
	}
}
