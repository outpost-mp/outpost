//go:build perf

package main

import (
	"encoding/json"
	"fmt"
	"runtime"
	"sort"
	"sync"
	"testing"
	"time"
)

// Job spec J-6 (Fable review): the controller with 10, 25 and 50 simulated nodes. Every node sends a heartbeat each
// second while five clients read the state view (what /api/state returns, as JSON). Run with
// `go test -tags perf ./cmd/outpost -run TestControllerUnderManyNodes -v`; it is not part of the normal suite because it
// takes about half a minute and timing depends on the machine. Pass at 50 nodes: p95 of the state view under 150 ms,
// heap growth under 50 MB, no goroutine growth once the nodes are gone.
func TestControllerUnderManyNodes(t *testing.T) {
	for _, n := range []int{10, 25, 50} {
		t.Run(fmt.Sprintf("%d nodes", n), func(t *testing.T) { runManyNodes(t, n) })
	}
}

func runManyNodes(t *testing.T, n int) {
	c := authTestController(t)
	c.nodes, c.conns, c.lastHB, c.lastSeen = map[string]*NodeRec{}, map[string]*nodeConn{}, map[string]*Heartbeat{}, map[string]time.Time{}
	c.jobs, c.updates, c.nodeOps = map[string]*JobRec{}, map[string]*UpdateStatus{}, map[string]*nodeOpView{}
	c.pipelines, c.reserved, c.cooldown, c.restarts, c.poolStale = map[string]*pipeline{}, map[string]int{}, map[string]time.Time{}, map[string]time.Time{}, map[string]time.Time{}
	c.resumeWake = make(chan struct{}, 1)
	c.loadModels()
	c.loadTasks()
	ids := make([]string, n)
	for i := range ids {
		id := fmt.Sprintf("nd_%03d", i)
		ids[i] = id
		c.nodes[id] = &NodeRec{ID: id, Name: fmt.Sprintf("node%02d", i), Added: time.Now(),
			Hello: &Hello{AgentVersion: Version, NodeID: id, Hostname: id, OS: "linux", Arch: "amd64", RAMBytes: 32 << 30}}
		c.conns[id] = &nodeConn{}
		c.lastSeen[id] = time.Now()
	}
	runtime.GC()
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	goBefore := runtime.NumGoroutine()

	stop := make(chan struct{})
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Add(1)
		go func(id string) {
			defer wg.Done()
			tk := time.NewTicker(time.Second)
			defer tk.Stop()
			for {
				body, _ := json.Marshal(Heartbeat{LoadedModel: "m"})
				c.handleNodeMessage(id, &Envelope{Type: "node.heartbeat", TS: time.Now(), Body: body})
				select {
				case <-stop:
					return
				case <-tk.C:
				}
			}
		}(id)
	}
	var mu sync.Mutex
	var lat []time.Duration
	for p := 0; p < 5; p++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				select {
				case <-stop:
					return
				default:
				}
				t0 := time.Now()
				_, _ = json.Marshal(c.stateFor(&User{ID: adminID, Role: roleAdmin}, c.stateView()))
				d := time.Since(t0)
				mu.Lock()
				lat = append(lat, d)
				mu.Unlock()
				time.Sleep(100 * time.Millisecond)
			}
		}()
	}
	time.Sleep(8 * time.Second)
	close(stop)
	wg.Wait()
	runtime.GC()
	runtime.ReadMemStats(&after)
	sort.Slice(lat, func(i, j int) bool { return lat[i] < lat[j] })
	p95 := lat[len(lat)*95/100]
	growth := int64(after.HeapAlloc) - int64(before.HeapAlloc)
	t.Logf("%d nodes: %d state reads, p95 %v, max %v, heap growth %d KB, goroutines %d -> %d",
		n, len(lat), p95, lat[len(lat)-1], growth>>10, goBefore, runtime.NumGoroutine())
	if n == 50 && p95 > 150*time.Millisecond {
		t.Errorf("p95 of the state view with 50 nodes is %v, want under 150 ms", p95)
	}
	if growth > 50<<20 {
		t.Errorf("heap grew by %d MB", growth>>20)
	}
	time.Sleep(200 * time.Millisecond)
	if g := runtime.NumGoroutine(); g > goBefore+5 {
		t.Errorf("goroutines grew from %d to %d after the nodes stopped", goBefore, g)
	}
}
