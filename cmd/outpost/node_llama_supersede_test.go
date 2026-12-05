package main

import (
	"bytes"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"syscall"
	"testing"
	"time"
)

// runFakeLlamaServer is the test binary run under the name llama-server: it answers /health
// on --port and writes its pid into $OUTPOST_FAKE_PIDS/<pid>.
func runFakeLlamaServer(args []string) {
	port := "0"
	for i := 0; i+1 < len(args); i++ {
		if args[i] == "--port" {
			port = args[i+1]
		}
	}
	if dir := os.Getenv("OUTPOST_FAKE_PIDS"); dir != "" {
		_ = os.MkdirAll(dir, 0o755)
		_ = os.WriteFile(filepath.Join(dir, strconv.Itoa(os.Getpid())), nil, 0o644)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(200) })
	os.Exit(func() int {
		if err := http.ListenAndServe("127.0.0.1:"+port, mux); err != nil {
			return 1
		}
		return 0
	}())
}

func fakeLlamaProc(t *testing.T) (*llamaMgr, *runtimeRecord, string) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("uses a symlinked test binary as llama-server")
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "llama-server")
	if err := os.Symlink(os.Args[0], bin); err != nil {
		t.Skip("cannot symlink the test binary:", err)
	}
	pids := filepath.Join(dir, "pids")
	t.Setenv("OUTPOST_FAKE_PIDS", pids)
	n := &Node{dataDir: dir, stats: newStatSampler()}
	n.rpc = newRPCMgr(n)
	l := newLlamaMgr(n)
	n.llama = l
	return l, &runtimeRecord{ServerPath: bin}, pids
}

func TestLlamaStartSupersededLeavesNoProcess(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	e1 := l.begin()
	l.begin() // a newer request arrived while the first was getting ready
	err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e1)
	if !errors.Is(err, errSuperseded) {
		t.Fatalf("want errSuperseded, got %v", err)
	}
	time.Sleep(200 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("stray llama-server: %v", p)
	}
	if m, _, _, _ := l.status(); m != "" {
		t.Fatalf("a superseded start must not register a model, status says %q", m)
	}
}

func TestLlamaStopIfStaleKeepsNewerServer(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	e1 := l.begin()
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e1); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(e1, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	e2 := l.begin() // a newer request; the older one's stop must not touch the server
	if _, ok := l.stopIf(e1); ok {
		t.Fatal("stopIf with an old ticket must do nothing")
	}
	if p := fakeAlive(t, pids); len(p) != 1 {
		t.Fatalf("server should still run: %v", p)
	}
	if _, ok := l.stopIf(e2); !ok {
		t.Fatal("stopIf with the current ticket must stop")
	}
	time.Sleep(200 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("server should be gone: %v", p)
	}
}

func TestLlamaWaitReadySuperseded(t *testing.T) {
	l, rt, _ := fakeLlamaProc(t)
	defer l.stop()
	e1 := l.begin()
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e1); err != nil {
		t.Fatal(err)
	}
	l.begin() // replaced before the server answered
	if err := l.waitReady(e1, 10*time.Second); !errors.Is(err, errSuperseded) {
		t.Fatalf("want errSuperseded, got %v", err)
	}
	if _, ready, _, _ := l.status(); ready {
		t.Fatal("a replaced load must not mark another server ready")
	}
}

func TestLlamaUnloadAfterLoadWins(t *testing.T) {
	// Requests take tickets in arrival order: load, then unload. Whichever goroutine runs
	// first, the unload is the newest, so a load that wakes up late finds itself replaced.
	l, _, _ := fakeLlamaProc(t)
	loadTicket := l.begin()
	unloadTicket := l.begin()
	if _, ok := l.stopIf(loadTicket); ok {
		t.Fatal("the older load must be replaced by the later unload")
	}
	if _, ok := l.stopIf(unloadTicket); !ok {
		t.Fatal("the unload holds the newest ticket")
	}
}

// fakeAlive lists the fake servers (by the pid files they wrote) that are still running.
func fakeAlive(t *testing.T, dir string) []int {
	t.Helper()
	ents, _ := os.ReadDir(dir)
	var out []int
	for _, e := range ents {
		pid, err := strconv.Atoi(e.Name())
		if err != nil || syscall.Kill(pid, 0) != nil {
			continue
		}
		if b, err := os.ReadFile("/proc/" + e.Name() + "/stat"); err == nil {
			// a killed child nobody has reaped yet is a zombie, not a stray server
			if i := bytes.LastIndexByte(b, ')'); i >= 0 && i+2 < len(b) && b[i+2] == 'Z' {
				continue
			}
		}
		out = append(out, pid)
	}
	return out
}
