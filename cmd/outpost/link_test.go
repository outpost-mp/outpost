package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func init() { fetchGiveUp = 2 * time.Second } // a controller that is really gone must not hold a test up

// badLink carries TCP connections to a server the way a bad network does: it can hold everything back, cut what is
// open and let nothing new through.
type badLink struct {
	l    net.Listener
	to   string
	down atomic.Bool // hold back: connections stay open and carry nothing
	rate atomic.Int64
	mu   sync.Mutex
	open []net.Conn
}

func newBadLink(t *testing.T, to string) *badLink {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	b := &badLink{l: l, to: to}
	go func() {
		for {
			in, err := l.Accept()
			if err != nil {
				return
			}
			out, err := net.Dial("tcp", to)
			if err != nil {
				in.Close()
				continue
			}
			for _, c := range []net.Conn{in, out} {
				// Small buffers, as on a real slow link. With the usual ones, which grow to megabytes, Linux lets the
				// sender go on only when a big part of them is empty, so a steady slow link looks stuck for seconds.
				_ = c.(*net.TCPConn).SetReadBuffer(64 << 10)
				_ = c.(*net.TCPConn).SetWriteBuffer(64 << 10)
			}
			b.mu.Lock()
			b.open = append(b.open, in, out)
			b.mu.Unlock()
			go b.carry(in, out)
			go b.carry(out, in)
		}
	}()
	t.Cleanup(func() { l.Close(); b.cut() })
	return b
}

func (b *badLink) addr() string { return b.l.Addr().String() }

func (b *badLink) cut() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, c := range b.open {
		c.Close()
	}
	b.open = nil
}

func (b *badLink) carry(to, from net.Conn) {
	defer to.Close()
	defer from.Close()
	buf := make([]byte, 16<<10)
	for {
		k, err := from.Read(buf)
		for b.down.Load() {
			time.Sleep(5 * time.Millisecond)
		}
		if r := b.rate.Load(); r > 0 {
			time.Sleep(time.Duration(int64(k) * int64(time.Second) / r))
		}
		if _, werr := to.Write(buf[:k]); werr != nil || err != nil {
			return
		}
	}
}

// mailRig is a controller and one real node with a badLink between them.
type mailRig struct {
	c    *Controller
	n    *Node
	link *badLink
}

func newMailRig(t *testing.T) *mailRig {
	t.Helper()
	g := newNodeLink(t)
	var open sync.WaitGroup
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Done()
		g.c.handleNodeWS(w, r)
	}))
	srv.Listener = movingListener{srv.Listener}
	srv.Config.ConnContext = withMoving
	srv.StartTLS()
	t.Cleanup(func() { srv.Close(); open.Wait() }) // before the data folder is removed
	link := newBadLink(t, srv.Listener.Addr().String())
	n := testNode(t)
	n.workRoot = t.TempDir()
	n.rpc, n.ext, n.vllm = newRPCMgr(n), newExtEngine(n), newVLLMMgr(n)
	n.cfg = NodeConfig{NodeID: "n1", NodeKey: "k1", Controller: "https://" + link.addr(), Fingerprint: certFingerprint(srv.Certificate().Raw)}
	return &mailRig{g.c, n, link}
}

