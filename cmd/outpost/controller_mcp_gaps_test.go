package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http/httptest"
	"net/netip"
	"reflect"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/mcppkg"
	"outpost/internal/netguard"
)

// Gaps found by breaking the code (docs/roadmap/mutation-testing.md, third round): programs as connectors, the
// controller's side. Nothing here starts a program.

func mcpGapFixture(t *testing.T) *Controller {
	t.Helper()
	c, _, _ := clusterFixture(t)
	c.settings.MCPPrograms = true
	c.nodes["n"].Local = true // the fixture's node is no candidate
	c.mcp.fetch = func(context.Context, string, int64) ([]byte, error) { return nil, errors.New("no network here") }
	return c
}

// mcpReq sends a request as a person ("" is the admin) and gives the status and the answer.
func mcpReq(t *testing.T, c *Controller, as *User, method, path, body string) (int, string) {
	t.Helper()
	mux := connMux(c)
	mux.HandleFunc("GET /api/mcp/nodes", c.handleMCPNodes)
	mux.HandleFunc("POST /api/mcp/look", c.handleMCPLook)
	mux.HandleFunc("POST /api/mcp/install", c.handleMCPInstall)
	mux.HandleFunc("POST /api/mcp/{id}/stop", c.handleMCPStop)
	r := httptest.NewRequest(method, path, strings.NewReader(body))
	if as != nil {
		c.withUser(r, as)
	}
	w := httptest.NewRecorder()
	mux.ServeHTTP(w, r)
	return w.Code, w.Body.String()
}

func stubProgramRec(version, state, node string) *LocalProgram {
	return &LocalProgram{Program: &mcppkg.Program{Registry: mcppkg.PyPI, Package: "stub-mcp", Env: []mcppkg.EnvVar{{Name: "TOKEN"}, {Name: "REGION"}}},
		Node: node, State: state, Lock: &mcppkg.Lock{Registry: mcppkg.PyPI, Runtime: "python 3.12", Main: mcppkg.Dep{Name: "stub-mcp", Version: version, Published: time.Now().AddDate(0, 0, -60)}}}
}

func (c *Controller) setMCPConns(xs ...*Connector) {
	c.conn.mu.Lock()
	defer c.conn.mu.Unlock()
	c.connLoadLocked()
	c.conn.items = xs
	_ = c.connSaveLocked()
}

