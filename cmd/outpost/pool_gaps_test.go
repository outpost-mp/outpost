package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"outpost/transfer"
)

// Tests added after breaking memory pooling and node-to-node copies on purpose
// (docs/roadmap/mutation-testing.md): each one covers a break that no other test noticed.

// gapPool is a controller with pooling on, main node "a" pooled with "b", and llama.cpp b200 everywhere.
func gapPool(t *testing.T) *Controller {
	t.Helper()
	c := poolTestController(t)
	c.settings = defaultSettings()
	on := true
	c.settings.PoolingEnabled = &on
	clearOps(c)
	setHB(c, map[string]*Heartbeat{})
	c.rtCache = &runtimeCache{locks: map[string]*sync.Mutex{}, ceiling: map[string]string{}, blocked: map[string]blockedBuild{}}
	for _, id := range []string{"a", "b", "d"} {
		c.nodes[id] = &NodeRec{ID: id, Name: "node-" + id, Hello: gapPoolHello()}
		c.liveLocked(id).conn = &nodeConn{addr: "192.0.2.1:1"}
	}
	c.nodes["a"].Pool = []string{"b"}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "m"}
	c.runtimes = map[string]*RuntimeRec{gapPoolHello().Runtime.Variant: {Build: "b200", Repo: llamaDefaultRepo}}
	return c
}

func gapPoolHello() *Hello {
	h := &Hello{OS: "linux", Arch: "amd64", Glibc: "2.39", Peer: &PeerInfo{Stream: true, Fingerprint: "ab", Port: 8444}}
	v, _ := nodeVariant(h)
	h.Runtime = &RuntimeInfo{Build: "b200", Variant: v}
	return h
}

// recordPoolNode is recordingNode for a node that gapPool already shows as connected.
func recordPoolNode(t *testing.T, c *Controller, id string) func() []string {
	t.Helper()
	c.mu.Lock()
	c.peekLiveLocked(id).conn = nil // recordingNode waits until there is one
	c.mu.Unlock()
	return recordingNode(t, c, id)
}

