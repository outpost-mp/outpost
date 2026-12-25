package main

import (
	"errors"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// runFakeRPCServer is the test binary run under the name rpc-server: it listens on the
// -p port, writes its pid into $LLAMA_CACHE/<pid> and holds connections until killed.
func runFakeRPCServer(args []string) {
	port := ""
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "-p" {
			port = args[i+1]
		}
	}
	if dir := os.Getenv("LLAMA_CACHE"); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o644)
	}
	ln, err := net.Listen("tcp", "127.0.0.1:"+port)
	if err != nil {
		fmt.Fprintln(os.Stderr, "Failed to create server socket") // ggml-rpc-server's words, and its exit code
		os.Exit(0)
	}
	for {
		c, err := ln.Accept()
		if err != nil {
			return
		}
		go func() {
			buf := make([]byte, 512)
			for {
				if _, err := c.Read(buf); err != nil {
					return
				}
			}
		}()
	}
}

// fakeRPCNode makes a Node whose rpcMgr can launch the fake server.
func fakeRPCNode(t *testing.T) (*Node, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a symlinked test binary as the RPC server")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "rpc-server")
	if err := os.Symlink(os.Args[0], bin); err != nil {
		t.Skip("cannot symlink the test binary:", err)
	}
	n := &Node{dataDir: dir}
	n.rpc = newRPCMgr(n)
	ownRPCPorts(t)
	return n, bin
}

// ownRPCPorts keeps the ports this test's RPC servers get from being taken by a test in another process: the tests run in
// several at once (testing/split_test.sh), and two that look at the same moment would both find the first port free. A port
// is claimed by listening on the one 10000 higher until the test ends.
func ownRPCPorts(t *testing.T) {
	var mu sync.Mutex
	claims := map[int]net.Listener{}
	old := rpcPortFree
	rpcPortFree = func(host string, port int) bool {
		mu.Lock()
		defer mu.Unlock()
		if claims[port] == nil {
			ln, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port+10000)))
			if err != nil {
				return false
			}
			claims[port] = ln
		}
		return portFree(host, port)
	}
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		rpcPortFree = old
		for _, ln := range claims {
			ln.Close()
		}
	})
}

func alivePIDs(t *testing.T, dir string) []int {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil {
			continue
		}
		if testPidAlive(pid) {
			if b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid)); err == nil && len(b) > 0 {
				// a killed child that nobody has reaped yet is a zombie, not a stray server
				if i := lastIndexByte(b, ')'); i >= 0 && i+2 < len(b) && b[i+2] == 'Z' {
					continue
				}
			}
			out = append(out, pid)
		}
	}
	return out
}

func lastIndexByte(b []byte, c byte) int {
	for i := len(b) - 1; i >= 0; i-- {
		if b[i] == c {
			return i
		}
	}
	return -1
}