func TestMCPNodeReasons(t *testing.T) {
	c := mcpGapFixture(t)
	c.nodes = map[string]*NodeRec{}
	add := func(id string, change func(*NodeRec)) {
		n := &NodeRec{ID: id, Name: id, ExecEnabled: true, LastAddr: "192.0.2.9:4000", Hello: &Hello{OS: "linux", RAMBytes: 31<<30 + 700<<20, Features: []string{"mcp.run"}, MCPRun: "ok"}}
		n.Hello.CPU.Cores = 8
		c.liveLocked(id).conn = &nodeConn{}
		change(n)
		c.nodes[id] = n
	}
	add("z-good", func(n *NodeRec) { n.Hello.Tools = []ToolInfo{{Name: "python"}, {Name: "uv"}} })
	add("y-good", func(n *NodeRec) { n.Hello.Tools = []ToolInfo{{Name: "node"}} })
	add("a-local", func(n *NodeRec) { n.Local = true })
	add("b-mac", func(n *NodeRec) { n.Hello.OS = "darwin" })
	add("c-gone", func(n *NodeRec) { c.liveLocked(n.ID).conn = nil })
	add("d-old", func(n *NodeRec) { n.Hello.Features = nil })
	add("e-exec", func(n *NodeRec) { n.ExecEnabled = false })
	add("f-soon", func(n *NodeRec) { n.Hello.MCPRun = "" })
	add("g-why", func(n *NodeRec) { n.Hello.MCPRun = "its kernel is too old" })
	add("h-never", func(n *NodeRec) { n.Hello = nil })
	var got []string
	for _, v := range c.mcpNodes() {
		got = append(got, fmt.Sprintf("%s %v %s %v", v.Name, v.OK, v.Why, v.Missing))
	}
	want := []string{
		"y-good true  [python uv]",
		"z-good true  [node]",
		"a-local false Never on the controller []",
		"b-mac false Linux only []",
		"c-gone false Offline []",
		"d-old false Needs a newer Outpost version []",
		"e-exec false Allow commands is off []",
		"f-soon false Checking, try again in a moment []",
		"g-why false Its kernel is too old []",
	}
	if !slices.Equal(got, want) {
		t.Errorf("got\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if about := c.mcpNodes()[0].About; about != "linux, 8 cores, 32 GB" {
		t.Errorf("about: %q", about)
	}
	var page struct {
		On    bool
		Nodes []mcpNodeView
	}
	code, body := mcpReq(t, c, nil, "GET", "/api/mcp/nodes", "")
	if json.Unmarshal([]byte(body), &page) != nil || code != 200 || !page.On || len(page.Nodes) != len(want) {
		t.Errorf("page: %d %s", code, body)
	}

	// Outside a test nothing runs on this machine, even as a node of its own.
	c.mcp.fetch = nil
	c.nodes = map[string]*NodeRec{}
	add("here", func(n *NodeRec) { n.LastAddr = "127.0.0.1:5000" })
	add("here6", func(n *NodeRec) { n.LastAddr = "[::ffff:127.0.0.1]:5000" })
	add("there", func(*NodeRec) {})
	for _, v := range c.mcpNodes() {
		if v.OK != (v.ID == "there") {
			t.Errorf("%s: %+v", v.ID, v)
		}
	}
	if err := c.mcpSendTo("here", "mcp.stop", MCPStop{}); err == nil || !strings.Contains(err.Error(), "never run on the controller") {
		t.Errorf("sent to this machine: %v", err)
	}
	if onThisMachine("no address") {
		t.Error("no address is this machine")
	}
}

func TestMCPSendToRefuses(t *testing.T) {
	c := mcpGapFixture(t)
	c.nodes["far"] = &NodeRec{ID: "far", Name: "far away"}
	c.nodes["up"] = &NodeRec{ID: "up", Name: "up"}
	c.liveLocked("up").conn = &nodeConn{} // a link that is not open says so itself
	say := func(node, typ string) string {
		if err := c.mcpSendTo(node, typ, struct{}{}); err != nil {
			return err.Error()
		}
		return ""
	}
	if s := say("gone", "mcp.start"); !strings.Contains(s, "node was removed") {
		t.Errorf("removed: %q", s)
	}
	if s := say("n", "mcp.start"); !strings.Contains(s, "never run on the controller") {
		t.Errorf("local: %q", s)
	}
	if s := say("far", "mcp.start"); s != "far away is offline" {
		t.Errorf("offline: %q", s)
	}
	if s := say("up", "mcp.start"); !strings.Contains(s, "not open") {
		t.Errorf("a failed send is not reported: %q", s)
	}
	c.settings.MCPPrograms = false
	if s := say("up", "mcp.start"); !strings.Contains(s, "switched off") {
		t.Errorf("switched off: %q", s)
	}
	for _, typ := range []string{"mcp.stop", "mcp.keep"} { // these clean up, so they still go
		if s := say("up", typ); !strings.Contains(s, "not open") {
			t.Errorf("%s while switched off: %q", typ, s)
		}
	}
	if s := c.mcpNodeName("gone"); s != "a removed node" {
		t.Errorf("name: %q", s)
	}
}

func mcpRunOf(id, node, conn, uid string) *ctlRun {
	r := &ctlRun{id: id, node: node, conn: conn, uid: uid, started: make(chan struct{}), ended: make(chan struct{}), calls: map[string]chan MCPReply{}, used: time.Now()}
	return r
}

func fromNode(c *Controller, node, typ string, body any) {
	b, _ := json.Marshal(body)
	c.mcpFromNode(node, &Envelope{Type: typ, Body: b})
}

func TestMCPEndsAreRemembered(t *testing.T) {
	c := mcpGapFixture(t)
	m := &c.mcp
	bad, own, told := mcpRunOf("bad", "a", "c1", "u"), mcpRunOf("own", "a", "c2", "u"), mcpRunOf("told", "a", "c3", "u")
	m.runs = map[string]*ctlRun{"bad": bad, "own": own, "told": told}
	long := strings.Repeat("x", maxReportedText+9)
	fromNode(c, "a", "mcp.started", MCPStarted{RunID: "bad", Error: long})
	if !isClosed(bad.started) || !isClosed(bad.ended) || bad.startErr == nil || len(bad.startErr.Error()) != maxReportedText || m.fails["c1"] != 1 {
		t.Errorf("a start that failed: %+v, fails %v", bad, m.fails)
	}
	fromNode(c, "a", "mcp.started", MCPStarted{RunID: "own"})
	fromNode(c, "a", "mcp.started", MCPStarted{RunID: "own", Error: "again"}) // a second word changes nothing
	if own.startErr != nil || own.over {
		t.Error("a program that had started failed to start")
	}
	fromNode(c, "a", "mcp.exit", MCPExit{RunID: "own", Own: true, Reason: "it ended", Stderr: "first\nlast words\x1b", Blocked: []string{"b.example.com", "a.example.com", "b.example.com"}})
	if m.fails["c2"] != 1 || m.last["c2"] != "it ended\nfirst\nlast words" {
		t.Errorf("fails %v, last %q", m.fails, m.last["c2"])
	}
	fromNode(c, "a", "mcp.exit", MCPExit{RunID: "told", Reason: "stopped"})
	if m.fails["c3"] != 0 || len(m.runs) != 0 {
		t.Errorf("an ordinary stop counts as a failure: %v, runs %v", m.fails, m.runs)
	}
	c.setMCPConns(&Connector{ID: "c2", Name: "two", Local: stubProgramRec("1.0.0", mcpReady, "a")})
	v := c.connView(c.connByID("c2")).Local
	if v.State != "stopped" || v.Error != "it ended" || v.Detail != "first\nlast words" || !slices.Equal(v.Blocked, []string{"a.example.com", "b.example.com"}) || v.NodeName != "a removed node" {
		t.Errorf("view: %+v", v)
	}
	if v.Env[0].Set || v.Env[0].Name != "TOKEN" {
		t.Errorf("settings: %+v", v.Env)
	}

	// The last word about a program that was stopped from here still counts, once, and only from its node.
	left := mcpRunOf("left", "a", "c4", "u")
	m.leaving = map[string]*ctlRun{"left": left}
	fromNode(c, "b", "mcp.exit", MCPExit{RunID: "left", Blocked: []string{"forged.example.com"}})
	fromNode(c, "a", "mcp.exit", MCPExit{RunID: "left", Blocked: []string{"late.example.com"}})
	fromNode(c, "a", "mcp.exit", MCPExit{RunID: "left", Blocked: []string{"twice.example.com"}})
	if !reflect.DeepEqual(m.blocked["c4"], map[string]int{"late.example.com": 1}) {
		t.Errorf("blocked: %v", m.blocked["c4"])
	}

	// A node cannot fill the memory with names.
	var names []string
	for i := range 30 {
		names = append(names, fmt.Sprintf("s%d.example.com", i))
	}
	m.noteBlockedLocked("c5", names)
	if len(m.blocked["c5"]) != 20 {
		t.Errorf("%d names from one message", len(m.blocked["c5"]))
	}
	for i := range 100 {
		m.noteBlockedLocked("c5", []string{fmt.Sprintf("t%d.example.com", i)})
	}
	if len(m.blocked["c5"]) != 50 {
		t.Errorf("%d names in all", len(m.blocked["c5"]))
	}

	// What cannot be read is no message.
	open := mcpRunOf("", "a", "c6", "u")
	open.calls[""] = make(chan MCPReply, 1)
	m.runs[""] = open
	m.waits = map[string]*mcpWait{"": {node: "a", ch: make(chan MCPInstallStatus, 1)}}
	for _, typ := range []string{"mcp.started", "mcp.reply", "mcp.exit", "mcp.install_status"} {
		c.mcpFromNode("a", &Envelope{Type: typ, Body: json.RawMessage(`[1]`)})
		c.mcpFromNode("a", &Envelope{Type: typ, Body: json.RawMessage(`{"error":"` + strings.Repeat("x", 64<<20) + `"}`)})
	}
	if isClosed(open.started) || open.over || len(open.calls) != 1 || len(m.waits) != 1 {
		t.Errorf("a broken message was taken: %+v", open)
	}

	c.mcpGone("c2")
	if m.fails["c2"] != 0 || m.last["c2"] != "" || m.blocked["c2"] != nil {
		t.Error("a removed connector is still remembered")
	}
}

func TestProgramText(t *testing.T) {
	for _, tc := range []struct {
		in   string
		max  int
		want string
	}{
		{"short", 5, "short"},
		{"cut line\nwhole", 8, "whole"},
		{"0123456789", 4, "6789"},
		{"a\tb\nc\x00\x7f\x1bd", 100, "a\tb\ncd"},
		{"bad\xffbyte", 100, "badbyte"},
	} {
		if got := programText(tc.in, tc.max); got != tc.want {
			t.Errorf("%q, %d: %q", tc.in, tc.max, got)
		}
	}
}

func TestMCPEndNodeOnlyItsLink(t *testing.T) {
	c := mcpGapFixture(t)
	m := &c.mcp
	older, newer := &nodeConn{}, &nodeConn{}
	set := func() (map[string]*ctlRun, map[string]*mcpWait) {
		rs := map[string]*ctlRun{"old": mcpRunOf("old", "a", "c", "u"), "new": mcpRunOf("new", "a", "c", "v"), "other": mcpRunOf("other", "b", "c", "u")}
		rs["old"].link, rs["new"].link, rs["other"].link = older, newer, older
		ws := map[string]*mcpWait{}
		for k, r := range rs {
			ws[k] = &mcpWait{node: r.node, link: r.link, ch: make(chan MCPInstallStatus, 1)}
		}
		m.runs, m.waits = map[string]*ctlRun{}, map[string]*mcpWait{}
		for k := range rs {
			m.runs[k], m.waits[k] = rs[k], ws[k]
		}
		return rs, ws
	}
	check := func(what string, end func()) {
		t.Helper()
		rs, ws := set()
		end()
		for k, r := range rs {
			if r.over != (k == "old") {
				t.Errorf("%s: run %s over = %v", what, k, r.over)
			}
			if _, waits := m.waits[k]; waits == (k == "old") || len(ws[k].ch) == 1 != (k == "old") {
				t.Errorf("%s: install %s waits = %v", what, k, waits)
			}
		}
		if rs["old"].end.Reason != "why" || (<-ws["old"].ch).Error != "why" {
			t.Errorf("%s: no reason given", what)
		}
	}
	check("a closed link", func() { c.mcpEndNode("a", older, nil, "why") })
	check("a new link", func() { c.mcpEndNode("a", nil, newer, "why") })

	rs, _ := set()
	c.mcpNodeUp("a", newer, []string{"something else"})
	if rs["old"].over {
		t.Error("a node that cannot run programs ended one")
	}
	c.mcpNodeUp("a", newer, []string{"mcp.run"})
	if !rs["old"].over || !strings.Contains(rs["old"].end.Reason, "connected again") {
		t.Errorf("after a new connection: %+v", rs["old"])
	}
}

func TestMCPSwitchedOff(t *testing.T) {
	c := mcpGapFixture(t)
	r := mcpRunOf("r", "a", "c", "u")
	c.mcp.runs = map[string]*ctlRun{"r": r}
	c.mcp.drafts = map[string]*mcpDraft{"d": {uid: adminID, at: time.Now()}}
	c.mcpSwitched(true)
	if r.over || len(c.mcp.drafts) != 1 {
		t.Error("switched on, a program was ended")
	}
	c.mcpSwitched(false)
	if !r.over || !strings.Contains(r.end.Reason, "switched off") || len(c.mcp.drafts) != 0 {
		t.Errorf("switched off: %+v, %d drafts", r, len(c.mcp.drafts))
	}
}

func TestMCPLocksAreOfTheNode(t *testing.T) {
	c := mcpGapFixture(t)
	x, y := stubProgramRec("2.0.0", mcpInstalling, "a"), stubProgramRec("1.0.0", mcpReady, "b")
	x.Lock.Files, y.Lock.Files = []byte("two"), []byte("one")
	x.Previous = y
	noLock := stubProgramRec("1", mcpFailed, "a")
	noLock.Lock = nil
	c.conn.loaded = true
	c.conn.items = []*Connector{{ID: "http", URL: "https://x.example.com"}, {ID: "c", Local: x}, {ID: "d", Local: noLock}}
	for node, want := range map[string][]string{"a": {x.Lock.ID()}, "b": {y.Lock.ID()}, "c": {}} {
		if got, known := c.mcpLocks(node); !known || !slices.Equal(got, want) || got == nil {
			t.Errorf("%s: %v (known %v), want %v", node, got, known, want)
		}
	}
}

func TestMCPRunForRefuses(t *testing.T) {
	c := mcpGapFixture(t)
	c.nodes["a"] = &NodeRec{ID: "a", Name: "node a"}
	c.nodes["b"] = &NodeRec{ID: "b", Name: "node b"}
	updating, secret := stubProgramRec("2.0.0", mcpInstalling, "a"), stubProgramRec("1.0.0", mcpReady, "a")
	updating.Previous = stubProgramRec("1.0.0", mcpReady, "b")
	secret.Secrets = map[string]string{"TOKEN": "not encrypted by this controller"}
	c.setMCPConns(&Connector{ID: "http", URL: "https://x.example.com"},
		&Connector{ID: "installing", Local: stubProgramRec("1.0.0", mcpInstalling, "a")},
		&Connector{ID: "failed", Local: stubProgramRec("1.0.0", mcpFailed, "a")},
		&Connector{ID: "updating", Local: updating},
		&Connector{ID: "secret", Local: secret},
		&Connector{ID: "ready", Local: stubProgramRec("1.0.0", mcpReady, "a")})
	run := func(conn string) string {
		_, err := c.mcpRunFor(t.Context(), conn, "u", true)
		return fmt.Sprint(err)
	}
	for conn, want := range map[string]string{
		"nope": gone("connector"), "http": gone("connector"),
		"installing": "still being installed", "failed": "not installed", "secret": "TOKEN cannot be read",
		"updating": "node b is offline", // the version before is the one that runs
		"ready":    "node a is offline",
	} {
		if got := run(conn); !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %q", conn, got, want)
		}
	}
	if len(c.mcp.runs) != 0 {
		t.Errorf("a run that never began stays: %v", c.mcp.runs)
	}
	if _, err := c.mcpRunFor(t.Context(), "ready", "u", false); !errors.Is(err, errMCPSessionGone) {
		t.Errorf("a later message began a program: %v", err)
	}
	c.mcp.mu.Lock()
	c.mcp.fails, c.mcp.last = map[string]int{"ready": mcpMaxFails - 1}, map[string]string{"ready": "no such file\nand a lot more"}
	c.mcp.mu.Unlock()
	if got := run("ready"); !strings.Contains(got, "offline") {
		t.Errorf("one failure below the limit: %s", got)
	}
	c.mcp.mu.Lock()
	c.mcp.fails["ready"] = mcpMaxFails
	c.mcp.mu.Unlock()
	if got := run("ready"); !strings.Contains(got, "failed 3 times in a row") || !strings.Contains(got, "(no such file)") {
		t.Errorf("at the limit: %s", got)
	}
	c.settings.MCPPrograms = false
	if got := run("ready"); !strings.Contains(got, "switched off") {
		t.Errorf("switched off: %s", got)
	}
}