// run keeps the node connected until the test ends.
func (r *mailRig) run(t *testing.T) {
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for {
			_, _ = r.n.session()
			select {
			case <-stop:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	}()
	t.Cleanup(func() {
		close(stop)
		r.link.down.Store(false)
		for { // more than once: the node may be connecting again just now
			r.link.cut()
			select {
			case <-done:
				return
			case <-time.After(50 * time.Millisecond):
			}
		}
	})
	r.online(t)
}

func (r *mailRig) online(t *testing.T) {
	t.Helper()
	waitUntil(t, "the node to be connected", func() bool {
		r.n.connMu.Lock()
		open := r.n.mail.open
		r.n.connMu.Unlock()
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		return open && r.c.peekLiveLocked("n1").conn != nil
	})
}

func (r *mailRig) job(id string) (status string) {
	r.c.mu.Lock()
	defer r.c.mu.Unlock()
	return r.c.jobs[id].Status
}

func (r *mailRig) waiting() int {
	r.n.mail.mu.Lock()
	defer r.n.mail.mu.Unlock()
	return len(r.n.mail.items)
}

func quickLink(t *testing.T, alive, dead time.Duration) {
	a, d := aliveEvery, linkDead
	aliveEvery, linkDead = alive, dead
	t.Cleanup(func() { aliveEvery, linkDead = a, d })
}

// What a node has to say while the link is down arrives once it is back, exactly once, and is then forgotten.
func TestResultsOutlastACut(t *testing.T) {
	quickLink(t, 50*time.Millisecond, 10*time.Second)
	r := newMailRig(t)
	r.c.jobs["j1"] = &JobRec{ID: "j1", NodeID: "n1", Kind: "exec", Status: "running"}
	r.c.jobs["j2"] = &JobRec{ID: "j2", NodeID: "n1", Kind: "exec", Status: "running"}
	r.n.mu.Lock()
	r.n.jobs["j1"], r.n.jobs["j2"] = func() {}, func() {}
	r.n.mu.Unlock()
	r.run(t)

	r.link.down.Store(true)
	r.link.cut()
	waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn == nil })
	r.n.mu.Lock()
	delete(r.n.jobs, "j1") // it ended while the link was down; j2 still runs
	r.n.mu.Unlock()
	if err := r.n.send("job.result", JobResult{JobID: "j1", Status: "succeeded"}); err != nil {
		t.Fatalf("a result was refused while the link is down: %v", err)
	}
	if err := r.n.send("node.heartbeat", Heartbeat{}); err == nil {
		t.Error("a heartbeat that went nowhere counts as sent")
	}
	r.link.down.Store(false)
	r.online(t)
	waitUntil(t, "the result", func() bool { return r.job("j1") == "succeeded" })
	if s := r.job("j2"); s != "running" {
		t.Errorf("the job that still runs is %s", s)
	}
	waitUntil(t, "the confirmation", func() bool { return r.waiting() == 0 })
}

// A report the controller had taken, but could not confirm before the link broke, is sent again and not counted twice.
func TestReportsAreTakenOnce(t *testing.T) {
	quickLink(t, time.Hour, time.Hour) // nothing is confirmed
	r := newMailRig(t)
	r.run(t)
	events := func() int {
		r.c.mu.Lock()
		defer r.c.mu.Unlock()
		return int(r.c.peekLiveLocked("n1").mail.got)
	}
	for range 3 {
		if err := r.n.send("ws.closed", struct{}{}); err != nil {
			t.Fatal(err)
		}
	}
	waitUntil(t, "three reports", func() bool { return events() == 3 })
	if r.waiting() != 3 {
		t.Fatalf("%d reports wait for a confirmation, want 3", r.waiting())
	}
	r.c.mu.Lock()
	run := r.c.peekLiveLocked("n1").mail.run
	r.c.mu.Unlock()
	for seq, want := range map[int64]bool{1: false, 3: false} {
		if r.c.takeMail("n1", run, seq) != want {
			t.Errorf("report %d after report 3: taken again", seq)
		}
	}
	if !r.c.takeMail("n1", "another run", 1) {
		t.Error("the first report after a restart of the node counts as an old one")
	}
	r.link.cut()
	waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return !r.n.mail.open })
	r.online(t)
	if err := r.n.send("ws.closed", struct{}{}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the fourth report", func() bool { return events() == 4 })
}

// Silence on the link ends the connection long before the system would notice.
func TestSilentLinkIsReplaced(t *testing.T) {
	quickLink(t, 50*time.Millisecond, 2*time.Second)
	r := newMailRig(t)
	r.run(t)
	r.n.connMu.Lock()
	first := r.n.conn
	r.n.connMu.Unlock()
	time.Sleep(3 * time.Second)
	r.n.connMu.Lock()
	same := r.n.conn == first
	r.n.connMu.Unlock()
	if !same {
		t.Fatal("an idle but working link was dropped")
	}
	r.link.down.Store(true)
	waitUntil(t, "the node to give the connection up", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn != first })
}

// Both ends work as before with an older one on the other side.
func TestLinkMailWithOlderVersions(t *testing.T) {
	quickLink(t, 20*time.Millisecond, time.Hour)
	g := newNodeLink(t) // an older node: no feature in its hello
	h := helloNow()
	h.RunID = "run1"
	l := g.connect("k1", h)
	ctx, cancel := context.WithTimeout(t.Context(), 300*time.Millisecond)
	defer cancel()
	for {
		_, b, err := l.Read(ctx)
		if err != nil {
			break
		}
		if bytes.Contains(b, []byte("node.alive")) {
			t.Fatal("an older node was sent node.alive")
		}
	}
	g.c.mu.Lock()
	if g.c.runOfLocked("n1") != "" {
		t.Error("an older node is taken for one that keeps its reports")
	}
	g.c.mu.Unlock()

	n := testNode(t) // an older controller: no Mail in its welcome
	if err := n.send("job.result", JobResult{JobID: "j"}); err == nil || len(n.mail.items) != 0 {
		t.Errorf("a result kept for a controller that never confirms: %v, %d", err, len(n.mail.items))
	}
}

