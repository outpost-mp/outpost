package main

// Replays of waits on the controller whose end never came (docs/roadmap/controller-hangs.md). Each test makes the
// thing that is waited for stay away and expects the wait to end all the same. None waits for time to pass to hit a
// moment: limits are shortened or set into the past.

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// quietNode connects node id to c as a node that hears everything and answers nothing. It returns the types of the
// messages the node was sent.
func quietNode(t *testing.T, c *Controller, id string) <-chan string {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		defer conn.CloseNow()
		c.mu.Lock()
		c.liveLocked(id).conn = &nodeConn{conn: conn}
		c.liveLocked(id).lastSeen = time.Now()
		c.mu.Unlock()
		holdConn(conn)
	}))
	t.Cleanup(srv.Close)
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	ws, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	got := make(chan string, 16)
	go func() {
		for {
			_, b, err := ws.Read(ctx)
			if err != nil {
				return
			}
			var env Envelope
			json.Unmarshal(b, &env)
			select {
			case got <- env.Type:
			default:
			}
		}
	}()
	waitUntil(t, "the quiet node to connect", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		nc := c.peekLiveLocked(id).conn
		return nc != nil && nc.conn != nil // some rigs start with an empty one, which every send fails on
	})
	return got
}

// A node that goes on sending heartbeats but never reports the end of a job (its program for the job hangs where the
// job's own time limit does not reach) left whoever waited for the result waiting for good: a task until somebody
// pressed Stop, the Artifacts index on "indexing" with the node's turn for embeddings taken, a speed check with the
// node held back for everything else. The controller now gives such a job up some time after its limit.
func TestJobTheNodeNeverReportsIsGivenUp(t *testing.T) {
	c := chatController(t)
	got := quietNode(t, c, "n")
	type answer struct {
		out *InferenceOutput
		err error
	}
	done := make(chan answer, 1)
	go func() {
		out, err := c.runInferenceJob(context.Background(), "n", InferenceSpec{}, "test", time.Minute) // a context nobody ends
		done <- answer{out, err}
	}()
	var job *JobRec
	waitUntil(t, "the job to be sent", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		for _, j := range c.jobs {
			job = j
		}
		return job != nil
	})
	if typ := <-got; typ != "job.dispatch" {
		t.Fatalf("the node was sent %q first, want job.dispatch", typ)
	}

	c.sweepOnce(time.Now()) // inside its time: the wait goes on
	select {
	case a := <-done:
		t.Fatalf("the job was given up within its time limit: %v", a.err)
	case <-time.After(50 * time.Millisecond):
	}
	c.mu.Lock()
	if want := monoNow() + int64(time.Minute+jobLateGrace); job.due > want || job.due < want-int64(time.Minute) {
		t.Errorf("the job is due %s from now, want about %s", time.Duration(job.due-monoNow()), time.Minute+jobLateGrace)
	}
	job.due = monoNow() - 1 // its limit and the grace have passed
	c.liveLocked("n").lastSeen = time.Now()
	c.mu.Unlock()
	c.sweepOnce(time.Now())

	select {
	case a := <-done:
		e, _ := a.err.(*ErrInfo)
		if e == nil || e.Code != "lost" || !e.Retryable {
			t.Fatalf("the wait ended with %v, want a retryable \"lost\"", a.err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("the controller still waits for a job that is long past its time limit")
	}
	select {
	case typ := <-got:
		if typ != "job.cancel" {
			t.Errorf("the node was sent %q, want job.cancel", typ)
		}
	case <-time.After(10 * time.Second):
		t.Error("the node was not told to stop the job")
	}
	c.mu.Lock()
	status, waiting := job.Status, job.wait != nil
	online := c.peekLiveLocked("n").conn != nil
	c.mu.Unlock()
	if status != "lost" || waiting || !online {
		t.Errorf("job %q, waiting %v, node connected %v; want lost, false, true", status, waiting, online)
	}

	// The node's report, should it come after all, changes nothing.
	res, _ := json.Marshal(JobResult{JobID: job.ID, Status: "succeeded"})
	c.handleNodeMessage("n", &Envelope{Type: "job.result", Body: res})
	c.mu.Lock()
	defer c.mu.Unlock()
	if job.Status != "lost" {
		t.Errorf("a late report turned the job to %q", job.Status)
	}
}

func TestJobDueAfter(t *testing.T) {
	if got, want := jobDueAfter(0), jobNoLimit+jobLateGrace; got != want {
		t.Errorf("a job without a limit is due after %s, want %s (the limit a node gives it, and the grace)", got, want)
	}
	if got, want := jobDueAfter(7200), 2*time.Hour+jobLateGrace; got != want {
		t.Errorf("a two-hour job is due after %s, want %s", got, want)
	}
}

// Two model calls of one task can wait at its spending cap at once: a subtask that is being done again by the planner,
// beside the task's own run. Resume woke one of them. The other waited on, the task showed as running and kept its
// project's place until somebody pressed Stop.
func TestResumeWakesEveryCallPausedAtTheCap(t *testing.T) {
	r := lifeRig(t, "running")
	tk := r.task
	tk.resume = make(chan struct{}, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 2)
	for i := 0; i < 2; i++ {
		go func() { done <- r.c.pauseForCap(ctx, tk, 0.5, "") }()
	}
	waitUntil(t, "both calls to wait at the cap", func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return len(tk.capWaiting) == 2 && tk.Status == "paused_cap"
	})
	if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":9}`); w.Code != 200 {
		t.Fatalf("resume: %d %s", w.Code, w.Body)
	}
	for i := 0; i < 2; i++ {
		select {
		case err := <-done:
			if err != nil {
				t.Errorf("a call ended with %v", err)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%d of 2 calls went on after Resume; the other still waits at the cap", i)
		}
	}
	tk.mu.Lock()
	status, left, token := tk.Status, len(tk.capWaiting), len(tk.resume)
	tk.mu.Unlock()
	if status != "running" || left != 0 || token != 0 {
		t.Errorf("status %q, %d waiting, %d wake-ups left over; want running, 0, 0", status, left, token)
	}

	// A call that pauses again (the cap is still too low) is not woken by the Resume it just had.
	go func() { done <- r.c.pauseForCap(ctx, tk, 0.5, "") }()
	waitUntil(t, "a call to wait again", func() bool {
		tk.mu.Lock()
		defer tk.mu.Unlock()
		return len(tk.capWaiting) == 1
	})
	select {
	case err := <-done:
		t.Fatalf("a call that paused after the Resume went on by itself: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-done; err != errCancelled {
		t.Errorf("Stop ended the waiting call with %v", err)
	}
}

// stuckReaderServer serves a big file through the controller's limit for stuck readers and its count of files being
// sent, and tells on ended when the handler returns.
func stuckReaderServer(t *testing.T, c *Controller, h2 bool, limit time.Duration) (srv *httptest.Server, ended chan error) {
	t.Helper()
	old := respStuck
	respStuck = limit
	t.Cleanup(func() { respStuck = old })
	ended = make(chan error, 4)
	big := make([]byte, 1<<20)
	serve := c.counting(&c.serving, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/quiet" { // a stream that says something, is silent for longer than the limit, and goes on
			fl := w.(http.Flusher)
			io.WriteString(w, "one\n")
			fl.Flush()
			time.Sleep(respStuck + respStuck/2)
			io.WriteString(w, "two\n")
			fl.Flush()
			time.Sleep(respStuck + respStuck/2)
			_, err := io.WriteString(w, "three\n") // not flushed: the server sends it when the handler returns
			ended <- err
			return
		}
		var err error
		for i := 0; i < 256 && err == nil; i++ { // 256 MB: more than any connection keeps for a reader
			_, err = w.Write(big)
		}
		ended <- err
	})
	srv = httptest.NewUnstartedServer(dropStuckReaders(serve))
	limitStuckWrites(srv.Config)

	srv.EnableHTTP2 = h2
	if h2 {
		srv.StartTLS()
	} else {
		srv.Start()
	}
	t.Cleanup(srv.Close)
	return srv, ended
}

