package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// NC-7: the new connection is in c.conns before the welcome is written. Anything that sends to the node in
// between (the pool keeper, a settings broadcast, a waiting chat) must not get ahead of the welcome: the node
// drops a connection whose first message is something else.
func TestWelcomeIsTheFirstMessageToANode(t *testing.T) {
	c := chatController(t)
	// The hub writes its last notes about a connection (last seen, events) a moment after the socket closes,
	// which can be after this test: a folder that is removed without failing the test when that happens.
	dir, err := os.MkdirTemp("", "welcome")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	c.dataDir = dir
	c.mu.Lock()
	c.nodes["b"] = &NodeRec{ID: "b", KeyHash: hashSecret("node", "key-b")}
	c.mu.Unlock()
	srv := httptest.NewServer(http.HandlerFunc(c.handleNodeWS))
	defer srv.Close()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ { // other senders: each sends once to every new connection as soon as it sees it
		wg.Add(1)
		go func() {
			defer wg.Done()
			var last *nodeConn
			for {
				select {
				case <-stop:
					return
				default:
				}
				c.mu.Lock()
				nc := c.peekLiveLocked("b").conn
				c.mu.Unlock()
				if nc != nil && nc != last {
					last = nc
					_ = nc.send("node.settings", struct{}{})
				}
			}
		}()
	}
	defer func() { close(stop); wg.Wait() }()

	hello, _ := newEnvelope("node.hello", Hello{NodeID: "b", Protocol: supportedProtocols(), AgentVersion: Version})
	for i := 0; i < 40; i++ {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), &websocket.DialOptions{
			HTTPHeader: http.Header{"Authorization": {"Bearer key-b"}}})
		if err != nil {
			cancel()
			t.Fatal(err)
		}
		if err := ws.Write(ctx, websocket.MessageText, hello); err != nil {
			t.Fatal(err)
		}
		_, msg, err := ws.Read(ctx)
		if err != nil {
			t.Fatalf("connection %d: no answer to the hello: %v", i, err)
		}
		var env Envelope
		if json.Unmarshal(msg, &env) != nil || env.Type != "node.welcome" {
			t.Fatalf("connection %d: the first message was %q, want node.welcome", i, env.Type)
		}
		ws.Close(websocket.StatusNormalClosure, "")
		cancel()
	}
}