// When the pool keeper starts a pool again, and when it leaves it alone. The model is not in the library here,
// so a try ends at once with "no longer in the library" and shows as a failed load.
func TestPoolKeeperDecides(t *testing.T) {
	running := func(c *Controller) {
		c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", InferenceRdy: true}
	}
	longAgo := time.Now().Add(-time.Hour)
	for _, tc := range []struct {
		name  string
		set   func(c *Controller)
		last  time.Time
		tries bool
	}{
		{"nothing loaded", func(c *Controller) {}, time.Time{}, true},
		{"nothing loaded, tried an hour ago", func(c *Controller) {}, longAgo, true},
		{"tried a minute ago", func(c *Controller) {}, time.Now().Add(-time.Minute), false},
		{"running", running, longAgo, false},
		{"still starting", func(c *Controller) { c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m"} }, longAgo, false},
		{"stopped with an error", func(c *Controller) {
			c.liveLocked("a").hb = &Heartbeat{LoadedModel: "m", LlamaError: "out of memory"}
		}, longAgo, true},
		{"another model runs", func(c *Controller) {
			c.liveLocked("a").hb = &Heartbeat{LoadedModel: "other", InferenceRdy: true}
		}, longAgo, true},
		{"running, but a helper came back since", func(c *Controller) { running(c); c.liveLocked("a").poolStale = time.Now() }, longAgo, true},
		{"a helper came back right after the last try", func(c *Controller) { running(c); c.liveLocked("a").poolStale = time.Now() }, time.Now().Add(-time.Second), true},
		{"a helper came back before the last try", func(c *Controller) { running(c); c.liveLocked("a").poolStale = longAgo }, time.Now().Add(-time.Minute), false},
		{"pooling is off", func(c *Controller) { off := false; c.settings.PoolingEnabled = &off }, longAgo, false},
		{"no pool", func(c *Controller) { c.nodes["a"].Pool = nil }, longAgo, false},
		{"nothing to load", func(c *Controller) { c.nodes["a"].LoadPrefs = nil }, longAgo, false},
		{"the main node is offline", func(c *Controller) { c.liveLocked("a").conn = nil }, longAgo, false},
		{"the helper is offline", func(c *Controller) { c.liveLocked("b").conn = nil }, longAgo, false},
		{"stale, but the helper is offline", func(c *Controller) { c.liveLocked("a").poolStale = time.Now(); c.peekLiveLocked("b").conn = nil }, longAgo, false},
		{"a load is already going", func(c *Controller) { c.pipelines["a"] = newPipeline(func() {}) }, longAgo, false},
	} {
		c := gapPool(t)
		tc.set(c)
		last := map[string]time.Time{"a": tc.last}
		c.poolKeeperPass(last, map[string]bool{})
		c.mu.Lock()
		p, moved, stale := c.pipelines["a"], !last["a"].Equal(tc.last), !c.peekLiveLocked("a").poolStale.IsZero()
		c.mu.Unlock()
		if moved != tc.tries {
			t.Errorf("%s: tried = %v, want %v", tc.name, moved, tc.tries)
			continue
		}
		if !tc.tries {
			continue
		}
		if p != nil {
			waitPipeline(p, 5*time.Second)
		}
		waitFor(t, func() bool {
			c.mu.Lock()
			defer c.mu.Unlock()
			st := c.opResultLocked("a", "model.load", "m")
			return c.pipelines["a"] == nil && st != nil && st.State == "failed" && strings.Contains(st.Error, "no longer in the library")
		})
		if stale {
			t.Errorf("%s: the pool is still marked as needing a new start", tc.name)
		}
	}
}

// A pool with a member too old for TLS is not started; that is said once, and again only after it was fixed.
func TestPoolKeeperSaysOnceThatAMemberIsTooOld(t *testing.T) {
	c := gapPool(t)
	c.nodes["b"].Hello.Peer = nil
	last, warned := map[string]time.Time{}, map[string]bool{}
	said := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		st := c.opResultLocked("a", "model.load", "m")
		if st == nil {
			return ""
		}
		return st.Error
	}
	c.poolKeeperPass(last, warned)
	if said() != "node-b runs an older Outpost that cannot pool memory: update it on the Nodes page first" || !last["a"].IsZero() {
		t.Fatalf("said %q, last try %v", said(), last["a"])
	}
	c.mu.Lock()
	c.peekLiveLocked("a").op = nil
	c.peekLiveLocked("a").opFinal = nil
	c.mu.Unlock()
	c.poolKeeperPass(last, warned)
	if said() != "" {
		t.Fatalf("said again on the next look: %q", said())
	}
	c.mu.Lock()
	c.nodes["b"].Hello.Peer = gapPoolHello().Peer
	c.mu.Unlock()
	c.poolKeeperPass(last, warned)
	if last["a"].IsZero() || len(warned) > 0 {
		t.Fatal("the pool is not started after the update")
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
}

func TestCheckPoolRefusals(t *testing.T) {
	for _, tc := range []struct {
		name, main string
		pool       []string
		set        func(c *Controller)
		want       string // "" = allowed
	}{
		{"its own pool again", "a", []string{"b"}, nil, ""},
		{"two helpers", "a", []string{"b", "d"}, nil, ""},
		{"no helpers", "d", nil, nil, ""},
		{"itself", "a", []string{"a"}, nil, "cannot be the main node"},
		{"one twice", "a", []string{"d", "d"}, nil, "listed once"},
		{"one that is not there", "a", []string{"x"}, nil, "unknown node x"},
		{"one that is offline", "a", []string{"d"}, func(c *Controller) { c.liveLocked("d").conn = nil }, "node-d is offline"},
		{"a node that runs a pool", "d", []string{"a"}, nil, "node-a runs its own pool"},
		{"a helper of another", "d", []string{"b"}, nil, "node-b already lends its memory to node-a"},
		{"a main node that lends", "b", nil, nil, "this node lends its memory to node-a"},
		{"a helper that is loading a model", "a", []string{"d"}, func(c *Controller) { c.pipelines = map[string]*pipeline{"d": {}} }, "node-d is setting up or measuring"},
		{"a main node that is loading it", "a", []string{"d"}, func(c *Controller) { c.pipelines = map[string]*pipeline{"a": {}} }, ""},
		{"a helper that a model is being copied to", "a", []string{"d"}, func(c *Controller) { c.pipelines = map[string]*pipeline{"d": {release: true}} }, ""},
		{"a helper that is being tuned", "a", []string{"d"}, func(c *Controller) { c.nodes["d"].Benching = true }, "node-d is setting up or measuring"},
		{"a helper that is too old", "a", []string{"d"}, func(c *Controller) { c.nodes["d"].Hello.Peer.Stream = false }, "node-d runs an older Outpost"},
		{"a main node that is too old", "a", []string{"d"}, func(c *Controller) { c.nodes["a"].Hello.Peer.Port = 0 }, "node-a runs an older Outpost"},
	} {
		c := gapPool(t)
		if tc.set != nil {
			tc.set(c)
		}
		err := c.checkPool(tc.main, tc.pool)
		if tc.want == "" && err != nil || tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
			t.Errorf("%s: %v, want %q", tc.name, err, tc.want)
		}
	}
}

// llamaReleases answers like GitHub: every release has the plain Linux build, only some the Windows one.
func llamaReleases(t *testing.T, windows map[string]bool, tags ...string) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasSuffix(r.URL.Path, "/"+llamaDefaultRepo+"/releases") {
			http.NotFound(w, r)
			return
		}
		var out []map[string]any
		for _, tag := range tags {
			as := []map[string]any{{"name": "llama-" + tag + "-bin-ubuntu-x64.tar.gz", "size": 1}, {"name": "llama-" + tag + "-bin-ubuntu-vulkan-x64.tar.gz", "size": 1}}
			if windows[tag] {
				as = append(as, map[string]any{"name": "llama-" + tag + "-bin-win-vulkan-x64.zip", "size": 1}, map[string]any{"name": "llama-" + tag + "-bin-win-cpu-x64.zip", "size": 1})
			}
			out = append(out, map[string]any{"tag_name": tag, "assets": as})
		}
		json.NewEncoder(w).Encode(out)
	}))
	t.Cleanup(srv.Close)
	t.Setenv("OUTPOST_GITHUB_API", srv.URL)
}

