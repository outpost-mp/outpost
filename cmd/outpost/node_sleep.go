package main

// Sleep when idle, node side. With the setting on (the controller sends the
// wait in NodeSettings.SleepAfterS; 0 = off, the default) the node suspends
// its machine after it has been idle that long, and the controller wakes it
// with Wake-on-LAN when it is needed (sleep.go).
//
// The node never sleeps on its own word alone:
//  1. it must be idle by its own measure (sleepBusy) for the whole wait;
//  2. nobody may be using the machine, and it must be wakeable (sleepBlocked);
//  3. the controller must agree (node.sleep_request -> node.sleep_ok), which
//     also stops it sending work here.
//
// Before suspending, the model is unloaded the way idle unload does it (it
// loads again on the next request), so nothing depends on a GPU driver
// bringing a loaded model back intact.

import (
	"context"
	"fmt"
	"log"
	"net"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"
)

const (
	sleepAskAgain   = time.Minute      // after a request that got no answer
	sleepAskRefused = 5 * time.Minute  // after the controller said no
	sleepFailHold   = time.Hour        // after the machine did not actually suspend
	sleepMinGap     = 10 * time.Second // a real suspend stops the clock for at least this long
)

// sleepSys holds the system calls and timings. Tests replace them through
// setSleepSys; the lock is there because nodes of other tests read them from
// their own goroutines at the same time.
type sleepSys struct {
	support func() (bool, string)         // can this machine suspend and be woken
	check   func() string                 // why it must not suspend right now
	suspend func() error                  // suspend it
	since   func(time.Time) time.Duration // how long it was suspended since then
	settle  time.Duration                 // how long to wait for the suspend to happen after asking for it
	poll    time.Duration
	busyCPU float64 // percent; at or above this something is using the machine
}

var (
	sleepSysMu  sync.RWMutex
	sleepSysNow = sleepSys{support: osSleepSupport, check: osSleepCheck, suspend: osSuspend, since: clockGap,
		settle: 2 * time.Minute, poll: time.Second, busyCPU: 20}
)

func getSleepSys() sleepSys {
	sleepSysMu.RLock()
	defer sleepSysMu.RUnlock()
	return sleepSysNow
}

type nodeSleep struct {
	mu        sync.Mutex
	after     time.Duration // 0 = off
	idleSince time.Time     // start of the current unbroken idle stretch
	why       string        // what last counted as use
	nextAsk   time.Time
	askedAt   time.Time     // when the node last decided to ask; use after this cancels the sleep (goToSleep)
	holdUntil time.Time     // no tries before this (a suspend that did not happen)
	note      string        // why the last try failed, for the Nodes page
	sleeping  bool          // from the controller's yes until the machine is awake again
	done      chan struct{} // closed when sleeping ends
}

// sleepSet applies the setting. A changed value starts a fresh wait and
// forgets an old failure.
func (n *Node) sleepSet(after time.Duration) {
	if n.local || after < 0 {
		after = 0
	}
	s := &n.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	if after == s.after && !s.idleSince.IsZero() {
		return
	}
	s.after, s.idleSince, s.why = after, time.Now(), "the setting changed"
	s.nextAsk, s.holdUntil, s.note = time.Time{}, time.Time{}, ""
}

// sleepTouch counts a message from the controller as use of the node.
func (n *Node) sleepTouch(msgType string) {
	switch msgType {
	case "node.settings", "cache.close", "node.repin", "node.sleep_ok", "node.sleep_no": // the first three go to every node at once; not a sign of use here
		return
	}
	s := &n.sleep
	s.mu.Lock()
	s.idleSince, s.why = time.Now(), "the controller sent "+msgType
	s.mu.Unlock()
}

// sleepBusy is what in a heartbeat counts as use ("" = idle).
func sleepBusy(hb *Heartbeat) string {
	switch {
	case len(hb.RunningJobs) > 0:
		return "a job is running"
	case hb.Workspaces > 0:
		return "a task has files here"
	case hb.InferenceBusy > 0:
		return "the model is answering"
	case hb.GPUYielding:
		return "another program is using the GPU"
	case hb.LoadedModel != "" && !hb.InferenceRdy && !hb.IdleUnloaded:
		return "a model is loading"
	case hb.RPCEndpoint != "":
		return "it is lending memory to a pool"
	case hb.ImageServer:
		return "the picture server is running"
	case hb.CPUPct >= getSleepSys().busyCPU:
		return fmt.Sprintf("the CPU is at %.0f%%", hb.CPUPct)
	}
	return ""
}

// sleepBusyLocal is use that no heartbeat field shows.
func (n *Node) sleepBusyLocal() string {
	n.mu.Lock()
	defer n.mu.Unlock()
	switch {
	case n.updating:
		return "an update is being installed"
	case len(n.busyModels) > 0:
		return "a model is being copied or loaded"
	}
	return ""
}

