package main

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Tests for what the owner does to nodes from the web UI (update, pause, restart, link test) and for the service file
// of the controller, found missing by breaking the code on purpose (testing/mutate).

// talkingNode connects a node that hands every message to on and sends back what it returns, if anything.
type talkingNode struct {
	mu   sync.Mutex
	got  []Envelope
	conn *websocket.Conn
}

func newTalkingNode(t *testing.T, c *Controller, id string, on func(Envelope) (kind string, body any)) *talkingNode {
	t.Helper()
	n := &talkingNode{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ws, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) != nil {
				continue
			}
			n.mu.Lock()
			n.got = append(n.got, env)
			n.mu.Unlock()
			if on == nil {
				continue
			}
			if kind, v := on(env); kind != "" {
				body, _ := json.Marshal(v)
				c.handleNodeMessage(id, &Envelope{Type: kind, Body: body})
			}
		}
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	n.conn = conn
	t.Cleanup(func() { conn.CloseNow() })
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.lastSeen == nil {
		c.lastSeen = map[string]time.Time{}
	}
	c.conns[id] = &nodeConn{conn: conn, addr: "192.0.2.7:51000"}
	return n
}

// sent waits until the node got count messages of that kind and returns the last one's body.
func (n *talkingNode) sent(t *testing.T, kind string, count int) json.RawMessage {
	t.Helper()
	var last json.RawMessage
	waitUntil(t, fmt.Sprint(count, " times ", kind), func() bool {
		n.mu.Lock()
		defer n.mu.Unlock()
		seen := 0
		for _, e := range n.got {
			if e.Type == kind {
				seen, last = seen+1, e.Body
			}
		}
		return seen >= count
	})
	return last
}

func pressNode(h http.HandlerFunc, id, body string) (int, string) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue("id", id)
	w := httptest.NewRecorder()
	h(w, r)
	return w.Code, w.Body.String()
}

func lastEvent(t *testing.T, c *Controller, id string) string {
	t.Helper()
	_, evs := getEvents(t, c, id)
	if len(evs) == 0 {
		return ""
	}
	return evs[0].Text
}

func TestPauseAndRestartButtons(t *testing.T) {
	c := rolloutRig(t)
	n := newTalkingNode(t, c, "a", nil)
	c.nodes["a"].Hello.Features = []string{"node.pause"}
	c.nodes["gone"] = &NodeRec{ID: "gone"}
	for _, tc := range []struct {
		id, body string
		code     int
		want     string
	}{
		{"a", `{`, 400, msgBadRequest},
		{"a", `{"mode":"sleep"}`, 400, "drain, now or resume"},
		{"a", `{"mode":"now","minutes":-1}`, 400, "minutes must be"},
		{"a", `{"mode":"now","minutes":10081}`, 400, "minutes must be"},
		{"gone", `{"mode":"now"}`, 409, msgNodeOffline},
		{"b", `{"mode":"now"}`, 409, "older Outpost"},
	} {
		if code, got := pressNode(c.handlePauseNode, tc.id, tc.body); code != tc.code || !strings.Contains(got, tc.want) {
			t.Errorf("%s %s: %d %s", tc.id, tc.body, code, got)
		}
	}
	for i, tc := range []struct{ body, event string }{
		{`{"mode":"drain","minutes":10080}`, "Paused (drain)"},
		{`{"mode":"now"}`, "Paused (now)"},
		{`{"mode":"resume"}`, "Resumed"},
	} {
		if code, got := pressNode(c.handlePauseNode, "a", tc.body); code != 200 || !strings.Contains(got, "true") {
			t.Fatalf("%s: %d %s", tc.body, code, got)
		}
		if e := lastEvent(t, c, "a"); e != tc.event {
			t.Errorf("%s: History says %q", tc.body, e)
		}
		var asked, sent NodePause
		json.Unmarshal([]byte(tc.body), &asked)
		if json.Unmarshal(n.sent(t, "node.pause", i+1), &sent); sent != asked {
			t.Errorf("sent %+v for %+v", sent, asked)
		}
	}
	if code, _ := pressNode(c.handleRestartNode, "a", ""); code != 200 || c.peekLiveLocked("a").restarts.IsZero() || !strings.HasPrefix(lastEvent(t, c, "a"), "Restart asked") {
		t.Errorf("restart: %d, %v, %q", code, c.peekLiveLocked("a").restarts, lastEvent(t, c, "a"))
	}
	n.sent(t, "node.restart", 1)
	if code, _ := pressNode(c.handleRestartNode, "gone", ""); code != 409 || !c.peekLiveLocked("gone").restarts.IsZero() {
		t.Errorf("restart of a node that is away: %d", code)
	}
	// The connection is cut and the controller has not noticed yet: nobody may wait for a restart that never comes.
	n.conn.CloseNow()
	if code, _ := pressNode(c.handleRestartNode, "a", ""); code != 502 || !c.peekLiveLocked("a").restarts.IsZero() {
		t.Errorf("restart over a cut connection: %d, waits %v", code, !c.peekLiveLocked("a").restarts.IsZero())
	}
	if code, _ := pressNode(c.handlePauseNode, "a", `{"mode":"now"}`); code != 502 {
		t.Errorf("pause over a cut connection: %d", code)
	}
}