// Every member of a pool must run the same llama.cpp build: which one that is.
func TestPoolBuildChoice(t *testing.T) {
	win := func(c *Controller) {
		c.nodes["b"].Hello.OS = "windows"
		c.nodes["b"].Hello.Runtime = nil
	}
	ctx := context.Background()
	members := []string{"a", "b"}
	pick := func(set ...func(c *Controller)) (string, error) {
		c := gapPool(t)
		for _, f := range set {
			f(c)
		}
		return c.poolBuild(ctx, members)
	}
	noBuilds := func(c *Controller) {
		for _, n := range c.nodes {
			n.Hello.Runtime = nil
		}
	}

	llamaReleases(t, map[string]bool{"b300": true, "b200": true}, "b400", "b300", "b200")
	for _, tc := range []struct {
		name string
		set  []func(c *Controller)
		want string
	}{
		{"what the nodes run", nil, "b200"},
		{"nothing installed: the newest", []func(*Controller){noBuilds}, "b400"},
		{"nothing installed, one on Windows: the newest both have", []func(*Controller){noBuilds, win}, "b300"},
		{"an older settled build is used by name", []func(*Controller){func(c *Controller) {
			c.nodes["a"].Hello.Runtime.Build = "b150"
			c.nodes["b"].Hello.Runtime = nil
			c.nodes["d"].Hello.Runtime = nil
		}}, "b150"},
		{"a settled build Windows lacks", []func(*Controller){func(c *Controller) { c.nodes["a"].Hello.Runtime.Build = "b400" }, win}, "b300"},
		{"the build Settings hold", []func(*Controller){func(c *Controller) { c.settings.LlamaBuild = "b123" }}, "b123"},
	} {
		if got, err := pick(tc.set...); err != nil || got != tc.want {
			t.Errorf("%s: %q %v, want %s", tc.name, got, err, tc.want)
		}
	}
	for name, set := range map[string]func(c *Controller){
		"unknown member":         func(c *Controller) { delete(c.nodes, "b") },
		"member never connected": func(c *Controller) { c.nodes["b"].Hello = nil },
	} {
		if _, err := pick(set); err == nil || !strings.Contains(err.Error(), "pool member b is unknown") {
			t.Errorf("%s: %v", name, err)
		}
	}
	llamaReleases(t, nil, "b400")
	if _, err := pick(noBuilds, win); err == nil || !strings.Contains(err.Error(), "no recent llama.cpp release has builds for all") {
		t.Errorf("no common build: %v", err)
	}

	// Without the internet: the controller's own copy, when one build fits all.
	t.Setenv("OUTPOST_GITHUB_API", "http://127.0.0.1:1")
	if got, err := pick(); err != nil || got != "b200" {
		t.Errorf("offline: %q %v", got, err)
	}
	if _, err := pick(win); err == nil || !strings.Contains(err.Error(), "keeps no build that fits the whole pool") {
		t.Errorf("offline, with no copy for Windows: %v", err)
	}
	if _, err := pick(win, func(c *Controller) {
		v, _ := nodeVariant(c.nodes["b"].Hello)
		c.runtimes[v] = &RuntimeRec{Build: "b199"}
	}); err == nil || !strings.Contains(err.Error(), "keeps no build that fits the whole pool") {
		t.Errorf("offline, two different copies: %v", err)
	}
}

