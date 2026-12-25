package main

import (
	"testing"
	"time"

	"outpost/internal/platform"
)

// A laptop that got hot works again only once it stayed cool for the whole time, and every new heat starts that time anew.
func TestLaptopThatHeatsUpAgain(t *testing.T) {
	hot, cool := platform.Power{Laptop: true, Hot: true}, platform.Power{Laptop: true}
	var r restState
	now := time.Now()
	step := func(after time.Duration, p platform.Power, want string) {
		t.Helper()
		now = now.Add(after)
		if got := r.step(p, now); got != want {
			t.Fatalf("after %s: %q, want %q", after, got, want)
		}
	}
	step(0, hot, "")
	step(restHotAfter-time.Second, hot, "")
	step(0, cool, "") // for a moment: the minute begins again
	step(time.Second, hot, "")
	step(restHotAfter-time.Second, hot, "")
	step(time.Second, hot, restHeat)
	step(time.Second, cool, restHeat)
	step(restCoolFor-time.Second, cool, restHeat)
	step(0, hot, restHeat) // hot once more just before it was cool for long enough
	step(time.Second, cool, restHeat)
	step(restCoolFor-time.Second, cool, restHeat)
	step(time.Second, cool, "")
	// The next time, a long while later, takes its minute and its three minutes too.
	step(time.Hour, hot, "")
	step(restHotAfter, hot, restHeat)
	step(time.Second, cool, restHeat)
	step(restCoolFor, cool, "")
}

// Told to work although it is on battery and hot, a laptop does both; each word ends with its own reason.
func TestToldToWorkOnBatteryAndHot(t *testing.T) {
	n, _ := laptopNode(t)
	now := time.Now().Add(-time.Hour)
	n.rest.readAt = now.Add(48 * time.Hour) // the heartbeats that a change sends do not read the battery as well
	p := platform.Power{Laptop: true, Percent: 40, OnBattery: true, Hot: true}
	look := func(at time.Time) { n.restChange(func() { n.rest.step(p, at) }, "") }
	look(now)
	look(now.Add(restHotAfter))
	if n.restWhy() != restBattery {
		t.Fatalf("it rests because of %q", n.restWhy())
	}
	if n.restBypass(); n.restWhy() != "" || !n.rest.okBattery || !n.rest.okHeat || !n.restReport().Bypass {
		t.Fatalf("told to work: %q, battery %v, heat %v", n.restWhy(), n.rest.okBattery, n.rest.okHeat)
	}
	p.OnBattery = false
	if look(now.Add(2 * restHotAfter)); n.restWhy() != "" || n.rest.okBattery || !n.rest.okHeat || !n.restReport().Bypass {
		t.Errorf("plugged in and still hot: %q, battery %v, heat %v", n.restWhy(), n.rest.okBattery, n.rest.okHeat)
	}
	p.Hot = false
	look(now.Add(3 * restHotAfter))
	if look(now.Add(3*restHotAfter + restCoolFor)); n.rest.okHeat || n.restReport().Bypass || n.restReport().Hot {
		t.Error("it has cooled, and the word to work although it is hot still holds")
	}
	p.Hot = true
	look(now.Add(20 * time.Minute))
	if look(now.Add(20*time.Minute + restHotAfter)); n.restWhy() != restHeat || !n.restReport().Hot {
		t.Errorf("hot the next time: %q", n.restWhy())
	}
	// With the setting on it works, and nothing is said to be bypassed.
	n.rest.mu.Lock()
	n.rest.okHeat = true
	n.rest.mu.Unlock()
	n.restSet(true)
	if n.restWhy() != "" || n.restReport().Bypass {
		t.Errorf("set to work on battery: %q, bypass %v", n.restWhy(), n.restReport().Bypass)
	}
}

// The battery is read at most every PowerEvery, and never for the controller's built-in node.
func TestHowOftenTheBatteryIsRead(t *testing.T) {
	n, _ := laptopNode(t)
	reads := 0
	n.rest.read = func() platform.Power { reads++; return platform.Power{Laptop: true} }
	now := time.Now()
	for _, after := range []time.Duration{0, time.Second, platform.PowerEvery - time.Second, platform.PowerEvery, platform.PowerEvery + time.Second, 2 * platform.PowerEvery} {
		n.restObserve(now.Add(after))
	}
	if reads != 3 {
		t.Errorf("read %d times, want 3", reads)
	}
	n.local = true
	if n.restObserve(now.Add(time.Hour)); reads != 3 {
		t.Error("read for the built-in node")
	}
}
