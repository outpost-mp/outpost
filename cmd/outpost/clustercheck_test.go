package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestControllerHostFromURL(t *testing.T) {
	for in, want := range map[string]string{
		"https://192.0.2.10:8443": "192.0.2.10",
		"https://example.local":   "example.local",
		"":                        "",
		"::bad":                   "",
	} {
		if got := controllerHostFromURL(in); got != want {
			t.Errorf("controllerHostFromURL(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestBuildNotes(t *testing.T) {
	builds := map[string]string{"a": "b6789", "b": "b6789", "c": "b6700"}
	got := buildNotes(builds, "")
	if len(got) != 1 || got["c"] == "" {
		t.Fatalf("majority: %v", got)
	}
	if got := buildNotes(builds, "b6700"); len(got) != 2 || got["c"] != "" {
		t.Fatalf("pinned: %v", got)
	}
	if got := buildNotes(map[string]string{"a": "b1", "b": "b2"}, ""); len(got) != 1 || got["a"] == "" {
		t.Fatalf("tie keeps the newest: %v", got)
	}
	if got := buildNotes(nil, ""); len(got) != 0 {
		t.Fatalf("empty: %v", got)
	}
}

// The built-in node refuses commands when no sandbox keeps them out of the controller's files. The check
// used to send one anyway and then advised "try Sandbox: basic", which cannot help there.
func TestClusterCheckSkipsCommandOnOpenBuiltinNode(t *testing.T) {
	c := &Controller{}
	local := &NodeRec{ID: "l", Local: true, ExecEnabled: true, Hello: &Hello{OS: "darwin"}}
	if c.nodeConfinesLocked(local) {
		t.Fatal("a built-in node without Landlock counts as confined")
	}
	row := &checkRow{ID: "l", Name: "built-in", Online: true, Steps: map[string]checkStep{}}
	c.checkCommand(row, true, true, *local.Hello)
	if st := row.Steps["command"]; st.State != "skip" || !strings.Contains(st.Text, "built-in") {
		t.Fatalf("command step = %+v, want a skip that names the built-in node", st)
	}
	var notes string
	for _, n := range row.Notes {
		notes += n.Text + "\n"
	}
	if !strings.Contains(notes, "runs commands only when its sandbox") || strings.Contains(notes, "Sandbox: basic") {
		t.Fatalf("notes = %q", notes)
	}
}

// realNodeConn is a real Node that the controller reaches over a real WebSocket.
func realNodeConn(t *testing.T, c *Controller, n *Node) *nodeConn {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		n.connMu.Lock()
		n.conn = ws
		n.connMu.Unlock()
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			var jd JobDispatch
			if json.Unmarshal(b, &env) == nil && env.Type == "job.dispatch" && json.Unmarshal(env.Body, &jd) == nil {
				go n.acceptJob(jd)()
			}
		}
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	go func() {
		for {
			_, b, err := conn.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) == nil {
				c.handleNodeMessage("n1", &env)
			}
		}
	}()
	return &nodeConn{conn: conn, addr: "192.0.2.10:5000"}
}

func checkedRow(c *Controller) *checkRow {
	c.check.Rows = c.checkRowsInit()
	c.runClusterCheck()
	return c.check.Rows[0]
}

// A paused node refuses the check's model call and command. It is not broken, and "try Sandbox: basic" does not help.
func TestClusterCheckOfAPausedNode(t *testing.T) {
	for _, known := range []bool{true, false} { // paused before the check, and just after it read the node's state
		c := testController(t)
		c.jobs = map[string]*JobRec{}
		c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "desk", ExecEnabled: true, Hello: &Hello{OS: "linux", AgentVersion: Version, ModelsFreeBytes: 100 << 30}}}
		n := testNode(t)
		n.rpc = &rpcMgr{n: n}
		n.setPausedBy(true, "web", time.Time{})
		nc := realNodeConn(t, c, n)
		paused := &Heartbeat{LoadedModel: "qwen", InferenceRdy: true, Paused: true, PausedBy: "web"}
		c.mu.Lock()
		c.liveLocked("n1").conn, c.liveLocked("n1").hb = nc, paused
		c.mu.Unlock()
		var row *checkRow
		if known {
			row = checkedRow(c)
		} else {
			c.check.Rows = c.checkRowsInit()
			row = c.check.Rows[0]
			c.checkModel(row, &Heartbeat{LoadedModel: "qwen", InferenceRdy: true})
			c.checkCommand(row, true, false, Hello{})
		}
		for _, s := range []string{"model", "command"} {
			if st := row.Steps[s]; st.State != "skip" || st.Text != "paused" {
				t.Errorf("known %v, %s: %+v", known, s, st)
			}
		}
		if len(row.Notes) != 0 {
			t.Errorf("known %v: %+v", known, row.Notes)
		}
	}
}

func TestClusterCheckWaitsForNoModelThatCannotAnswer(t *testing.T) {
	c := testController(t)
	c.jobs = map[string]*JobRec{}
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "desk"}}
	for _, x := range []struct {
		hb          Heartbeat
		state, text string
	}{
		{Heartbeat{LoadedModel: "m", GPUYielding: true}, "skip", "GPU in use"},
		{Heartbeat{LoadedModel: "m"}, "skip", "still loading"},
		{Heartbeat{LoadedModel: "m", Paused: true, PausedBy: restBattery}, "skip", "on battery"},
		{Heartbeat{LoadedModel: "m", Paused: true, PausedBy: restHeat}, "skip", "too hot"},
		{Heartbeat{LoadedModel: "m", LlamaError: "it crashed"}, "fail", ""}, // this one is broken (and here offline)
	} {
		row := &checkRow{ID: "n1", Name: "desk", Steps: map[string]checkStep{}}
		c.checkModel(row, &x.hb)
		if st := row.Steps["model"]; st.State != x.state || x.text != "" && st.Text != x.text {
			t.Errorf("%+v: %+v", x.hb, st)
		}
	}
}

func TestClusterCheckReportsAFullDisk(t *testing.T) {
	c := testController(t)
	c.nodes = map[string]*NodeRec{"n1": {ID: "n1", Name: "desk", Hello: &Hello{OS: "linux", AgentVersion: Version}}}
	c.liveLocked("n1").conn = &nodeConn{}
	c.liveLocked("n1").hb = &Heartbeat{Storage: &StorageUse{DiskFree: 0, DiskTotal: 500 << 30}}
	if row := checkedRow(c); row.Steps["disk"].State != "warn" || len(row.Notes) != 1 {
		t.Errorf("full disk: %+v %+v", row.Steps["disk"], row.Notes)
	}
	c.liveLocked("n1").hb = &Heartbeat{Storage: &StorageUse{}}
	if row := checkedRow(c); row.Steps["disk"].State != "skip" {
		t.Errorf("unknown disk: %+v", row.Steps["disk"])
	}
}
