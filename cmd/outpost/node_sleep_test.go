package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestSleepBusy(t *testing.T) {
	for want, hb := range map[string]Heartbeat{
		"":           {LoadedModel: "m", InferenceRdy: true, IdleUnloaded: true, CPUPct: 3},
		"job":        {RunningJobs: []string{"j"}},
		"files":      {Workspaces: 1},
		"answering":  {LoadedModel: "m", InferenceRdy: true, InferenceBusy: 1},
		"GPU":        {LoadedModel: "m", GPUYielding: true},
		"loading":    {LoadedModel: "m"},
		"lending":    {RPCEndpoint: "192.0.2.17:50052"},
		"picture":    {ImageServer: true},
		"CPU is at ": {CPUPct: 55},
	} {
		got := sleepBusy(&hb)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("want %q, got %q", want, got)
		}
	}
	if sleepBusy(&Heartbeat{LoadedModel: "m", InferenceRdy: true}) != "" {
		t.Error("a loaded, idle model must not keep the machine awake (it is unloaded before the suspend)")
	}
}

func TestLogindSleepCheck(t *testing.T) {
	for out, want := range map[string]string{
		"b true\ns \"\"\n": "",
		"b true\ns \"handle-power-key:handle-lid-switch\"\n": "",
		"b false\ns \"\"\n":                   "someone",
		"b true\ns \"shutdown:sleep:idle\"\n": "inhibitor",
		"b true\n":                            "could not tell",
		"":                                    "could not tell",
		"b maybe\ns \"\"\n":                   "could not tell",
		"b true\nb false\n":                   "could not tell",
	} {
		got := logindSleepCheck(out)
		if (want == "") != (got == "") || !strings.Contains(got, want) {
			t.Errorf("%q: got %q, want %q", out, got, want)
		}
	}
}

func TestControllerIsLocal(t *testing.T) {
	for u, want := range map[string]bool{"https://127.0.0.1:8443": true, "https://[::1]:8443": true, "https://localhost:8443": true,
		"https://192.0.2.10:8443": false, "": false, "::bad": false} {
		if got := controllerIsLocal(u); got != want {
			t.Errorf("%q: %v", u, got)
		}
	}
}

// sleepNode is a node connected to a test server that records what the node
// sends and when it closes; the system calls are stubbed.
type sleepRig struct {
	n      *Node
	mu     sync.Mutex
	types  []string
	closed chan struct{}
}

func (r *sleepRig) count(typ string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	k := 0
	for _, x := range r.types {
		if x == typ {
			k++
		}
	}
	return k
}

func newSleepRig(t *testing.T) *sleepRig {
	t.Helper()
	r := &sleepRig{closed: make(chan struct{})}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		ws, err := websocket.Accept(w, req, nil)
		if err != nil {
			return
		}
		defer close(r.closed)
		for {
			_, b, err := ws.Read(context.Background())
			if err != nil {
				return
			}
			var env Envelope
			if json.Unmarshal(b, &env) == nil {
				r.mu.Lock()
				r.types = append(r.types, env.Type)
				r.mu.Unlock()
			}
		}
	}))
	t.Cleanup(srv.Close)
	conn, _, err := websocket.Dial(context.Background(), "ws"+strings.TrimPrefix(srv.URL, "http"), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { conn.CloseNow() })
	go func() { // the node's read loop, so a close handshake can finish
		for {
			if _, _, err := conn.Read(context.Background()); err != nil {
				return
			}
		}
	}()
	n := &Node{dataDir: t.TempDir(), hbSeconds: 10, jobs: map[string]context.CancelFunc{}, wsLastUsed: map[string]time.Time{}, stats: newStatSampler(), conn: conn}
	n.llama = newLlamaMgr(n)
	n.rpc = newRPCMgr(n)
	n.cfg.Controller = "https://192.0.2.10:8443"
	r.n = n

	setSleepSys(t, func(s *sleepSys) {
		s.support = func() (bool, string) { return true, "" }
		s.check = func() string { return "" }
		s.suspend = func() error { return nil }
		s.since = func(time.Time) time.Duration { return time.Hour }
		s.busyCPU, s.poll, s.settle = 1000, time.Millisecond, 50*time.Millisecond
	})
	return r
}

// setSleepSys changes the system calls and timings for this test.
func setSleepSys(t *testing.T, change func(*sleepSys)) {
	t.Helper()
	sleepSysMu.Lock()
	old := sleepSysNow
	change(&sleepSysNow)
	sleepSysMu.Unlock()
	t.Cleanup(func() { sleepSysMu.Lock(); sleepSysNow = old; sleepSysMu.Unlock() })
}

