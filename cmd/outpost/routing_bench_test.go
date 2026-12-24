package main

import (
	"context"
	"testing"
	"time"
)

// A benchmark that gives up early (the model was unloaded between the check and
// the run) must not leave the node marked as benchmarking.
func TestBenchmarkGivingUpFreesTheNode(t *testing.T) {
	c := &Controller{
		conns: map[string]*nodeConn{"n": {}}, nodes: map[string]*NodeRec{"n": {ID: "n", Benching: true}},
		lastHB: map[string]*Heartbeat{"n": {InferenceRdy: true}}, // no model any more
		lives:  map[string]*nodeLive{"n": {reserved: exclusive}}, pipelines: map[string]*pipeline{},
	}
	func() {
		defer c.benchDone("n")
		c.benchmarkNode(context.Background(), "n") // returns at once: nothing is loaded
	}()
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes["n"].Benching || c.peekLiveLocked("n").reserved != 0 {
		t.Fatalf("node still held: benching=%v reserved=%d", c.nodes["n"].Benching, c.peekLiveLocked("n").reserved)
	}
	c.lastHB["n"].LoadedModel = "m"
	if why := c.benchBlockedLocked("n"); why != "" {
		t.Fatalf("the node should be free for the next benchmark: %s", why)
	}
}

func TestWebAddress(t *testing.T) {
	for u, want := range map[string]bool{
		"https://192.0.2.10:8443": true, "http://example.local:8443/": true,
		"": false, "file:///etc/passwd": false, `C:\\Windows\\System32\\calc.exe`: false, "calc.exe": false, "https://": false, "javascript:alert(1)": false,
	} {
		if got := webAddress(u); got != want {
			t.Errorf("webAddress(%q) = %v, want %v", u, got, want)
		}
	}
}

// A benchmark that keeps failing is tried less and less often, so it does not keep an unused node busy for good.
func TestBenchmarkRetriesGetRarer(t *testing.T) {
	now, tries := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), 0
	var last benchTry
	for end := now.Add(7 * 24 * time.Hour); now.Before(end); now = now.Add(20 * time.Second) {
		if last.due(now) {
			last, tries = last.next(now), tries+1
			if tries == 2 && last.wait != 2*benchRetry {
				t.Errorf("after the second attempt it waits %v", last.wait)
			}
		}
	}
	if tries < 8 || tries > 16 {
		t.Errorf("%d attempts in a week", tries)
	}
}