func TestMCPMakesRoomForTheNext(t *testing.T) {
	c := mcpGapFixture(t)
	m := &c.mcp
	base := time.Now()
	add := func(id, node, uid string, idle time.Duration, started bool, calls int) *ctlRun {
		r := mcpRunOf(id, node, "c-"+id, uid)
		r.used = base.Add(-idle)
		if started {
			close(r.started)
		}
		for i := range calls {
			r.calls[fmt.Sprint(i)] = make(chan MCPReply, 1)
		}
		m.runs[id] = r
		return r
	}
	left := func() string {
		var ids []string
		for id := range m.runs {
			ids = append(ids, id)
		}
		slices.Sort(ids)
		return strings.Join(ids, " ")
	}
	m.runs = map[string]*ctlRun{}
	add("mine", "a", "u", time.Hour, true, 0)
	add("theirs", "a", "v", 2*time.Hour, true, 0)
	if err := c.mcpMakeRoom(t.Context(), "u", "a"); err != nil || left() != "mine theirs" {
		t.Errorf("there was room: %v, left %s", err, left())
	}
	add("mine2", "b", "u", time.Minute, true, 0) // the most one person may have
	if err := c.mcpMakeRoom(t.Context(), "u", "z"); err != nil || left() != "mine2 theirs" {
		t.Errorf("the person's own oldest: %v, left %s", err, left())
	}
	m.runs = map[string]*ctlRun{}
	add("busy", "a", "v1", 3*time.Hour, true, 1)
	add("starting", "a", "v2", 2*time.Hour, false, 0)
	add("idle", "a", "v3", time.Hour, true, 0)
	add("fresh", "a", "v4", time.Minute, true, 0)
	if err := c.mcpMakeRoom(t.Context(), "u", "a"); err != nil || left() != "busy fresh starting" {
		t.Errorf("the node's oldest idle one: %v, left %s", err, left())
	}
	m.runs = map[string]*ctlRun{}
	add("one", "a", "u", time.Hour, true, 1)
	add("two", "a", "u", time.Hour, false, 0)
	if err := c.mcpMakeRoom(t.Context(), "u", "b"); err == nil || !strings.Contains(err.Error(), "all busy") || left() != "one two" {
		t.Errorf("all busy: %v, left %s", err, left())
	}
}

