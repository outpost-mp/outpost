package main

import (
	"context"
	"io"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Failure cases found by breaking the e2e rig on purpose (testing/e2e/chaos.py):
// each test here is one thing that went wrong when a node or its model server died.

// The only node drops out mid-answer: the chat says so and that nothing else
// could take over. It used to blame a missing Vision model (no image was sent)
// and add a note that it "was answered again on another node".
func TestChatOnlyNodeDropsOut(t *testing.T) {
	c := chatController(t)
	c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond}
	gotJob := silentNode(t, c, "n")
	c.chats["c1"] = &Chat{ID: "c1"}
	go func() {
		<-gotJob
		c.mu.Lock()
		c.peekLiveLocked("n").conn = nil
		c.mu.Unlock()
	}()
	msg := c.answerChatRun(context.Background(), "c1", "auto", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, nil, func() {})
	if !strings.Contains(msg.Error, "went offline while answering") || !strings.Contains(msg.Error, "no other node is ready to take over") {
		t.Fatalf("error %q", msg.Error)
	}
	if strings.HasPrefix(msg.Error, "lost:") || strings.Contains(msg.Error, "Vision") || strings.Contains(msg.Note, "answered again") {
		t.Fatalf("misleading: error %q note %q", msg.Error, msg.Note)
	}
	// It went away, so it is not cooled down: once it connects again it may answer at once.
	c.mu.Lock()
	cooled := !c.peekLiveLocked("n").cooldown.IsZero()
	c.mu.Unlock()
	if cooled {
		t.Fatal("a node that went offline was cooled down")
	}
}

// A node that stays connected but could not answer (its model server died) is
// still kept off for a short while; one that dropped its connection is not.
func TestCoolDownLostOnlyOnTheSameConnection(t *testing.T) {
	c := chatController(t)
	a := &nodeConn{}
	c.liveLocked("n").conn = a
	c.coolDownLost("n", a)
	if c.peekLiveLocked("n").cooldown.IsZero() {
		t.Fatal("same connection: not cooled down")
	}
	c.peekLiveLocked("n").cooldown = time.Time{}
	c.liveLocked("n").conn = &nodeConn{} // it reconnected while the answer was failing
	c.coolDownLost("n", a)
	c.peekLiveLocked("n").conn = nil
	c.coolDownLost("n", a) // and offline
	if !c.peekLiveLocked("n").cooldown.IsZero() {
		t.Fatal("a node on a new connection was cooled down")
	}
}

// A stream that just ends (the model server died and closed the connection)
// is a failure another node may retry, never a whole answer.
func TestReadChatStreamCutOff(t *testing.T) {
	read := func(body string) (*InferenceOutput, *ErrInfo) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		return readChatStream(ctx, ctx, cancel, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	}
	half := "data: {\"choices\":[{\"delta\":{\"content\":\"A hash map stores\"},\"finish_reason\":null}]}\n\n"
	out, e := read(half)
	if e == nil || e.Code != "inference_unavailable" || !isNodeProblem(e) {
		t.Fatalf("cut-off stream: out %+v err %+v", out, e)
	}
	// With a finish reason (some servers end without [DONE]) or [DONE], it is whole.
	out, e = read(half + "data: {\"choices\":[{\"delta\":{},\"finish_reason\":\"stop\"}]}\n\n")
	if e != nil || out.Text != "A hash map stores" {
		t.Fatalf("finished: %+v %+v", out, e)
	}
	out, e = read(half + "data: [DONE]\n\n")
	if e != nil || out.Text != "A hash map stores" {
		t.Fatalf("done: %+v %+v", out, e)
	}
	// A read error mid-stream is a node problem too.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	_, e = readChatStream(ctx, ctx, cancel, io.MultiReader(strings.NewReader(half), errReader{}), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if e == nil || !isNodeProblem(e) {
		t.Fatalf("read error: %+v", e)
	}
}

func TestWithoutErrCode(t *testing.T) {
	for in, want := range map[string]string{
		"lost: vm went offline":         "vm went offline",
		"inference_unavailable: x: y":   "x: y",
		"Error: something":              "Error: something",
		"stream: a line is too long":    "stream: a line is too long",
		"no node has a model ready":     "no node has a model ready",
		"the node said: try again soon": "the node said: try again soon",
	} {
		if got := withoutErrCode(in); got != want {
			t.Errorf("%q: got %q", in, got)
		}
	}
}

type errReader struct{}

func (errReader) Read([]byte) (int, error) { return 0, io.ErrUnexpectedEOF }

