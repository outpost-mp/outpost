package main

import (
	"context"
	"encoding/json"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// A load that was under way when the controller stopped is not forgotten without a word: the next controller says so,
// once. When the node had been told, it reports itself.
func TestLoadCutOffByARestartIsReported(t *testing.T) {
	for _, told := range []bool{false, true} {
		c := loadTestController(t)
		c.nodes["a"].LoadDue, c.nodes["a"].LoadPrefs = "m", &ModelLoad{Name: "m"}
		if told {
			c.loanSent("a")
		}
		b, _ := json.Marshal(c.nodes["a"]) // what the stopped controller had saved
		next := loadTestController(t)
		var n NodeRec
		if err := json.Unmarshal(b, &n); err != nil {
			t.Fatal(err)
		}
		next.nodes["a"] = &n
		next.lostLoads()
		next.lostLoads()
		got := 0
		for _, e := range next.nodeEventsStore().events["a"] {
			if e.Kind == "load_failed" && strings.Contains(e.Text, "Loading m") && strings.Contains(e.Error, "controller stopped") {
				got++
			}
		}
		if want := map[bool]int{false: 1, true: 0}[told]; got != want || n.LoadDue != "" {
			t.Errorf("node told %v: %d lines in its history, want %d; still due %q", told, got, want, n.LoadDue)
		}
	}
}

// A controller that was about to close and goes on: a load that failed meanwhile is over, one that runs is not.
func TestLoadDueWhenTheRestartFails(t *testing.T) {
	c := loadTestController(t)
	p := newPipeline(func() {})
	p.byHand = true
	c.nodes["a"].LoadDue, c.nodes["b"].LoadDue, c.pipelines["b"] = "m", "m", p
	c.dropEndedLoads()
	if c.nodes["a"].LoadDue != "" || c.nodes["b"].LoadDue != "m" {
		t.Errorf("a %q, b %q", c.nodes["a"].LoadDue, c.nodes["b"].LoadDue)
	}
}

// The note is there while a person's load runs, and gone when it ended or was unloaded.
func TestLoadDueFollowsTheLoad(t *testing.T) {
	c := loadTestController(t)
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	due := func() string { c.mu.Lock(); defer c.mu.Unlock(); return c.nodes["a"].LoadDue }
	p := newPipeline(func() {})
	p.byHand = true
	c.nodes["a"].LoadDue, c.pipelines["a"] = "m", p
	other := newPipeline(func() {})
	other.byHand = true
	c.endPipeline("a", other) // one that was replaced
	if due() != "m" {
		t.Error("a load that was replaced ended the note of the newer one")
	}
	c.endPipeline("a", p)
	if due() != "" {
		t.Error("the load ended, the note stayed")
	}
	if w := loadReq(c, "a", `{"name":"m"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	waitUntil(t, "the load to end", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	if due() != "" {
		t.Error("a load that failed left its note")
	}
}

// The controller is killed while a person's load waits on a busy node. The next one hears from the node that it is
// still loading, so no task takes it for free, and one that borrows it all the same gives it the person's model back.
func TestLoadStillUnderWayAfterARestart(t *testing.T) {
	c, key := hubController(t)
	n := c.nodes["n1"]
	n.LoadPrefs = &ModelLoad{Name: "asked", Ctx: 8192}
	look := func() (prev string, loading bool) {
		c.mu.Lock()
		defer c.mu.Unlock()
		if ln := c.newLoanLocked("n1", "t1", "tasks-model"); ln.Prev != nil {
			prev = ln.Prev.Name
		}
		return prev, c.stillLoadingLocked("n1")
	}
	connectAndDrop(t, c, key, func(conn *websocket.Conn) {
		send := func(typ string, body any) {
			b, _ := newEnvelope(typ, body)
			if err := conn.Write(context.Background(), websocket.MessageText, b); err != nil {
				t.Fatal(err)
			}
		}
		send("node.heartbeat", Heartbeat{LoadedModel: "earlier", InferenceRdy: true, InferenceBusy: 1})
		waitUntil(t, "the report", func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.peekLiveLocked("n1").hb != nil })
		if prev, loading := look(); prev != "asked" || !loading {
			t.Errorf("while the node loads: goes back to %q (still loading %v), want the model that was asked for", prev, loading)
		}
		// The load ends before the node's next report, which would still name the earlier model.
		time.Sleep(50 * time.Millisecond) // longer than a step of the clock of Windows, where both would be at the same time
		send("node.op_status", OpStatus{Op: "model.load", Target: "asked", State: "ready"})
		waitUntil(t, "the load to end", func() bool { _, loading := look(); return !loading })
		if prev, _ := look(); prev != "asked" {
			t.Errorf("just after the load: goes back to %q", prev)
		}
	}, 0, opKey("model.load", "asked"))

	// A node that says nothing of a load runs what it reports.
	connectAndDrop(t, c, key, nil, 0)
	if _, loading := look(); loading {
		t.Error("a node that is at work on nothing counts as loading")
	}
}