// sleepObserve is called with every heartbeat sent: it resets the idle clock
// on use and reports whether the node has now been idle long enough to ask
// (sleepAsk).
func (n *Node) sleepObserve(hb *Heartbeat, now time.Time) bool {
	why := sleepBusy(hb)
	if why == "" {
		why = n.sleepBusyLocal()
	}
	if why == "" && n.vllm.running() {
		why = "it is serving a vLLM model" // vLLM does not survive a suspend and takes minutes to start
	}
	if why == "" && n.vllm != nil && n.vllm.installing.Load() {
		why = "vLLM is being installed" // a long download, which a suspend would cut off
	}
	used := n.llama.usedAt()
	s := &n.sleep
	s.mu.Lock()
	switch {
	case why != "" || s.idleSince.IsZero():
		s.idleSince, s.why = now, why
	case used.After(s.idleSince): // a request served between two heartbeats
		s.idleSince, s.why = used, "the model was used"
	}
	due := s.after > 0 && !s.sleeping && now.Sub(s.idleSince) >= s.after && now.After(s.holdUntil) && now.After(s.nextAsk)
	if due {
		s.nextAsk, s.askedAt = now.Add(sleepAskAgain), now
	}
	s.mu.Unlock()
	return due
}

// sleepAsk makes the slower checks and, if they pass, asks the controller.
func (n *Node) sleepAsk() {
	s := &n.sleep
	if why := n.sleepBlocked(); why != "" {
		s.mu.Lock()
		s.idleSince, s.why = time.Now(), why
		s.mu.Unlock()
		return
	}
	s.mu.Lock()
	idle := time.Since(s.idleSince)
	s.mu.Unlock()
	log.Printf("idle for %s; asking the controller whether this machine may sleep", formatIdleDuration(idle.Round(time.Minute)))
	_ = n.send("node.sleep_request", struct{}{})
}

// sleepBlocked is why the machine must not sleep although the node is idle:
// it could not be woken, or someone is using it ("" = nothing).
func (n *Node) sleepBlocked() string {
	if ok, why := n.sleepCapable(); !ok {
		return why
	}
	return getSleepSys().check()
}

// sleepCapable reports whether this machine can sleep and be woken at all.
func (n *Node) sleepCapable() (bool, string) {
	if n.local {
		return false, ""
	}
	if ok, why := getSleepSys().support(); !ok {
		return false, why
	}
	if controllerIsLocal(n.config().Controller) {
		return false, "the controller runs on this machine"
	}
	return true, ""
}

// sleepHello is what the Hello says: whether the node can sleep, and why not
// or why the last try failed.
func (n *Node) sleepHello() (bool, string) {
	ok, why := n.sleepCapable()
	if !ok {
		return false, why
	}
	s := &n.sleep
	s.mu.Lock()
	defer s.mu.Unlock()
	return true, s.note
}

// sleepRefused: the controller said not now. The idle clock keeps running and
// the node asks again later.
func (n *Node) sleepRefused(reason string) {
	s := &n.sleep
	s.mu.Lock()
	s.nextAsk = time.Now().Add(sleepAskRefused)
	s.mu.Unlock()
	log.Printf("the controller keeps this machine awake: %s", reason)
}

// sleepWait blocks while the machine is suspending or asleep, so the connect
// loop does not dial the controller in the seconds before the suspend.
func (n *Node) sleepWait() {
	s := &n.sleep
	s.mu.Lock()
	done, sleeping := s.done, s.sleeping
	s.mu.Unlock()
	if sleeping && done != nil {
		<-done
	}
}

// closeForSleep closes the controller connection; the connect loop then waits
// in sleepWait until goToSleep is finished.
func (n *Node) closeForSleep() {
	n.connMu.Lock()
	conn := n.conn
	n.connMu.Unlock()
	if conn != nil {
		_ = conn.Close(websocket.StatusNormalClosure, "sleeping")
	}
}