func TestMCPRunnerTellsHowItEnded(t *testing.T) {
	c := mcpGapFixture(t)
	r, other := mcpRunOf("r", "n", "c", "u"), mcpRunOf("o", "n", "c", "v")
	other2 := mcpRunOf("o2", "n", "d", "u")
	c.mcp.starting = map[string]*sync.Mutex{}
	c.mcp.runs = map[string]*ctlRun{"r": r, "o": other, "o2": other2}
	run := &mcpRunner{c: c, conn: "c", uid: "u"}
	if _, err := run.send(t.Context(), "tools/list", []byte(`{}`), true); err == nil || !strings.Contains(err.Error(), "never run") || len(r.calls) != 0 {
		t.Errorf("a message that could not be sent: %v, %d calls wait", err, len(r.calls))
	}
	run.reset()
	if !r.over || other.over || other2.over {
		t.Errorf("reset ended %v %v %v", r.over, other.over, other2.over)
	}
	run.reset() // nothing left to end
}

func TestMCPLookAndInstallRefuse(t *testing.T) {
	c := mcpGapFixture(t)
	sam := c.users[1]
	expect := func(what, path, body string, code int, want string) {
		t.Helper()
		if got, out := mcpReq(t, c, nil, "POST", path, body); got != code || !strings.Contains(out, want) {
			t.Errorf("%s: %d %s, want %d %q", what, got, out, code, want)
		}
	}
	const look, install = "/api/mcp/look", "/api/mcp/install"
	expect("broken", look, `{`, 400, msgBadRequest)
	expect("broken", install, `{`, 400, msgBadRequest)
	expect("no text", look, `{"text":""}`, 400, "error")
	paste := `{"text":"uvx stub-mcp"}`
	expect("no node", look, paste, 409, "no node can run programs yet")
	expect("no such node", look, `{"text":"uvx stub-mcp","node":"gone"}`, 409, "it was removed")
	c.nodes["mac"] = &NodeRec{ID: "mac", Name: "mac", Hello: &Hello{OS: "darwin"}}
	expect("a node that cannot", look, `{"text":"uvx stub-mcp","node":"mac"}`, 409, "cannot run it: Linux only")
	expect("no such connector", look, `{"connector":"nope"}`, 404, gone("connector"))
	expect("no such draft", look, `{"draft":"nope"}`, 410, "start again")
	expect("no such draft", install, `{"draft":"nope","name":"x"}`, 410, "start again")

	had := stubProgramRec("1.0.0", mcpReady, "a")
	c.setMCPConns(&Connector{ID: "http", URL: "https://x.example.com"}, &Connector{ID: "busy", Local: stubProgramRec("1.0.0", mcpInstalling, "a")}, &Connector{ID: "c", Local: had})
	expect("not a program", look, `{"connector":"http"}`, 404, gone("connector"))
	draft := func(conn string, age time.Duration) string {
		d := &mcpDraft{uid: adminID, program: &mcppkg.Program{Registry: mcppkg.PyPI, Package: "stub-mcp"}, node: "a", lock: had.Lock, conn: conn}
		id := c.mcpKeepDraft(d)
		d.at = time.Now().Add(-age)
		return id
	}
	send := func(draft, more string) string { return fmt.Sprintf(`{"draft":%q%s}`, draft, more) }
	expect("too old", install, send(draft("", mcpDraftTime), `,"name":"x"`), 410, "start again")
	mine := draft("", 0)
	if code, _ := mcpReq(t, c, sam, "POST", install, send(mine, `,"name":"x"`)); code != 410 {
		t.Errorf("another person's draft: %d", code)
	}
	expect("no name", install, send(mine, `,"name":"  "`), 400, "a name")
	expect("a bad site", install, send(mine, `,"name":"x","sites":[{"host":"nope"}]`), 400, "not a site")
	expect("an inside site", install, send(mine, `,"name":"x","sites":[{"host":"10.1.2.3"}]`), 409, `"inside":{"host":"10.1.2.3","port":443,"addrs":["10.1.2.3"]}`)
	expect("gone since", install, send(draft("nope", 0), `,"name":"x"`), 404, gone("connector"))
	expect("another kind", install, send(draft("http", 0), `,"name":"x"`), 404, gone("connector"))
	expect("busy", install, send(draft("busy", 0), `,"name":"x"`), 409, "being installed right now")
	expect("no program to stop", "/api/mcp/http/stop", ``, 404, gone("connector"))
	expect("no connector to stop", "/api/mcp/nope/stop", ``, 404, gone("connector"))

	many := []*Connector{{ID: "c", Local: had}}
	for i := 1; i < maxConnectors; i++ {
		many = append(many, &Connector{ID: fmt.Sprint(i), URL: "https://x.example.com"})
	}
	c.setMCPConns(many...)
	expect("one too many", install, send(mine, `,"name":"x"`), 400, fmt.Sprintf("at most %d connectors", maxConnectors))

	defer netguard.SetOn(false)
	netguard.SetOn(true)
	expect("local only", look, paste, 400, "local-only mode")
	expect("local only", install, send(draft("", 0), `,"name":"x"`), 400, "local-only mode")
	netguard.SetOn(false)
	c.settings.MCPPrograms = false
	expect("off", look, paste, 400, "switch on")
	expect("off", install, send(draft("", 0), `,"name":"x"`), 400, "switch on")
}

