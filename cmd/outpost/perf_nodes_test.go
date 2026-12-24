//go:build perf

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// Job spec J-6 (Fable review): the controller with many simulated nodes. Each node is a real WebSocket client of the
// controller's node endpoint (handleNodeWS): it sends a full hello (GPUs, ten models, tools), then a heartbeat every
// second (ten times the real rate) for the whole run. At the same time five clients read /api/state through its
// handler, two read /api/models, three tabs (two admins, one plain user) hold the pushed state stream, and a probe
// measures how long anything has to wait for the controller's main lock.
//
// Run: `go test -tags perf ./cmd/outpost -run TestControllerUnderManyNodes -v -timeout 20m`. Sizes default to
// 10, 25, 50, 100 and 200 nodes; OUTPOST_PERF_NODES=50,100 picks others and OUTPOST_PERF_SECONDS the run length
// (default 8). It is not part of the normal suite because timing depends on the machine.
//
// Pass, at 100 nodes and below, steady: p95 of /api/state under 150 ms, p95 of /api/models under 300 ms, p99 wait for the
// main lock under 50 ms. When all of them drop at once and reconnect: back within 10 s, main lock never held 1 s or more.
// Always: heap growth under 50 MB (50 KB a node on more than 1,000), and no goroutines left once the nodes are gone (tolerance 5). More than 100 nodes are measured and reported only.
func TestControllerUnderManyNodes(t *testing.T) {
	sizes := []int{10, 25, 50, 100, 200}
	if s := os.Getenv("OUTPOST_PERF_NODES"); s != "" {
		sizes = nil
		for _, f := range strings.Split(s, ",") {
			if n, err := strconv.Atoi(strings.TrimSpace(f)); err == nil && n > 0 {
				sizes = append(sizes, n)
			}
		}
	}
	secs := 8
	if s, err := strconv.Atoi(os.Getenv("OUTPOST_PERF_SECONDS")); err == nil && s > 0 {
		secs = s
	}
	var report []string
	for _, n := range sizes {
		t.Run(fmt.Sprintf("%d nodes", n), func(t *testing.T) {
			report = append(report, runManyNodes(t, n, time.Duration(secs)*time.Second))
		})
	}
	t.Log("\n" + strings.Join(report, "\n"))
}

func perfController(t *testing.T) *Controller {
	c := authTestController(t)
	c.nodes, c.conns, c.lastHB, c.lastSeen = map[string]*NodeRec{}, map[string]*nodeConn{}, map[string]*Heartbeat{}, map[string]time.Time{}
	c.jobs, c.updates, c.nodeOps = map[string]*JobRec{}, map[string]*UpdateStatus{}, map[string]*nodeOpView{}
	c.pipelines, c.reserved, c.cooldown, c.restarts, c.poolStale = map[string]*pipeline{}, map[string]int{}, map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	c.usedTok, c.tokens = map[string]usedToken{}, map[string]time.Time{}
	c.resumeWake = make(chan struct{}, 1)
	c.loadModels()
	c.loadTasks()
	return c
}

// perfHello is a node as a real one reports itself: a GPU on every third node, ten models, a handful of tools.
func perfHello(i int) Hello {
	h := Hello{AgentVersion: Version, Protocol: []int{ProtocolVersion}, Hostname: fmt.Sprintf("node%03d", i), OS: "linux", Arch: "amd64",
		CPU: CPUInfo{Model: "AMD EPYC 7543 32-Core Processor", Cores: 32, Threads: 64}, RAMBytes: 64 << 30, MemBWGBs: 80,
		Backends: []string{"cpu", "vulkan"}, WorkFreeBytes: 200 << 30, ModelsFreeBytes: 400 << 30, MaxConcurrentJobs: 2, ExecEnabled: i%2 == 0,
		Runtime: &RuntimeInfo{}, VulkanAvailable: true, Glibc: "2.39", Shell: "sh", Sandbox: "basic", MACs: []string{fmt.Sprintf("02:00:00:00:%02x:%02x", i/256, i%256)},
		LoadedModel: "qwen2.5-coder-7b-instruct-q4_k_m"}
	if i%3 == 0 {
		h.GPUs = []GPUInfo{{Vendor: "nvidia", Name: "NVIDIA GeForce RTX 4090", VRAMBytes: 24 << 30, Backend: "vulkan"}}
	}
	for m := 0; m < 10; m++ {
		h.Models = append(h.Models, ModelInfo{Name: fmt.Sprintf("model-%d-q4_k_m", m), Bytes: int64(m+1) << 30})
	}
	for _, tl := range []string{"go", "python3", "node", "git", "make", "gcc"} {
		h.Tools = append(h.Tools, ToolInfo{Name: tl, Version: "1.0"})
	}
	return h
}