func TestStartHelpersRefusals(t *testing.T) {
	start := func(set func(c *Controller)) error {
		c := gapPool(t)
		set(c)
		_, _, err := c.startHelpers(context.Background(), "a", []string{"b"}, "b200")
		return err
	}
	for name, tc := range map[string]struct {
		set  func(c *Controller)
		want string
	}{
		"main offline":    {func(c *Controller) { c.peekLiveLocked("a").conn = nil }, "main node is offline"},
		"helper offline":  {func(c *Controller) { c.peekLiveLocked("b").conn = nil }, "node-b is offline"},
		"helper too old":  {func(c *Controller) { c.nodes["b"].Hello.Peer = nil }, "node-b runs an older Outpost"},
		"main is too old": {func(c *Controller) { c.nodes["a"].Hello.Peer = nil }, "node-a runs an older Outpost"},
	} {
		if err := start(tc.set); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, err, tc.want)
		}
	}

	// A helper that says "ready" but names no address cannot be reached: the load must not go on without it.
	c := gapPool(t)
	got := recordPoolNode(t, c, "b")
	done := make(chan error, 1)
	go func() {
		_, _, err := c.startHelpers(context.Background(), "a", []string{"b"}, "b200")
		done <- err
	}()
	waitFor(t, func() bool { return slices.Contains(got(), "rpc.start") })
	c.setNodeOp("b", OpStatus{Op: "rpc", Target: "serve", State: "ready"})
	if err := <-done; err == nil || !strings.Contains(err.Error(), "node-b started lending memory but gave no address") {
		t.Errorf("no address: %v", err)
	}

	// Unloading while the helpers start ends the wait with the cancel, not with a made-up fault of a helper.
	c = gapPool(t)
	got = recordPoolNode(t, c, "b")
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		_, _, err := c.startHelpers(ctx, "a", []string{"b"}, "b200")
		done <- err
	}()
	waitFor(t, func() bool { return slices.Contains(got(), "rpc.start") })
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
}