// A node asked to restart gets no new chat until it is back, and a chat sent
// meanwhile waits for it instead of saying that no node is online.
func TestRestartingNodeIsWaitedFor(t *testing.T) {
	c := chatController(t)
	clearRestartsAndUpdates(c)
	now := time.Now()
	c.liveLocked("n").conn = &nodeConn{since: now.Add(-time.Hour)}
	if ids := c.workerNodes(); len(ids) != 1 {
		t.Fatalf("before: %v", ids)
	}
	c.liveLocked("n").restarts = now
	if ids := c.workerNodes(); len(ids) != 0 {
		t.Fatalf("restarting node offered work: %v", ids)
	}
	c.peekLiveLocked("n").conn = nil    // it went away to restart,
	c.liveLocked("n").hb = &Heartbeat{} // after a last heartbeat with its model stopped
	if !c.nodeMayBecomeReady("auto", nil) {
		t.Fatal("a restarting node is not waited for")
	}
	c.liveLocked("n").restarts = now.Add(-plannedRestartWindow - time.Second)
	if c.nodeMayBecomeReady("auto", nil) {
		t.Fatal("a node that never came back is waited for forever")
	}
	// An update that restarts: the same until the node says hello on a newer connection.
	c.peekLiveLocked("n").restarts = time.Time{}
	c.liveLocked("n").update = &UpdateStatus{Version: "9.9.9", State: "restarting", Updated: now}
	c.mu.Lock()
	r := c.restartingLocked("n", now)
	c.liveLocked("n").conn = &nodeConn{since: now.Add(time.Second)} // back (an update that failed and went back keeps "restarting")
	back := c.restartingLocked("n", now.Add(2*time.Second))
	c.mu.Unlock()
	if !r || back {
		t.Fatalf("update restart: before %v, after hello %v", r, back)
	}
}

// A job cut off by the node's own restart is a node problem, and jobs hear
// "restarting", not "installing an update".
func TestNodeRestartMessages(t *testing.T) {
	n := &Node{}
	if e := n.updatingErrLocked(); !strings.Contains(e.Message, "update") {
		t.Fatal(e)
	}
	n.restarting = true
	if e := n.updatingErrLocked(); e.Message != "the node is restarting: try again in a minute" || !isNodeProblem(e) {
		t.Fatal(e)
	}
}

// An answer cut off by a planned restart of the only node waits for that node
// and is answered there once it is back, with a note saying so.
func TestChatWaitsForRestartingNode(t *testing.T) {
	c := chatController(t)
	clearRestartsAndUpdates(c)
	c.nodeGone = [2]time.Duration{300 * time.Millisecond, 50 * time.Millisecond}
	silentNode(t, c, "n")
	c.chats["c1"] = &Chat{ID: "c1"}
	done := make(chan ChatMsg, 1)
	go func() {
		done <- c.answerChatRun(context.Background(), "c1", "auto", chatHistoryDocs([]ChatMsg{{Role: "user", Text: "hello"}}, nil, nil), false, nil, func() {})
	}()
	time.Sleep(200 * time.Millisecond)
	c.mu.Lock()
	c.liveLocked("n").restarts = time.Now() // Restart pressed on the Nodes page;
	c.liveLocked("n").hb = &Heartbeat{}     // the node stopped its model
	c.peekLiveLocked("n").conn = nil        // and went away to restart
	c.mu.Unlock()
	time.Sleep(time.Second) // past the grace: the answer is cut off and waits
	select {
	case msg := <-done:
		t.Fatalf("gave up instead of waiting: %+v", msg)
	default:
	}
	var specs []InferenceSpec
	var mu sync.Mutex
	fakeInferNode(t, c, "n", &specs, &mu) // back, as handleNodeWS does on hello:
	c.mu.Lock()
	c.peekLiveLocked("n").restarts = time.Time{}
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true} // its model loaded again
	c.mu.Unlock()
	select {
	case msg := <-done:
		if msg.Error != "" || msg.Text != "echo: hello" || !strings.Contains(msg.Note, "gpu-box restarted, so this was answered again once it was back") {
			t.Fatalf("answer %+v", msg)
		}
	case <-time.After(20 * time.Second):
		t.Fatal("no answer after the node came back")
	}
}