func perfHeartbeat(i int, k int) Heartbeat {
	hb := Heartbeat{CPUPct: float64((i*7 + k) % 100), RAMUsedBytes: 20 << 30, RAMTotalBytes: 64 << 30, Workspaces: 1,
		LoadedModel: "qwen2.5-coder-7b-instruct-q4_k_m", InferenceRdy: true, ModelsBytes: 55 << 30,
		Storage: &StorageUse{Models: 55 << 30, Total: 60 << 30, DiskFree: 400 << 30, DiskTotal: 1 << 40, At: time.Now().Unix()}}
	if i%3 == 0 {
		hb.GPUUtilPct, hb.VRAMUsedBytes, hb.GPUTempC, hb.PowerW = []int{(i + k) % 100}, []uint64{8 << 30}, []int{60}, 220
	}
	return hb
}

// perfNode is one simulated node: a WebSocket client that sends its hello, then heartbeats until stop closes.
func perfNode(ctx context.Context, url, key string, i int, stop <-chan struct{}, welcomed func()) error {
	ws, _, err := websocket.Dial(ctx, url, &websocket.DialOptions{HTTPHeader: http.Header{"Authorization": {"Bearer " + key}}})
	if err != nil {
		return err
	}
	defer ws.CloseNow()
	ws.SetReadLimit(64 << 20)
	b, _ := newEnvelope("node.hello", perfHello(i))
	if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
		return err
	}
	_, msg, err := ws.Read(ctx)
	if err != nil {
		return err
	}
	var env Envelope
	if json.Unmarshal(msg, &env) != nil || env.Type != "node.welcome" {
		return fmt.Errorf("node %d: expected node.welcome, got %q", i, env.Type)
	}
	welcomed()
	go func() { // drain whatever the controller sends (settings and the like)
		for {
			if _, _, err := ws.Read(ctx); err != nil {
				return
			}
		}
	}()
	tk := time.NewTicker(time.Second)
	defer tk.Stop()
	for k := 0; ; k++ {
		b, _ := newEnvelope("node.heartbeat", perfHeartbeat(i, k))
		if err := ws.Write(ctx, websocket.MessageText, b); err != nil {
			return nil
		}
		select {
		case <-stop:
			ws.Close(websocket.StatusNormalClosure, "")
			return nil
		case <-ctx.Done():
			return nil
		case <-tk.C:
		}
	}
}

type latencies struct {
	mu sync.Mutex
	d  []time.Duration
}

func (l *latencies) add(d time.Duration) { l.mu.Lock(); l.d = append(l.d, d); l.mu.Unlock() }
func (l *latencies) pct(p int) time.Duration {
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.d) == 0 {
		return 0
	}
	sort.Slice(l.d, func(i, j int) bool { return l.d[i] < l.d[j] })
	return l.d[(len(l.d)-1)*p/100]
}

func cpuTime() time.Duration {
	var ru syscall.Rusage
	_ = syscall.Getrusage(syscall.RUSAGE_SELF, &ru)
	return time.Duration(ru.Utime.Nano() + ru.Stime.Nano())
}