// Leaving a pool, or turning pooling off, stops the lending of exactly the nodes concerned, and only after a
// load that was still running has sent its last message.
func TestHelpersAreReleased(t *testing.T) {
	c := gapPool(t)
	gotB, gotD := recordPoolNode(t, c, "b"), recordPoolNode(t, c, "d")
	delete(c.nodes, "x")
	c.releaseHelpers([]string{"b", "d", "x"}, []string{"d"})
	waitFor(t, func() bool { return slices.Contains(gotB(), "rpc.stop") })
	if len(gotD()) != 0 {
		t.Errorf("a helper that stays in the pool was told %v", gotD())
	}

	c = gapPool(t)
	gotA := recordPoolNode(t, c, "a")
	gotB, gotD = recordPoolNode(t, c, "b"), recordPoolNode(t, c, "d")
	ctx, cancel := context.WithCancel(context.Background())
	p := newPipeline(cancel)
	c.pipelines["a"] = p
	go func() {
		<-ctx.Done()
		time.Sleep(300 * time.Millisecond)
		c.mu.Lock()
		nc := c.peekLiveLocked("a").conn
		c.mu.Unlock()
		nc.send("model.load", ModelLoad{Name: "m"}) // the running load's last message
		c.endPipeline("a", p)
	}()
	c.disablePooling()
	waitFor(t, func() bool { return slices.Contains(gotA(), "rpc.stop") && len(gotB()) > 0 && len(gotD()) > 0 })
	if want := []string{"model.load", "model.unload", "rpc.stop"}; !slices.Equal(gotA(), want) {
		t.Errorf("the main node was told %v, want %v", gotA(), want)
	}
	for id, got := range map[string][]string{"b": gotB(), "d": gotD()} {
		if !slices.Equal(got, []string{"rpc.stop"}) {
			t.Errorf("%s was told %v", id, got)
		}
	}
	if n := savedNode(c, "a"); n == nil || len(n.Pool) != 0 || n.LoadPrefs != nil {
		t.Errorf("the pool is still in the saved record: %+v", n)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.pipelines["a"] != nil {
		t.Error("the cancelled load is still listed")
	}
}

// A setup that ended after a newer one took its place must not remove the newer one.
func TestEndPipelineLeavesANewerOne(t *testing.T) {
	c := gapPool(t)
	cancelled := false
	old, newer := newPipeline(func() { cancelled = true }), newPipeline(func() {})
	c.pipelines["a"] = newer
	c.endPipeline("a", old)
	if c.pipelines["a"] != newer {
		t.Error("the newer setup was dropped")
	}
	if !cancelled {
		t.Error("the setup that ended was not cancelled")
	}
	select {
	case <-old.done:
	default:
		t.Error("waiters are not told that it ended")
	}
	c.endPipeline("a", old) // twice is harmless
	waitPipeline(nil, time.Minute)
	(&pipeline{}).finish()
}

// ---------- the lending node ----------

// lendingNode is a Node with a peer server and a llama.cpp folder whose RPC server is the fake one.
func lendingNode(t *testing.T) *Node {
	t.Helper()
	n, bin := fakeRPCNode(t)
	n.llama, n.vllm, n.stats = newLlamaMgr(n), newVLLMMgr(n), newStatSampler()
	rec, _ := json.Marshal(runtimeRecord{RuntimeInfo: RuntimeInfo{Build: "b200"}, ServerPath: bin})
	os.MkdirAll(n.llamaDir(), 0o755)
	if err := os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), rec, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("OUTPOST_PEER_PORT", "0")
	n.startPeerServer()
	t.Cleanup(func() { n.rpc.stop(true) })
	return n
}

func (n *Node) dialPool(token string) (net.Conn, error) {
	pi := n.peerInfo()
	return transfer.DialStream("127.0.0.1:"+strconv.Itoa(pi.Port), pi.Fingerprint, token, 3*time.Second)
}

// Lending from start to end: only the pool's token reaches the RPC server, a restart of the node picks the
// lending up again, and stopping takes the token, the process and the saved token away.
func TestLendingLifecycle(t *testing.T) {
	n := lendingNode(t)
	saved, _ := json.Marshal(ModelLoad{Name: "own"})
	os.WriteFile(n.autoloadPath(), saved, 0o644)
	n.rpc.start(RPCStart{Host: "192.0.2.7", TLS: true, Token: "pool"})
	port := strconv.Itoa(n.peerInfo().Port)
	if got := n.rpc.current(); got != net.JoinHostPort("192.0.2.7", port) {
		t.Fatalf("lending at %q, want the peer server's port %s", got, port)
	}
	if fileExists(n.autoloadPath()) {
		t.Error("the node's own model would start again beside the lending")
	}
	if fi, err := os.Stat(n.rpcConfigPath()); err != nil || (runtime.GOOS != "windows" && fi.Mode().Perm() != 0o600) {
		t.Errorf("the saved lending holds the token and must be private: %v %v", fi, err)
	}
	if _, err := n.dialPool("other"); err == nil {
		t.Error("another token was let in")
	}
	// The connection must reach the RPC server and stay open while it runs.
	conn, err := n.dialPool("pool")
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	conn.SetReadDeadline(time.Now().Add(300 * time.Millisecond))
	if _, err := conn.Read(make([]byte, 1)); !errors.Is(err, os.ErrDeadlineExceeded) {
		t.Errorf("the connection to the RPC server did not stay open: %v", err)
	}

	// The node restarts: a new manager reads what was saved.
	n.rpc.stop(false)
	if _, err := n.dialPool("pool"); err == nil {
		t.Error("the token still works after lending stopped")
	}
	n.autostartRPC()
	if n.rpc.current() == "" {
		t.Fatal("lending did not resume")
	}
	if again, err := n.dialPool("pool"); err != nil {
		t.Errorf("the main node cannot come back after the restart: %v", err)
	} else {
		again.Close()
	}

	n.rpc.stop(true)
	if n.rpc.current() != "" || fileExists(n.rpcConfigPath()) || len(alivePIDs(t, n.rpcCacheDir())) != 0 {
		t.Error("lending left something behind")
	}
	if _, err := os.Stat(n.rpcCacheDir()); err == nil {
		t.Error("the tensor cache is still on the disk")
	}
	n.autostartRPC()
	if n.rpc.current() != "" {
		t.Error("lending resumed after it was ended for good")
	}
}