// A node that asked for a model file and then stopped reading it, still connected (its own disk hangs in the middle of
// the copy, or its program is stopped), kept the controller writing for good. The count of files being sent never went
// back, and a controller update waits for that count: it waited until somebody pressed Restart now.
func TestReaderThatStopsReadingIsDropped(t *testing.T) {
	c := testController(t)
	srv, ended := stuckReaderServer(t, c, false, 300*time.Millisecond)
	conn, err := net.Dial("tcp", srv.Listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	if _, err := io.WriteString(conn, "GET /file HTTP/1.1\r\nHost: x\r\n\r\n"); err != nil {
		t.Fatal(err)
	}
	// ... and reads nothing.
	select {
	case err := <-ended:
		if err == nil {
			t.Error("256 MB were written to a reader that reads nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the controller still writes to a reader that stopped reading (%d being sent)", c.serving.Load())
	}
	waitUntil(t, "the count of files being sent to go back", func() bool { return c.serving.Load() == 0 })
}

// The same over HTTP/2, which browsers use: a download that is paused in the browser stops one stream while the
// connection itself stays lively.
func TestBrowserThatStopsReadingIsDropped(t *testing.T) {
	c := testController(t)
	srv, ended := stuckReaderServer(t, c, true, 300*time.Millisecond)
	resp, err := srv.Client().Get(srv.URL + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("the test spoke %s, want HTTP/2", resp.Proto)
	}
	// ... and reads nothing of the body.
	select {
	case err := <-ended:
		if err == nil {
			t.Error("256 MB were written to a reader that reads nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatal("the controller still writes to a browser that stopped reading")
	}
}

// frozenConn is a connection whose reader can be stopped: what the other side sends then stays where it is.
type frozenConn struct {
	net.Conn
	frozen atomic.Bool
	thaw   chan struct{}
}

func (f *frozenConn) Read(p []byte) (int, error) {
	if f.frozen.Load() {
		<-f.thaw
		return 0, io.EOF
	}
	return f.Conn.Read(p)
}

// A browser that is frozen as a whole (the system has put it to sleep, still connected) takes no bytes at all on its
// connection. On HTTP/2 the limit for one stream cannot end that write: the notice that the stream is over waits
// behind the bytes that are stuck. The connection has the limit too. Found by the review of the first fix.
func TestFrozenBrowserIsDropped(t *testing.T) {
	c := testController(t)
	srv, ended := stuckReaderServer(t, c, true, 300*time.Millisecond)
	tr := srv.Client().Transport.(*http.Transport).Clone()
	// Room for everything on each stream, so that it is the connection that fills up and not one stream's share.
	tr.HTTP2 = &http.HTTP2Config{MaxReceiveBufferPerStream: 512 << 20, MaxReceiveBufferPerConnection: 1 << 30}
	fc := &frozenConn{thaw: make(chan struct{})}
	defer close(fc.thaw)
	tr.DialTLSContext = func(ctx context.Context, network, addr string) (net.Conn, error) {
		raw, err := (&net.Dialer{}).DialContext(ctx, network, addr)
		if err != nil {
			return nil, err
		}
		fc.Conn = raw
		cfg := tr.TLSClientConfig.Clone()
		cfg.NextProtos, cfg.ServerName = []string{"h2"}, "example.com"
		tc := tls.Client(fc, cfg)
		return tc, tc.HandshakeContext(ctx)
	}
	defer tr.CloseIdleConnections()
	resp, err := (&http.Client{Transport: tr}).Get(srv.URL + "/file")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.ProtoMajor != 2 {
		t.Fatalf("the test spoke %s, want HTTP/2", resp.Proto)
	}
	fc.frozen.Store(true)
	select {
	case err := <-ended:
		if err == nil {
			t.Error("256 MB were written to a browser that takes nothing")
		}
	case <-time.After(20 * time.Second):
		t.Fatalf("the controller still writes to a frozen browser (%d being sent)", c.serving.Load())
	}
}

// The limit is for a piece that cannot be written, not for an answer that is quiet: a stream that says nothing for
// longer than the limit goes on, and what the handler leaves for the server to send at the end arrives.
func TestQuietStreamIsNotDropped(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		srv, ended := stuckReaderServer(t, testController(t), h2, 400*time.Millisecond)
		resp, err := srv.Client().Get(srv.URL + "/quiet")
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if string(b) != "one\ntwo\nthree\n" || err != nil || <-ended != nil {
			t.Errorf("HTTP/2 %v: a quiet stream arrived as %q (%v)", h2, b, err)
		}
	}
}

// A slow reader gets everything, however long the whole answer takes: here longer than the limit.
func TestSlowReaderIsNotDropped(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		limit := time.Second // long beside the reader's pauses, so a busy machine does not make a pause look like a stop
		srv, ended := stuckReaderServer(t, testController(t), h2, limit)
		resp, err := srv.Client().Get(srv.URL + "/file")
		if err != nil {
			t.Fatal(err)
		}
		var n int64
		buf := make([]byte, 4<<20)
		for start := time.Now(); ; {
			if time.Since(start) < limit+limit/4 {
				time.Sleep(limit / 20)
			}
			// 4 MB each time, not whatever one Read gives (64 KB): the system lets a waiting writer go on only when about a
			// third of what it keeps for the connection has gone, which can be more than a megabyte (http_stuck.go).
			k, err := io.ReadFull(resp.Body, buf)
			n += int64(k)
			if err != nil {
				break
			}
		}
		resp.Body.Close()
		if werr := <-ended; n != 256<<20 || werr != nil {
			t.Errorf("HTTP/2 %v: a slow reader got %d MB of 256 (%v)", h2, n>>20, werr)
		}
	}
}

// A call that is woken and pauses again (the cap was raised, but not by enough for it) must leave the task paused,
// whatever the task's other call does meanwhile: when the other call wrote "running" over it, the next Resume was
// refused as "not paused" and the call slept on. Found by the review of the first fix; the order is a matter of
// moments, so it is tried many times.
func TestTaskStaysPausedWhileACallWaitsAtTheCap(t *testing.T) {
	r := lifeRig(t, "running")
	tk := r.task
	for i := 0; i < 60; i++ {
		tk.mu.Lock()
		tk.Status, tk.PausedFrom, tk.resume = "running", "", make(chan struct{}, 1)
		tk.mu.Unlock()
		ctx, cancel := context.WithCancel(context.Background())
		big, small := make(chan error, 1), make(chan error, 1)
		go func() { // the big call: woken, it finds the cap still too low and waits again
			if err := r.c.pauseForCap(ctx, tk, 5, ""); err != nil {
				big <- err
				return
			}
			big <- r.c.pauseForCap(ctx, tk, 5, "")
		}()
		go func() { small <- r.c.pauseForCap(ctx, tk, 0.5, "") }()
		waiting := func(n int) func() bool {
			return func() bool {
				tk.mu.Lock()
				defer tk.mu.Unlock()
				return len(tk.capWaiting) == n
			}
		}
		waitUntil(t, "both calls to wait", waiting(2))
		if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":2}`); w.Code != 200 {
			t.Fatalf("run %d: first resume %d", i, w.Code)
		}
		if err := <-small; err != nil {
			t.Fatalf("run %d: the small call ended with %v", i, err)
		}
		waitUntil(t, "the big call to wait again", func() bool {
			tk.mu.Lock()
			defer tk.mu.Unlock()
			return len(tk.capWaiting) == 1 && len(tk.resume) == 0 && tk.capWokenTo < tk.capSeq
		})
		tk.mu.Lock()
		status := tk.Status
		tk.mu.Unlock()
		if status != "paused_cap" {
			cancel()
			t.Fatalf("run %d: a call waits at the cap and the task shows %q", i, status)
		}
		if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":9}`); w.Code != 200 {
			cancel()
			t.Fatalf("run %d: the second resume was refused (%d) while a call waits", i, w.Code)
		}
		select {
		case err := <-big:
			if err != nil {
				t.Fatalf("run %d: the big call ended with %v", i, err)
			}
		case <-time.After(10 * time.Second):
			cancel()
			t.Fatalf("run %d: the big call still sleeps after the second Resume", i)
		}
		cancel()
		tk.mu.Lock()
		status = tk.Status
		tk.mu.Unlock()
		if status != "running" {
			t.Fatalf("run %d: nobody waits and the task shows %q", i, status)
		}
	}
}

