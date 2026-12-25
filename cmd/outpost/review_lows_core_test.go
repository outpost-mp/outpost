package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for the small findings of the December 2026 line-by-line review: controller core and node core.

// A refused settings request leaves every setting as it was.
func TestRefusedSettingsChangeNothing(t *testing.T) {
	c := fuzzNodeController(t)
	before := c.settings.GitHubCheckHours
	w := httptest.NewRecorder()
	c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"github_check_hours":7,"health_amber":9,"health_red":3}`)))
	if w.Code != 400 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	if c.settings.GitHubCheckHours != before {
		t.Fatal("a refused request changed a setting in memory")
	}
	w = httptest.NewRecorder()
	c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(`{"health_red":40}`)))
	if w.Code != 200 || healthRedOf(c.settings) != 40 {
		t.Fatalf("one of the pair alone: %d %s", w.Code, w.Body)
	}
}

func takePayload(t *testing.T, ch chan []byte) string {
	t.Helper()
	select {
	case b := <-ch:
		return string(b)
	case <-time.After(5 * time.Second):
		t.Fatal("nothing was sent")
		return ""
	}
}

// Someone who comes back while another person has a tab open gets the state of now, not of their last visit.
func TestStateStreamFirstPayloadIsFresh(t *testing.T) {
	old := statePushEvery
	statePushEvery = time.Hour // only the first payloads count here
	defer func() { statePushEvery = old }()
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	a, b := &User{ID: "a", Role: roleAdmin}, &User{ID: "b", Role: roleAdmin}
	_, endB := c.stateHub.subscribe(c, b)
	defer endB()
	ch, endA := c.stateHub.subscribe(c, a)
	takePayload(t, ch)
	endA()
	c.mu.Lock()
	c.nodes["n9"] = &NodeRec{ID: "n9", Name: "newcomer"}
	c.mu.Unlock()
	ch, endA = c.stateHub.subscribe(c, a)
	defer endA()
	if p := takePayload(t, ch); !strings.Contains(p, "newcomer") {
		t.Fatalf("an old state was sent first: %.300s", p)
	}
	// A shutdown ends the open tabs' streams instead of waiting for them.
	c.stateHub.closeAll()
	select {
	case _, open := <-ch:
		if open {
			t.Fatal("the stream was not ended")
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the stream was not ended")
	}
}

// What a removed node still says on its open connection does not bring its records back.
func TestRemovedNodeLeavesNothing(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	l := g.connect("k1", helloNow())
	l.say("node.heartbeat", Heartbeat{LoadedModel: "m"})
	g.eventually("a heartbeat", func(c *Controller) bool { c.mu.Lock(); defer c.mu.Unlock(); return c.peekLiveLocked("n1").hb != nil })
	r := httptest.NewRequest("DELETE", "/api/nodes/n1", nil)
	r.SetPathValue("id", "n1")
	c.handleNodeDelete(httptest.NewRecorder(), r)
	l.say("node.heartbeat", Heartbeat{LoadedModel: "m"})
	l.say("node.op_status", OpStatus{Op: "model.load", Target: "m", State: "ready"})
	l.CloseNow()
	for end := time.Now().Add(10 * time.Second); g.ended.Load() < 1 && time.Now().Before(end); {
		time.Sleep(5 * time.Millisecond)
	}
	c.mu.Lock()
	hb := c.peekLiveLocked("n1").hb != nil
	seen := !c.peekLiveLocked("n1").lastSeen.IsZero()
	hist := c.peekLiveLocked("n1").hist != nil
	op := c.peekLiveLocked("n1").op != nil
	why := c.peekLiveLocked("n1").why != nil
	c.mu.Unlock()
	e := c.nodeEventsStore()
	e.mu.Lock()
	events := len(e.events["n1"])
	e.mu.Unlock()
	if hb || seen || hist || op || why || events > 0 {
		t.Fatalf("left behind: heartbeat %v, last seen %v, charts %v, operation %v, drops %v, %d events", hb, seen, hist, op, why, events)
	}
	w := httptest.NewRecorder()
	c.handleNodeDelete(w, r)
	if w.Code != 404 {
		t.Fatalf("removing it again: %d", w.Code)
	}
}

// A node gets its key only when the controller has it on disk, and the code still works after the disk was full.
func TestJoinWaitsForTheDisk(t *testing.T) {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	good := c.dataDir
	c.dataDir = filepath.Join(good, "not-there")
	c.joinCodes["code"] = joinCode{Expires: time.Now().Add(time.Minute)}
	join := func() (int, string) {
		w := httptest.NewRecorder()
		c.handleJoin(w, httptest.NewRequest("POST", "/node/join", strings.NewReader(`{"secret":"code","hostname":"box"}`)))
		return w.Code, w.Body.String()
	}
	if code, body := join(); code != 500 || len(c.nodes) != 0 || strings.Contains(body, "node_key") {
		t.Fatalf("a node that was not saved got its key: %d %s", code, body)
	}
	c.dataDir = good
	if code, body := join(); code != 200 || len(c.nodes) != 1 {
		t.Fatalf("the code was spent: %d %s", code, body)
	}
}

// A node's word about a job, another node or a model counts only where it can be true.
func TestNodeClaimsAreChecked(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	say := func(typ string, body any) {
		b, _ := json.Marshal(body)
		c.handleNodeMessage("n1", &Envelope{Type: typ, Body: b})
	}
	c.jobs["j"] = &JobRec{ID: "j", NodeID: "n1", Kind: "exec", Status: "running"}
	say("job.result", JobResult{JobID: "j", Status: "running"})
	if j := c.jobs["j"]; j.Status != "failed" || j.Result.Status != "failed" || j.Ended == nil {
		t.Fatalf("an ended job counts as running: %+v", j)
	}
	c.models["real"] = &ModelRec{Name: "real"}
	c.nodes["n1"].Hello = &Hello{Models: []ModelInfo{{Name: "own"}}}
	for _, m := range []string{"real", "own", "made-up"} {
		say("node.heartbeat", Heartbeat{LoadedModel: m})
	}
	u := c.useStore()
	u.mu.Lock()
	_, real := u.Models["real"]
	_, own := u.Models["own"]
	_, made := u.Models["made-up"]
	u.mu.Unlock()
	if !real || !own || made {
		t.Fatalf("model use: library %v, on the node %v, made up %v", real, own, made)
	}
	now := time.Now()
	if !c.updateNoteDueLocked("n2", now) || c.updateNoteDueLocked("n2", now.Add(time.Minute)) || !c.updateNoteDueLocked("n2", now.Add(updateNoteEvery)) {
		t.Fatal("a failing node must be notified once per interval")
	}
}

// Small files that together would not fit one message to the controller are served instead.
func TestCollectedFilesFitTheMessage(t *testing.T) {
	n := newTestPeerNode(t)
	t.Setenv("OUTPOST_PEER_PORT", "0")
	dir := n.wsDir("ws_many")
	os.MkdirAll(dir, 0o755)
	for i := range 30 {
		os.WriteFile(filepath.Join(dir, string(rune('a'+i%26))+strings.Repeat("x", i/26)+".bin"), make([]byte, inlineMax), 0o644)
	}
	if _, e := n.collectFiles(dir, "many", []string{"*.bin"}); e == nil {
		t.Fatal("too much for one message, and nothing serves the rest")
	}
	n.startPeerServer()
	files, e := n.collectFiles(dir, "many", []string{"*.bin"})
	if e != nil || len(files) != 30 {
		t.Fatalf("%d files, %v", len(files), e)
	}
	b, _ := json.Marshal(JobResult{JobID: "many", Files: files})
	if len(b) > 30<<20 {
		t.Fatalf("the result is %d bytes; the controller drops the connection at 32 MiB", len(b))
	}
}

// Two restarts after one freeze tell it once.
func TestFreezeIsToldOnce(t *testing.T) {
	c := fuzzNodeController(t)
	if err := os.WriteFile(filepath.Join(c.dataDir, "freeze-20261223.txt"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if first, second := c.freezeToTell(), c.freezeToTell(); first != "freeze-20261223.txt" || second != "" {
		t.Fatalf("told %q, then %q", first, second)
	}
}