func TestNodeMailLimitsAndDrops(t *testing.T) {
	swap(t, mailMax, 100)
	n := &Node{}
	m := &n.mail
	add := func(seq int64, typ, job string, size int) {
		m.add(mailItem{seq: seq, typ: typ, job: job, b: make([]byte, size)})
	}
	left := func() string {
		var s []string
		total := 0
		for _, it := range m.items {
			s = append(s, fmt.Sprint(it.seq))
			total += len(it.b)
		}
		if total != m.bytes {
			t.Errorf("counts %d bytes, holds %d", m.bytes, total)
		}
		return strings.Join(s, " ")
	}
	add(1, "job.output", "a", 40)
	add(2, "job.result", "b", 40)
	add(3, "job.output", "a", 40)
	add(4, "op.status", "", 10)
	if got := left(); got != "2 3 4" {
		t.Errorf("over the limit the oldest output goes: left %s", got)
	}
	add(5, "job.result", "c", 90)
	if got := left(); got != "4 5" {
		t.Errorf("then the oldest results: left %s", got)
	}
	if ids := m.finishedJobs(); !reflect.DeepEqual(ids, []string{"c"}) {
		t.Errorf("finished jobs: %v", ids)
	}
	n.dropJobMail("nobody")
	n.mailConfirmed(3)
	if len(n.mail.items) != 2 {
		t.Errorf("%d reports left, want 2", len(n.mail.items))
	}
	n.dropJobMail("")
	if len(n.mail.items) != 1 || n.mail.items[0].seq != 4 {
		t.Errorf("giving up the jobs also dropped other reports: %+v", n.mail.items)
	}
	n.mailConfirmed(4)
	add(6, "job.output", "late", 5) // a command that ended only after its job was given up
	add(7, "op.status", "", 5)
	n.mailConfirmed(5)
	if len(n.mail.items) != 1 || n.mail.items[0].seq != 7 {
		t.Errorf("job data is kept for a controller that gave the jobs up: %+v", n.mail.items)
	}
	n.mailConfirmed(7)
	if n.mail.items != nil || n.mail.bytes != 0 {
		t.Error("something is left after the last confirmation")
	}
	for _, c := range []struct {
		typ  string
		body any
		want bool
	}{
		{"op.status", OpStatus{State: "done"}, true},
		{"op.status", OpStatus{State: "downloading", BytesDone: 5}, false},
		{"node.update_status", UpdateStatus{State: "failed"}, true},
		{"node.update_status", UpdateStatus{State: "downloading", BytesDone: 5}, false},
		{"node.heartbeat", Heartbeat{}, false},
	} {
		if _, ok := isMail(c.typ, c.body); ok != c.want {
			t.Errorf("isMail(%s %+v) = %v", c.typ, c.body, ok)
		}
	}
}

// A big message on a slow link takes longer than the limit for silence, on both sides, and still arrives; one that does not
// move at all ends.
//
// The limit is short so that the test is quick. A machine that stands still for that long (the lab's Windows machine,
// while it pages) loses the connection with nothing wrong in the program, so a cut is tried once more with four times the
// limit. A limit on the whole message would fail both: the message always takes more than twice as long as the limit.
func TestBigMessageOnASlowLink(t *testing.T) {
	for _, limit := range []time.Duration{2500 * time.Millisecond, 10 * time.Second} {
		var cut string
		if !t.Run(limit.String(), func(t *testing.T) { cut = bigMessageOnASlowLink(t, limit) }) || cut == "" {
			return
		}
		t.Log(cut)
	}
	t.Error("the connection was cut with both limits")
}

