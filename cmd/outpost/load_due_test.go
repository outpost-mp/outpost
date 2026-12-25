package main

import (
	"encoding/json"
	"strings"
	"sync"
	"testing"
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