// goToSleep runs after the controller's yes. From that moment the controller
// treats this node as asleep and sends it nothing, so every way out of here
// ends with the connection closed: the node then connects afresh and the
// controller sees it awake.
func (n *Node) goToSleep() {
	s := &n.sleep
	s.mu.Lock()
	if s.sleeping {
		s.mu.Unlock()
		return
	}
	s.sleeping, s.done = true, make(chan struct{})
	done := s.done
	s.mu.Unlock()
	note, hold := "", time.Time{}
	defer func() {
		s.mu.Lock()
		s.sleeping, s.idleSince, s.why = false, time.Now(), "the machine just woke"
		s.note, s.holdUntil = note, hold
		s.mu.Unlock()
		close(done)
	}()
	defer n.closeForSleep()

	n.waitStopped() // a model unloaded for idleness a moment ago can still be saving its chat caches

	// One last look: something may have started here since the request. The
	// controller's yes only covers what it knew when it answered; a message it
	// sent just before (an install, a recheck, a copy) reset the idle clock here
	// and may not show in the heartbeat yet.
	hb := n.buildHeartbeat()
	why := s.usedSinceAsk()
	if why == "" {
		why = sleepBusy(&hb)
	}
	if why == "" {
		why = n.sleepBusyLocal()
	}
	if why == "" {
		why = n.sleepBlocked()
	}
	if why != "" {
		log.Printf("not going to sleep after all: %s", why)
		return
	}
	if _, err := n.llama.unloadNow("the machine is going to sleep"); err != nil && err != errUnloadNothing {
		log.Printf("not going to sleep after all: %v", explainErr(err))
		return
	}
	n.pushHeartbeat() // the controller keeps this one: it shows the model as unloaded and ready to load back
	log.Printf("going to sleep; the controller wakes this machine with Wake-on-LAN when it is needed")
	n.closeForSleep()

	sys := getSleepSys()
	start := time.Now()
	err := sys.suspend()
	slept := sys.since(start) // the call may return only after the machine is awake again
	for err == nil && slept < sleepMinGap && time.Since(start) < sys.settle {
		time.Sleep(sys.poll)
		slept = sys.since(start)
	}
	switch {
	case err != nil:
		note = "Could not sleep: " + err.Error()
	case slept < sleepMinGap:
		note = "Could not sleep: the system accepted the request but the machine stayed awake."
	default:
		log.Printf("awake again after about %s asleep", slept.Round(time.Second))
		return
	}
	hold = time.Now().Add(sleepFailHold)
	log.Printf("%s Not trying again for %s.", note, formatIdleDuration(sleepFailHold))
}

// usedSinceAsk is why a sleep the controller agreed to must not happen: the
// node was used (or the setting changed) after it decided to ask, or it never
// asked at all ("" = nothing).
func (s *nodeSleep) usedSinceAsk() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case s.after == 0:
		return "sleep when idle is off"
	case s.askedAt.IsZero():
		return "this node did not ask to sleep"
	case s.idleSince.After(s.askedAt):
		return firstNonEmpty(s.why, "the node was used after it asked")
	}
	return ""
}

// logindSleepCheck reads busctl's answer for the logind manager's IdleHint and
// BlockInhibited properties, one per line: `b true` and `s "shutdown:sleep"`.
// Anything it cannot read means "do not sleep".
func logindSleepCheck(out string) string {
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 {
		return "could not tell whether someone is using the machine"
	}
	idle, block := strings.TrimSpace(lines[0]), strings.TrimSpace(lines[1])
	if !strings.HasPrefix(block, "s ") {
		return "could not tell whether a program is holding the machine awake"
	}
	for _, what := range strings.Split(strings.Trim(strings.TrimPrefix(block, "s "), `"`), ":") {
		if what == "sleep" {
			return "a program is holding the machine awake (a sleep inhibitor)"
		}
	}
	switch idle {
	case "b true":
		return ""
	case "b false":
		return "someone is using the machine"
	}
	return "could not tell whether someone is using the machine"
}

// clockGap is how long the machine was suspended since start (a time.Now()
// value): the wall clock keeps counting through a suspend and Go's monotonic
// clock does not, so the difference is the time asleep.
func clockGap(start time.Time) time.Duration {
	now := time.Now()
	return now.Round(0).Sub(start.Round(0)) - now.Sub(start)
}

// usedAt is when the model last served a request.
func (l *llamaMgr) usedAt() time.Time {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.lastUsed
}

// controllerIsLocal reports whether the controller's address is this machine:
// suspending it would take the controller down with it.
func controllerIsLocal(controller string) bool {
	u, err := url.Parse(controller)
	if err != nil || u.Hostname() == "" {
		return false
	}
	host := u.Hostname()
	var ips []net.IP
	if ip := net.ParseIP(host); ip != nil {
		ips = []net.IP{ip}
	} else {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		addrs, _ := net.DefaultResolver.LookupIPAddr(ctx, host)
		for _, a := range addrs {
			ips = append(ips, a.IP)
		}
	}
	own, _ := net.InterfaceAddrs()
	for _, ip := range ips {
		if ip.IsLoopback() {
			return true
		}
		for _, a := range own {
			if ipn, ok := a.(*net.IPNet); ok && ipn.IP.Equal(ip) {
				return true
			}
		}
	}
	return strings.EqualFold(host, "localhost")
}