// bigMessageOnASlowLink is one try of TestBigMessageOnASlowLink. It says what happened when the big message did not get
// through on its first connection, and "" when it did and the rest was checked too.
func bigMessageOnASlowLink(t *testing.T, limit time.Duration) (cut string) {
	quickLink(t, 50*time.Millisecond, limit)
	old := writeStuck
	writeStuck = limit
	t.Cleanup(func() { writeStuck = old }) // after the rig is gone
	r := newMailRig(t)
	r.c.jobs["big"] = &JobRec{ID: "big", NodeID: "n1", Kind: "exec", Status: "running"}
	r.n.jobs["big"] = func() {}
	r.run(t)
	r.n.connMu.Lock()
	first := r.n.conn
	// As in newBadLink, for the node's own end: how much Linux keeps there differs between machines.
	if tc, ok := r.n.link.Conn.(*net.TCPConn); !ok || tc.SetWriteBuffer(64<<10) != nil {
		t.Error("the node's send buffer keeps its size")
	}
	r.n.connMu.Unlock()
	r.link.rate.Store(int64(float64(1<<20) * float64(2500*time.Millisecond) / float64(limit))) // 6 MB in 2.4 times the limit
	start := time.Now()
	if err := r.n.send("job.result", JobResult{JobID: "big", Status: "succeeded", Output: json.RawMessage(`{"stdout_tail":"` + strings.Repeat("x", 6<<20) + `"}`)}); err != nil {
		t.Fatal(err)
	}
	replaced := func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn != first }
	// A cut ends the wait at once: sending the message again can take longer than the test waits.
	waitUntil(t, "the result", func() bool { return replaced() || r.job("big") != "running" })
	took := time.Since(start)
	if replaced() {
		return fmt.Sprintf("the connection was replaced before the message was through (after %s, limit %s)", took, limit)
	}
	if r.job("big") != "succeeded" {
		t.Fatalf("the job is %s", r.job("big"))
	}
	if took < 2*limit {
		t.Fatalf("too quick to prove anything: %s", took)
	}

	r.c.mu.Lock()
	nc := r.c.peekLiveLocked("n1").conn
	r.c.mu.Unlock()
	if nc.link == nil {
		t.Fatal("the controller does not watch its end of the connection")
	}
	r.link.down.Store(true)
	gaveUp := make(chan error, 1)
	go func() { gaveUp <- nc.send("node.settings", strings.Repeat("x", 20<<20)) }()
	if waitChan(t, gaveUp, "the controller to give up") == nil {
		t.Error("20 MB went into a link that carries nothing")
	}
	return ""
}

// The controller does not take a node for gone while part of a big message still comes in.
func TestSweepSeesBytesArriving(t *testing.T) {
	c := chatController(t)
	now := time.Now()
	moving := newMovingConn(nil)
	c.mu.Lock()
	c.liveLocked("n").conn = &nodeConn{link: moving}
	c.liveLocked("n").lastSeen = now.Add(-5 * time.Minute)
	c.mu.Unlock()
	c.sweepOnce(now)
	c.mu.Lock()
	here := c.peekLiveLocked("n").conn != nil
	c.mu.Unlock()
	if !here {
		t.Fatal("a node whose message is still arriving was dropped")
	}
	// Its jobs have a minute from the last byte, not from the last whole message.
	c.mu.Lock()
	seen := c.peekLiveLocked("n").lastSeen
	c.mu.Unlock()
	if now.Sub(seen) > time.Second {
		t.Errorf("last seen %s ago", now.Sub(seen))
	}
}

// A wait for a copy or a load outlasts a short cut, and ends early when the node cannot be doing it any more.
func TestWaitForAnOperationOutlastsACut(t *testing.T) {
	quickLink(t, 50*time.Millisecond, 10*time.Second)
	r := newMailRig(t)
	r.run(t)
	wait := func(target string) chan error {
		done := make(chan error, 1)
		go func() {
			done <- r.c.waitNodeOpState(context.Background(), "n1", "model.push", target, 30*time.Second, "done")
		}()
		time.Sleep(100 * time.Millisecond) // the wait has begun
		return done
	}
	cut := func() {
		r.link.cut()
		waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return !r.n.mail.open })
	}
	ended := func(done chan error) error {
		select {
		case err := <-done:
			return err
		case <-time.After(10 * time.Second):
			t.Fatal("still waiting")
			return nil
		}
	}

	end := r.n.opBegin("model.push", "m")
	done := wait("m")
	cut()
	r.n.opStatus("model.push", "m", "done", 1, 1, "") // it ends while the node is away
	end()
	if err := ended(done); err != nil {
		t.Errorf("a copy that ended during a cut: %v", err)
	}
	r.online(t)

	done = wait("never")
	cut()
	if err := ended(done); !errors.Is(err, errNodeAway) || !strings.Contains(err.Error(), "never got this request") {
		t.Errorf("a request that was lost on the way: %v", err)
	}
	r.online(t)

	done = wait("other")
	r.c.mu.Lock()
	r.c.peekLiveLocked("n1").mail.run = "a new run" // as after a hello from the restarted program
	r.c.mu.Unlock()
	if err := ended(done); !errors.Is(err, errNodeAway) || !strings.Contains(err.Error(), "restarted") {
		t.Errorf("the node restarted: %v", err)
	}
}

