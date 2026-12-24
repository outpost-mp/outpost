package main

// Replays of waits on the controller whose end never came (docs/roadmap/controller-hangs.md). Each test makes the
// thing that is waited for stay away and expects the wait to end all the same. None waits for time to pass to hit a
// moment: limits are shortened or set into the past.

import (
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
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
		c.conns[id] = &nodeConn{conn: conn}
		c.lastSeen[id] = time.Now()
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
		return c.conns[id] != nil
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
	c.lastSeen["n"] = time.Now()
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
	status, waiting := job.Status, len(c.waiters)
	_, online := c.conns["n"]
	c.mu.Unlock()
	if status != "lost" || waiting != 0 || !online {
		t.Errorf("job %q, %d waiting, node connected %v; want lost, 0, true", status, waiting, online)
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
			time.Sleep(3 * respStuck)
			io.WriteString(w, "two\n")
			fl.Flush()
			time.Sleep(3 * respStuck)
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

// The limit is for a piece that cannot be written, not for an answer that is quiet: a stream that says nothing for
// longer than the limit goes on, and what the handler leaves for the server to send at the end arrives.
func TestQuietStreamIsNotDropped(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		srv, ended := stuckReaderServer(t, testController(t), h2, 150*time.Millisecond)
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
			k, err := resp.Body.Read(buf)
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