func TestUpdateChosenNodes(t *testing.T) {
	c := rolloutRig(t)
	c.nodes["a"].Hello.AgentVersion = "9.9.9" // is current
	c.nodes["d"] = &NodeRec{ID: "d", Name: "node-d", Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: "0.8.0"}}
	for _, body := range []string{"{", `{"ids":[]}`} {
		if code, got := pressNode(c.handleUpdateSelected, "", body); code != 400 || !strings.Contains(got, "pick at least one node") {
			t.Errorf("%s: %d %s", body, code, got)
		}
	}
	code, got := pressNode(c.handleUpdateSelected, "", `{"ids":["a","d","nobody","a"]}`)
	var v struct {
		Error, Canary string
		Waiting       int
		Skipped       []struct{ ID, Reason string }
	}
	json.Unmarshal([]byte(got), &v)
	want := "[{a already up to date or no release for it} {d offline} {nobody no such node}]"
	if code != 409 || v.Error == "" || fmt.Sprint(v.Skipped) != want {
		t.Fatalf("nothing to update: %d %s", code, got)
	}
	code, got = pressNode(c.handleUpdateSelected, "", `{"ids":["c","b","c","a"]}`)
	json.Unmarshal([]byte(got), &v)
	if code != 200 || v.Waiting != 1 || !strings.Contains(v.Canary, "node-b") || len(v.Skipped) != 1 {
		t.Fatalf("two nodes: %d %s", code, got)
	}
	c.mu.Lock()
	u := c.peekLiveLocked("b").update
	c.mu.Unlock()
	if u == nil || u.Version != "9.9.9" || u.State != "sent" || lastEvent(t, c, "b") != "Update to 9.9.9 sent" {
		t.Fatalf("the first node: %+v, History %q", u, lastEvent(t, c, "b"))
	}
	c.mu.Lock()
	c.liveLocked("b").update = &UpdateStatus{State: "failed", Error: "stop here", Updated: time.Now()}
	c.mu.Unlock()
	waitRollout(t, c)
	if code, got := pressNode(c.handleUpdateNode, "d", ""); code != 409 || !strings.Contains(got, msgNodeOffline) {
		t.Errorf("update of a node that is away: %d %s", code, got)
	}
}

// A release that needs three times its size: exactly that much is enough, a byte less is not.
func TestRoomForANodeUpdate(t *testing.T) {
	rel := &Release{Bytes: 1000}
	if p := updatePreflight(&Hello{WorkFreeBytes: 3000}, rel); p != nil {
		t.Errorf("exactly enough: %v", p)
	}
	if p := updatePreflight(&Hello{WorkFreeBytes: 2999}, rel); len(p) != 1 {
		t.Errorf("a byte short: %v", p)
	}
}