// A node that is just leaving still has its connection on record for a moment. A button pressed in that moment got
// "failed to write msg: use of closed network connection" (found by testing/cluster_drill.py: Pause right after a
// restart). The answer now says what happened and what to do.
func TestASendToALeavingNodeSaysWhatToDo(t *testing.T) {
	c := chatController(t)
	c.mu.Lock()
	c.nodes["n1"] = &NodeRec{ID: "n1", Hello: &Hello{Features: []string{"node.pause"}}}
	c.mu.Unlock()
	quietNode(t, c, "n1")
	c.mu.Lock()
	nc := c.peekLiveLocked("n1").conn
	c.mu.Unlock()
	nc.conn.CloseNow()
	w := httptest.NewRecorder()
	r := httptest.NewRequest("POST", "/api/nodes/n1/pause", strings.NewReader(`{"mode":"drain"}`))
	r.SetPathValue("id", "n1")
	c.handlePauseNode(w, r)
	if w.Code != 502 || !strings.Contains(w.Body.String(), "connection was lost as this was sent: wait until it is connected again") {
		t.Errorf("%d %s", w.Code, w.Body.String())
	}
}

// A call that pauses again after a Resume listens on the same channel as a call that still waits for that Resume
// to be passed on. When it got there first it went on without any Resume for it (and the test above timed out once
// under the race check, waiting for it to wait again). The wake-up goes back for the call it was for.
func TestAWakeUpAtTheCapIsNotTakenByALaterCall(t *testing.T) {
	tk := &Task{ID: "t1"}
	ch := make(chan struct{}, 1)
	// Calls 1 and 2 waited when the Resume came. Call 1 was woken, passed the wake-up on for call 2, found the cap
	// still too low and waits again as call 3.
	tk.capWaiting, tk.capSeq, tk.capWokenTo = map[int]string{2: "", 3: ""}, 3, 2
	if tk.passResume(3, ch) {
		t.Fatal("call 3 took the wake-up that was passed on for call 2")
	}
	if len(ch) != 1 || len(tk.capWaiting) != 2 || tk.capWokenTo != 2 {
		t.Fatalf("after call 3 looked: %d wake-up(s) in the channel, waiting %v, woken to %d", len(ch), tk.capWaiting, tk.capWokenTo)
	}
	<-ch
	if !tk.passResume(2, ch) {
		t.Fatal("call 2 did not take the wake-up that was passed on for it")
	}
	if len(ch) != 0 || len(tk.capWaiting) != 1 {
		t.Fatalf("after call 2 went on: %d wake-up(s) in the channel, waiting %v; call 3 waits for the next Resume", len(ch), tk.capWaiting)
	}
	ch <- struct{}{} // the next Resume
	<-ch
	if !tk.passResume(3, ch) || tk.capWokenTo != 3 || len(tk.capWaiting) != 0 {
		t.Fatalf("the next Resume did not wake call 3: woken to %d, waiting %v", tk.capWokenTo, tk.capWaiting)
	}
}

