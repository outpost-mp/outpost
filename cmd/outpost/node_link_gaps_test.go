package main

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests for the link between controller and node that mutation testing (testing/mutate) showed were missing:
// joining, the first message, what a reconnect puts right, and what each message changes.

// nodeLink is a controller behind a real WebSocket server with two known nodes, n1 (key "k1") and n2 (key "k2").
type nodeLink struct {
	t     *testing.T
	c     *Controller
	url   string
	ended atomic.Int32 // connections whose handler has returned
}

func newNodeLink(t *testing.T) *nodeLink {
	t.Helper()
	c := fuzzNodeController(t)
	c.jobs, c.nodes = map[string]*JobRec{}, map[string]*NodeRec{
		"n1": {ID: "n1", Name: "one", KeyHash: hashSecret("node", "k1")},
		"n2": {ID: "n2", Name: "two", KeyHash: hashSecret("node", "k2")},
	}
	mux := http.NewServeMux()
	g := &nodeLink{t: t, c: c}
	var open sync.WaitGroup
	mux.HandleFunc("/ws", func(w http.ResponseWriter, r *http.Request) {
		open.Add(1)
		defer open.Done()
		defer g.ended.Add(1)
		c.handleNodeWS(w, r)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(func() { // after every connection was dropped, before the data folder is removed
		srv.Close()
		open.Wait()
	})
	g.url = "ws" + strings.TrimPrefix(srv.URL, "http") + "/ws"
	return g
}

// linkConn is the node's end of a connection.
type linkConn struct {
	t *testing.T
	*websocket.Conn
}

func (g *nodeLink) dial(key string) *linkConn {
	g.t.Helper()
	conn, _, err := websocket.Dial(context.Background(), g.url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		g.t.Fatal(err)
	}
	conn.SetReadLimit(1 << 20)
	g.t.Cleanup(func() { conn.CloseNow() })
	return &linkConn{g.t, conn}
}

func (l *linkConn) say(typ string, body any) {
	l.t.Helper()
	b, err := newEnvelope(typ, body)
	if err != nil {
		l.t.Fatal(err)
	}
	if err := l.Write(context.Background(), websocket.MessageText, b); err != nil {
		l.t.Fatal(err)
	}
}

// next is the next message, or the close code once the controller hung up.
func (l *linkConn) next() (Envelope, websocket.StatusCode) {
	l.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, b, err := l.Read(ctx)
	var env Envelope
	if err != nil {
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			l.t.Fatal("no message and no close from the controller")
		}
		return env, websocket.CloseStatus(err)
	}
	if err := json.Unmarshal(b, &env); err != nil {
		l.t.Fatal(err)
	}
	return env, 0
}

func helloNow() Hello {
	return Hello{Protocol: []int{ProtocolVersion}, Hostname: "one", AgentVersion: Version}
}

// connect says hello and takes the welcome.
func (g *nodeLink) connect(key string, h Hello) *linkConn {
	g.t.Helper()
	l := g.dial(key)
	l.say("node.hello", h)
	env, code := l.next()
	var w Welcome
	if env.Type != "node.welcome" || json.Unmarshal(env.Body, &w) != nil || !w.Accepted {
		g.t.Fatalf("no welcome: %s %s (closed %d)", env.Type, env.Body, code)
	}
	return l
}

// eventually waits for something the controller does right after a message.
func (g *nodeLink) eventually(what string, ok func(c *Controller) bool) {
	g.t.Helper()
	for end := time.Now().Add(10 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok(g.c) {
			return
		}
	}
	g.t.Fatalf("never happened: %s", what)
}

func (g *nodeLink) hasEvent(node, kind, text string) func(*Controller) bool {
	return func(c *Controller) bool {
		_, list := getEvents(g.t, c, node)
		return slices.ContainsFunc(list, func(e nodeEvent) bool { return e.Kind == kind && strings.Contains(e.Text+e.Error, text) })
	}
}

// savedNode is a node's record as a restarted controller would read it.
func savedNode(c *Controller, id string) *NodeRec {
	c2 := &Controller{dataDir: c.dataDir, nodes: map[string]*NodeRec{}}
	_ = c2.loadNodes()
	return c2.nodes[id]
}

func TestJoinCodeRules(t *testing.T) {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	c.joinCodes["good"], c.joinCodes["late"] = joinCode{Expires: time.Now().Add(time.Minute)}, joinCode{Expires: time.Now().Add(-time.Second)}
	join := func(body string) (int, JoinResponse, string) {
		w := httptest.NewRecorder()
		c.handleJoin(w, httptest.NewRequest("POST", "/node/join", strings.NewReader(body)))
		var v JoinResponse
		_ = json.Unmarshal(w.Body.Bytes(), &v)
		return w.Code, v, w.Body.String()
	}
	for body, code := range map[string]int{`{`: 400, `{"secret":"guess","hostname":"x"}`: 403, `{"secret":"late","hostname":"x"}`: 403, `{"hostname":"x"}`: 403} {
		if got, _, text := join(body); got != code || text == "" || len(c.nodes) != 0 {
			t.Errorf("%s: %d %q, %d nodes, want %d and none", body, got, text, len(c.nodes), code)
		}
	}
	if !c.joinCodes["late"].Used.IsZero() || !c.joinCodes["good"].Used.IsZero() || len(c.joinCodes) != 2 {
		t.Errorf("a refused code is shown as used: %v", c.joinCodes)
	}
	code, v, _ := join(`{"secret":"good","hostname":"box\u202e\n"}`)
	n := c.nodes[v.NodeID]
	if code != 200 || n == nil || n.Name != "box" || len(v.NodeKey) < 32 || n.KeyHash != hashSecret("node", v.NodeKey) {
		t.Fatalf("join: %d %+v %+v", code, v, n)
	}
	if u := c.joinCodes["good"]; u.Node != "box" || time.Since(u.Used) > time.Minute {
		t.Errorf("the Add node dialog would not see who joined: %+v", c.joinCodes)
	}
	if got, _, _ := join(`{"secret":"good","hostname":"second"}`); got != 403 || len(c.nodes) != 1 {
		t.Errorf("a join code worked twice: %d, %d nodes", got, len(c.nodes))
	}
	if s := savedNode(c, v.NodeID); s == nil || s.KeyHash != n.KeyHash {
		t.Error("the new node is lost when the controller restarts")
	}
	// Its key, and no other, is this node.
	r := httptest.NewRequest("GET", "/", nil)
	if c.nodeFromBearer(r) != nil {
		t.Error("a request without a key is a node")
	}
	r.Header.Set("Authorization", "Bearer "+v.NodeKey)
	if c.nodeFromBearer(r) != n {
		t.Error("the key it was given is not accepted")
	}
}

func TestNodeLinkRefusesBadFirstMessages(t *testing.T) {
	g := newNodeLink(t)
	_, resp, err := websocket.Dial(context.Background(), g.url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer wrong"}}})
	if err == nil || resp == nil || resp.StatusCode != 401 {
		t.Fatalf("a wrong key: %v %v", resp, err)
	}
	big := helloNow()
	big.LoadedModel = strings.Repeat("x", nodeBodyLimit["node.hello"])
	for name, first := range map[string]func(l *linkConn){
		"not json":        func(l *linkConn) { _ = l.Write(context.Background(), websocket.MessageText, []byte("{")) },
		"another message": func(l *linkConn) { l.say("node.heartbeat", helloNow()) },
		"wrong shape":     func(l *linkConn) { l.say("node.hello", []int{1}) },
		"too big":         func(l *linkConn) { l.say("node.hello", big) },
	} {
		l := g.dial("k1")
		first(l)
		if env, code := l.next(); code != websocket.StatusPolicyViolation {
			t.Errorf("%s: got %s, closed %d", name, env.Type, code)
		}
	}
	l := g.dial("k1")
	l.say("node.hello", Hello{Protocol: []int{ProtocolVersion + 1000}, Hostname: "one", AgentVersion: "99.0.0"})
	env, _ := l.next()
	var w Welcome
	if json.Unmarshal(env.Body, &w) != nil || env.Type != "node.welcome" || w.Accepted || w.Error == nil || w.Error.Code != "unsupported_protocol" {
		t.Errorf("another protocol: %s %s", env.Type, env.Body)
	}
	if _, code := l.next(); code != websocket.StatusPolicyViolation {
		t.Errorf("another protocol: closed %d", code)
	}
	if g.c.mu.Lock(); g.c.onlineCountLocked() != 0 || g.c.nodes["n1"].Hello != nil {
		t.Error("a refused connection was registered")
	}
	g.c.mu.Unlock()
}

// What a node says when it connects replaces what the controller believed about it.
func TestNodeReconnectPutsTheRecordRight(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	c.nodes["n1"].Hello = &Hello{Hostname: "one", NodeID: "n1"}
	c.nodes["n1"].Name = "one"
	asleep := time.Now().Add(-time.Hour)
	c.nodes["n1"].AsleepSince = &asleep
	c.liveLocked("n1").restarts = time.Now()
	c.liveLocked("n1").cooldown = time.Now().Add(time.Hour)
	c.liveLocked("n1").hb = &Heartbeat{InferenceRdy: true, LoadedModel: "m"}
	c.liveLocked("n1").update = &UpdateStatus{Version: Version, State: "restarting"}
	c.jobs = map[string]*JobRec{
		"kept":   {ID: "kept", NodeID: "n1", Status: "running"},
		"lost1":  {ID: "lost1", NodeID: "n1", Status: "running"},
		"lost2":  {ID: "lost2", NodeID: "n1", Status: "dispatched"},
		"done":   {ID: "done", NodeID: "n1", Status: "succeeded"},
		"others": {ID: "others", NodeID: "n2", Status: "running"},
	}
	h := helloNow()
	h.Hostname, h.NodeID, h.RunningJobs = "uno\n", "n2", []string{"kept", "unknown"} // it cannot claim to be another node
	l := g.connect("k1", h)
	if env, _ := l.next(); env.Type != "job.cancel" || !strings.Contains(string(env.Body), `"unknown"`) {
		t.Errorf("a job nobody waits for goes on: %s %s", env.Type, env.Body)
	}
	c.mu.Lock()
	n := c.nodes["n1"]
	if n.Name != "uno" || n.Hello.Hostname != "uno" || n.Hello.NodeID != "n1" || n.Hello.AgentVersion != Version {
		t.Errorf("record: %q %+v", n.Name, n.Hello)
	}
	if n.AsleepSince != nil || !c.peekLiveLocked("n1").restarts.IsZero() || !c.peekLiveLocked("n1").cooldown.IsZero() {
		t.Error("still asleep, restarting or cooling down after it connected")
	}
	if hb := c.peekLiveLocked("n1").hb; hb.InferenceRdy || hb.LoadedModel != "m" {
		t.Errorf("heartbeat from before it went away: %+v", hb)
	}
	if time.Since(c.peekLiveLocked("n1").lastSeen) > time.Minute || n.LastSeenAt == nil || !strings.HasPrefix(n.LastAddr, "127.0.0.1:") {
		t.Errorf("last seen %v, saved %v, from %q", c.peekLiveLocked("n1").lastSeen, n.LastSeenAt, n.LastAddr)
	}
	if u := c.peekLiveLocked("n1").update; u.State != "done" || u.Version != Version {
		t.Errorf("update: %+v", u)
	}
	got := map[string]string{}
	for id, j := range c.jobs {
		got[id] = j.Status
	}
	if want := map[string]string{"kept": "running", "lost1": "lost", "lost2": "lost", "done": "succeeded", "others": "running"}; !reflect.DeepEqual(got, want) {
		t.Errorf("jobs %v, want %v", got, want)
	}
	c.mu.Unlock()
	for kind, text := range map[string]string{"renamed": "from one to uno", "connected": Version, "update": Version, "wake": "Awake"} {
		if !g.hasEvent("n1", kind, text)(c) {
			t.Errorf("history lacks %s", kind)
		}
	}
	c.flushState()
	if s := savedNode(c, "n1"); s == nil || s.Name != "uno" || s.LastSeenAt == nil || s.LastAddr == "" {
		t.Errorf("on disk: %+v", s)
	}
	// A second connection replaces the first.
	l2 := g.connect("k1", helloNow())
	if _, code := l.next(); code != websocket.StatusGoingAway {
		t.Errorf("the old connection was closed with %d", code)
	}
	waitFor(t, func() bool { return g.ended.Load() == 1 }) // the old connection's handler must leave the new one alone
	c.mu.Lock()
	if c.peekLiveLocked("n1").conn == nil {
		t.Error("the old connection's end took the new connection off the list")
	}
	c.peekLiveLocked("n1").update = nil // a disconnect right after an update is expected and not recorded
	c.mu.Unlock()
	l2.CloseNow()
	g.eventually("disconnected", g.hasEvent("n1", "disconnected", "lost"))
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("n1").conn != nil || !n.LastSeenAt.Equal(c.peekLiveLocked("n1").lastSeen) {
		t.Errorf("after the disconnect: connected %v, last seen saved as %v, was %v", c.peekLiveLocked("n1").conn != nil, n.LastSeenAt, c.peekLiveLocked("n1").lastSeen)
	}
}

func TestReconnectKeepsAnUpdateThatIsNotDone(t *testing.T) {
	for _, tc := range []struct {
		version, state, want string
	}{{"999.0.0", "restarting", "restarting"}, {Version, "restarting", "done"}, {"0.0.1", "failed", "done"}} {
		g := newNodeLink(t)
		g.c.liveLocked("n1").update = &UpdateStatus{Version: tc.version, State: tc.state}
		g.connect("k1", helloNow())
		g.c.mu.Lock()
		if u := g.c.peekLiveLocked("n1").update; u.State != tc.want {
			t.Errorf("update to %s that was %s, back on %s: %s, want %s", tc.version, tc.state, Version, u.State, tc.want)
		}
		g.c.mu.Unlock()
	}
}

func TestReconnectReformsPools(t *testing.T) {
	stale := func(prep func(c *Controller), h Hello, key string) string {
		g := newNodeLink(t)
		prep(g.c)
		g.connect(key, h)
		g.c.mu.Lock()
		defer g.c.mu.Unlock()
		var out []string
		for id, lv := range g.c.lives {
			if at := lv.poolStale; !at.IsZero() && time.Since(at) < time.Minute {
				out = append(out, id)
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	pool := func(c *Controller) {
		c.nodes["n1"].Pool, c.nodes["n1"].LoadPrefs = []string{"n2"}, &ModelLoad{Name: "m"}
	}
	loaded := helloNow()
	loaded.LoadedModel = "m"
	if got := stale(pool, helloNow(), "k1"); got != "n1" {
		t.Errorf("a pool's main node came back without its model: %q will be formed again", got)
	}
	if got := stale(pool, loaded, "k1"); got != "" {
		t.Errorf("the main node still has its model: %q", got)
	}
	if got := stale(pool, loaded, "k2"); got != "n1" {
		t.Errorf("a helper came back: %q", got)
	}
	// A helper that ran on while only the controller was away still serves the pool.
	run := helloNow()
	run.RunID = "r1"
	had := func(id string, seen bool) func(c *Controller) {
		return func(c *Controller) {
			pool(c)
			c.nodes["n2"].Hello = &Hello{RunID: id}
			if seen {
				c.liveLocked("n2").lastSeen = time.Now()
			}
		}
	}
	if got := stale(had("r1", false), run, "k2"); got != "" {
		t.Errorf("the controller restarted, the helper did not: %q", got)
	}
	if got := stale(had("r0", false), run, "k2"); got != "n1" {
		t.Errorf("the helper restarted while the controller was away: %q", got)
	}
	if got := stale(had("r1", true), run, "k2"); got != "" {
		t.Errorf("only the helper's connection was away, its program ran on and still lends: %q", got)
	}
	if got := stale(had("r0", true), run, "k2"); got != "n1" {
		t.Errorf("the helper's program started again: %q", got)
	}
	due := func(c *Controller) { had("r1", false)(c); c.nodes["n1"].PoolDue = true }
	if got := stale(due, run, "k2"); got != "n1" {
		t.Errorf("the pool was not whole when the controller restarted: %q", got)
	}
	if got := stale(func(c *Controller) { c.nodes["n1"].LoadPrefs = &ModelLoad{Name: "m"} }, helloNow(), "k1"); got != "" {
		t.Errorf("a node without a pool: %q", got)
	}
	if got := stale(func(c *Controller) { c.nodes["n1"].Pool = []string{"n2"} }, helloNow(), "k1"); got != "" {
		t.Errorf("a pool with nothing to load: %q", got)
	}
}

func TestLinkSurvivesNonsenseAndReadsLargeResults(t *testing.T) {
	g := newNodeLink(t)
	g.c.jobs["j"] = &JobRec{ID: "j", NodeID: "n1", Kind: "exec", Status: "running"}
	h := helloNow()
	h.RunningJobs = []string{"j"} // a job the node does not name is given up at the hello, and its result is then left alone
	l := g.connect("k1", h)
	_ = l.Write(context.Background(), websocket.MessageText, []byte("not json"))
	l.say("node.sleep_request", struct{}{}) // refused or not, the connection goes on
	l.say("job.result", JobResult{JobID: "j", Status: "succeeded", Output: json.RawMessage(`{"stdout_tail":"` + strings.Repeat("x", 1<<20) + `"}`)})
	g.eventually("a 1 MB result arrived", func(c *Controller) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.jobs["j"].Status == "succeeded"
	})
}

func TestFailedTrialReportIsShown(t *testing.T) {
	g := newNodeLink(t)
	h := helloNow()
	h.TrialFailed = "9.9.9\n" + strings.Repeat("x", 400)
	g.connect("k1", h)
	g.c.mu.Lock()
	u := g.c.peekLiveLocked("n1").update
	g.c.mu.Unlock()
	if u == nil || u.State != "failed" || u.Version != "9.9.9" || len(u.Error) != 300 {
		t.Fatalf("%+v", u)
	}
	for _, report := range []string{"", "9.9.9", "9.9.9\n", "\nmessage"} {
		g.c.mu.Lock()
		g.c.peekLiveLocked("n1").update = nil
		if note := g.c.trialFailedLocked(g.c.nodes["n1"], report); note != "" || g.c.peekLiveLocked("n1").update != nil {
			t.Errorf("%q is not a report, but gave %q %+v", report, note, g.c.peekLiveLocked("n1").update)
		}
		g.c.mu.Unlock()
	}
}

func TestHostnameFollowsOnlyAnAutomaticName(t *testing.T) {
	for _, tc := range []struct {
		name, prev, next string
		local            bool
		want             string
	}{
		{"one", "one", "uno", false, "uno"},
		{"ONE", " one ", " uno ", false, "uno"},
		{"mine", "one", "uno", false, "mine"},
		{"one", "", "uno", false, "one"},
		{"one", "one", "", false, "one"},
		{"", "one", "uno", false, ""},
		{"One", "one", "one", false, "One"},
		{"one", "One", "one", false, "one"},
		{"one (controller)", "one", "uno", true, "uno (controller)"},
	} {
		n := &NodeRec{Name: tc.name, Local: tc.local}
		_, _, ok := followHostname(n, tc.prev, tc.next)
		if n.Name != tc.want || ok != (tc.want != tc.name) {
			t.Errorf("%q, host %q to %q: %q (renamed %v), want %q", tc.name, tc.prev, tc.next, n.Name, ok, tc.want)
		}
	}
}

func TestDispatchJobFailures(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	if _, err := c.dispatchJob("n1", &JobDispatch{Kind: "exec"}, "x"); err == nil {
		t.Error("a job went to a node that is not connected")
	}
	c.liveLocked("gone").conn = &nodeConn{}
	if _, err := c.dispatchJob("gone", &JobDispatch{Kind: "exec"}, "x"); err == nil {
		t.Error("a job went to a node that was removed")
	}
	c.peekLiveLocked("gone").conn = nil
	g.connect("k1", helloNow())
	c.mu.Lock()
	nc := c.peekLiveLocked("n1").conn
	c.mu.Unlock()
	nc.conn.CloseNow()
	waitFor(t, func() bool { return g.ended.Load() == 1 }) // its handler takes it off the list
	c.mu.Lock()
	c.liveLocked("n1").conn = nc // the connection just broke and nobody has noticed yet
	c.mu.Unlock()
	job := &JobDispatch{Kind: "exec"}
	_, err := c.dispatchJob("n1", job, "x")
	c.mu.Lock()
	defer c.mu.Unlock()
	if j := c.jobs[job.JobID]; err == nil || j == nil || j.Status != "failed" || j.Ended == nil || j.Result == nil || j.Result.Error == nil || j.wait != nil {
		t.Errorf("sending failed: err %v, job %+v", err, j)
	}
}

// answerJob makes n1 answer its next job with res and returns what the job was.
func (g *nodeLink) answerJob(l *linkConn, res JobResult) <-chan JobDispatch {
	out := make(chan JobDispatch, 1)
	go func() {
		env, _ := l.next()
		var j JobDispatch
		_ = json.Unmarshal(env.Body, &j)
		res.JobID = j.JobID
		b, _ := newEnvelope("job.result", res)
		_ = l.Write(context.Background(), websocket.MessageText, b)
		out <- j
	}()
	return out
}

func TestJobsReportHowTheyEnded(t *testing.T) {
	g := newNodeLink(t)
	l := g.connect("k1", helloNow())
	ctx := context.Background()
	infer := func(res JobResult) (*InferenceOutput, error) {
		g.answerJob(l, res)
		return g.c.runInferenceSpec(ctx, "n1", []byte("{}"), "test", time.Minute, nil)
	}
	if _, err := infer(JobResult{Status: "failed", Error: errf("oom", false, "out of memory")}); err == nil || !strings.Contains(err.Error(), "out of memory") {
		t.Errorf("a failed call with a reason: %v", err)
	}
	if _, err := infer(JobResult{Status: "lost"}); err == nil || !strings.Contains(err.Error(), "lost") {
		t.Errorf("a failed call without a reason: %v", err)
	}
	if _, err := infer(JobResult{Status: "succeeded", Output: json.RawMessage(`[1]`)}); err == nil {
		t.Error("an answer that cannot be read is an empty answer")
	}
	if out, err := infer(JobResult{Status: "succeeded", Output: json.RawMessage(`{"text":"hi"}`)}); err != nil || out.Text != "hi" {
		t.Errorf("%+v %v", out, err)
	}
	run := func(res JobResult) (*ExecOutput, string, error) {
		g.answerJob(l, res)
		return g.c.runExecJob(ctx, "n1", []string{"true"}, nil, "test", time.Minute)
	}
	if _, st, err := run(JobResult{Status: "failed", Error: errf("exec", false, "no such program")}); err == nil || st != "failed" || !strings.Contains(err.Error(), "no such program") {
		t.Errorf("%s %v", st, err)
	}
	if _, st, err := run(JobResult{Status: "cancelled"}); err == nil || st != "cancelled" {
		t.Errorf("%s %v", st, err)
	}
	if out, st, err := run(JobResult{Status: "succeeded", Output: json.RawMessage(`{"exit_code":3}`)}); err != nil || st != "succeeded" || out.ExitCode != 3 {
		t.Errorf("%+v %s %v", out, st, err)
	}
	if _, _, err := g.c.runExecJob(ctx, "n2", []string{"true"}, nil, "test", time.Minute); err == nil {
		t.Error("ran on a node that is not connected")
	}
}

// Giving up on a job tells the node to stop it: otherwise it keeps the node busy for nobody.
func TestGivingUpCancelsOnTheNode(t *testing.T) {
	g := newNodeLink(t)
	l := g.connect("k1", helloNow())
	for _, kind := range []string{"exec", "inference"} {
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() {
			var err error
			if kind == "exec" {
				_, _, err = g.c.runExecJob(ctx, "n1", []string{"sleep"}, nil, "test", time.Minute)
			} else {
				_, err = g.c.runInferenceSpec(ctx, "n1", []byte("{}"), "test", time.Minute, nil)
			}
			done <- err
		}()
		env, _ := l.next()
		var j JobDispatch
		if json.Unmarshal(env.Body, &j) != nil || j.Kind != kind {
			t.Fatalf("%s %s", env.Type, env.Body)
		}
		cancel()
		if err := <-done; !errors.Is(err, context.Canceled) {
			t.Errorf("%s: %v", kind, err)
		}
		if env, _ = l.next(); env.Type != "job.cancel" || !strings.Contains(string(env.Body), j.JobID) {
			t.Errorf("%s: the node was sent %s %s, want job.cancel for %s", kind, env.Type, env.Body, j.JobID)
		}
	}
	g.c.cancelJob("never-existed") // must not panic
}

func TestJobMessages(t *testing.T) {
	c := fuzzNodeController(t)
	say := func(typ string, body any) {
		b, _ := json.Marshal(body)
		c.handleNodeMessage("n", &Envelope{Type: typ, Body: b})
	}
	j := c.jobs["j_exec"]
	say("job.output", JobOutput{JobID: "j_exec", Seq: 1, Stream: "stdout", Data: "hello"})
	if j.Status != "running" || j.OutBytes != 5 || len(j.Chunks) != 1 || j.Chunks[0].Data != "hello" || j.Truncated {
		t.Fatalf("after output: %+v", j)
	}
	j.OutBytes = maxJobOutputBytes - 5
	say("job.output", JobOutput{JobID: "j_exec", Seq: 2, Stream: "stdout", Data: "fits!"})
	if j.Truncated || len(j.Chunks) != 2 {
		t.Errorf("output up to the limit was cut: %d chunks", len(j.Chunks))
	}
	say("job.output", JobOutput{JobID: "j_exec", Seq: 3, Stream: "stdout", Data: "x"})
	if !j.Truncated || len(j.Chunks) != 2 || j.OutBytes != maxJobOutputBytes {
		t.Errorf("output past the limit was kept: %+v", j.OutBytes)
	}
	say("job.output", JobOutput{JobID: "nobody's", Data: "x"}) // must not panic
	ch := make(chan *JobResult, 1)
	j.wait = ch
	say("job.result", JobResult{JobID: "j_exec", Status: "succeeded", Output: json.RawMessage(`{"exit_code":7}`)})
	if j.Status != "succeeded" || j.ExecOutput == nil || j.ExecOutput.ExitCode != 7 || j.Inference != nil || j.Ended == nil || (<-ch).Status != "succeeded" || j.wait != nil {
		t.Errorf("after the result: %+v", j)
	}
	inf := c.jobs["j_inf"]
	say("job.result", JobResult{JobID: "j_inf", Status: "succeeded", Output: json.RawMessage(`{"text":"x","output_tokens":-5,"tokens_per_s":1e300}`)})
	if inf.Inference == nil || inf.Inference.Text != "x" || inf.Inference.OutputTokens != 0 || inf.Inference.TokensPerSec != maxReportedSpeed || inf.ExecOutput != nil {
		t.Errorf("a model call's result: %+v", inf.Inference)
	}
	for _, out := range []string{``, `[]`} { // nothing usable: no made-up zeros
		c.jobs["j"] = &JobRec{ID: "j", NodeID: "n", Kind: "exec", Status: "running"}
		c.jobs["i"] = &JobRec{ID: "i", NodeID: "n", Kind: "inference", Status: "running"}
		say("job.result", JobResult{JobID: "j", Status: "failed", Output: json.RawMessage(out)})
		say("job.result", JobResult{JobID: "i", Status: "failed", Output: json.RawMessage(out)})
	}
	if c.jobs["j"].ExecOutput != nil || c.jobs["i"].Inference != nil {
		t.Errorf("made up an output: %+v %+v", c.jobs["j"].ExecOutput, c.jobs["i"].Inference)
	}
	say("job.result", JobResult{JobID: "nobody's", Status: "succeeded"})
	say("job.result", JobResult{JobID: "j_other", Status: "succeeded"})
	if c.jobs["j_other"].Status != "running" {
		t.Error("a node ended another node's job")
	}
	// The clean-up report reaches the job it names, by id or by workspace, on this node only.
	c.jobs["w"] = &JobRec{ID: "w", NodeID: "n", workspace: "ws_named"}
	c.jobs["elsewhere"] = &JobRec{ID: "elsewhere", NodeID: "other", workspace: "ws_named"}
	say("ws.closed", WSClosed{WorkspaceID: "ws_named"})
	say("ws.closed", WSClosed{WorkspaceID: "ws_j_exec"})
	say("ws.closed", []int{1})
	var cleaned []string
	for id, j := range c.jobs {
		if j.Cleaned != nil {
			cleaned = append(cleaned, id)
		}
	}
	if slices.Sort(cleaned); !slices.Equal(cleaned, []string{"j_exec", "w"}) {
		t.Errorf("cleaned up: %v", cleaned)
	}
	// A waiter gets something to look at even when a job ends without a result.
	c.finishJobLocked(&JobRec{ID: "j", wait: ch}, "lost", nil)
	if res := <-ch; res == nil || res.Status != "lost" || res.JobID != "j" {
		t.Errorf("%+v", res)
	}
	keep := &JobRec{ID: "k", Result: &JobResult{Status: "succeeded"}}
	c.finishJobLocked(keep, "failed", errf("x", false, "late"))
	if keep.Result.Status != "succeeded" {
		t.Error("the node's own result was replaced")
	}
}

func TestStatusMessages(t *testing.T) {
	c := fuzzNodeController(t)
	raw := func(typ, body string, ts time.Time) {
		c.handleNodeMessage("n", &Envelope{Type: typ, Body: json.RawMessage(body), TS: ts})
	}
	c.liveLocked("n").lastSeen = time.Now().Add(-time.Hour)
	raw("node.heartbeat", `{"cpu_pct":12}`, time.Now().Add(90*time.Second))
	if hb := c.peekLiveLocked("n").hb; hb == nil || hb.CPUPct != 12 || time.Since(hb.recv) > time.Minute {
		t.Fatalf("%+v", hb)
	}
	if time.Since(c.peekLiveLocked("n").lastSeen) > time.Minute {
		t.Error("a message does not count as a sign of life")
	}
	if s := c.peekLiveLocked("n").clockSkew; s < 80*time.Second || s > 91*time.Second {
		t.Errorf("clock difference %v, want about 90 s", s)
	}
	raw("node.heartbeat", `{"cpu_pct":13}`, time.Time{})
	if s := c.peekLiveLocked("n").clockSkew; s < 80*time.Second {
		t.Errorf("a message without a time changed the clock difference to %v", s)
	}
	if len(c.resumeWake) == 0 {
		t.Error("a heartbeat does not wake tasks waiting for a node")
	}
	raw("node.heartbeat", `[]`, time.Time{})
	if c.peekLiveLocked("n").hb.CPUPct != 13 {
		t.Error("an unreadable heartbeat replaced the last good one")
	}

	before := c.nodes["n"].Hello
	raw("node.hello_update", `[]`, time.Time{})
	if c.nodes["n"].Hello != before {
		t.Error("an unreadable update replaced what is known about the node")
	}
	raw("node.hello_update", `{"node_id":"other","hostname":"new\nname"}`, time.Time{})
	if h := c.nodes["n"].Hello; h.NodeID != "n" || h.Hostname != "newname" {
		t.Errorf("%+v", h)
	}
	c.flushState()
	if s := savedNode(c, "n"); s == nil || s.Hello == nil || s.Hello.Hostname != "newname" {
		t.Errorf("on disk: %+v", s)
	}
	c.handleNodeMessage("removed", &Envelope{Type: "node.hello_update", Body: json.RawMessage(`{}`)}) // must not panic

	raw("node.op_status", `{"op":"model.load","target":"m","state":"failed","error":"no memory"}`, time.Time{})
	if len(c.opsViewLocked()) == 0 {
		t.Error("an operation's status is not shown")
	}
	raw("node.op_status", `[]`, time.Time{})

	failures := func() (n int) {
		_, list := getEvents(t, c, "n")
		for _, e := range list {
			if e.Kind == "update_failed" {
				n++
			}
		}
		return
	}
	raw("node.update_status", `[]`, time.Time{})
	if c.peekLiveLocked("n").update != nil {
		t.Error("an unreadable update status was stored")
	}
	raw("node.update_status", `{"version":"9.9.9","state":"downloading"}`, time.Time{})
	if u := c.peekLiveLocked("n").update; u == nil || u.State != "downloading" || time.Since(u.Updated) > time.Minute || failures() != 0 {
		t.Fatalf("%+v, %d failures", u, failures())
	}
	raw("node.update_status", `{"version":"9.9.9","state":"failed","error":"disk full"}`, time.Time{})
	raw("node.update_status", `{"version":"9.9.9","state":"failed","error":"disk full"}`, time.Time{})
	if failures() != 1 {
		t.Errorf("%d failures in the history, want one however often the node repeats it", failures())
	}

	raw("node.repin_ack", `{"fingerprint":"ab"}`, time.Time{}) // nobody asked: must not panic
	c.repinAcks = map[string]string{}
	raw("node.repin_ack", `[]`, time.Time{})
	if _, there := c.repinAcks["n"]; there {
		t.Error("an unreadable answer counts as one")
	}
	raw("node.repin_ack", `{"fingerprint":"ab"}`, time.Time{})
	if c.repinAcks["n"] != "ab" {
		t.Errorf("%v", c.repinAcks)
	}
}

// A node whose owner attached a model server has dropped what Outpost loaded; a plain or managed one has not.
func TestAttachedEngineEndsTheLoadAndThePool(t *testing.T) {
	for _, tc := range []struct {
		body string
		kept bool
	}{{`{"engine":"vllm"}`, false}, {`{"engine":"vllm","engine_managed":true}`, true}, {`{}`, true}} {
		for _, pool := range [][]string{nil, {"other"}} {
			c := fuzzNodeController(t)
			c.nodes["n"].LoadPrefs, c.nodes["n"].Pool = &ModelLoad{Name: "m"}, pool
			c.saveNodesLocked()
			c.handleNodeMessage("n", &Envelope{Type: "node.heartbeat", Body: json.RawMessage(tc.body)})
			c.mu.Lock()
			n := c.nodes["n"]
			if (n.LoadPrefs != nil) != tc.kept || (tc.kept && len(n.Pool) != len(pool)) || (!tc.kept && n.Pool != nil) {
				t.Errorf("%s with pool %v: load %v, pool %v", tc.body, pool, n.LoadPrefs, n.Pool)
			}
			c.mu.Unlock()
			if s := savedNode(c, "n"); s == nil || (s.LoadPrefs != nil) != tc.kept {
				t.Errorf("%s: on disk %+v", tc.body, s)
			}
		}
	}
	c := fuzzNodeController(t)
	c.handleNodeMessage("removed", &Envelope{Type: "node.heartbeat", Body: json.RawMessage(`{"engine":"vllm"}`)}) // must not panic
}

func TestSweepEndsWhatWentQuiet(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	quiet, alive := g.connect("k1", helloNow()), g.connect("k2", helloNow())
	now := time.Now()
	c.mu.Lock()
	c.liveLocked("n1").lastSeen = now.Add(-3*heartbeatSeconds*time.Second - time.Millisecond)
	c.liveLocked("n2").lastSeen = now.Add(-3 * heartbeatSeconds * time.Second)
	saved := now.Add(-10 * time.Minute)
	c.nodes["n1"].LastSeenAt, c.nodes["n2"].LastSeenAt = &saved, &saved
	c.liveLocked("away60").lastSeen, c.liveLocked("away61").lastSeen = now.Add(-60*time.Second), now.Add(-61*time.Second)
	c.nodes["away60"], c.nodes["away61"] = &NodeRec{ID: "away60"}, &NodeRec{ID: "away61"}
	c.jobs = map[string]*JobRec{
		"on":   {ID: "on", NodeID: "n2", Status: "running"},
		"60":   {ID: "60", NodeID: "away60", Status: "running"},
		"61":   {ID: "61", NodeID: "away61", Status: "running"},
		"61d":  {ID: "61d", NodeID: "away61", Status: "dispatched"},
		"past": {ID: "past", NodeID: "away61", Status: "succeeded"},
	}
	c.joinCodes["old"], c.joinCodes["new"] = joinCode{Expires: now.Add(-time.Second)}, joinCode{Expires: now.Add(time.Second)}
	c.joinCodes["used long ago"], c.joinCodes["used"] = joinCode{Used: now.Add(-2*joinTokenTTL - time.Second)}, joinCode{Used: now.Add(-2 * joinTokenTTL)}
	c.sessions["gone"] = savedSession{Expires: now.Add(-time.Second)}
	c.mu.Unlock()
	c.sweepOnce(now)
	if _, code := quiet.next(); code != websocket.StatusGoingAway {
		t.Errorf("the quiet node's connection closed with %d", code)
	}
	_ = alive
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.peekLiveLocked("n1").conn != nil || c.peekLiveLocked("n2").conn == nil {
		t.Errorf("connected: n1 %v, n2 %v", c.peekLiveLocked("n1").conn != nil, c.peekLiveLocked("n2").conn != nil)
	}
	if !c.nodes["n1"].LastSeenAt.Equal(c.peekLiveLocked("n1").lastSeen) || !c.nodes["n2"].LastSeenAt.Equal(c.peekLiveLocked("n2").lastSeen) {
		t.Error("the time a node was last seen is not saved")
	}
	got := map[string]string{}
	for id, j := range c.jobs {
		got[id] = j.Status
	}
	if want := map[string]string{"on": "running", "60": "running", "61": "lost", "61d": "lost", "past": "succeeded"}; !reflect.DeepEqual(got, want) {
		t.Errorf("jobs %v, want %v", got, want)
	}
	if len(c.joinCodes) != 2 || c.joinCodes["new"].Expires.IsZero() || c.joinCodes["used"].Used.IsZero() || len(c.sessions) != 0 {
		t.Errorf("left: codes %v, sessions %v", c.joinCodes, c.sessions)
	}
}

func TestLastSeenIsSavedInSteps(t *testing.T) {
	c := fuzzNodeController(t)
	n, at := c.nodes["n"], time.Now()
	c.saveLastSeenLocked("n", 0) // never seen: nothing to save
	c.liveLocked("ghost").lastSeen = at
	c.saveLastSeenLocked("ghost", 0) // removed: must not panic
	if n.LastSeenAt != nil {
		t.Fatal("saved a time for a node that never connected")
	}
	c.liveLocked("n").lastSeen = at
	c.saveLastSeenLocked("n", time.Minute)
	c.liveLocked("n").lastSeen = at.Add(59 * time.Second)
	c.saveLastSeenLocked("n", time.Minute)
	if !n.LastSeenAt.Equal(at) {
		t.Error("saved again before the step had passed")
	}
	c.liveLocked("n").lastSeen = at.Add(time.Minute)
	c.saveLastSeenLocked("n", time.Minute)
	if !n.LastSeenAt.Equal(at.Add(time.Minute)) {
		t.Error("not saved after the step had passed")
	}
	c.peekLiveLocked("n").lastSeen = time.Time{}
	if got, ok := c.lastSeenOfLocked("n"); !ok || !got.Equal(at.Add(time.Minute)) {
		t.Errorf("after a restart: %v %v", got, ok)
	}
	if _, ok := c.lastSeenOfLocked("nobody"); ok {
		t.Error("a node that does not exist was seen")
	}
}

func TestReportedNumbersAreBroughtIntoRange(t *testing.T) {
	over := func(n int) (g []int, u []uint64, s []string) {
		for range n {
			g, u, s = append(g, 5000), append(u, math.MaxUint64), append(s, "j")
		}
		return
	}
	for _, extra := range []int{0, 1} {
		pct, vram, _ := over(maxReportedGPUs + extra)
		temp, _, jobs := over(maxReportedJobs + extra)
		hb := Heartbeat{CPUPct: math.NaN(), PowerW: 1e9, RAMUsedBytes: math.MaxUint64, RAMTotalBytes: math.MaxUint64, SwapUsedBytes: math.MaxUint64,
			GPUUtilPct: pct, GPUTempC: temp[:maxReportedGPUs+extra], VRAMUsedBytes: vram, RunningJobs: jobs,
			Workspaces: -1, InferenceBusy: -1, ModelsBytes: -1, PackageStoreBytes: -1, LlamaError: strings.Repeat("e", maxReportedText+extra),
			Storage: &StorageUse{Models: -1, Packages: -1, Runtimes: -1, Other: -1, ChatCaches: -1, PoolCache: -1, Total: -1, DiskFree: math.MaxUint64, DiskTotal: math.MaxUint64}}
		hb.clean()
		if len(hb.GPUUtilPct) != maxReportedGPUs || len(hb.GPUTempC) != maxReportedGPUs || len(hb.VRAMUsedBytes) != maxReportedGPUs || len(hb.RunningJobs) != maxReportedJobs || len(hb.LlamaError) != maxReportedText {
			t.Errorf("lists kept: %d %d %d %d %d", len(hb.GPUUtilPct), len(hb.GPUTempC), len(hb.VRAMUsedBytes), len(hb.RunningJobs), len(hb.LlamaError))
		}
		if hb.CPUPct != 0 || hb.PowerW != maxReportedPowerW || hb.GPUUtilPct[0] != 100 || hb.GPUTempC[0] != maxReportedTempC || hb.VRAMUsedBytes[0] != maxReportedBytes ||
			hb.RAMUsedBytes != maxReportedBytes || hb.RAMTotalBytes != maxReportedBytes || hb.SwapUsedBytes != maxReportedBytes ||
			hb.Workspaces != 0 || hb.InferenceBusy != 0 || hb.ModelsBytes != 0 || hb.PackageStoreBytes != 0 {
			t.Errorf("%+v", hb)
		}
		if want := (StorageUse{DiskFree: maxReportedBytes, DiskTotal: maxReportedBytes}); !reflect.DeepEqual(*hb.Storage, want) {
			t.Errorf("%+v", *hb.Storage)
		}
	}
	o := InferenceOutput{TokensPerSec: -1, PromptTPS: math.Inf(1), PromptTokens: -1, CachedTokens: -1, OutputTokens: -1, ThinkSecs: -1, FirstTokenMS: -1}
	o.clean()
	if want := (InferenceOutput{PromptTPS: maxReportedSpeed}); !reflect.DeepEqual(o, want) {
		t.Errorf("%+v", o)
	}
	limit := nodeBodyLimit["node.heartbeat"]
	if nodeBodyTooBig("node.heartbeat", make([]byte, limit)) || !nodeBodyTooBig("node.heartbeat", make([]byte, limit+1)) || nodeBodyTooBig("job.result", make([]byte, limit+1)) {
		t.Error("body limit")
	}
	type deep struct {
		F    float64
		Next *deep
		L    []float32
		M    map[string]float64
		P    map[string]*deep
		hid  float64
	}
	v := deep{F: 1e300, L: []float32{1e30}, M: map[string]float64{"a": -1e300}, P: map[string]*deep{"b": {F: math.Inf(1)}}, hid: 1e300, Next: &deep{F: math.NaN()}}
	clampFloats(&v)
	if v.F != maxReportedFloat || v.L[0] != maxReportedFloat || v.M["a"] != -maxReportedFloat || v.P["b"].F != maxReportedFloat || v.Next.F != -maxReportedFloat {
		t.Errorf("%+v", v)
	}
	ring := &deep{F: 1e300} // a value that contains itself ends the walk instead of the process
	ring.Next = ring
	if clampFloats(ring); ring.F != maxReportedFloat {
		t.Errorf("%v", ring.F)
	}
}

func TestControllerHeartbeatPing(t *testing.T) {
	var mu sync.Mutex
	code, hits, agent := 200, 0, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		hits++
		agent = r.UserAgent()
		w.WriteHeader(code)
	}))
	defer srv.Close()
	c := &Controller{}
	if v := c.heartbeatView(); len(v) != 0 {
		t.Errorf("shown before the first one: %v", v)
	}
	c.settings.Notify.HeartbeatURL = srv.URL
	c.heartbeatOnce(srv.URL)
	if v := c.heartbeatView(); v["ok"] != true || v["error"] != "" || agent != "Outpost-heartbeat" {
		t.Errorf("%v, sent as %q", v, agent)
	}
	code = 500
	c.heartbeatOnce(srv.URL)
	if v := c.heartbeatView(); v["ok"] != false || !strings.Contains(v["error"].(string), "500") {
		t.Errorf("%v", v)
	}
	c.heartbeatOnce("http://bad host/")
	if c.hb.ok || c.hb.err == "" {
		t.Error("an address that cannot be asked is a success")
	}
	c.settings.Notify.HeartbeatURL = "http://192.0.2.1/other"
	if v := c.heartbeatView(); len(v) != 0 {
		t.Errorf("the old address's result is shown for the new one: %v", v)
	}
	for in, ok := range map[string]bool{"": true, " https://a.example ": true, "ftp://a.example": false, "https://": false, "https://u:p@a.example": false, "http://%zz": false} {
		if got, err := checkHeartbeatURL(in); (err == nil) != ok || got != strings.TrimSpace(got) {
			t.Errorf("%q: %q %v", in, got, err)
		}
	}
}

// What a restarted controller must still know: a pool that was only half set up. A helper that drops out does not make
// it so: when its program ran on, the pool is whole (TestReconnectReformsPools).
func TestPoolDueLastsUntilThePoolIsLoaded(t *testing.T) {
	g := newNodeLink(t)
	g.c.nodes["n1"].Pool, g.c.nodes["n1"].LoadPrefs = []string{"n2"}, &ModelLoad{Name: "m"}
	due := func() bool {
		g.c.mu.Lock()
		defer g.c.mu.Unlock()
		return g.c.nodes["n1"].PoolDue
	}
	l := g.connect("k2", helloNow())
	g.c.mu.Lock()
	clearPoolStale(g.c)
	g.c.mu.Unlock()
	l.CloseNow()
	g.eventually("the helper is offline", func(c *Controller) bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.peekLiveLocked("n2").conn == nil
	})
	if due() {
		t.Error("a helper that dropped out made the pool one to set up again")
	}
	g.c.mu.Lock()
	g.c.nodes["n1"].PoolDue = true // as a setup that begins (loadPipelineOn)
	g.c.mu.Unlock()
	if g.c.poolLoaded("n1", []string{"n2"}, nil); !due() {
		t.Error("the helper is offline, so the pool is not whole")
	}
	g.connect("k2", helloNow())
	if g.c.poolLoaded("n1", []string{"n2"}, nil); !due() {
		t.Error("the helper came back during the load, so the pool must be set up again")
	}
	g.c.mu.Lock()
	clearPoolStale(g.c) // as the pool keeper does when it starts
	g.c.mu.Unlock()
	if g.c.poolLoaded("n1", []string{"n2"}, errors.New("no")); !due() {
		t.Error("a failed load ended the need")
	}
	if g.c.poolLoaded("n1", []string{"n2"}, nil); due() {
		t.Error("loaded, and still due")
	}
}