func runManyNodes(t *testing.T, n int, dur time.Duration) string {
	// Save state files in the background as the real controller does (tests normally save in place).
	asyncStateWrites = true
	defer func() { asyncStateWrites = false }()
	c := perfController(t)
	c.users = []*User{{ID: adminID, Name: "admin", Role: roleAdmin}, {ID: "u_plain", Name: "pat", Role: roleUser}}
	keys := make([]string, n)
	for i := range keys {
		id := fmt.Sprintf("nd_%03d", i)
		keys[i] = randHex(32)
		c.nodes[id] = &NodeRec{ID: id, Name: fmt.Sprintf("node%03d", i), KeyHash: hashSecret("node", keys[i]), Added: time.Now().Add(time.Duration(i) * time.Millisecond)}
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/node/ws", c.handleNodeWS)
	srv := httptest.NewServer(mux)
	defer srv.Close()
	url := "ws" + strings.TrimPrefix(srv.URL, "http") + "/v1/node/ws"

	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	goBefore := runtime.NumGoroutine()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	// connect starts every node and returns how long until all were welcomed.
	var nodesWG sync.WaitGroup
	connect := func(stop chan struct{}) time.Duration {
		var welcomed atomic.Int32
		all := make(chan struct{})
		t0 := time.Now()
		for i := range keys {
			nodesWG.Add(1)
			go func(i int) {
				defer nodesWG.Done()
				if err := perfNode(ctx, url, keys[i], i, stop, func() {
					if welcomed.Add(1) == int32(n) {
						close(all)
					}
				}); err != nil {
					t.Errorf("node %d: %v", i, err)
				}
			}(i)
		}
		select {
		case <-all:
		case <-time.After(60 * time.Second):
			t.Errorf("only %d of %d nodes were welcomed within 60 s", welcomed.Load(), n)
		}
		return time.Since(t0)
	}
	stop := make(chan struct{})
	firstJoin := connect(stop)

	admin, plain := c.users[0], c.users[1]
	// Samples go to [0] while the cluster is steady and to [1] while every node reconnects at once.
	var state, models, lockWait, hub [2]latencies
	var phase atomic.Int32
	var stateBytes, modelsBytes atomic.Int64
	var pushes, pushBytes atomic.Int64
	done := make(chan struct{})
	var wg sync.WaitGroup
	loop := func(every time.Duration, f func()) {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-done:
					return
				default:
				}
				f()
				time.Sleep(every)
			}
		}()
	}
	cpu0, wall0 := cpuTime(), time.Now()
	for p := 0; p < 5; p++ { // five tabs that poll (the fallback when the stream is blocked)
		loop(200*time.Millisecond, func() {
			r := httptest.NewRequest("GET", "/api/state", nil)
			c.withUser(r, admin)
			w := httptest.NewRecorder()
			t0 := time.Now()
			c.handleState(w, r)
			state[phase.Load()].add(time.Since(t0))
			stateBytes.Store(int64(w.Body.Len()))
		})
	}
	for p := 0; p < 2; p++ { // two Models pages open
		loop(time.Second, func() {
			r := httptest.NewRequest("GET", "/api/models", nil)
			c.withUser(r, admin)
			w := httptest.NewRecorder()
			t0 := time.Now()
			c.handleListModels(w, r)
			models[phase.Load()].add(time.Since(t0))
			modelsBytes.Store(int64(w.Body.Len()))
		})
	}
	loop(10*time.Millisecond, func() { // anything else that needs the main lock: how long it waits
		t0 := time.Now()
		c.mu.Lock()
		c.mu.Unlock() //lint:ignore SA2001 taking the lock is the measurement
		lockWait[phase.Load()].add(time.Since(t0))
	})
	loop(time.Second, func() { // what the push loop builds for one person each second
		t0 := time.Now()
		c.stateParts(admin)
		hub[phase.Load()].add(time.Since(t0))
	})
	for _, u := range []*User{admin, admin, plain} { // three open tabs on the pushed stream
		ch, unsub := c.stateHub.subscribe(c, u)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer unsub()
			for {
				select {
				case <-done:
					return
				case b, ok := <-ch:
					if !ok {
						return
					}
					pushes.Add(1)
					pushBytes.Add(int64(len(b)))
				}
			}
		}()
	}
	time.Sleep(dur)
	cpu := cpuTime() - cpu0
	wall := time.Since(wall0)

	// Every node drops at once (a controller restart or a network blip) and comes back.
	phase.Store(1)
	close(stop)
	nodesWG.Wait()
	stop2 := make(chan struct{})
	rejoin := connect(stop2)
	time.Sleep(time.Second)

	close(done)
	wg.Wait()
	close(stop2)
	nodesWG.Wait()
	srv.CloseClientConnections()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		c.mu.Lock()
		left := len(c.conns)
		c.mu.Unlock()
		if left == 0 {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	c.flushState()
	for c.stateHub.running() && time.Now().Before(deadline) {
		time.Sleep(50 * time.Millisecond)
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	time.Sleep(300 * time.Millisecond)
	goAfter := runtime.NumGoroutine()

	r := func(d time.Duration) time.Duration { return d.Round(10 * time.Microsecond) }
	line := fmt.Sprintf("%4d nodes | steady: /api/state p95 %v (%d KB), /api/models p95 %v (%d KB), push build p95 %v (%d KB/s to 3 tabs before gzip), lock wait p99 %v max %v, CPU %.0f%% of one core"+
		" | all reconnect: in %v, /api/state max %v, /api/models max %v, lock wait max %v | first join %v, heap %+d KB, goroutines %d -> %d",
		n, r(state[0].pct(95)), stateBytes.Load()>>10, r(models[0].pct(95)), modelsBytes.Load()>>10, r(hub[0].pct(95)), pushBytes.Load()>>10/int64(wall/time.Second+1),
		r(lockWait[0].pct(99)), r(lockWait[0].pct(100)), 100*cpu.Seconds()/wall.Seconds(),
		rejoin.Round(time.Millisecond), r(state[1].pct(100)), r(models[1].pct(100)), r(lockWait[1].pct(100)),
		firstJoin.Round(time.Millisecond), growth>>10, goBefore, goAfter)
	t.Log(line)
	if n <= 100 {
		if p := state[0].pct(95); p > 150*time.Millisecond {
			t.Errorf("p95 of /api/state with %d nodes is %v, want under 150 ms", n, p)
		}
		if p := models[0].pct(95); p > 300*time.Millisecond {
			t.Errorf("p95 of /api/models with %d nodes is %v, want under 300 ms", n, p)
		}
		if p := lockWait[0].pct(99); p > 50*time.Millisecond {
			t.Errorf("p99 wait for the main lock with %d nodes is %v, want under 50 ms", n, p)
		}
		if p := lockWait[1].pct(100); p > time.Second {
			t.Errorf("while %d nodes reconnected at once the main lock was held for %v, want under 1 s", n, p)
		}
		if rejoin > 10*time.Second {
			t.Errorf("%d nodes took %v to reconnect, want under 10 s", n, rejoin)
		}
	}
	if growth > max(50<<20, int64(n)*50<<10) {
		t.Errorf("heap grew by %d MB", growth>>20)
	}
	if goAfter > goBefore+5 {
		t.Errorf("goroutines grew from %d to %d after the nodes stopped", goBefore, goAfter)
	}
	return line
}

// running reports whether the push loop is still going (it stops on its own a second after the last tab leaves).
func (h *stateHub) running() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.on }