func TestLinkTestMeasures(t *testing.T) {
	c := linkRig()
	c.waiters = map[string]chan *JobResult{}
	for _, id := range []string{"a", "b"} {
		c.nodes[id].Name = "node-" + id
		c.nodes[id].Hello.Features = append(c.nodes[id].Hello.Features, "node.ask")
	}
	var fail []string // the errors of the next answers
	var asked []LinkTestArgs
	var mu sync.Mutex
	newTalkingNode(t, c, "a", func(e Envelope) (string, any) {
		var q AskRequest
		var args LinkTestArgs
		if e.Type != "node.ask" || json.Unmarshal(e.Body, &q) != nil || q.Kind != "link.test" || json.Unmarshal(q.Args, &args) != nil {
			return "", nil
		}
		mu.Lock()
		defer mu.Unlock()
		asked = append(asked, args)
		if len(fail) > 0 {
			why := fail[0]
			fail = fail[1:]
			return "node.answer", AskAnswer{Req: q.Req, Error: why}
		}
		return "node.answer", AskAnswer{Req: q.Req, Data: json.RawMessage(`{"rtt_ms":1.5,"mbps":940}`)}
	})
	b := newTalkingNode(t, c, "b", nil)
	revoked := func(times int) {
		t.Helper()
		var g PeerGrant
		if json.Unmarshal(b.sent(t, "peer.grant", 2*times), &g); g.TTLSeconds != 0 || g.Token != asked[len(asked)-1].Token {
			t.Errorf("the key for the test still works: %+v", g)
		}
	}
	rec := c.testLink("a", "b")
	if rec.Error != "" || rec.RTTMs != 1.5 || rec.Mbps != 940 || rec.FromName != "node-a" || rec.ToName != "node-b" {
		t.Fatalf("%+v", rec)
	}
	if q := asked[0]; q.Addr != "192.0.2.7:8444" || q.Fingerprint != strings.Repeat("a", 64) || q.Bytes != linkTestBytes || q.Token == "" {
		t.Fatalf("asked %+v", q)
	}
	revoked(1)
	fail = []string{"peer said 401"} // the key had not arrived yet: tried once more
	if rec = c.testLink("a", "b"); rec.Error != "" || rec.Mbps != 940 {
		t.Fatalf("a late key: %+v", rec)
	}
	revoked(2)
	fail = []string{"connection refused"}
	if rec = c.testLink("a", "b"); !strings.Contains(rec.Error, "connection refused") || len(asked) != 4 {
		t.Fatalf("a refused connection: %+v, asked %d times", rec, len(asked))
	}
	revoked(3)
	if code, got := pressNode(c.handleLinkTest, "", ""); code != 202 || !strings.Contains(got, `"pairs":1`) {
		t.Fatalf("test all: %d %s", code, got)
	}
	var v struct {
		Links   []LinkRec
		Running bool
	}
	waitUntil(t, "the result", func() bool {
		v.Links = nil
		_, got := pressNode(c.handleGetLinks, "", "")
		json.Unmarshal([]byte(got), &v)
		return len(v.Links) == 1 && v.Links[0].Mbps == 940 && !v.Running
	})
	c.mu.Lock()
	delete(c.lastHB, "b")
	c.mu.Unlock()
	if code, got := pressNode(c.handleLinkTest, "", "{}"); code != 409 || !strings.Contains(got, "at least two") {
		t.Fatalf("one node: %d %s", code, got)
	}
	now := time.Now()
	c.links.recs = map[string]*LinkRec{}
	for i, p := range [][2]string{{"n2", "n1"}, {"n1", "n3"}, {"n1", "n2"}} {
		c.links.recs[fmt.Sprint(i)] = &LinkRec{FromName: p[0], ToName: p[1], At: now}
	}
	_, got := pressNode(c.handleGetLinks, "", "")
	json.Unmarshal([]byte(got), &v)
	if len(v.Links) != 3 || v.Links[0].ToName != "n2" || v.Links[1].ToName != "n3" || v.Links[2].FromName != "n2" {
		t.Fatalf("order: %s", got)
	}
}

// ---------- the controller's service file ----------

func TestServiceFileWords(t *testing.T) {
	for in, want := range map[string][]string{
		"a b": {"a", "b"}, " a  b ": {"a", "b"}, `-"/a b" c`: {"-/a b", "c"}, `"a \"b"`: {`a "b`}, "-/a": {"-/a"}, "": nil,
	} {
		if got, ok := splitUnitWords(in); !ok || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %q %v", in, got, ok)
		}
	}
	for _, in := range []string{`"open`, `"a"b`, `a"b"`, `it's`, `a\b`} {
		if got, ok := splitUnitWords(in); ok {
			t.Errorf("%q was read as %q", in, got)
		}
	}
	for _, exec := range []string{"/usr/local/bin/outpost", "/opt/other controller", `/usr/local/bin/outpost "open`} {
		if a, ok := execStartArgs("ExecStart=" + exec); ok {
			t.Errorf("%s: %q", exec, a)
		}
	}
	if _, ok := execStartArgs("Type=simple"); ok {
		t.Error("a unit that starts nothing")
	}
}