// A list that cannot be saved must not leave a connector that says "installing" for ever.
func TestMCPInstallSaveFailureLeavesNothing(t *testing.T) {
	c := mcpGapFixture(t)
	had := stubProgramRec("1.0.0", mcpReady, "a")
	c.setMCPConns(&Connector{ID: "c", Name: "Old name", Local: had})
	free := blockSaves(c)
	for _, conn := range []string{"", "c"} {
		draft := c.mcpKeepDraft(&mcpDraft{uid: adminID, program: &mcppkg.Program{Registry: mcppkg.PyPI, Package: "stub-mcp"}, node: "a", lock: had.Lock, conn: conn})
		body := fmt.Sprintf(`{"draft":%q,"name":"New name"}`, draft)
		if code, out := mcpReq(t, c, nil, "POST", "/api/mcp/install", body); code != 500 || !strings.Contains(out, "error") {
			t.Errorf("%q: %d %s", conn, code, out)
		}
		x := c.connByID("c")
		if len(c.conn.items) != 1 || x.Local.State != mcpReady || x.Name != "Old name" {
			t.Errorf("%q: %d connectors, %+v %+v", conn, len(c.conn.items), x, x.Local)
		}
		if c.mcpDraftOf(draft, adminID) == nil {
			t.Errorf("%q: the look-up has to be done again", conn)
		}
	}
	free()
	if strings.Contains(auditText(c), "program_install") {
		t.Error("the audit log says it was installed")
	}
}

func TestMCPDraftsAreFew(t *testing.T) {
	c := mcpGapFixture(t)
	first := c.mcpKeepDraft(&mcpDraft{uid: "u"})
	c.mcp.drafts[first].at = time.Now().Add(-time.Minute)
	second := c.mcpKeepDraft(&mcpDraft{uid: "u"})
	c.mcp.drafts[second].at = time.Now().Add(-time.Second)
	for range mcpMaxDrafts - 2 {
		c.mcpKeepDraft(&mcpDraft{uid: "u"})
	}
	if len(c.mcp.drafts) != mcpMaxDrafts || c.mcpDraftOf(first, "u") == nil {
		t.Fatalf("%d drafts, the first is there: %v", len(c.mcp.drafts), c.mcpDraftOf(first, "u") != nil)
	}
	c.mcpKeepDraft(&mcpDraft{uid: "u"})
	if len(c.mcp.drafts) != mcpMaxDrafts || c.mcpDraftOf(first, "u") != nil || c.mcpDraftOf(second, "u") == nil {
		t.Error("not the oldest one went")
	}
	c.mcp.drafts[second].at = time.Now().Add(-2 * mcpDraftTime)
	c.mcpKeepDraft(&mcpDraft{uid: "u"})
	if _, there := c.mcp.drafts[second]; there || len(c.mcp.drafts) != mcpMaxDrafts {
		t.Errorf("an old draft stays: %d", len(c.mcp.drafts))
	}
}