func waitSleep(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for i := 0; i < 400; i++ {
		if ok() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s", what)
}

// The node asks only after the whole wait has passed with nothing happening,
// never with the setting off, and not while someone uses the machine.
func TestSleepObserve(t *testing.T) {
	r := newSleepRig(t)
	n := r.n
	idle := &Heartbeat{}
	if n.sleepObserve(idle, time.Now().Add(time.Hour)) {
		t.Fatal("due with the setting off (the default)")
	}
	n.sleepSet(10 * time.Minute)
	t0 := time.Now().Add(-3 * time.Hour) // the test's clock runs in the past, so real "now" stamps are always later
	n.sleep.mu.Lock()
	n.sleep.idleSince = t0
	n.sleep.mu.Unlock()
	if n.sleepObserve(idle, t0.Add(9*time.Minute)) ||
		n.sleepObserve(&Heartbeat{RunningJobs: []string{"j"}}, t0.Add(9*time.Minute+30*time.Second)) || // use: the wait starts again
		n.sleepObserve(idle, t0.Add(19*time.Minute)) {
		t.Fatal("due before the idle wait was over")
	}
	if !n.sleepObserve(idle, t0.Add(20*time.Minute)) {
		t.Fatal("not due after the whole wait")
	}
	if n.sleepObserve(idle, t0.Add(20*time.Minute+10*time.Second)) {
		t.Fatal("due again at once, before any answer")
	}
	n.sleepAsk()
	waitSleep(t, "the sleep request", func() bool { return r.count("node.sleep_request") == 1 })
	n.sleepRefused("a call is holding it")
	if n.sleepObserve(idle, time.Now().Add(sleepAskRefused-time.Second)) {
		t.Fatal("due right after a refusal")
	}
	if !n.sleepObserve(idle, time.Now().Add(sleepAskRefused+time.Second)) {
		t.Fatal("never asks again after a refusal")
	}

	// Someone at the keyboard: no request, and the wait starts again.
	setSleepSys(t, func(s *sleepSys) { s.check = func() string { return "someone is using the machine" } })
	n.sleepAsk()
	time.Sleep(30 * time.Millisecond)
	if k := r.count("node.sleep_request"); k != 1 {
		t.Fatalf("asked to sleep while someone uses the machine")
	}
	n.sleep.mu.Lock()
	why, since := n.sleep.why, n.sleep.idleSince
	n.sleep.mu.Unlock()
	if !strings.Contains(why, "someone") || time.Since(since) > time.Minute {
		t.Fatalf("idle clock not reset: %q", why)
	}

	// A message from the controller counts as use; a settings push does not.
	n.sleep.mu.Lock()
	n.sleep.idleSince = t0
	n.sleep.mu.Unlock()
	n.sleepTouch("node.settings")
	n.sleep.mu.Lock()
	old := n.sleep.idleSince.Equal(t0)
	n.sleep.mu.Unlock()
	n.sleepTouch("model.load")
	n.sleep.mu.Lock()
	fresh := time.Since(n.sleep.idleSince) < time.Minute
	n.sleep.mu.Unlock()
	if !old || !fresh {
		t.Fatalf("touch: settings kept the clock %v, a load reset it %v", old, fresh)
	}
}

func TestSleepNotCapable(t *testing.T) {
	r := newSleepRig(t)
	setSleepSys(t, func(s *sleepSys) { s.support = func() (bool, string) { return false, "Wake-on-LAN is off" } })
	if ok, why := r.n.sleepHello(); ok || !strings.Contains(why, "Wake-on-LAN") {
		t.Fatalf("hello: %v %q", ok, why)
	}
	r.n.sleepSet(5 * time.Minute)
	if !r.n.sleepObserve(&Heartbeat{}, time.Now().Add(time.Hour)) {
		t.Fatal("setup: not due")
	}
	r.n.sleepAsk()
	time.Sleep(30 * time.Millisecond)
	if r.count("node.sleep_request") != 0 {
		t.Fatal("a machine that cannot be woken asked to sleep")
	}
	setSleepSys(t, func(s *sleepSys) { s.support = func() (bool, string) { return true, "" } })
	r.n.cfg.Controller = "https://127.0.0.1:8443"
	if ok, why := r.n.sleepHello(); ok || !strings.Contains(why, "controller") {
		t.Fatalf("controller on this machine: %v %q", ok, why)
	}
	r.n.cfg.Controller = "https://192.0.2.10:8443"
	r.n.local = true
	r.n.sleepSet(5 * time.Minute)
	r.n.sleep.mu.Lock()
	after := r.n.sleep.after
	r.n.sleep.mu.Unlock()
	if after != 0 {
		t.Fatal("the built-in node took the sleep setting")
	}
}

// asked puts the node where it is when the controller's yes arrives: idle, and
// it has asked.
func asked(n *Node) {
	n.sleep.mu.Lock()
	n.sleep.askedAt = time.Now()
	n.sleep.mu.Unlock()
}

// The controller agreed, but it had sent this node something a moment before
// (an install, a recheck): that reset the idle clock after the request, so the
// machine stays awake and the connection is closed for a fresh start. The same
// for a yes nobody asked for and for a setting turned off meanwhile.
func TestSleepCancelledByLateMessage(t *testing.T) {
	for name, late := range map[string]func(n *Node){
		"late message": func(n *Node) { asked(n); time.Sleep(2 * time.Millisecond); n.sleepTouch("toolchain.install") },
		"never asked":  func(n *Node) {},
		"turned off":   func(n *Node) { asked(n); n.sleepSet(0) },
	} {
		r := newSleepRig(t)
		n := r.n
		n.sleepSet(5 * time.Minute)
		setSleepSys(t, func(s *sleepSys) { s.suspend = func() error { t.Errorf("%s: suspended", name); return nil } })
		late(n)
		n.goToSleep()
		select {
		case <-r.closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: connection left open, so the controller would keep the node as asleep", name)
		}
		if _, note := n.sleepHello(); note != "" {
			t.Fatalf("%s: a cancelled sleep is not a failure: %q", name, note)
		}
	}
	// Messages that go to every node at once are not use.
	r := newSleepRig(t)
	n := r.n
	n.sleepSet(5 * time.Minute)
	asked(n)
	time.Sleep(2 * time.Millisecond)
	n.sleepTouch("node.settings")
	n.sleepTouch("node.sleep_ok")
	if why := n.sleep.usedSinceAsk(); why != "" {
		t.Fatalf("a settings push cancelled the sleep: %q", why)
	}
}

// After the controller's yes: the connection is closed before the suspend, the
// connect loop waits until the machine is awake, and the idle wait starts over.
func TestGoToSleep(t *testing.T) {
	r := newSleepRig(t)
	n := r.n
	n.sleepSet(5 * time.Minute)
	release := make(chan struct{})
	suspended := make(chan struct{})
	suspend := func() error {
		select {
		case <-r.closed:
		case <-time.After(5 * time.Second):
			t.Error("suspended with the controller connection still open")
		}
		close(suspended)
		<-release
		return nil
	}
	setSleepSys(t, func(s *sleepSys) { s.suspend = suspend })
	asked(n)
	go n.goToSleep()
	waitChan(t, suspended, "the machine to be suspended")
	waited := make(chan struct{})
	go func() { n.sleepWait(); close(waited) }()
	select {
	case <-waited:
		t.Fatal("the connect loop did not wait for the machine to wake")
	case <-time.After(50 * time.Millisecond):
	}
	n.goToSleep() // a second yes while asleep: ignored
	close(release)
	select {
	case <-waited:
	case <-time.After(5 * time.Second):
		t.Fatal("sleepWait never returned")
	}
	n.sleep.mu.Lock()
	defer n.sleep.mu.Unlock()
	if n.sleep.sleeping || n.sleep.note != "" || !n.sleep.holdUntil.IsZero() || time.Since(n.sleep.idleSince) > time.Minute {
		t.Fatalf("state after waking: %+v", struct {
			sleeping bool
			note     string
		}{n.sleep.sleeping, n.sleep.note})
	}
}

// A suspend that fails, or is accepted but never happens, is reported and not
// tried again for an hour; the node connects again either way.
func TestGoToSleepFails(t *testing.T) {
	for name, set := range map[string]func(*sleepSys){
		"systemctl": func(s *sleepSys) { s.suspend = func() error { return errors.New("systemctl suspend: Access denied") } },
		"stayed":    func(s *sleepSys) { s.since = func(time.Time) time.Duration { return 0 } },
	} {
		r := newSleepRig(t)
		n := r.n
		n.sleepSet(5 * time.Minute)
		setSleepSys(t, set)
		asked(n)
		n.goToSleep()
		select {
		case <-r.closed:
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: connection left open, so the controller would keep the node as asleep", name)
		}
		ok, note := n.sleepHello()
		if !ok || !strings.Contains(note, "Could not sleep") {
			t.Fatalf("%s: hello %v %q", name, ok, note)
		}
		if n.sleepObserve(&Heartbeat{}, time.Now().Add(sleepFailHold-time.Minute)) {
			t.Fatalf("%s: tried again inside the hold", name)
		}
		if !n.sleepObserve(&Heartbeat{}, time.Now().Add(sleepFailHold+time.Minute)) {
			t.Fatalf("%s: never tries again after the hold", name)
		}
	}
}

// Something started between the request and the yes: no suspend, and the
// connection is closed so the controller sees the node awake again.
func TestGoToSleepChangedMind(t *testing.T) {
	r := newSleepRig(t)
	n := r.n
	n.sleepSet(5 * time.Minute)
	setSleepSys(t, func(s *sleepSys) { s.suspend = func() error { t.Error("suspended a busy machine"); return nil } })
	n.mu.Lock()
	n.jobs["j"] = func() {}
	n.mu.Unlock()
	asked(n)
	n.goToSleep()
	select {
	case <-r.closed:
	case <-time.After(5 * time.Second):
		t.Fatal("connection left open")
	}
	if _, note := n.sleepHello(); note != "" {
		t.Fatalf("a changed mind is not a failure: %q", note)
	}
}
