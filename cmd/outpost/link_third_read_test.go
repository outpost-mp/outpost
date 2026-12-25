package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// A message that takes long to handle in the node's reader (here: a lock that is held) is not silence on the link: no
// bytes are seen to arrive meanwhile only because nothing reads.
func TestBusyReaderIsNotASilentLink(t *testing.T) {
	quickLink(t, 50*time.Millisecond, time.Second)
	r := newMailRig(t)
	r.run(t)
	r.n.connMu.Lock()
	first := r.n.conn
	r.n.connMu.Unlock()
	r.c.mu.Lock()
	nc := r.c.peekLiveLocked("n1").conn
	r.c.mu.Unlock()

	r.n.mu.Lock() // job.cancel waits for this in the reader
	if err := nc.send("job.cancel", JobCancel{JobID: "none"}); err != nil {
		r.n.mu.Unlock()
		t.Fatal(err)
	}
	time.Sleep(2500 * time.Millisecond)
	r.n.mu.Unlock()
	time.Sleep(500 * time.Millisecond) // a connection that was closed meanwhile is given up once the reader goes on
	r.n.connMu.Lock()
	same := r.n.conn == first
	r.n.connMu.Unlock()
	if !same {
		t.Fatal("a working link was dropped while the node handled a message")
	}
	// A link that goes silent after that is still noticed.
	r.link.down.Store(true)
	waitUntil(t, "the node to give the silent connection up", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn != first })
}

// Silence is counted from when the reader reads again, and by the program's own count of time, not by the clock.
func TestHeardCountsFromWhenTheReaderIsFree(t *testing.T) {
	var mu sync.Mutex
	m := newMovingConn(nil)
	if at := m.in.Load(); at < 0 || at > monoNow() {
		t.Fatalf("the time bytes arrived is %d, not a count since the program started (now %d): a clock that is set would move it", at, monoNow())
	}
	hourAgo := monoNow() - int64(time.Hour)
	m.in.Store(hourAgo)
	if d := time.Since(m.heard(&mu)); d < 59*time.Minute || d > 61*time.Minute {
		t.Fatalf("idle for an hour: heard %s ago", d)
	}
	m.handling()
	if d := time.Since(m.heard(&mu)); d > time.Minute {
		t.Errorf("the reader is handling a message: heard %s ago", d)
	}
	m.reading()
	if d := time.Since(m.heard(&mu)); d > time.Minute {
		t.Errorf("the reader has just become free: heard %s ago", d)
	}
	m.free.Store(hourAgo)
	if d := time.Since(m.heard(&mu)); d < 59*time.Minute {
		t.Errorf("free and silent for an hour: heard %s ago", d)
	}
	closed := make(chan struct{})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	m.handling()
	go watchLink(ctx, m, &mu, 100*time.Millisecond, func() { close(closed) })
	select {
	case <-closed:
		t.Fatal("the link was closed while its reader was busy")
	case <-time.After(400 * time.Millisecond):
	}
	m.reading()
	select {
	case <-closed:
	case <-time.After(5 * time.Second):
		t.Fatal("a silent link was not closed once its reader was free")
	}
	(*movingConn)(nil).handling() // a connection that is not watched
	(*movingConn)(nil).reading()
}

// Closing a workspace does not hold the reader up: the message after it is handled while the close still runs.
func TestWorkspaceCloseRunsBesideTheReader(t *testing.T) {
	quickLink(t, 50*time.Millisecond, 10*time.Second)
	r := newMailRig(t)
	r.run(t)
	dir := r.n.wsDir("ws_j1")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.c.mu.Lock()
	nc := r.c.peekLiveLocked("n1").conn
	r.c.mu.Unlock()
	chat := strings.Repeat("ab", 16)
	since := time.Now()

	r.n.mu.Lock() // the close waits for this, as it would for a slow disk
	err := nc.send("ws.close", WSClose{WorkspaceID: "ws_j1"})
	if err == nil {
		err = nc.send("kv.drop", KVDrop{IDs: []string{chat}})
	}
	deadline := time.Now().Add(5 * time.Second)
	for err == nil && !r.n.kvIsDropped(chat, since) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	handled := r.n.kvIsDropped(chat, since)
	r.n.mu.Unlock()
	if err != nil {
		t.Fatal(err)
	}
	if !handled {
		t.Fatal("the message after ws.close waited for the workspace to be closed")
	}
	waitUntil(t, "the workspace to be deleted", func() bool { _, err := os.Stat(dir); return os.IsNotExist(err) })
}