func TestMCPSiteRules(t *testing.T) {
	c := mcpGapFixture(t)
	c.nodes["x"] = &NodeRec{ID: "x", LastAddr: "[fd00::5]:7000"}
	many := make([]MCPSite, mcpMaxSites)
	for i := range many {
		many[i] = MCPSite{Host: "192.0.2.7", Port: uint16(i + 1)}
	}
	if s, err := c.mcpCheckSites(t.Context(), many); err != nil || len(s) != mcpMaxSites {
		t.Errorf("%d sites: %v", len(s), err)
	}
	if _, err := c.mcpCheckSites(t.Context(), append(many, MCPSite{Host: "192.0.2.8"})); err == nil || !strings.Contains(err.Error(), "at most 20") {
		t.Errorf("one too many: %v", err)
	}
	for _, h := range []string{"224.0.0.1", "::ffff:169.254.1.1", "fd00::5", "[fd00::5]", strings.Repeat("a.", 126) + "ab", "10.0.0.300", "x.1"} {
		if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: h}}); err == nil {
			t.Errorf("%q was accepted: %+v", h, s)
		}
	}
	// What else a request claims about the inside is dropped: only what the address is now stays.
	in := netip.MustParseAddr("192.168.4.4")
	extra := netip.MustParseAddr("192.168.4.9")
	if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "192.168.4.4", Inside: []netip.Addr{in, extra}}}); err != nil || !slices.Equal(s[0].Inside, []netip.Addr{in}) {
		t.Errorf("%+v %v", s, err)
	}
	if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "192.0.2.7", Inside: []netip.Addr{extra}}}); err != nil || len(s[0].Inside) != 0 {
		t.Errorf("%+v %v", s, err)
	}
	if s, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "not-there.invalid"}}); err != nil || len(s) != 1 {
		t.Errorf("a name only the node may know: %+v %v", s, err)
	}
	if _, err := c.mcpCheckSites(t.Context(), []MCPSite{{Host: "not-there.invalid", Inside: []netip.Addr{extra}}}); err == nil || !strings.Contains(err.Error(), "cannot be found right now") {
		t.Errorf("confirmed without an address: %v", err)
	}
}

func TestMCPSecretsKeepAndCheck(t *testing.T) {
	c := mcpGapFixture(t)
	p := &mcppkg.Program{Registry: mcppkg.PyPI, Package: "stub-mcp", Env: []mcppkg.EnvVar{{Name: "A", Value: "pasted"}, {Name: "B"}}}
	got, err := c.mcpSecrets(p, map[string]string{"A": "", "B": ""}, map[string]string{"B": "as it was"})
	if err != nil {
		t.Fatal(err)
	}
	if a, err := c.decrypt(got["A"]); err != nil || a != "pasted" || got["B"] != "as it was" {
		t.Errorf("%v (%q, %v)", got, a, err)
	}
	if got, err = c.mcpSecrets(p, map[string]string{"A": "typed", "B": "new"}, map[string]string{"B": "as it was"}); err != nil {
		t.Fatal(err)
	}
	a, _ := c.decrypt(got["A"])
	if b, _ := c.decrypt(got["B"]); a != "typed" || b != "new" {
		t.Errorf("%q %q", a, b)
	}
	if _, err := c.mcpSecrets(p, nil, nil); err == nil || !strings.Contains(err.Error(), "enter a value for B") {
		t.Errorf("%v", err)
	}
	if _, err := c.mcpSecrets(p, map[string]string{"B": "a\x00b"}, nil); err == nil {
		t.Error("a value no program can be given was taken")
	}
}

func TestMCPEditOfAProgram(t *testing.T) {
	c := mcpGapFixture(t)
	had := stubProgramRec("1.0.0", mcpReady, "a")
	var err error
	if had.Secrets, err = c.mcpSecrets(had.Program, map[string]string{"TOKEN": "t", "REGION": "eu"}, nil); err != nil {
		t.Fatal(err)
	}
	c.setMCPConns(&Connector{ID: "c", Name: "C", Local: had})
	r := mcpRunOf("r", "a", "c", "u")
	c.mcp.runs = map[string]*ctlRun{"r": r}
	edit := func(body string) (int, string) { return mcpReq(t, c, nil, "POST", "/api/connectors/c", body) }
	if code, out := edit(`{"sites":[{"host":"10.1.2.3"}]}`); code != 409 || !strings.Contains(out, `"inside"`) {
		t.Errorf("%d %s", code, out)
	}
	if code, out := edit(`{"env":{"OTHER":"x"}}`); code != 400 || !strings.Contains(out, "no setting OTHER") {
		t.Errorf("%d %s", code, out)
	}
	if code, out := edit(`{"env":{"REGION":"a\u0000b"}}`); code != 400 {
		t.Errorf("%d %s", code, out)
	}
	if r.over || c.connByID("c").Local != had {
		t.Error("a refused change had an effect")
	}
	if code, out := edit(`{"sites":[{"host":"192.0.2.7"}]}`); code != 200 {
		t.Fatalf("%d %s", code, out)
	}
	l := c.connByID("c").Local
	if len(l.Sites) != 1 || l.Secrets["REGION"] != had.Secrets["REGION"] || !r.over {
		t.Errorf("sites %+v, secrets kept %v, copies stopped %v", l.Sites, l.Secrets["REGION"] == had.Secrets["REGION"], r.over)
	}
	if code, _ := edit(`{"env":{"REGION":"us"}}`); code != 200 {
		t.Fatal(code)
	}
	l = c.connByID("c").Local
	if v, _ := c.decrypt(l.Secrets["REGION"]); v != "us" || l.Secrets["TOKEN"] != had.Secrets["TOKEN"] || len(l.Sites) != 1 {
		t.Errorf("after a new value: %q %+v", v, l)
	}
}