func TestExtraFoldersOfTheService(t *testing.T) {
	unixOnly(t)
	if got := mergePaths([]string{"/b", "", "relative", "/a/"}, nil, []string{"/a", "/b/../b", "/c"}); !reflect.DeepEqual(got, []string{"/b", "/a", "/c"}) {
		t.Errorf("merged %q", got)
	}
	var l pathList
	l.Set("/a/")
	l.Set("/b/../c")
	if l.String() != "/a,/c" {
		t.Errorf("list %q", l.String())
	}
	unit := unitTextWith("controller", "x", "root", "", []string{"controller", "--data", "/d"}, unitOpts{Writable: []string{"/b"}}) +
		"ReadWritePaths=\"broken\nReadWritePaths=/mnt/ -/media relative /d/ -/e/\n"
	if got := unitWritable(unit); !reflect.DeepEqual(got, []string{"/b", "/e"}) {
		t.Errorf("kept %q", got)
	}
	if !pathAllowedBy("/d/", "/d", nil) || !pathAllowedBy("/x/y/../z", "/d", []string{"/x/z/"}) || pathAllowedBy("/d/../e", "/d/", nil) {
		t.Error("folders are compared as written, not by the place they name")
	}
	for _, p := range confinementProps("# note=1\n[Service]\nPrivateTmp=yes\nType=simple") {
		if p != "--property=PrivateTmp=yes" {
			t.Errorf("a line that is no rule: %q", p)
		}
	}
	if m := confinedHint(syscall.EROFS, "/my backups"); !strings.Contains(m, `--allow-write "/my backups"`) == (thisPlatform()[:5] == "linux") {
		t.Errorf("read-only: %q", m)
	}
	if m := confinedHint(syscall.EACCES, "/b"); strings.Contains(m, "--allow-write") {
		t.Errorf("another fault: %q", m)
	}
}

// Installing again without options keeps the ones in the service file, but only from a file that Outpost wrote.
func TestInstallAgainKeepsOnlyKnownOptions(t *testing.T) {
	oldOut := os.Stdout
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	os.Stdout = w
	defer func() { os.Stdout = oldOut }()
	set := func(unit string) (listen, data string) {
		f := flag.NewFlagSet("t", flag.ContinueOnError)
		l, d := f.String("listen", ":8443", ""), f.String("data", "/d", "")
		keepInstalledFlags(f, unit)
		return *l, *d
	}
	for name, tc := range map[string]struct{ exec, listen, data string }{
		"changed":       {"controller --data /other --listen :8443", ":8443", "/other"},
		"unknown first": {"controller --odd x --data /other", ":8443", "/d"},
		"unknown later": {"controller --listen :9 --odd x --data /other", ":9", "/d"},
		"not asked for": {"controller --advertise https://192.0.2.1 --listen :9", ":9", "/d"},
		"a node":        {"node --data /other --listen :9", ":8443", "/d"},
	} {
		if l, d := set("ExecStart=/usr/local/bin/outpost " + tc.exec); l != tc.listen || d != tc.data {
			t.Errorf("%s: listen %q data %q", name, l, d)
		}
	}
	w.Close()
	said, _ := io.ReadAll(r)
	if s := string(said); !strings.Contains(s, "Keeping --data /other") || strings.Contains(s, "Keeping --listen :8443") {
		t.Errorf("said %q", s)
	}
}

// The check two minutes after a change of the service file touches nothing on a machine without such a change.
func TestServiceCheckOnlyRunsForTheService(t *testing.T) {
	if err := runUnitCheck(nil); err == nil || !strings.Contains(err.Error(), "run by the controller service itself") {
		t.Fatalf("without a data folder: %v", err)
	}
	if got := confinementFailedPath("/d"); got != filepath.Join("/d", "unit-confinement-failed") {
		t.Fatal(got)
	}
	t.Setenv("INVOCATION_ID", "x") // under systemd, but as another service
	if runsAsControllerService() {
		t.Fatal("a test is not the controller's service")
	}
}