// Bytes go both ways through the node, and nothing is reachable when no RPC server runs.
func TestLendingCarriesBytesBothWays(t *testing.T) {
	n := lendingNode(t)
	n.peerGrantStream("pool", time.Minute)
	read := func() (string, error) {
		conn, err := n.dialPool("pool")
		if err != nil {
			return "", err
		}
		defer conn.Close()
		conn.SetDeadline(time.Now().Add(5 * time.Second))
		io.WriteString(conn, "ping")
		b := make([]byte, 4)
		_, err = io.ReadFull(conn, b)
		return string(b), err
	}
	if got, err := read(); err == nil {
		t.Errorf("answered %q with no RPC server", got)
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() { defer c.Close(); io.Copy(c, c) }()
		}
	}()
	n.rpc.mu.Lock()
	n.rpc.target = l.Addr().String()
	n.rpc.mu.Unlock()
	if got, err := read(); err != nil || got != "ping" {
		t.Errorf("%q %v", got, err)
	}
	n.peerRevokeStream("pool")
	if _, err := read(); err == nil {
		t.Error("a revoked token was let in")
	}
}

func TestLendingRefusals(t *testing.T) {
	good := RPCStart{Host: "192.0.2.7", TLS: true, Token: "pool", Threads: 1}
	for name, tc := range map[string]struct {
		set func(n *Node)
		rs  RPCStart
	}{
		"no llama.cpp": {func(n *Node) { os.Remove(filepath.Join(n.llamaDir(), "current.json")) }, good},
		"no RPC server": {func(n *Node) {
			os.Rename(filepath.Join(n.dataDir, "rpc-server"), filepath.Join(n.dataDir, "llama-server"))
			n.pointRuntime("llama-server")
		}, good},
		"no token": {func(n *Node) {}, RPCStart{Host: "192.0.2.7", TLS: true, Threads: 1}},
		"it does not start": {func(n *Node) {
			os.Remove(filepath.Join(n.dataDir, "rpc-server"))
			os.WriteFile(filepath.Join(n.dataDir, "rpc-server"), []byte("#!/bin/sh\nexit 3\n"), 0o755)
		}, good},
	} {
		n := lendingNode(t)
		tc.set(n)
		n.rpc.start(tc.rs)
		if n.rpc.current() != "" || fileExists(n.rpcConfigPath()) {
			t.Errorf("%s: the node says it lends", name)
		}
		if _, err := n.dialPool("pool"); err == nil {
			t.Errorf("%s: the token was granted", name)
		}
	}
}

func (n *Node) pointRuntime(bin string) {
	rec, _ := json.Marshal(runtimeRecord{ServerPath: filepath.Join(n.dataDir, bin)})
	os.WriteFile(filepath.Join(n.llamaDir(), "current.json"), rec, 0o644)
}

// The RPC server that dies is started again by itself, and is unreachable in between.
func TestLendingRestartsAServerThatDied(t *testing.T) {
	n := lendingNode(t)
	n.rpc.start(RPCStart{Host: "192.0.2.7", TLS: true, Token: "pool", Threads: 1})
	n.rpc.mu.Lock()
	srv := n.rpc.srv
	n.rpc.mu.Unlock()
	if srv == nil {
		t.Fatal("not lending")
	}
	srv.cmd.Process.Kill()
	waitFor(t, func() bool { return n.rpc.current() == "" })
	n.rpc.mu.Lock()
	target := n.rpc.target
	n.rpc.mu.Unlock()
	if target != "" {
		t.Error("connections still go to a port that nobody of ours holds")
	}
	for end := time.Now().Add(15 * time.Second); n.rpc.current() == ""; time.Sleep(50 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("the RPC server was not started again")
		}
	}
	if pids := alivePIDs(t, n.rpcCacheDir()); len(pids) != 1 {
		t.Errorf("RPC servers running: %v", pids)
	}
}

