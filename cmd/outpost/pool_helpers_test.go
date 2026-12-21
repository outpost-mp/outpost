package main

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

// Helpers of a pool start lending side by side: the second is asked before the first has answered, and the
// pool waits for both. Started one by one, the second rpc.start would only go out once the first was ready.
func TestPoolHelpersStartTogether(t *testing.T) {
	hello := func() *Hello {
		h := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", Peer: &PeerInfo{Stream: true, Fingerprint: "ab", Port: 1}}
		v, _ := nodeVariant(h)
		h.Runtime = &RuntimeInfo{Build: "b200", Variant: v}
		return h
	}
	variant := hello().Runtime.Variant
	c := poolTestController(t)
	c.settings = defaultSettings()
	c.nodeOps = map[string]*nodeOpView{}
	c.lastHB = map[string]*Heartbeat{}
	c.runtimes = map[string]*RuntimeRec{variant: {Build: "b200", Repo: llamaDefaultRepo}}
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	for _, id := range []string{"main", "h1", "h2"} {
		c.nodes[id] = &NodeRec{ID: id, Hello: hello()}
	}
	c.conns["main"] = &nodeConn{addr: "192.0.2.1:1"}
	got1, got2 := recordingNode(t, c, "h1"), recordingNode(t, c, "h2")

	type result struct {
		peers []RPCPeer
		err   error
	}
	done := make(chan result, 1)
	go func() {
		_, peers, err := c.startHelpers(context.Background(), "main", []string{"h1", "h2"}, "b200")
		done <- result{peers, err}
	}()
	asked := func(got func() []string) bool { return slices.Contains(got(), "rpc.start") }
	deadline := time.Now().Add(3 * time.Second)
	for !(asked(got1) && asked(got2)) {
		if time.Now().After(deadline) {
			t.Fatalf("both helpers should be asked before either answers: h1 %v, h2 %v", got1(), got2())
		}
		time.Sleep(10 * time.Millisecond)
	}
	select {
	case r := <-done:
		t.Fatalf("returned before the helpers were ready: %+v", r)
	default:
	}
	for _, id := range []string{"h2", "h1"} {
		c.mu.Lock()
		c.lastHB[id] = &Heartbeat{RPCEndpoint: "192.0.2.9:50052"}
		c.recordNodeOpLocked(id, OpStatus{Op: "rpc", Target: "serve", State: "ready"})
		c.mu.Unlock()
	}
	select {
	case r := <-done:
		if r.err != nil || len(r.peers) != 2 {
			t.Fatalf("pool start: %d peers, %v", len(r.peers), r.err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("the pool did not finish once both helpers were ready")
	}
}

// One helper that cannot lend ends the pool start at once with its own error; the others stop waiting.
func TestPoolHelperFailureStopsOthers(t *testing.T) {
	hello := func() *Hello {
		h := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", Peer: &PeerInfo{Stream: true, Fingerprint: "ab", Port: 1}}
		v, _ := nodeVariant(h)
		h.Runtime = &RuntimeInfo{Build: "b200", Variant: v}
		return h
	}
	variant := hello().Runtime.Variant
	c := poolTestController(t)
	c.settings = defaultSettings()
	c.nodeOps = map[string]*nodeOpView{}
	c.lastHB = map[string]*Heartbeat{}
	c.runtimes = map[string]*RuntimeRec{variant: {Build: "b200", Repo: llamaDefaultRepo}}
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	for _, id := range []string{"main", "h1", "h2"} {
		c.nodes[id] = &NodeRec{ID: id, Hello: hello()}
	}
	c.conns["main"] = &nodeConn{addr: "192.0.2.1:1"}
	got1, got2 := recordingNode(t, c, "h1"), recordingNode(t, c, "h2")
	done := make(chan error, 1)
	go func() {
		_, _, err := c.startHelpers(context.Background(), "main", []string{"h1", "h2"}, "b200")
		done <- err
	}()
	for deadline := time.Now().Add(3 * time.Second); !(slices.Contains(got1(), "rpc.start") && slices.Contains(got2(), "rpc.start")); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("helpers were not asked")
		}
	}
	c.setNodeOp("h2", OpStatus{Op: "rpc", Target: "serve", State: "failed", Error: "port busy"})
	select {
	case err := <-done:
		if err == nil || !strings.Contains(err.Error(), "port busy") {
			t.Fatalf("want h2's own error, got %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a failed helper did not end the pool start; it waited for the other one")
	}
}