func TestMCPLooksForNewer(t *testing.T) {
	c := mcpGapFixture(t)
	version, days, asked := "2.0.0", 30, 0
	c.mcp.fetch = func(context.Context, string, int64) ([]byte, error) {
		asked++
		if version == "" {
			return nil, errors.New("down")
		}
		return []byte(fmt.Sprintf(`{"info":{"version":%q},"urls":[{"upload_time_iso_8601":%q}]}`, version, time.Now().AddDate(0, 0, -days).Format(time.RFC3339))), nil
	}
	look := func(state string, seen time.Time) *LocalProgram {
		l := stubProgramRec("1.0.0", state, "a")
		l.NewerSeen, l.Newer = seen, &mcppkg.Dep{Version: "1.5.0"}
		c.setMCPConns(&Connector{ID: "http", URL: "https://x.example.com"}, &Connector{ID: "c", Name: "C", Local: l}, &Connector{ID: "d", Local: stubProgramRec("1.0.0", mcpReady, "a")})
		c.mcpLookForNewer("c")
		if c.connByID("d").Local.Newer != nil {
			t.Error("another connector was changed")
		}
		return c.connByID("c").Local
	}
	l := look(mcpReady, time.Time{})
	if l.Newer == nil || l.Newer.Version != "2.0.0" || time.Since(l.NewerSeen) > time.Minute {
		t.Fatalf("%+v", l)
	}
	if v := c.connView(c.connByID("c")).Local; v.NewerAge != 30 || v.Newer.Version != "2.0.0" {
		t.Errorf("view: %+v", v)
	}
	asked = 0
	look(mcpReady, time.Now().Add(-time.Hour))
	look(mcpFailed, time.Time{})
	c.mcpLookForNewer("http")
	c.mcpLookForNewer("nope")
	netguard.SetOn(true)
	look(mcpReady, time.Time{})
	netguard.SetOn(false)
	if asked != 0 {
		t.Errorf("asked %d times", asked)
	}
	if look(mcpReady, time.Now().Add(-mcpNewerEvery-time.Minute)); asked != 1 {
		t.Errorf("not asked again a day later: %d", asked)
	}
	for _, tc := range []struct {
		v    string
		days int
		what string
	}{{"1.0.0", 60, "the same version"}, {"2.0.0", 3, "a version that is too young"}, {"0.9.0", 90, "an older version"}} {
		version, days = tc.v, tc.days
		if l := look(mcpReady, time.Time{}); l.Newer != nil {
			t.Errorf("%s is offered: %+v", tc.what, l.Newer)
		}
	}
	version = ""
	if l := look(mcpReady, time.Time{}); l.Newer == nil || l.NewerSeen.IsZero() {
		t.Errorf("an answer that did not come: %+v", l)
	}
}

func TestMCPWords(t *testing.T) {
	c := mcpGapFixture(t)
	c.nodes["a"] = &NodeRec{ID: "a", Name: "node a"}
	site := func(h string) MCPSite { return MCPSite{Host: h, Port: 443} }
	for _, tc := range []struct {
		sites []MCPSite
		want  string
	}{
		{nil, "and can reach no site."},
		{[]MCPSite{site("one")}, "can reach one. It"},
		{[]MCPSite{{Host: "one", Port: 8443}, site("two")}, "can reach one:8443 and two. It"},
		{[]MCPSite{site("1"), site("2"), site("3"), site("4")}, "can reach 1, 2, 3 and 4. It"},
		{[]MCPSite{site("1"), site("2"), site("3"), site("4"), site("5")}, "can reach 1, 2, 3 and 2 more sites. It"},
	} {
		if got := c.mcpReach(&LocalProgram{Node: "a", Sites: tc.sites}); !strings.HasPrefix(got, "This program runs on node a ") || !strings.Contains(got, tc.want) {
			t.Errorf("%+v: %s", tc.sites, got)
		}
	}
	p := &mcppkg.Program{Package: "pkg", Args: []string{"-v", "two words", "", `a"b`}}
	if got := mcpRuns(p, &mcppkg.Lock{Registry: mcppkg.NPM, Start: "x/cli.js"}); got != `node x/cli.js -v "two words" "" "a\"b"` {
		t.Error(got)
	}
	p.Command, p.Args = "cmd", nil
	if got := mcpRuns(p, &mcppkg.Lock{Registry: mcppkg.PyPI}); got != "python3 cmd" {
		t.Error(got)
	}
	if mcpCap("") != "" {
		t.Error("mcpCap")
	}
}

// What the real programs of the test cluster do when a call is given up, and what an install writes down.
func TestMCPProgramCallGivenUp(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	if a := auditText(m.Controller); !strings.Contains(a, "connector.program_install") || !strings.Contains(a, "Tracker: stub-mcp 1.0.0") || !strings.Contains(a, "on box") {
		t.Errorf("audit log: %s", a)
	}
	cl, err := m.connClient(m.connByID(id), adminID)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	if _, _, err := cl.callTool(ctx, mcpToolInfo{Name: "hang"}, nil); err == nil || !strings.Contains(err.Error(), "did not answer in time") {
		t.Fatalf("a call that hangs: %v", err)
	}
	m.until(t, "nobody waits for the answer", func() bool {
		m.mcp.mu.Lock()
		m.n.mcp.mu.Lock()
		defer m.mcp.mu.Unlock()
		defer m.n.mcp.mu.Unlock()
		calls := 0
		for _, r := range m.mcp.runs {
			calls += len(r.calls)
		}
		for _, r := range m.n.mcp.runs {
			calls += len(r.calls)
		}
		return calls == 0
	})
	// Two bad ends, one answer: the count starts again.
	m.api(t, "POST", "/api/mcp/"+id+"/stop", nil, 200, nil)
	if !strings.Contains(auditText(m.Controller), "connector.program_stop") {
		t.Error("a stop is not in the audit log")
	}
	for range mcpMaxFails - 1 {
		_, _ = m.call(t, adminID, id, "die", nil)
	}
	if v := m.connView(m.connByID(id)).Local; v.State == "gave_up" || !strings.Contains(v.Detail, "boom") {
		t.Errorf("before the limit: %+v", v)
	}
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil {
		t.Fatal(err)
	}
	if v := m.connView(m.connByID(id)).Local; v.State != "running" || v.Error != "" || v.Detail != "" {
		t.Errorf("after an answer: %+v", v)
	}
	_, _ = m.call(t, adminID, id, "die", nil)
	if got, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil || got != "eu" {
		t.Errorf("one more bad end: %q, %v", got, err)
	}
}