// ---------- copies between nodes ----------

func TestPeerFileNamesAreChecked(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	// Even a manifest that names a file elsewhere (a hostile model repository) opens nothing outside its folder.
	md := filepath.Join(n.modelsDir(), "m")
	os.MkdirAll(filepath.Join(md, "sub"), 0o755)
	os.WriteFile(filepath.Join(n.dataDir, "node.json"), []byte("the node's key"), 0o600)
	files := []string{"a.gguf", "../../node.json", "/etc/hostname", ".."}
	var parts []string
	for _, f := range files {
		parts = append(parts, fmt.Sprintf(`{"path":%q,"bytes":1}`, f))
	}
	manifest := []byte(`{"name":"m","files":[` + strings.Join(parts, ",") + `]}`)
	os.WriteFile(filepath.Join(md, "manifest.json"), manifest, 0o644)
	os.WriteFile(filepath.Join(n.modelsDir(), "manifest.json"), manifest, 0o644)
	if _, ok := n.resolvePeerFile("m/a.gguf"); !ok {
		t.Fatal("test set-up: a listed file must be served")
	}
	for _, id := range []string{"m/../../node.json", "m//etc/hostname", "m/..", "./a.gguf", "../models/a.gguf", "/a.gguf", "m/", "a.gguf"} {
		if p, ok := n.resolvePeerFile(id); ok {
			t.Errorf("%q is served as %s", id, p)
		}
	}
	if _, err := n.fetchFromPeers(ModelPush{Name: "m"}, ModelFile{Path: "a.gguf", Bytes: 1}, filepath.Join(md, "b"), nil); err == nil || !strings.Contains(err.Error(), "no trusted hash") {
		t.Errorf("a file without a hash was asked for: %v", err)
	}
	n.peerGrant(PeerGrant{Token: "t", TTLSeconds: 1}) // before the peer server is up: ignored
	n.peerGrantStream("t", time.Second)
}

func TestPickPeersOrderAndLimits(t *testing.T) {
	c := poolTestController(t)
	for i := range 6 {
		id := fmt.Sprintf("n%d", i)
		c.nodes[id] = peerNode("m")
		c.nodes[id].ID = id
		c.liveLocked(id).conn = &nodeConn{addr: "192.0.2.1:1"}
	}
	names := func() (out []string) {
		for _, p := range c.pickPeers("self", "m") {
			out = append(out, p.Name)
		}
		return out
	}
	c.nodes["n0"].Hello.RunningJobs = []string{"j"}
	c.nodes["n1"].Hello.Peer.Fingerprint = "" // cannot be pinned, so never used
	want := []string{"n2", "n3", "n4", "n5", "n0"}[:min(maxPeers, 5)]
	if got := names(); !slices.Equal(got, want) {
		t.Errorf("sources %v, want %v (idle ones first)", got, want)
	}
	c.liveLocked("n2").peerBad, c.liveLocked("n3").peerBad = time.Now().Add(time.Hour), time.Now().Add(-time.Hour)
	c.nodes["n4"].Hello = nil
	if got := names(); slices.Contains(got, "n2") || !slices.Contains(got, "n3") || slices.Contains(got, "n4") {
		t.Errorf("sources %v: n2 sent bad data within the hour, n3 long ago, n4 never connected", got)
	}
}