// A report is taken and acted on in one step, so that two connections of one node (the old one still has reports in
// hand when the new one brings the next) cannot act on them out of order.
func TestReportsOfTwoConnectionsStayInOrder(t *testing.T) {
	for range 10 { // one round alone lets the fault through now and then
		reportsStayInOrder(t)
	}
}

func reportsStayInOrder(t *testing.T) {
	c := newNodeLink(t).c
	c.mu.Lock()
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n1", Kind: "exec", Status: "running"}
	c.liveLocked("n1").mail = &mailBox{run: "r"}
	c.mu.Unlock()
	const reports = 2000
	var wg sync.WaitGroup
	for range 4 { // each connection brings every report, in order
		wg.Go(func() {
			for seq := int64(1); seq <= reports; seq++ {
				b, _ := json.Marshal(JobOutput{JobID: "j", Seq: int(seq), Stream: "stdout", Data: "x"})
				c.handleNodeMail("n1", "r", &Envelope{Type: "job.output", Seq: seq, Body: b})
			}
		})
	}
	wg.Wait()
	c.mu.Lock()
	defer c.mu.Unlock()
	if got := len(c.jobs["j"].Chunks); got != reports {
		t.Fatalf("%d reports were acted on, want each of the %d once", got, reports)
	}
	for i, ch := range c.jobs["j"].Chunks {
		if ch.Seq != i+1 {
			t.Fatalf("report %d was acted on in place %d", ch.Seq, i+1)
		}
	}
}

// A result that arrives for a job the controller has given up changes nothing: whoever waited was told "lost".
func TestLateResultLeavesAnEndedJobAlone(t *testing.T) {
	c := newNodeLink(t).c
	ch := make(chan *JobResult, 1)
	c.mu.Lock()
	j := &JobRec{ID: "j", NodeID: "n1", Kind: "exec", Status: "running", wait: ch}
	c.jobs["j"] = j
	c.finishJobLocked(j, "lost", errf("lost", true, "node offline for more than 60 s"))
	ended := *j.Ended
	c.mu.Unlock()
	if res := <-ch; res.Status != "lost" {
		t.Fatalf("the waiter heard %q", res.Status)
	}
	b, _ := json.Marshal(JobResult{JobID: "j", Status: "succeeded"})
	c.handleNodeMessage("n1", &Envelope{Type: "job.result", Body: b})
	c.mu.Lock()
	defer c.mu.Unlock()
	if j.Status != "lost" || j.Result == nil || j.Result.Status != "lost" || !j.Ended.Equal(ended) {
		t.Errorf("a late result changed the job that was given up: %s, result %+v", j.Status, j.Result)
	}

	// A job that still runs takes its result as before.
	live := &JobRec{ID: "k", NodeID: "n1", Kind: "exec", Status: "running"}
	c.jobs["k"] = live
	b, _ = json.Marshal(JobResult{JobID: "k", Status: "succeeded"})
	c.mu.Unlock()
	c.handleNodeMessage("n1", &Envelope{Type: "job.result", Body: b})
	c.mu.Lock()
	if live.Status != "succeeded" || live.Ended == nil {
		t.Errorf("a running job's result was not taken: %s", live.Status)
	}
}

// The welcome's word on reports is taken before the reader starts, without waiting for a writer: a job that is
// dispatched right after the welcome and ends at once has its result kept.
func TestWelcomeOpensMailWithoutWaiting(t *testing.T) {
	n := &Node{}
	n.mail.welcomed(true)
	n.dropJobMail("") // as after a minute without the controller
	if _ = n.send("job.result", JobResult{JobID: "old"}); len(n.mail.items) != 0 {
		t.Fatal("test set-up: a result is kept although the jobs were given up")
	}
	n.connMu.Lock() // something is being written
	done := make(chan struct{})
	go func() { n.mail.welcomed(true); close(done) }()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("taking the welcome waits for a writer")
	}
	n.connMu.Unlock()
	if err := n.send("job.result", JobResult{JobID: "new"}); err != nil {
		t.Fatal(err)
	}
	if ids := n.mail.finishedJobs(); !slices.Equal(ids, []string{"new"}) {
		t.Errorf("results kept after the welcome: %v", ids)
	}
	n.mail.welcomed(false) // a controller that confirms nothing: reports are sent, not kept
	if err := n.send("job.result", JobResult{JobID: "x"}); err == nil {
		t.Error("a result for a controller that keeps no count was kept without a connection")
	}
}

