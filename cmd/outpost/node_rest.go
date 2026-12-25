package main

// Rest: a laptop on battery power, or close to overheating, finishes the work it has and takes no new work. It goes
// back to work when it is plugged in, or has cooled. On by default (NodeSettings.WorkOnBattery turns it off for good),
// and only machines that say they are portable are looked at (platform.ReadPower), so a desktop or a server on a UPS
// never rests.
//
// To the controller a resting node is a paused one (Heartbeat.Paused with PausedBy restBattery or restHeat), so all
// that holds work back from a paused node holds here, and an older controller understands it too. "Resume" in the web
// UI and "Accept new work" in the tray icon let the node work all the same until it is plugged in, or has cooled.

import (
	"log"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"outpost/internal/platform"
)

// What PausedBy says while a node rests.
const (
	restBattery = "battery"
	restHeat    = "heat"
)

const (
	restBatteryAfter = 30 * time.Second // on battery this long: a loose plug or a change of socket is no reason to stop
	restHotAfter     = time.Minute      // hot this long
	restCoolFor      = 3 * time.Minute  // cool this long before it works again, or it would be hot at once
	restBlindFor     = 5 * time.Minute  // failed readings change nothing for this long
)

type restState struct {
	mu     sync.Mutex
	off    bool // the owner lets this laptop work on battery and when hot
	read   func() platform.Power
	readAt time.Time
	power  platform.Power

	seen      bool      // a reading has come in
	blind     time.Time // since when readings fail
	batSince  time.Time
	hot       bool
	hotSince  time.Time
	coolSince time.Time
	okBattery bool // told to work on battery, until it is plugged in; kept in <data>/battery-ok
	okHeat    bool // told to work although hot, until it has cooled
	why       string
}

// step takes a reading and says why the node rests now ("" = it does not). r.mu must be held.
func (r *restState) step(p platform.Power, now time.Time) string {
	if p.Unknown { // no sign that it was plugged in: a bypass must not end for it
		if r.blind.IsZero() {
			r.blind = now
		}
		if now.Sub(r.blind) < restBlindFor {
			return r.decide(now)
		}
	} else {
		r.blind = time.Time{}
	}
	first := !r.seen
	r.seen, r.power = true, p
	switch {
	case !p.Laptop || !p.OnBattery:
		r.batSince, r.okBattery = time.Time{}, false
	case r.batSince.IsZero():
		r.batSince = now
		if first { // it started on battery: nothing to wait for
			r.batSince = now.Add(-restBatteryAfter)
		}
	}
	switch {
	case !p.Laptop:
		r.hot, r.okHeat, r.hotSince = false, false, time.Time{}
	case p.Hot:
		r.coolSince = time.Time{}
		if r.hotSince.IsZero() {
			r.hotSince = now
		}
		r.hot = r.hot || now.Sub(r.hotSince) >= restHotAfter
	default:
		r.hotSince = time.Time{}
		if r.hot && r.coolSince.IsZero() {
			r.coolSince = now
		}
		if r.hot && now.Sub(r.coolSince) >= restCoolFor {
			r.hot, r.okHeat, r.coolSince = false, false, time.Time{}
		}
	}
	return r.decide(now)
}

// decide sets why from what is known. r.mu must be held.
func (r *restState) decide(now time.Time) string {
	r.why = ""
	switch {
	case r.off:
	case !r.batSince.IsZero() && now.Sub(r.batSince) >= restBatteryAfter && !r.okBattery:
		r.why = restBattery
	case r.hot && !r.okHeat:
		r.why = restHeat
	}
	return r.why
}

// restWhy is why the node rests now, "" when it does not.
func (n *Node) restWhy() string {
	n.rest.mu.Lock()
	defer n.rest.mu.Unlock()
	return n.rest.why
}