// After a failed copy the token is taken back from the sources, and one that sent bad data is not used again.
func TestCopyFromPeersCleansUp(t *testing.T) {
	c := poolTestController(t)
	clearOps(c)
	for _, id := range []string{"a", "s"} {
		c.nodes[id] = peerNode("m")
		c.nodes[id].ID = id
	}
	gotA, gotS := recordingNode(t, c, "a"), recordingNode(t, c, "s")
	m := &ModelRec{Name: "m", Files: []ModelFile{{Path: "a.gguf", Bytes: 5, SHA256: strings.Repeat("ab", 32)}}}
	done := make(chan error, 1)
	go func() { done <- c.copyFromPeers(context.Background(), "a", m) }()
	waitFor(t, func() bool { return slices.Contains(gotA(), "model.push") })
	waitFor(t, func() bool { return slices.Equal(gotS(), []string{"peer.grant"}) }) // the source was told of the copy
	c.setNodeOp("a", OpStatus{Op: "model.push", Target: "m", State: "failed", Error: "hash mismatch", BadPeers: []string{"s"}})
	if err := <-done; err == nil || err.Error() != "hash mismatch" {
		t.Errorf("the copy ended with %v", err)
	}
	waitFor(t, func() bool { return slices.Equal(gotS(), []string{"peer.grant", "peer.grant"}) }) // granted, then revoked
	if got := c.pickPeers("a", "m"); len(got) != 0 {
		t.Errorf("a source that sent bad data is offered again: %v", got)
	}
}

// Falling back from CUDA to Vulkan is not "an older build had to be found": the node follows newer builds afterwards.
func TestVariantFallbackHoldsNoNodeBack(t *testing.T) {
	const vk = "win-x64-vulkan"
	llamaReleases(t, map[string]bool{"b200": true, "b300": true, "b400": true}, "b400", "b300", "b200") // no CUDA files
	c := gapPool(t)
	h := winNvidia("560.94", GPUTrial{Variant: vk, GPUTPS: 40})
	h.Runtime = &RuntimeInfo{Build: "b200", Variant: vk}
	c.nodes["a"].Hello, c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = h, nil, nil
	playNode(t, c, "a")
	for _, b := range []string{"b300", "b400"} {
		c.mu.Lock()
		c.settings.LlamaBuild = b
		c.runtimes = map[string]*RuntimeRec{vk: {Variant: vk, Build: b, Archive: "x.zip", Repo: llamaDefaultRepo}}
		c.mu.Unlock()
		if err := c.installRuntimeOn(context.Background(), "a", ""); err != nil {
			t.Fatal(err)
		}
		c.mu.Lock()
		on := c.nodes["a"].Hello.Runtime.Build
		c.mu.Unlock()
		if on != b {
			t.Errorf("the node stays on %s although Settings hold it to %s", on, b)
		}
	}
}

func TestPoolBuildLeavesOutCUDAWhereItIsOut(t *testing.T) {
	const vk = "win-x64-vulkan"
	llamaReleases(t, map[string]bool{"b200": true, "b300": true}, "b300", "b200") // Vulkan files, no CUDA ones
	c := gapPool(t)
	h := winNvidia("560.94", GPUTrial{Variant: vk, GPUTPS: 40})
	h.Peer = gapPoolHello().Peer
	h.Runtime = &RuntimeInfo{Build: "b200", Variant: vk}
	c.nodes["b"].Hello = h
	c.markCUDABad("b")
	members := []string{"a", "b"}
	if b, err := c.poolBuild(context.Background(), members); err != nil {
		t.Errorf("both nodes have files in every release: %q, %v", b, err)
	}
	// The pool ran b200, its members differ now, and b300 failed in a pool: b200 has files for all of them.
	c.nodes["a"].PoolBuild = "b200"
	c.nodes["b"].Hello.Runtime.Build = "b300"
	c.setPoolFailed("b300", "it crashed")
	if b := c.poolBuildNow(context.Background(), "a", members, "b300", &poolRun{}); b != "b200" {
		t.Errorf("the pool goes to %s, which failed", b)
	}
}

// Run on its own it ended the program: the Go runtime does not let a map be read while it is written.
func TestSettledStatusWhileATrialFails(t *testing.T) {
	c := gapPool(t)
	c.rtCache.stLoaded = true
	stop, done := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; ; i++ {
			select {
			case <-stop:
				return
			default:
			}
			c.rtCache.stMu.Lock()
			c.rtCache.st.fail(fmt.Sprint("b", i%19), "x")
			c.rtCache.stMu.Unlock()
		}
	}()
	waitFor(t, func() bool { return len(c.settledStatus().Failed) > 0 }) // on a busy machine the loop below may be over first
	for i := 0; i < 20000; i++ {
		c.settledStatus()
	}
	close(stop)
	<-done
	if f := c.settledStatus().Failed; len(f) == 0 || !slices.IsSorted(f) {
		t.Errorf("failed builds: %q", f)
	}
}