// Every reason for "the node went away" is the wait's own, not the node's verdict on a build.
func TestNodeAwayIsNotARefusedBuild(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{"n": {ID: "n", Hello: &Hello{}}}}
	c.liveLocked("n").mail = &mailBox{run: "r"}
	w := &opWatch{node: "n", key: opKey("runtime", "v"), run: "r", conn: &nodeConn{}}
	var errs []error
	errs = append(errs, c.goneLocked(&opWatch{node: "n"}, time.Now())) // gone, and it keeps no reports
	c.liveLocked("n").conn = &nodeConn{}
	errs = append(errs, c.goneLocked(w, time.Now())) // back on a new connection, and not doing this
	c.peekLiveLocked("n").mail.run = "r2"
	errs = append(errs, c.goneLocked(w, time.Now())) // restarted
	texts := map[string]bool{}
	for _, err := range errs {
		if err == nil {
			t.Fatal("test set-up: the wait goes on")
		}
		texts[err.Error()] = true
		for _, e := range []error{err, fmt.Errorf("installing llama.cpp on n: %w", err), &buildRefused{err, "v", "b1"}} {
			if !errors.Is(e, errNodeAway) {
				t.Errorf("%q is not known as the node being away", e)
			}
			if nodeRefusedBuild(e) {
				t.Errorf("%q counts as the node's verdict on the build", e)
			}
		}
	}
	if len(texts) != 3 {
		t.Fatalf("test set-up: want three different reasons, got %v", texts)
	}
}

// A helper that has just come back sends what it kept before it is asked to lend: an old "failed" is not this start's.
func TestHelperStartWaitsForWhatTheNodeKept(t *testing.T) {
	hello := func() *Hello {
		h := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", Peer: &PeerInfo{Stream: true, Fingerprint: "ab", Port: 1}}
		v, _ := nodeVariant(h)
		h.Runtime = &RuntimeInfo{Build: "b200", Variant: v}
		return h
	}
	variant := hello().Runtime.Variant
	c := poolTestController(t)
	c.settings = defaultSettings()
	clearOps(c)
	setHB(c, map[string]*Heartbeat{})
	c.runtimes = map[string]*RuntimeRec{variant: {Build: "b200", Repo: llamaDefaultRepo}}
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	c.nodes["h1"] = &NodeRec{ID: "h1", Hello: hello()}
	got := recordingNode(t, c, "h1")
	c.mu.Lock()
	c.peekLiveLocked("h1").conn.behind = true
	c.mu.Unlock()

	done := make(chan error, 1)
	go func() {
		_, _, err := c.startHelper(context.Background(), "h1", hello(), "b200")
		done <- err
	}()
	time.Sleep(600 * time.Millisecond)
	if slices.Contains(got(), "rpc.start") {
		t.Fatal("the helper was asked to lend before it had sent what it kept")
	}
	c.mu.Lock()
	c.recordNodeOpLocked("h1", OpStatus{Op: "rpc", Target: "serve", State: "failed", Error: "an old failure"}) // from before the cut
	c.peekLiveLocked("h1").conn.behind = false                                                                 // node.mail_sent
	c.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); !slices.Contains(got(), "rpc.start"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the helper was never asked to lend")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("an old report answered the new request: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	c.mu.Lock()
	c.liveLocked("h1").hb = &Heartbeat{RPCEndpoint: "192.0.2.9:50052"}
	c.recordNodeOpLocked("h1", OpStatus{Op: "rpc", Target: "serve", State: "ready"})
	c.mu.Unlock()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("helper start: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the helper start did not end")
	}
}

