package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A VM without hyper-threads leaves one CPU free; real machines, small VMs and VMs that show
// hyper-threads keep llama.cpp's own choice.
func TestVMThreads(t *testing.T) {
	info := func(flags, siblings, cores string) string {
		return strings.Repeat("processor\t: 0\nsiblings\t: "+siblings+"\ncpu cores\t: "+cores+"\nflags\t\t: "+flags+"\n\n", 2)
	}
	for _, c := range []struct {
		name, info string
		cpus, want int
	}{
		{"vm", info("fpu sse4_2 hypervisor lahf_lm", "16", "16"), 16, 15},
		{"real machine", info("fpu sse4_2 lahf_lm", "16", "16"), 16, 0},
		{"vm with hyper-threads", info("fpu hypervisor", "16", "8"), 16, 0},
		{"small vm", info("fpu hypervisor", "4", "4"), 4, 0},
		{"unreadable", "", 16, 0},
	} {
		if got := vmThreadsFrom(c.info, c.cpus); got != c.want {
			t.Errorf("%s: got %d, want %d", c.name, got, c.want)
		}
	}
	if !hasThreadsArg([]string{"--threads=4"}) || !hasThreadsArg([]string{"-t", "4"}) || hasThreadsArg([]string{"-tb", "4"}) {
		t.Error("hasThreadsArg")
	}
}

// Seen on a real node: the split timed at 1.8 tok/s while something else was busy, the expert cache at
// 5.8. Undisturbed the split does 15, so the second timing must keep it.
func TestMoeSecondTimingKeepsSplit(t *testing.T) {
	cache := map[string][]float64{moeCache: {5.8, 5.8}}
	if got, _ := moePick([]float64{1.8, 1.8}, cache); got != moeCache {
		t.Fatalf("one disturbed timing: got %q", got)
	}
	if got, _ := moePick(fasterOf([]float64{1.8, 1.8}, []float64{15, 14}), cache); got != moeSplit {
		t.Errorf("after the second timing: got %q", got)
	}
	if got := fasterOf([]float64{3, 1}, []float64{2, 4}); got[0] != 3 || got[1] != 4 {
		t.Errorf("fasterOf: %v", got)
	}
}

// Verdicts against the split from before the second timing existed are checked again.
func TestMoeUnconfirmedVerdictIsRetried(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	if err := os.MkdirAll(n.llamaDir(), 0o755); err != nil {
		t.Fatal(err)
	}
	b, err := json.Marshal(map[string]moeVerdict{
		"old cache":       {Winner: moeCache},
		"confirmed cache": {Winner: moeCache, Confirmed: true},
		"old split":       {Winner: moeSplit},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(n.moeFile(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	for key, used := range map[string]bool{"old cache": false, "confirmed cache": true, "old split": true, "none": false} {
		if got := n.savedMoeVerdict(key) != nil; got != used {
			t.Errorf("%s: used %v, want %v", key, got, used)
		}
	}
}

// A load's own speed checks keep the GPU busy without a request: not another program, not idle.
func TestSpeedCheckIsNotAnotherProgram(t *testing.T) {
	l := &llamaMgr{cmd: &exec.Cmd{}, ready: true, checking: 1, idleAfter: time.Second}
	l.yield.on = true
	now := time.Now()
	l.yieldObserve(yieldIn{pct: 90, known: true}, now)
	if !l.yield.since.IsZero() {
		t.Error("the speed check counted as another program")
	}
	if l.idleCheck(now) {
		t.Error("unloaded as idle during a speed check")
	}
	if _, err := l.unloadNow("test"); err != errUnloadLoading {
		t.Errorf("unloadNow during a speed check: %v", err)
	}
	l.checking = 0
	l.yieldObserve(yieldIn{pct: 90, known: true}, now)
	if l.yield.since.IsZero() {
		t.Error("a busy GPU without work of ours must count")
	}
}