func TestRPCLaunchSupersededLeavesNoProcess(t *testing.T) {
	n, bin := fakeRPCNode(t)
	r := n.rpc
	r.mu.Lock()
	r.gen = 5
	r.mu.Unlock()
	cfg := rpcConfig{Host: "127.0.0.1", Threads: 1, TLS: true}
	// a stop (gen bump) happened after the caller read gen 5
	err := r.launch(bin, cfg, 0, 4)
	if !errors.Is(err, errRPCSuperseded) {
		t.Fatalf("want errRPCSuperseded, got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if p := alivePIDs(t, n.rpcCacheDir()); len(p) != 0 {
		t.Fatalf("stray RPC server still running: %v", p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.srv != nil || r.target != "" {
		t.Fatal("a superseded launch left state behind")
	}
}

func TestRPCTwoLaunchesOneProcess(t *testing.T) {
	n, bin := fakeRPCNode(t)
	r := n.rpc
	r.mu.Lock()
	want := r.gen
	r.mu.Unlock()
	cfg := rpcConfig{Host: "127.0.0.1", Port: 0, Threads: 1, TLS: true}
	// Two starts that both read the same generation: the second one to store loses. (In the
	// program opMu also keeps them apart; this is the second line of defence.)
	if err := r.launch(bin, cfg, 0, want); err != nil {
		t.Fatalf("first launch: %v", err)
	}
	if err := r.launch(bin, cfg, 0, want); !errors.Is(err, errRPCSuperseded) {
		t.Fatalf("second launch with the same generation: want errRPCSuperseded, got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if p := alivePIDs(t, n.rpcCacheDir()); len(p) != 1 {
		t.Fatalf("want exactly one RPC server, found %v", p)
	}
	r.stop(false)
	time.Sleep(200 * time.Millisecond)
	if p := alivePIDs(t, n.rpcCacheDir()); len(p) != 0 {
		t.Fatalf("stop left a process: %v", p)
	}
}

func TestRPCTokenRegranted(t *testing.T) {
	old := poolRegrantEvery
	poolRegrantEvery = 20 * time.Millisecond
	defer func() { poolRegrantEvery = old }()
	n := &Node{}
	r := newRPCMgr(n)
	var mu sync.Mutex
	var calls []time.Duration
	r.grant = func(tok string, ttl time.Duration) { mu.Lock(); calls = append(calls, ttl); mu.Unlock() }
	r.mu.Lock()
	r.token = "tok"
	r.mu.Unlock()
	r.keepGranted("tok")
	granted := func() int { mu.Lock(); defer mu.Unlock(); return len(calls) }
	for end := time.Now().Add(20 * time.Second); granted() < 2; time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("token was granted again %d times, want several", granted())
		}
	}
	r.stopInner(false)
	time.Sleep(60 * time.Millisecond)
	mu.Lock()
	after := len(calls)
	mu.Unlock()
	time.Sleep(100 * time.Millisecond)
	mu.Lock()
	defer mu.Unlock()
	if len(calls) != after {
		t.Fatal("the token kept being granted after stop")
	}
}

func TestOpQueueOrder(t *testing.T) {
	var q opQueue
	var mu sync.Mutex
	var order []int
	var running, overlap atomic.Int32
	done := make(chan struct{})
	for i := 0; i < 100; i++ {
		i := i
		q.add(func() {
			if running.Add(1) > 1 {
				overlap.Add(1)
			}
			mu.Lock()
			order = append(order, i)
			mu.Unlock()
			running.Add(-1)
			if i == 99 {
				close(done)
			}
		})
	}
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("queue did not finish")
	}
	if overlap.Load() != 0 {
		t.Fatal("two queued functions ran at once")
	}
	for i, v := range order {
		if v != i {
			t.Fatalf("out of order at %d: %d", i, v)
		}
	}
}

// Another program on the machine takes the loopback port between the look and the RPC server's
// start: the port answers, but it is not our server (which gave up), so the launch must fail
// and nothing may be left pointing at the stranger.
func TestRPCLaunchRefusesAPortSomeoneElseHolds(t *testing.T) {
	n, bin := fakeRPCNode(t)
	r := n.rpc
	// A port of this test's own; the stand-in look-up says it, and only it, is free.
	port := rpcPortBase
	for !rpcPortFree("127.0.0.1", port) {
		if port++; port == rpcPortBase+rpcPorts {
			t.Fatal("no free port for the test")
		}
	}
	other, err := net.Listen("tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(port)))
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	go func() {
		for {
			c, err := other.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	claimed := rpcPortFree
	rpcPortFree = func(_ string, p int) bool { return p == port }
	defer func() { rpcPortFree = claimed }()
	r.mu.Lock()
	want := r.gen
	r.mu.Unlock()
	err = r.launch(bin, rpcConfig{Host: "127.0.0.1", Threads: 1, TLS: true}, 0, want)
	if err == nil {
		t.Fatal("launch took a port held by another program for its own RPC server")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.srv != nil || r.target != "" || r.endpoint != "" {
		t.Fatalf("a failed launch left state behind: target %q endpoint %q", r.target, r.endpoint)
	}
}