// Review findings: a model refusal in the stream is not a node problem; a
// restart that never came frees the node after a while; a node that just
// connected again is waited for while its model loads back.
func TestChaosReviewFollowUps(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	body := "data: {\"choices\":[{\"delta\":{\"content\":\"A\"}}]}\n\ndata: {\"error\":{\"code\":500,\"message\":\"context full\"}}\n\n"
	_, e := readChatStream(ctx, ctx, cancel, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if e == nil || isNodeProblem(e) || !strings.Contains(e.Message, "context full") {
		t.Fatalf("stream error: %+v", e)
	}

	// llama-server stopped mid-answer (an unload on the real cluster) says so in the stream.
	body = "data: {\"choices\":[{\"delta\":{\"content\":\"A\"}}]}\n\ndata: {\"error\":{\"code\":503,\"message\":\"server is shutting down\"}}\n\n"
	_, e = readChatStream(ctx, ctx, cancel, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if e == nil || !isNodeProblem(e) || !strings.Contains(e.Message, errModelStopped) {
		t.Fatalf("shutting down: %+v", e)
	}
	body = "data: {\"error\":{\"code\":400,\"message\":\"tool choice unavailable for this model\"}}\n\n"
	_, e = readChatStream(ctx, ctx, cancel, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if e == nil || isNodeProblem(e) {
		t.Fatalf("a refusal saying unavailable became a node problem: %+v", e)
	}

	c := chatController(t)
	clearRestartsAndUpdates(c)
	now := time.Now()
	c.liveLocked("n").conn = &nodeConn{since: now.Add(-time.Hour)}
	c.liveLocked("n").restarts = now.Add(-restartNeverCame - time.Second)
	if ids := c.workerNodes(); len(ids) != 1 {
		t.Fatalf("a node whose restart never came is still left out: %v", ids)
	}

	c.peekLiveLocked("n").restarts = time.Time{}
	c.liveLocked("n").hb = &Heartbeat{} // connected again, model not loaded back yet
	c.liveLocked("n").conn = &nodeConn{since: now}
	if !c.nodeMayBecomeReady("auto", nil) {
		t.Fatal("a node loading its model back after a reconnect is not waited for")
	}
	c.liveLocked("n").conn = &nodeConn{since: now.Add(-modelBackWait - time.Second)}
	if c.nodeMayBecomeReady("auto", nil) {
		t.Fatal("a node with no model is waited for long after it connected")
	}
	if got := droppedOutError("lost: vm restarted", "no node has a model ready", false); got != "vm restarted, and then: no node has a model ready" {
		t.Fatal(got)
	}
}

// Right after the controller started no node has connected yet: a chat waits a moment for one that had a model, and not
// for long for one that is switched off.
func TestChatWaitsForNodesAfterAControllerStart(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		name  string
		began time.Duration
		set   func(c *Controller)
		waits bool
	}{
		{"just started", time.Second, func(*Controller) {}, true},
		{"started a while ago", nodesBackWait + time.Second, func(*Controller) {}, false},
		{"the node had no model", time.Second, func(c *Controller) { c.nodes["n1"].LoadPrefs = nil }, false},
		{"the node was here and left", time.Second, func(c *Controller) { c.liveLocked("n1").lastSeen = now }, false},
		{"the node sleeps and must be woken", time.Second, func(c *Controller) { c.nodes["n1"].AsleepSince = &now }, false},
		{"connected, no report yet", time.Hour, func(c *Controller) { c.liveLocked("n1").conn = &nodeConn{since: now} }, true},
	} {
		c, _ := hubController(t)
		c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "m"}
		c.began = now.Add(-tc.began)
		tc.set(c)
		if got := c.nodeMayBecomeReady("auto", nil); got != tc.waits {
			t.Errorf("%s: waits %v, want %v", tc.name, got, tc.waits)
		}
		if got := c.nodeMayBecomeReady("auto", func(id string) bool { return c.chatNodeModel(id) == "m" }); got != tc.waits {
			t.Errorf("%s, by model: waits %v, want %v", tc.name, got, tc.waits)
		}
	}
}

// A node that crashed while its model was ready connects again: until its first
// new heartbeat it gets no work (it is still loading the model), but a chat
// waits for it. The old heartbeat used to count as ready.
func TestReconnectedNodeNotReadyUntilItsHeartbeat(t *testing.T) {
	c, key := hubController(t)
	c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "m"}
	before := &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	c.liveLocked("n1").hb = before
	ready := func() bool { return slices.Contains(c.workerNodes(), "n1") }
	connectAndDrop(t, c, key, func(conn *websocket.Conn) {
		if ready() {
			t.Error("ready on the heartbeat from before it went away")
		}
		if !c.nodeMayBecomeReady("auto", nil) {
			t.Error("a chat would not wait for it")
		}
		b, err := newEnvelope("node.heartbeat", Heartbeat{LoadedModel: "m", InferenceRdy: true})
		if err != nil {
			t.Fatal(err)
		}
		if err := conn.Write(context.Background(), websocket.MessageText, b); err != nil {
			t.Fatal(err)
		}
		for end := time.Now().Add(testPatience); !ready(); time.Sleep(5 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("still not ready after a new heartbeat")
			}
		}
	}, websocket.StatusGoingAway)
	if !before.InferenceRdy {
		t.Error("changed the old heartbeat in place")
	}
}

// The program behind the stream may be one the node's owner attached, so its numbers are not trusted.
func TestToolCallWithANonsenseIndex(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	body := `data: {"choices":[{"delta":{"tool_calls":[{"index":-1,"function":{"name":"a"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":2000000000,"function":{"name":"b"}}]}}]}` + "\n\n" +
		`data: {"choices":[{"delta":{"tool_calls":[{"index":0,"function":{"name":"c"}}]},"finish_reason":"tool_calls"}]}` + "\n\ndata: [DONE]\n\n"
	out, err := readChatStream(ctx, ctx, cancel, strings.NewReader(body), chatStreamOpts{model: "m", start: time.Now()}, func(bool, string) {}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(out.ToolCalls) != 1 || out.ToolCalls[0].Function.Name != "c" {
		t.Fatalf("%+v", out.ToolCalls)
	}
}