// restObserve reads the battery and the heat, when it is time to. It is called for every heartbeat.
func (n *Node) restObserve(now time.Time) {
	r := &n.rest
	r.mu.Lock()
	if n.local || !r.readAt.IsZero() && now.Sub(r.readAt) < platform.PowerEvery {
		r.mu.Unlock()
		return
	}
	r.readAt = now
	read := r.read
	r.mu.Unlock()
	if read == nil {
		read = platform.ReadPower
	}
	p := read() // starts a program on a Mac: no lock is held

	n.restChange(func() { r.step(p, now) }, "")
}

// restSet applies the owner's setting. Called with n.mu held, so it only touches the rest state.
func (n *Node) restSet(workOnBattery bool) {
	r := &n.rest
	r.mu.Lock()
	was := r.why
	r.off = workOnBattery
	why := r.decide(time.Now())
	r.mu.Unlock()
	if was != why {
		go n.restSay(why, "by its setting")
	}
}

// restBypass lets the node work although it is on battery or hot, until that ends. It does nothing on a node that does
// not rest.
func (n *Node) restBypass() {
	n.restChange(func() {
		r := &n.rest
		now := time.Now()
		for r.why != "" { // on battery and hot: both
			if r.why == restBattery {
				r.okBattery = true
			} else {
				r.okHeat = true
			}
			r.decide(now)
		}
	}, "by its user")
}

// restChange runs one change of the rest state and keeps the bypass in its file.
func (n *Node) restChange(change func(), how string) {
	r := &n.rest
	n.pauseMu.Lock() // the file must end as the state does
	r.mu.Lock()
	was, ok := r.why, r.okBattery
	change()
	why, okNow := r.why, r.okBattery
	r.mu.Unlock()
	if ok != okNow {
		n.keepBatteryOK(okNow)
	}
	n.pauseMu.Unlock()
	if was != why {
		go n.restSay(why, how) // also called while a heartbeat is built
	}
}

// restSay tells the log and the controller that the node began or stopped resting.
func (n *Node) restSay(why, how string) {
	switch why {
	case restBattery:
		log.Printf("this laptop runs on its battery: it finishes its work and takes no new work until it is plugged in")
	case restHeat:
		log.Printf("this laptop is very hot: it finishes its work and takes no new work until it has cooled")
	default:
		if how == "" {
			how = "it is plugged in, or has cooled"
		}
		log.Printf("this laptop takes new work again: %s", how)
	}
	n.pushHeartbeat()
	n.resendHello()
}

func (n *Node) batteryOKPath() string { return filepath.Join(n.dataDir, "battery-ok") }

// keepBatteryOK remembers the bypass, so that an update or a restart of Outpost does not end it.
func (n *Node) keepBatteryOK(ok bool) {
	if n.dataDir == "" {
		return
	}
	if !ok {
		_ = os.Remove(n.batteryOKPath())
		return
	}
	_ = writeFileAtomic(n.batteryOKPath(), []byte(strconv.FormatInt(time.Now().Unix(), 10)), 0o600)
}

// loadRest reads the bypass back at start-up. One from before the machine last started is over: nobody saw whether it
// was plugged in since.
func (n *Node) loadRest() {
	b, err := os.ReadFile(n.batteryOKPath())
	if err != nil {
		return
	}
	at, err := strconv.ParseInt(string(b), 10, 64)
	age := time.Since(time.Unix(at, 0))
	if err != nil || age < 0 || age > platform.MachineUptime() {
		_ = os.Remove(n.batteryOKPath())
		return
	}
	n.rest.mu.Lock()
	n.rest.okBattery = true
	n.rest.mu.Unlock()
}

// restReport is the battery for the heartbeat; nil on a machine that is no laptop.
func (n *Node) restReport() *LaptopInfo {
	r := &n.rest
	r.mu.Lock()
	defer r.mu.Unlock()
	if !r.power.Laptop {
		return nil
	}
	return &LaptopInfo{Percent: r.power.Percent, OnBattery: r.power.OnBattery, Hot: r.hot,
		Bypass: !r.off && (r.okBattery || r.okHeat)}
}
