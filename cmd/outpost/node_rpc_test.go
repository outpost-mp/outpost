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
	"syscall"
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
		os.Exit(1)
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
	return n, bin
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
		if syscall.Kill(pid, 0) == nil {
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
	cfg := rpcConfig{Host: "127.0.0.1", Threads: 1}
	// a stop (gen bump) happened after the caller read gen 5
	err := r.launch(bin, "127.0.0.1", cfg, 0, 4)
	if !errors.Is(err, errRPCSuperseded) {
		t.Fatalf("want errRPCSuperseded, got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if p := alivePIDs(t, n.rpcCacheDir()); len(p) != 0 {
		t.Fatalf("stray RPC server still running: %v", p)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.cmd != nil || r.gate != nil {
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
	if err := r.launch(bin, "", cfg, 0, want); err != nil {
		t.Fatalf("first launch: %v", err)
	}
	if err := r.launch(bin, "", cfg, 0, want); !errors.Is(err, errRPCSuperseded) {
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
	time.Sleep(150 * time.Millisecond)
	mu.Lock()
	got := len(calls)
	mu.Unlock()
	if got < 2 {
		t.Fatalf("token was granted again %d times, want several", got)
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
