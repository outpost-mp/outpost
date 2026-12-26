package main

import (
	"context"
	"net"
	"testing"
	"time"
)

// Stop pressed while the node is away, or on a link that is already dead without anybody having noticed: the node never
// got that cancel, and when it came back it went on with the job, for up to its whole time limit, for nobody.
func TestCancelReachesANodeThatWasAway(t *testing.T) {
	for name, noticed := range map[string]bool{"the controller knows that it is away": true, "the link is dead and nobody has noticed": false} {
		t.Run(name, func(t *testing.T) {
			quickLink(t, 50*time.Millisecond, 10*time.Second)
			r := newMailRig(t)
			r.c.jobs["j1"] = &JobRec{ID: "j1", NodeID: "n1", Kind: "inference", Status: "running"}
			r.c.jobs["j2"] = &JobRec{ID: "j2", NodeID: "n1", Kind: "inference", Status: "running"}
			stopped := make(chan string, 4)
			r.n.mu.Lock()
			r.n.jobs["j1"], r.n.jobs["j2"] = func() { stopped <- "j1" }, func() { stopped <- "j2" }
			r.n.mu.Unlock()
			r.run(t)

			r.link.down.Store(true)
			if noticed {
				r.link.cut()
				waitUntil(t, "the controller to notice", func() bool { return r.c.connOf("n1") == nil })
			}
			r.c.cancelJob("j1")
			r.link.cut()
			waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn == nil })
			r.link.down.Store(false)
			r.online(t)
			select {
			case id := <-stopped:
				if id != "j1" {
					t.Errorf("%s was stopped, and nobody asked for that", id)
				}
			case <-time.After(3 * time.Second):
				t.Error("the node is back and still runs the job that was stopped")
			}
			if s := r.job("j2"); s != "running" {
				t.Errorf("the other job is %s", s)
			}
		})
	}
}

// Once a job's kept output is full, nothing more is added: a short piece that still fitted used to land behind the gap,
// as if it followed what was before it.
func TestJobOutputEndsWhereItIsCut(t *testing.T) {
	g := newNodeLink(t)
	j := &JobRec{ID: "j1", NodeID: "n1", Kind: "exec", Status: "running", OutBytes: maxJobOutputBytes - 10}
	g.c.jobs["j1"] = j
	for i, s := range []string{"longer than ten bytes", "end"} {
		b, _ := makeEnvelope("job.output", JobOutput{JobID: "j1", Seq: i, Stream: "stdout", Data: s})
		g.c.handleNodeMessage("n1", &b)
	}
	if len(j.Chunks) != 0 || !j.Truncated {
		t.Errorf("kept %+v behind the cut (truncated %v)", j.Chunks, j.Truncated)
	}
}

// A node that lost its connection and came back while the controller fetched a job's files is told on its new connection
// that they can go. On the old one the word was lost, and the files stayed for half an hour.
func TestFetchedFilesAreReleasedOnTheNewConnection(t *testing.T) {
	g := newNodeLink(t)
	peer, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer peer.Close()
	hello := Hello{Protocol: []int{ProtocolVersion}, AgentVersion: Version, RunID: "r1", Peer: &PeerInfo{Port: peer.Addr().(*net.TCPAddr).Port, Fingerprint: certFingerprint([]byte("x"))}}
	connect := func() *linkConn {
		before := g.c.connOf("n1")
		l := g.dial("k1")
		l.say("node.hello", hello)
		waitUntil(t, "the connection", func() bool { nc := g.c.connOf("n1"); return nc != nil && nc != before })
		return l
	}
	connect()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	back := make(chan *linkConn, 1)
	go func() {
		conn, err := peer.Accept()
		if err != nil {
			return
		}
		back <- connect()
		conn.Close()
		cancel()
	}()
	_, _ = g.c.fetchJobFiles(ctx, "n1", "j1", []FileEntry{{Path: "big.bin", Bytes: 5 << 20, SHA256: certFingerprint([]byte("y")), Blob: true}}, t.TempDir(), nil)
	l := <-back
	for {
		env, code := l.next()
		if code != 0 {
			t.Fatalf("the connection ended (%d) without a word about the files", code)
		}
		if env.Type == "ws.close" {
			return
		}
	}
}