// A first install that fails says why, keeps what the installer printed, and can be tried again.
func TestMCPFirstInstallFails(t *testing.T) {
	m := newMCPCluster(t)
	m.fail.Store(true)
	var look mcpLookView
	m.api(t, "POST", "/api/mcp/look", map[string]any{"text": stubPaste}, 200, &look)
	var v connectorView
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker", "env": map[string]string{"REGION": "eu"}}, 200, &v)
	m.until(t, "the install failed", func() bool { return m.connByID(v.ID).Local.State == mcpFailed })
	if l := m.connView(m.connByID(v.ID)).Local; l.State != mcpFailed || !strings.Contains(l.Error, "on fire") {
		t.Errorf("view: %+v", l)
	}
	if _, err := m.call(t, adminID, v.ID, "env", nil); err == nil || !strings.Contains(err.Error(), "not installed") {
		t.Errorf("a call: %v", err)
	}
	m.fail.Store(false)
	m.api(t, "POST", "/api/mcp/look", map[string]any{"connector": v.ID}, 200, &look)
	if look.Now != "" || !look.Env[0].Set || look.Name != "Tracker" || look.Conn != v.ID {
		t.Errorf("look: %+v", look)
	}
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker"}, 200, nil)
	m.until(t, "installed", func() bool { return len(m.connByID(v.ID).Tools) == 6 })
	if got, err := m.call(t, adminID, v.ID, "env", map[string]any{"name": "REGION"}); err != nil || got != "eu" {
		t.Errorf("the value typed the first time: %q, %v", got, err)
	}
}

// A connector that is removed while its update is being looked up (the node and the registry are asked, which can
// take minutes) is answered as gone; the look-up used to crash there.
func TestMCPLookOfAConnectorRemovedMeanwhile(t *testing.T) {
	m := newMCPCluster(t)
	var remove atomic.Value // the connector to remove at the next question to the registry
	registry := m.mcp.fetch
	m.mcp.fetch = func(ctx context.Context, url string, max int64) ([]byte, error) {
		if id, _ := remove.Load().(string); id != "" {
			m.conn.mu.Lock()
			m.conn.items = slices.DeleteFunc(m.conn.items, func(x *Connector) bool { return x.ID == id })
			m.conn.mu.Unlock()
		}
		return registry(ctx, url, max)
	}
	var look mcpLookView
	m.api(t, "POST", "/api/mcp/look", map[string]any{"text": stubPaste}, 200, &look)
	var v connectorView
	m.api(t, "POST", "/api/mcp/install", map[string]any{"draft": look.Draft, "name": "Tracker", "env": map[string]string{"REGION": "eu"}}, 200, &v)
	m.until(t, "installed", func() bool { return len(m.connByID(v.ID).Tools) == 6 })
	remove.Store(v.ID)
	m.api(t, "POST", "/api/mcp/look", map[string]any{"connector": v.ID}, 404, nil)
}

// A node that starts no program at all refuses for a reason of its own: the program is not to blame.
func TestPausedNodeDoesNotStopAProgramForGood(t *testing.T) {
	m := newMCPCluster(t)
	id := m.install(t).ID
	m.n.setPaused(true)
	m.until(t, "the pause to be known", func() bool { return m.mcpHeldBack("box") })
	m.mcpStopConn(id)
	for range mcpMaxFails {
		if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err == nil || !strings.Contains(err.Error(), "the node is paused") {
			t.Errorf("while paused: %v", err)
		}
	}
	m.n.setPaused(false)
	if _, err := m.call(t, adminID, id, "env", map[string]any{"name": "REGION"}); err != nil {
		t.Errorf("after Resume: %v", err)
	}
}

// A package with a release every week always has a newest version that is too young; the one before it is offered.
func TestMCPOffersTheNewestOldEnough(t *testing.T) {
	day := func(n int) string { return time.Now().AddDate(0, 0, -n).Format(time.RFC3339) }
	c := mcpGapFixture(t)
	c.mcp.fetch = func(context.Context, string, int64) ([]byte, error) {
		return json.Marshal(jm{"dist-tags": jm{"latest": "1.4.0"}, "versions": jm{"1.0.0": jm{}, "1.2.0": jm{}, "1.3.0": jm{}, "1.4.0": jm{}},
			"time": jm{"1.0.0": day(200), "1.2.0": day(30), "1.3.0": day(20), "1.4.0": day(5)}})
	}
	l := stubProgramRec("1.0.0", mcpReady, "a")
	l.Program.Registry, l.Lock.Registry = mcppkg.NPM, mcppkg.NPM
	l.Lock.Main.Published = time.Now().AddDate(0, 0, -200)
	c.setMCPConns(&Connector{ID: "c", Name: "C", Local: l})
	c.mcpLookForNewer("c")
	if n := c.connByID("c").Local.Newer; n == nil || n.Version != "1.3.0" {
		t.Errorf("offered: %+v", n)
	}
}

// A start refused because the node already runs all the programs it may says nothing about this program.
func TestAStartRefusedForLackOfRoomIsNoFailure(t *testing.T) {
	c := mcpGapFixture(t)
	m := &c.mcp
	r := mcpRunOf("full", "a", "c1", "u")
	m.runs = map[string]*ctlRun{"full": r}
	fromNode(c, "a", "mcp.started", MCPStarted{RunID: "full", Error: "4 programs already run here", Busy: true})
	if !isClosed(r.ended) || r.startErr == nil || m.fails["c1"] != 0 {
		t.Errorf("run %+v, fails %v", r, m.fails)
	}
}