// A second Resume that comes while the wake-up of the first is still on its way to a waiting call finds the
// channel full and its own wake-up is dropped. It must still wake the call that began to wait in between.
func TestAResumeIsNotLostBehindAWakeUpOnItsWay(t *testing.T) {
	r := lifeRig(t, "paused_cap")
	tk := r.task
	ch := make(chan struct{}, 1)
	ch <- struct{}{} // passed on for call 2, not taken yet
	tk.mu.Lock()
	tk.resume, tk.capWaiting, tk.capSeq, tk.capWokenTo = ch, map[int]string{2: "", 3: ""}, 3, 2
	tk.mu.Unlock()
	if w := post(r.c, r.c.handleResumeTask, "t1", `{"cap_usd":9}`); w.Code != 200 {
		t.Fatalf("resume %d", w.Code)
	}
	<-ch // call 3 gets there first
	if !tk.passResume(3, ch) {
		t.Fatal("call 3 put the wake-up back: the second Resume was for it too, and nothing else would wake it")
	}
	if len(ch) != 1 {
		t.Fatal("call 3 did not pass the wake-up on to call 2")
	}
	<-ch
	if !tk.passResume(2, ch) || len(tk.capWaiting) != 0 || len(ch) != 0 {
		t.Fatalf("call 2: waiting %v, %d wake-up(s) left", tk.capWaiting, len(ch))
	}
}