func TestNodeConnSoon(t *testing.T) {
	c := chatController(t)
	away := func(run string, seen time.Duration) error {
		c.mu.Lock()
		c.peekLiveLocked("n").conn = nil
		c.liveLocked("n").mail = &mailBox{run: run}
		c.liveLocked("n").lastSeen = time.Now().Add(-seen)
		c.mu.Unlock()
		ctx, cancel := context.WithTimeout(t.Context(), 600*time.Millisecond)
		defer cancel()
		_, err := c.nodeConnSoon(ctx, "n")
		return err
	}
	if err := away("", 0); !errors.Is(err, errNodeAway) {
		t.Errorf("an older node: %v", err)
	}
	if err := away("r", 2*nodeAwayMax); !errors.Is(err, errNodeAway) {
		t.Errorf("a node that is long gone: %v", err)
	}
	if err := away("r", time.Second); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a node that just dropped out is not waited for: %v", err)
	}
	time.AfterFunc(100*time.Millisecond, func() { c.mu.Lock(); c.liveLocked("n").conn = &nodeConn{}; c.mu.Unlock() })
	if nc, err := c.nodeConnSoon(t.Context(), "n"); nc == nil || err != nil {
		t.Errorf("it came back: %v", err)
	}
}

// A download from the controller goes on after every cut, and only a cut is tried again.
func TestFetchFileGoesOnAfterCuts(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 40<<10)
	var asked, sent atomic.Int64
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		switch r.URL.Path {
		case "/gone":
			http.Error(w, "no", 404)
			return
		case "/dead":
			panic(http.ErrAbortHandler)
		}
		from := int64(0)
		if s := r.Header.Get("Range"); s != "" {
			fmt.Sscanf(s, "bytes=%d-", &from)
			w.WriteHeader(http.StatusPartialContent)
		}
		k, _ := w.Write(data[from:min(from+200<<10, int64(len(data)))])
		sent.Add(int64(k))
		if from+int64(k) < int64(len(data)) {
			w.(http.Flusher).Flush()
			panic(http.ErrAbortHandler) // cut
		}
	}))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(t.TempDir(), "f")
	if err := n.fetchFile("/f", dst, sumHex(data), int64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) {
		t.Fatal("the file differs from the original")
	}
	if sent.Load() > int64(len(data))+1<<20 || asked.Load() < 3 {
		t.Errorf("%d bytes in %d requests for a file of %d", sent.Load(), asked.Load(), len(data))
	}

	asked.Store(0)
	if err := n.fetchFile("/gone", dst+"2", "", 10, nil); err == nil || !strings.Contains(err.Error(), "404") || asked.Load() != 1 {
		t.Errorf("a refusal: %v after %d requests", err, asked.Load())
	}
	asked.Store(0)
	if err := n.fetchFileWatched(context.Background(), "/dead", dst+"3", "", 10, nil, nil, 1500*time.Millisecond); err == nil || asked.Load() < 2 {
		t.Errorf("nothing ever arrives: %v after %d requests", err, asked.Load())
	}
	good := n.cfg.Fingerprint
	n.cfg.Fingerprint = otherFingerprint(good)
	start := time.Now()
	if err := n.fetchFile("/f", dst+"4", "", 10, nil); err == nil || time.Since(start) > 5*time.Second {
		t.Errorf("another certificate: %v after %s", err, time.Since(start))
	}
}

