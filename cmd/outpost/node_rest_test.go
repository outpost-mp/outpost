package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"outpost/internal/platform"
)

func TestRestSteps(t *testing.T) {
	bat := platform.Power{Laptop: true, OnBattery: true, Percent: 60}
	ac := platform.Power{Laptop: true, Percent: 60}
	hot := platform.Power{Laptop: true, Percent: 60, Hot: true}
	var r restState
	now := time.Now()
	step := func(after time.Duration, p platform.Power, want string) {
		t.Helper()
		now = now.Add(after)
		if got := r.step(p, now); got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	step(0, bat, restBattery) // started on battery: at once
	step(10*time.Second, ac, "")
	step(10*time.Second, bat, "")
	step(10*time.Second, ac, "") // a loose plug
	step(10*time.Second, bat, "")
	step(20*time.Second, bat, "")
	step(10*time.Second, bat, restBattery)
	r.okBattery = true
	step(time.Hour, bat, "")
	blind := platform.Power{Unknown: true, Percent: -1}
	step(time.Second, blind, "") // a failed reading is no plug
	step(time.Second, bat, "")
	if !r.okBattery {
		t.Fatal("a failed reading ended the bypass")
	}
	step(time.Second, hot, "")
	if r.okBattery {
		t.Fatal("plugged in, and the bypass stayed")
	}
	step(time.Minute, hot, restHeat)
	step(time.Second, ac, restHeat)
	step(time.Minute, ac, restHeat)
	step(time.Second, hot, restHeat) // hot again: the cool stretch starts anew
	step(time.Second, ac, restHeat)
	step(restCoolFor-time.Second, ac, restHeat)
	step(time.Second, ac, "")
	r.off = true
	step(time.Hour, bat, "")
	step(time.Hour, bat, "")
	r.off = false
	step(0, bat, restBattery)
	step(time.Second, blind, restBattery)
	step(restBlindFor-time.Second, blind, restBattery)
	step(time.Second, blind, "") // it cannot be read any more: no reason to stay paused
	step(time.Second, bat, "")
	step(restBatteryAfter, bat, restBattery)
	step(0, platform.Power{Percent: -1}, "") // no laptop after all
}

func laptopNode(t *testing.T) (*Node, *platform.Power) {
	n := testNode(t)
	n.rpc = &rpcMgr{n: n}
	p := &platform.Power{Laptop: true, Percent: 40}
	n.rest.read = func() platform.Power { return *p }
	return n, p
}

// look reads the battery now, whatever was read a moment ago.
func (n *Node) look(at time.Time) {
	n.rest.mu.Lock()
	n.rest.readAt = time.Time{}
	n.rest.mu.Unlock()
	n.restObserve(at)
}

func TestLaptopRestsAndIsToldToWork(t *testing.T) {
	n, p := laptopNode(t)
	now := time.Now().Add(-time.Hour)
	n.look(now)
	if hb := n.buildHeartbeat(); hb.Paused || hb.Battery == nil || hb.Battery.OnBattery {
		t.Fatalf("plugged in: %+v", hb.Battery)
	}
	p.OnBattery = true
	n.look(now.Add(time.Second))
	n.look(now.Add(time.Minute))
	hb := n.buildHeartbeat()
	if !hb.Paused || hb.PausedBy != restBattery || !hb.Battery.OnBattery || hb.Battery.Bypass || !n.isPaused() {
		t.Fatalf("on battery: %+v %+v", hb.PausedBy, hb.Battery)
	}
	if _, err := os.Stat(pausedPath(n.dataDir)); err == nil {
		t.Error("a rest was saved as a pause: it would outlast the time on battery")
	}
	n.setPausedBy(false, "timer", time.Time{})
	if !n.isPaused() {
		t.Error("a timed pause that ran out let the laptop work on battery")
	}
	n.applyPause(NodePause{Mode: "resume"})
	if hb := n.buildHeartbeat(); hb.Paused || !hb.Battery.Bypass {
		t.Fatalf("told to work: paused %v, %+v", hb.Paused, hb.Battery)
	}
	// A restart of Outpost keeps the bypass, plugging in ends it.
	n2, p2 := laptopNode(t)
	n2.dataDir = n.dataDir
	n2.loadRest()
	p2.OnBattery = true
	if n2.look(now); n2.isPaused() {
		t.Error("the bypass was lost in a restart")
	}
	p2.OnBattery = false
	n2.look(now.Add(time.Minute))
	if _, err := os.Stat(n2.batteryOKPath()); err == nil {
		t.Error("plugged in, and the bypass is still on disk")
	}
	p2.OnBattery = true
	n2.look(now.Add(2 * time.Minute))
	if n2.look(now.Add(3 * time.Minute)); !n2.isPaused() {
		t.Error("the next time on battery does not pause")
	}
	n2.applySettings(NodeSettings{WorkOnBattery: true})
	if n2.isPaused() {
		t.Error("switched off, and it still rests")
	}
	n2.applySettings(NodeSettings{})
	if !n2.isPaused() {
		t.Error("switched on again, and it works on battery")
	}
	// A pause somebody asked for goes first, and Resume ends both.
	n2.applyPause(NodePause{Mode: "drain"})
	if _, by, _ := n2.pauseInfo(); by != "web" {
		t.Errorf("paused by %q, want web", by)
	}
	n2.applyPause(NodePause{Mode: "resume"})
	if n2.isPaused() {
		t.Error("resumed by hand, and still paused")
	}
}

func TestOldBypassIsForgotten(t *testing.T) {
	for text, want := range map[string]bool{
		strconv.FormatInt(time.Now().Unix()-1, 10):                          true,
		strconv.FormatInt(time.Now().Add(-100*365*24*time.Hour).Unix(), 10): false, // before the machine started
		strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10):             false, "junk": false,
	} {
		n := testNode(t)
		if err := os.WriteFile(filepath.Join(n.dataDir, "battery-ok"), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		if n.loadRest(); n.rest.okBattery != want {
			t.Errorf("%q: %v", text, n.rest.okBattery)
		}
	}
}

func TestDesktopNeverRests(t *testing.T) {
	n, p := laptopNode(t)
	*p = platform.Power{Percent: -1, OnBattery: true, Hot: true}
	for i := range 5 {
		n.look(time.Now().Add(time.Duration(i) * time.Hour))
	}
	if hb := n.buildHeartbeat(); hb.Paused || hb.Battery != nil {
		t.Errorf("%+v %+v", hb.Paused, hb.Battery)
	}
}

func TestRestInTheHistoryAndTheWords(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n": {ID: "n"}}}
	say := func(hb Heartbeat) {
		b, _ := json.Marshal(hb)
		c.handleNodeMessage("n", &Envelope{Type: "node.heartbeat", Body: b})
	}
	on := Heartbeat{Paused: true, PausedBy: restBattery, Battery: &LaptopInfo{Percent: 900, OnBattery: true}}
	say(Heartbeat{})
	say(on)
	say(on)
	say(Heartbeat{Battery: &LaptopInfo{}})
	say(on)
	say(Heartbeat{Battery: &LaptopInfo{OnBattery: true, Bypass: true}}) // its own line comes from the button
	say(Heartbeat{Paused: true, PausedBy: restHeat})
	say(Heartbeat{})
	say(on)
	say(Heartbeat{Battery: &LaptopInfo{OnBattery: true}}) // its setting was changed
	var got []string
	for _, e := range c.nodeEventsStore().events["n"] {
		got = append(got, e.Text)
	}
	want := "Paused: on battery|Plugged in, takes work again|Paused: on battery|Paused: very hot|Cooled down, takes work again|Paused: on battery|Takes work again"
	if strings.Join(got, "|") != want {
		t.Errorf("history: %q", got)
	}
	if s := pausedText(&on); !strings.Contains(s, "battery") {
		t.Error(s)
	}
	if s := pausedText(&Heartbeat{Paused: true, PausedBy: "web"}); s != "the node is paused" {
		t.Error(s)
	}
	if s := restWord(&controlStatus{PausedBy: restBattery, RunningJobs: 2}); s != "on battery: finishing 2 jobs, then paused" {
		t.Error(s)
	}
}

func TestSettleFree(t *testing.T) {
	const gb = 1 << 30
	for name, c := range map[string]struct {
		reads []uint64 // GB, the last one repeats
		ago   time.Duration
		want  uint64
		times int
	}{
		"memory comes back":     {[]uint64{2, 2, 6, 11, 11}, 0, 11, 4},
		"all free at once":      {[]uint64{12}, 0, 12, 1},
		"another program holds": {[]uint64{6}, 0, 6, 4},
		"ended long ago":        {[]uint64{2, 12}, time.Minute, 2, 1},
		"never stands still":    {[]uint64{1, 2, 3, 4, 5, 6, 7, 8, 9, 9, 9, 9, 9, 9}, 0, 9, 13},
	} {
		now := time.Now()
		stop, i := now.Add(-c.ago), 0
		_, got, ok := settleFree(func() (uint64, bool) {
			v := c.reads[min(i, len(c.reads)-1)]
			i++
			return v * gb, true
		}, 12*gb, stop, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) })
		if name == "never stands still" {
			if now.Sub(stop) > freeSettleMost {
				t.Errorf("%s: waited %v", name, now.Sub(stop))
			}
			continue
		}
		if !ok || got != c.want*gb || i != c.times {
			t.Errorf("%s: %d GB after %d readings, want %d after %d", name, got/gb, i, c.want, c.times)
		}
	}
}