// stalledUpload sends the start of a body to h over HTTP/1 or HTTP/2, stays connected and sends no more. It returns
// the answer.
func stalledUpload(t *testing.T, h http.HandlerFunc, method, target string, h2 bool) (int, string) {
	t.Helper()
	old := uploadIdleFor
	uploadIdleFor = 300 * time.Millisecond
	t.Cleanup(func() { uploadIdleFor = old }) // runs after the server's own cleanup below
	srv := httptest.NewUnstartedServer(dropStuckReaders(h))
	srv.EnableHTTP2 = h2
	srv.StartTLS()
	t.Cleanup(srv.Close)
	body, send := io.Pipe()
	t.Cleanup(func() { send.Close() })
	go io.WriteString(send, strings.Repeat("a", 1000)) // and nothing after it
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	t.Cleanup(cancel)
	req, _ := http.NewRequestWithContext(ctx, method, srv.URL+target, body)
	req.ContentLength = 5000
	resp, err := srv.Client().Do(req)
	if err != nil {
		t.Fatalf("HTTP/2 %v: no answer to an upload that stopped: %v", h2, err)
	}
	defer resp.Body.Close()
	if (resp.ProtoMajor == 2) != h2 {
		t.Fatalf("the test spoke %s", resp.Proto)
	}
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

// A browser that stopped sending a release file, still connected, counted as a transfer for good, and a controller
// restart waits for transfers.
func TestStalledReleaseUploadEnds(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		c := testController(t)
		c.dataDir = t.TempDir()
		code, body := stalledUpload(t, c.counting(&c.relUploads, c.handleUploadRelease), "POST", "/", h2)
		if code != 400 || !strings.Contains(body, "nothing more of the file arrived") {
			t.Errorf("HTTP/2 %v: %d %s", h2, code, body)
		}
		waitUntil(t, "the upload to stop counting", func() bool { return len(c.transfers()) == 0 })
	}
}