func TestJoinTriesAgainAfterACut(t *testing.T) {
	old := joinPause
	joinPause = 10 * time.Millisecond
	defer func() { joinPause = old }()
	var asked atomic.Int32
	answer := func(w http.ResponseWriter) { _ = json.NewEncoder(w).Encode(JoinResponse{NodeID: "nd", NodeKey: "k"}) }
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if asked.Add(1) < 3 {
			_, _ = io.ReadAll(r.Body)
			panic(http.ErrAbortHandler)
		}
		answer(w)
	}))
	defer srv.Close()
	token := encodeJoinToken(srv.URL, certFingerprint(srv.Certificate().Raw), "s")
	if cfg, err := doJoin(token, "box", nil); err != nil || cfg.NodeID != "nd" || asked.Load() != 3 {
		t.Fatalf("join: %+v %v after %d requests", cfg, err, asked.Load())
	}
	asked.Store(0)
	answer = func(w http.ResponseWriter) {
		w.WriteHeader(403)
		_ = json.NewEncoder(w).Encode(errf("forbidden", false, "used"))
	}
	if _, err := doJoin(token, "box", nil); err == nil || !strings.Contains(err.Error(), "make a new one") {
		t.Errorf("the code was used up by a try that was cut: %v", err)
	}
	asked.Store(10)
	if _, err := doJoin(token, "box", nil); err == nil || !strings.Contains(err.Error(), "join refused") || asked.Load() != 11 {
		t.Errorf("a plain refusal: %v", err)
	}
}

// The person is told which pooled node went away, not that llama-server printed a stack trace.
func TestLostPoolHelperIsNamed(t *testing.T) {
	h := fakeHelper(t, "tok")
	link := newBadLink(t, h.Addr)
	h.Addr, h.Name = link.addr(), "attic"
	fwds, addrs, err := startRPCForwards([]RPCPeer{h})
	if err != nil {
		t.Fatal(err)
	}
	defer stopRPCForwards(fwds)
	if err := echoVia(t, addrs[0]); err != nil {
		t.Fatal(err)
	}
	time.Sleep(100 * time.Millisecond)
	if got := cutHelper(fwds); got != "" {
		t.Fatalf("llama-server closed the connection itself, blamed on %s", got)
	}
	c, err := net.Dial("tcp", addrs[0])
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	_, _ = c.Write([]byte("x"))
	if _, err := io.ReadFull(c, make([]byte, 1)); err != nil {
		t.Fatal(err)
	}
	link.cut()
	_, _ = c.Read(make([]byte, 1)) // ends as llama-server's end does
	if got := cutHelper(fwds); got != "attic" {
		t.Fatalf("the lost helper is %q", got)
	}
	o := chatStreamOpts{model: "m", start: time.Now(), cut: func() string { return cutHelper(fwds) }}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	_, e := readChatStream(ctx, ctx, cancel, strings.NewReader("data: {\"choices\":[{\"delta\":{\"content\":\"A\"}}]}\n\n"), o, func(bool, string) {}, nil, nil)
	if e == nil || !isNodeProblem(e) || !strings.Contains(e.Message, errModelStopped) || !strings.Contains(e.Message, "attic") {
		t.Fatalf("the answer's error: %+v", e)
	}
}

// While a big message is being written, the bytes that leave show that the link works: the reader may be waiting for
// the writer. Otherwise only what arrives counts, because small messages vanish into a dead connection for a long time.
func TestHeardWhileWriting(t *testing.T) {
	var mu sync.Mutex
	m := newMovingConn(nil)
	old, now := time.Now().Add(-time.Hour), time.Now()
	m.in.Store(int64(old.Sub(procStarted)))
	m.out.Store(int64(now.Sub(procStarted)))
	if got := m.heard(&mu); got.Sub(old).Abs() > time.Millisecond {
		t.Errorf("idle: heard at %s", got)
	}
	mu.Lock()
	if got := m.heard(&mu); got.Sub(now).Abs() > time.Millisecond {
		t.Errorf("writing: heard at %s", got)
	}
	mu.Unlock()
	if !(*movingConn)(nil).heard(&mu).IsZero() {
		t.Error("a connection that is not watched was heard")
	}

	// Confirming reports never waits for a write.
	n := &Node{}
	n.connMu.Lock()
	defer n.connMu.Unlock()
	n.mail.add(mailItem{seq: 1, b: []byte("x")})
	done := make(chan struct{})
	go func() { n.mailConfirmed(1); n.dropJobMail("j"); close(done) }()
	select {
	case <-done:
	case <-time.After(testPatience):
		t.Fatal("the reader waits for the writer")
	}
}