// The same for a llama.cpp install: the request goes to the connection the node has now, after what it kept.
func TestRuntimeInstallWaitsForWhatTheNodeKept(t *testing.T) {
	h := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39"}
	variant, _ := nodeVariant(h)
	h.Runtime = &RuntimeInfo{Build: "b100", Variant: variant}
	c := poolTestController(t)
	c.settings = defaultSettings()
	clearOps(c)
	c.runtimes = map[string]*RuntimeRec{variant: {Build: "b200", Variant: variant, Repo: llamaDefaultRepo}}
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	c.nodes["a"] = &NodeRec{ID: "a", Hello: h}
	got := recordingNode(t, c, "a")
	c.mu.Lock()
	c.peekLiveLocked("a").conn.behind = true
	c.mu.Unlock()

	done := make(chan error, 1)
	go func() { done <- c.installRuntimeTry(context.Background(), "a", "b200") }()
	time.Sleep(600 * time.Millisecond)
	select {
	case err := <-done:
		t.Fatalf("test set-up: the install ended without asking the node: %v", err)
	default:
	}
	if slices.Contains(got(), "runtime.install") {
		t.Fatal("the install was asked for before the node had sent what it kept")
	}
	c.mu.Lock()
	c.recordNodeOpLocked("a", OpStatus{Op: "runtime", Target: variant, State: "failed", Error: "an old failure"})
	c.peekLiveLocked("a").conn.behind = false
	c.mu.Unlock()
	for deadline := time.Now().Add(5 * time.Second); !slices.Contains(got(), "runtime.install"); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the install was never asked for")
		}
	}
	select {
	case err := <-done:
		t.Fatalf("an old report answered the new request: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	c.setNodeOp("a", OpStatus{Op: "runtime", Target: variant, State: "done"})
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("install: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the install did not end")
	}
}

// On a real connection: the jobs' reports are kept again as soon as the welcome is read, while a write still holds
// the connection, not only once the kept reports go out.
func TestWelcomeIsTakenBeforeTheBacklog(t *testing.T) {
	quickLink(t, 50*time.Millisecond, 10*time.Second)
	r := newMailRig(t)
	r.run(t)
	shut := func() bool { r.n.mail.mu.Lock(); defer r.n.mail.mu.Unlock(); return r.n.mail.shut }
	for try := 0; ; try++ {
		if try == 30 {
			t.Skip("never caught a connection between its hello and its first report")
		}
		r.n.dropJobMail("") // as after a minute without the controller
		r.link.cut()
		waitUntil(t, "the node to notice", func() bool { r.n.connMu.Lock(); defer r.n.connMu.Unlock(); return r.n.conn == nil })
		caught := false
		for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); {
			r.n.connMu.Lock()
			if r.n.conn != nil {
				caught = !r.n.mail.open // the hello is out and the kept reports are not: hold the connection as a slow write would
				if !caught {
					r.n.connMu.Unlock()
				}
				break
			}
			r.n.connMu.Unlock()
		}
		if !caught {
			r.online(t)
			continue
		}
		deadline := time.Now().Add(3 * time.Second)
		for shut() && time.Now().Before(deadline) {
			time.Sleep(5 * time.Millisecond)
		}
		still := shut()
		r.n.connMu.Unlock()
		if still {
			t.Fatal("after the welcome, jobs' reports are not kept until a write lets go of the connection")
		}
		return
	}
}

// The node restarts after the request was sent and before the wait for it began, as a busy machine makes it happen.
func TestRestartJustBeforeTheWaitEndsIt(t *testing.T) {
	for _, again := range []bool{false, true} {
		c, _ := loadFixture(t)
		c.mu.Lock()
		c.liveLocked("a").mail = &mailBox{run: "r1"}
		c.mu.Unlock()
		c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "loading"})
		c.mu.Lock()
		c.liveLocked("a").mail = &mailBox{run: "r2"}
		c.mu.Unlock()
		if again { // the new run loads the model by itself: that is the load to wait for
			c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "loading"})
			time.AfterFunc(50*time.Millisecond, func() { c.setNodeOp("a", OpStatus{Op: "model.load", Target: "m", State: "ready"}) })
		}
		err := c.waitNodeOp(context.Background(), "a", "model.load", "m", 5*time.Second)
		if again && err != nil || !again && !errors.Is(err, errNodeAway) {
			t.Errorf("loads again %v: %v", again, err)
		}
	}
}