// The same for a piece of a model file: its upload stayed "being written", so choosing the file again was refused too.
func TestStalledModelUploadEnds(t *testing.T) {
	c := testController(t)
	c.dataDir = t.TempDir()
	m := &ModelRec{Name: "up", Status: "uploading", Source: "upload", Files: []ModelFile{{Path: "a.gguf", Bytes: 5000}}}
	c.models = map[string]*ModelRec{"up": m}
	os.MkdirAll(filepath.Join(c.modelsStoreDir(), "up"), 0o755)
	mux := http.NewServeMux()
	mux.HandleFunc("PUT /{name}/{index}", c.handleUploadChunk)
	code, body := stalledUpload(t, mux.ServeHTTP, "PUT", "/up/0?offset=0", true)
	if code != 400 || !strings.Contains(body, "nothing more of the file arrived") || !strings.Contains(body, `"have":1000`) {
		t.Errorf("%d %s", code, body)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if m.uploading {
		t.Error("the upload still counts as being written")
	}
}

// A slow upload whose pieces keep coming is not cut, however long it takes in all, and time the controller's own disk
// takes between two pieces does not count.
func TestSlowUploadIsNotCut(t *testing.T) {
	old := uploadIdleFor
	uploadIdleFor = time.Second
	defer func() { uploadIdleFor = old }()
	for _, h2 := range []bool{false, true} {
		srv := httptest.NewUnstartedServer(dropStuckReaders(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body := untilQuiet(w, r.Body)
			_, err := io.ReadFull(body, make([]byte, 1))
			time.Sleep(uploadIdleFor + uploadIdleFor/2) // the disk
			b, err2 := io.ReadAll(body)
			if err != nil || err2 != nil || len(b) != 9 {
				w.WriteHeader(400)
			}
		})))
		srv.EnableHTTP2 = h2
		srv.StartTLS()
		body, send := io.Pipe()
		go func() {
			for range 10 {
				time.Sleep(uploadIdleFor / 4)
				io.WriteString(send, "x")
			}
			send.Close()
		}()
		req, _ := http.NewRequest("POST", srv.URL, body)
		req.ContentLength = 10
		resp, err := srv.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != 200 {
			t.Errorf("HTTP/2 %v: a slow upload was cut", h2)
		}
		srv.Close()
	}
}
