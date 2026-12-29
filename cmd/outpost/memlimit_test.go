package main

import (
	"context"
	"encoding/json"
	"math"
	"os"
	"os/exec"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"weak"
)

func TestSoftMemLimit(t *testing.T) {
	for ram, want := range map[uint64]int64{0: 0, math.MaxUint64: 0, 1000: 600, 16 << 30: 10307921508} {
		if got := softMemLimit(ram); got != want {
			t.Errorf("softMemLimit(%d) = %d, want %d", ram, got, want)
		}
	}
}

func TestLimitControllerMemory(t *testing.T) {
	old := debug.SetMemoryLimit(-1)
	defer debug.SetMemoryLimit(old)
	debug.SetMemoryLimit(math.MaxInt64)
	t.Setenv("GOMEMLIMIT", "300MiB") // read by Go itself at the start; a choice of the person's own stays
	limitControllerMemory()
	if got := debug.SetMemoryLimit(-1); got != math.MaxInt64 {
		t.Fatalf("GOMEMLIMIT was overruled: %d", got)
	}
	t.Setenv("GOMEMLIMIT", "")
	limitControllerMemory()
	if got := debug.SetMemoryLimit(-1); runtime.GOOS == "linux" && got != softMemLimit(readMeminfo()["MemTotal"]) {
		t.Fatalf("limit is %d", got)
	}
}

func TestMemBWSize(t *testing.T) {
	const mb = 1 << 20
	for ram, want := range map[uint64]int64{0: 512 * mb, 300 * mb: 0, 480 * mb: 30 * mb, 1024 * mb: 64 * mb, 4096 * mb: 256 * mb, 65536 * mb: 512 * mb} {
		if got := memBWSize(ram); got != want {
			t.Errorf("memBWSize(%d MB) = %d MB, want %d", ram/mb, got/mb, want/mb)
		}
	}
}

// The buffer must be back with the system when the measurement ends, not minutes later.
func TestMemBandwidthGivesMemoryBack(t *testing.T) {
	if testing.Short() {
		t.Skip("measures for a second")
	}
	var before, after runtime.MemStats
	debug.FreeOSMemory()
	runtime.ReadMemStats(&before)
	if measureMemBandwidth(2<<30) <= 0 { // reads 128 MB
		t.Fatal("no measurement")
	}
	runtime.ReadMemStats(&after)
	if held := int64(after.HeapInuse+after.HeapIdle-after.HeapReleased) - int64(before.HeapInuse+before.HeapIdle-before.HeapReleased); held > 32<<20 {
		t.Fatalf("%d MB still held after the measurement", held>>20)
	}
}

// Memory that something holds on to a moment longer still goes back.
func TestGiveBackWaitsForTheLastUser(t *testing.T) {
	buf := make([]uint64, 1<<20)
	p := weak.Make(&buf[0])
	go func(b []uint64) {
		time.Sleep(50 * time.Millisecond)
		runtime.KeepAlive(b)
	}(buf)
	giveBack(p)
	if p.Value() != nil {
		t.Fatal("the memory is still held")
	}
}

func TestFindBuildVersion(t *testing.T) {
	mark := "OUTPOST_BUILD_INFO|"
	for _, at := range []int{0, 5000, 1<<20 - 10, 1<<20 - 1, 1 << 20, 3<<20 - 300} { // also across two pieces
		in := strings.Repeat("x", at) + mark + "([0-9]" + mark + "1.24.3-dev.7|" + strings.Repeat("y", 100) + mark + "9.9.9|"
		if v, err := findBuildVersion(strings.NewReader(in)); err != nil || v != "1.24.3-dev.7" {
			t.Errorf("marker at %d: %q %v", at, v, err)
		}
	}
	for _, in := range []string{"", "x", strings.Repeat("x", 1<<20), strings.Repeat("x", 5<<20) + mark + "1.2.3"} {
		if v, err := findBuildVersion(strings.NewReader(in)); err != nil || v != "" {
			t.Errorf("%d bytes without a marker: %q %v", len(in), v, err)
		}
	}
}

func TestKilledForMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Skip(err)
	}
	_ = cmd.Process.Kill()
	err := cmd.Wait()
	n := oomKills()
	if killedForMemory(err, n) {
		t.Error("a program killed by someone else counts as out of memory")
	}
	if n > 0 && !killedForMemory(err, n-1) {
		t.Error("killed while the kernel's count went up: not seen")
	}
	if killedForMemory(nil, 0) || killedForMemory(os.ErrClosed, 0) {
		t.Error("another end counts as out of memory")
	}
}

// A model server the kernel ends for lack of memory: while loading, the load fails at once with that reason (three
// more tries would end the same way); once it worked, it is started again, and if that fails too a request says why.
func TestModelServerOutOfMemory(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("Linux only")
	}
	l, rt, pids := fakeLlamaProc(t)
	sent := recordNodeSends(t, l.n)
	failed := func() (n int) {
		for _, env := range sent() {
			var st OpStatus
			if env.Type == "node.op_status" && json.Unmarshal(env.Body, &st) == nil && st.State == "failed" {
				n++
			}
		}
		return n
	}
	var kills atomic.Uint64
	swap(t, oomKillCount, func() uint64 { return kills.Load() })
	defer l.stop()
	self, _ := os.ReadFile("/proc/self/oom_score_adj")
	mayAdjust := os.WriteFile("/proc/self/oom_score_adj", self, 0) == nil // not in Outpost's own sandbox
	kill := func() (pid int) {
		t.Helper()
		l.mu.Lock()
		p, exited := l.srv.cmd.Process, l.srv.exited
		l.mu.Unlock()
		if b, _ := os.ReadFile("/proc/" + strconv.Itoa(p.Pid) + "/oom_score_adj"); mayAdjust && strings.TrimSpace(string(b)) != "500" {
			t.Errorf("oom_score_adj is %q, so the kernel may end Outpost instead", b)
		}
		kills.Add(1)
		_ = p.Kill()
		<-exited
		return p.Pid
	}
	e, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	kill()
	waitFor(t, func() bool { l.mu.Lock(); defer l.mu.Unlock(); return l.srv == nil })
	if err := l.waitReady(e, 5*time.Second); err == nil || err.Error() != noRAMText {
		t.Fatalf("the load failed with %v", err)
	}
	time.Sleep(2500 * time.Millisecond) // a restart comes after 2 s
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Fatalf("a load without room was tried again: %v", p)
	}
	if n := failed(); n != 0 { // the load itself reports, once its other settings failed too
		t.Fatalf("%d failures reported while the load may still go on", n)
	}

	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, e); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(e, 10*time.Second); err != nil {
		t.Fatal(err)
	}
	up := func() bool { _, ready, _, _ := l.status(); return ready }
	kill()
	waitFor(t, up)

	// Killed by the watchdog, long after another program ran out of memory: that is no reason to stay down.
	kills.Add(1)
	l.killHung()
	waitFor(t, up)

	// The try to start it again has no room either: it stays down, says so once, and tells whoever asks.
	l.mu.Lock()
	l.ready = false
	l.mu.Unlock()
	kill()
	waitFor(t, func() bool { return failed() == 1 })
	if _, err := l.chatT(context.Background(), InferenceSpec{}, func(bool, string) {}, nil, nil); err == nil || !strings.Contains(err.Message, noRAMText) {
		t.Fatalf("a request after it says %v", err)
	}
}