// A long backlog goes out in order, only from where the controller has it, and the node listens meanwhile.
func TestBacklogGoesOnWhereItStopped(t *testing.T) {
	quickLink(t, time.Hour, time.Hour)
	r := newMailRig(t)
	r.run(t)
	for i := range 5 {
		r.n.opStatus("model.push", fmt.Sprint("m", i), "done", 0, 0, "")
	}
	got := func() int64 { r.c.mu.Lock(); defer r.c.mu.Unlock(); return r.c.peekLiveLocked("n1").mail.got }
	waitUntil(t, "five reports", func() bool { return got() == 5 })
	r.link.down.Store(true)
	r.link.cut()
	waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn == nil })
	for i := range 40 {
		r.n.opStatus("model.push", "late", fmt.Sprint("step ", i), 0, 0, strings.Repeat("x", 100<<10))
	}
	r.n.opStatus("model.push", "late", "done", 0, 0, "")
	r.link.rate.Store(2 << 20)
	r.link.down.Store(false)
	waitUntil(t, "the welcome", func() bool { return r.waiting() == 41 }) // the first five were confirmed by it
	r.c.mu.Lock()
	nc := r.c.peekLiveLocked("n1").conn
	r.c.mu.Unlock()
	if nc == nil {
		t.Fatal("not connected")
	}
	if err := nc.send("node.alive", NodeAlive{Got: 6}); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the node to hear a confirmation", func() bool { return r.waiting() == 40 })
	if got() == 46 {
		t.Fatal("too quick to prove anything")
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	if _, err := r.c.nodeConnSoon(ctx, "n1"); err != nil {
		t.Fatal(err)
	}
	if got() != 46 {
		t.Errorf("a new request goes out with %d of 46 reports in", got())
	}
	r.c.mu.Lock()
	st := r.c.opResultLocked("n1", "model.push", "late")
	r.c.mu.Unlock()
	if st == nil || st.State != "done" {
		t.Errorf("the last report is %+v", st)
	}
}

// Two requests for the same file never write to it at the same time.
func TestSameFileIsFetchedOnceAtATime(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 16<<10)
	var open, most atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		most.Store(max(most.Load(), open.Add(1)))
		defer open.Add(-1)
		_, _ = w.Write(data[:len(data)/2])
		w.(http.Flusher).Flush()
		time.Sleep(200 * time.Millisecond)
		_, _ = w.Write(data[len(data)/2:])
	}))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(t.TempDir(), "f")
	var wg sync.WaitGroup
	for range 3 {
		wg.Go(func() {
			if err := n.fetchFile("/f", dst, sumHex(data), int64(len(data)), nil); err != nil {
				t.Error(err)
			}
		})
	}
	wg.Wait()
	if b, _ := os.ReadFile(dst); !bytes.Equal(b, data) || most.Load() != 1 {
		t.Errorf("%d at a time; the file is whole: %v", most.Load(), bytes.Equal(b, data))
	}
}

// Which end broke is read from the error io.Copy gives, whatever it is wrapped in.
func TestWriteFailed(t *testing.T) {
	inner := &net.OpError{Op: "write", Err: errors.New("reset")}
	if !writeFailed(&net.OpError{Op: "readfrom", Err: inner}) || !writeFailed(&net.OpError{Op: "writeto", Err: inner}) || !writeFailed(inner) {
		t.Error("a failed write is not seen")
	}
	if writeFailed(nil) || writeFailed(io.EOF) || writeFailed(&net.OpError{Op: "writeto", Err: &net.OpError{Op: "read", Err: errors.New("reset")}}) {
		t.Error("a failed read counts as a write")
	}
}

// Every file of every job is copied under a name of its own, so a name must not outlive its copies.
func TestOneCopyAtATimeAndNothingKept(t *testing.T) {
	n := &Node{}
	var now, most, ran atomic.Int32
	var wg sync.WaitGroup
	for i := range 40 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			end := n.oneCopy(fmt.Sprint("file ", i%2))
			defer end()
			if i%2 == 0 {
				most.Store(max(most.Load(), now.Add(1)))
				time.Sleep(time.Millisecond)
				now.Add(-1)
			}
			ran.Add(1)
		}()
	}
	wg.Wait()
	if most.Load() != 1 || ran.Load() != 40 {
		t.Errorf("%d copies of one file at once, %d ran", most.Load(), ran.Load())
	}
	if len(n.copies.by) != 0 {
		t.Errorf("%d names kept", len(n.copies.by))
	}
}
