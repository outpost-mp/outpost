package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// NC-1: a job that outlived the last connection keeps sending while the node reconnects. The
// first message on every new connection must still be the hello, with that job listed as
// running; the controller closes a connection that starts with anything else.
func TestHelloIsTheFirstMessageOnANewConnection(t *testing.T) {
	type first struct {
		typ     string
		running []string
	}
	var mu sync.Mutex
	var firsts []first
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		conn.SetReadLimit(32 << 20)
		_, b, err := conn.Read(r.Context())
		if err != nil {
			return
		}
		var env Envelope
		var h Hello
		_ = json.Unmarshal(b, &env)
		_ = json.Unmarshal(env.Body, &h)
		mu.Lock()
		firsts = append(firsts, first{env.Type, h.RunningJobs})
		mu.Unlock()
		// Let the job's output through for a moment, then drop the node as a network blip would.
		ctx, cancel := context.WithTimeout(r.Context(), 20*time.Millisecond)
		defer cancel()
		for {
			if _, _, err := conn.Read(ctx); err != nil {
				return
			}
		}
	}))
	defer srv.Close()

	n := testNode(t)
	n.workRoot = t.TempDir()
	n.rpc = newRPCMgr(n)
	n.ext = newExtEngine(n)
	n.vllm = newVLLMMgr(n)
	n.cfg.NodeID, n.cfg.NodeKey = "nd_test", "key"
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	n.jobs["job_1"] = func() {}

	stop := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(1)
	go func() { // the running job's output, sent as fast as the connection takes it
		defer wg.Done()
		for {
			select {
			case <-stop:
				return
			default:
				_ = n.send("job.output", JobOutput{JobID: "job_1", Data: "x"})
			}
		}
	}()
	const rounds = 5
	for i := 0; i < rounds; i++ {
		if welcomed, err := n.session(); welcomed || err == nil {
			t.Fatalf("round %d: the stand-in controller never welcomes: %v %v", i, welcomed, err)
		}
	}
	close(stop)
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(firsts) != rounds {
		t.Fatalf("%d connections reached the controller, want %d", len(firsts), rounds)
	}
	for i, f := range firsts {
		if f.typ != "node.hello" {
			t.Errorf("connection %d began with %q, want node.hello", i, f.typ)
		} else if len(f.running) != 1 || f.running[0] != "job_1" {
			t.Errorf("connection %d: the hello lists %v as running, want job_1", i, f.running)
		}
	}
	n.connMu.Lock()
	left := n.conn
	n.connMu.Unlock()
	if left != nil {
		t.Error("a closed connection was left in place for senders")
	}
}
