//go:build linux

package sandbox

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

// A probe that was ended at its time limit says that the machine was busy, not what it can do. Its answer used to be
// kept until the node restarted: no network namespace, no private file tree, no network lock for model programs.

func freshProbes(t *testing.T) {
	t.Helper()
	capsMu.Lock()
	oc, od, on := capsVal, capsDone, capsNext
	capsVal, capsDone, capsNext = sandboxCaps{}, [2]bool{}, time.Time{}
	capsMu.Unlock()
	netLockMu.Lock()
	nd, nn, nok, nw := netLockDone, netLockNext, netLockOK, netLockWhy
	netLockDone, netLockNext, netLockOK, netLockWhy = false, time.Time{}, false, ""
	netLockMu.Unlock()
	op, onp := runProbe, runNetLockProbe
	t.Cleanup(func() {
		runProbe, runNetLockProbe = op, onp
		capsMu.Lock()
		capsVal, capsDone, capsNext = oc, od, on
		capsMu.Unlock()
		netLockMu.Lock()
		netLockDone, netLockNext, netLockOK, netLockWhy = nd, nn, nok, nw
		netLockMu.Unlock()
	})
}

func TestProbeEndedAtItsLimitIsAskedAgain(t *testing.T) {
	freshProbes(t)
	busy, asked := true, 0
	runProbe = func(arg string, ns uintptr) (bool, bool) {
		asked++
		if busy {
			return false, true
		}
		return true, false
	}
	if c := sandboxProbe(); c.UserNetNS || c.Root {
		t.Fatalf("a probe that timed out counted as a yes: %+v", c)
	}
	if sandboxProbe(); asked != 2 {
		t.Fatalf("asked again within the minute: %d probes, want 2", asked)
	}
	busy = false
	capsMu.Lock()
	capsNext = time.Now().Add(-time.Second) // the minute is over
	capsMu.Unlock()
	if c := sandboxProbe(); !c.UserNetNS || !c.Root {
		t.Fatalf("the machine was not asked again after a time limit: %+v", c)
	}
	sandboxProbe()
	if asked != 4 {
		t.Errorf("a real answer must be kept: %d probes, want 4", asked)
	}
}

func TestProbeThatSaysNoIsKept(t *testing.T) {
	freshProbes(t)
	asked := 0
	runProbe = func(arg string, ns uintptr) (bool, bool) { asked++; return false, false }
	sandboxProbe()
	sandboxProbe()
	if asked != 2 {
		t.Errorf("a machine that answered no was asked %d times, want 2 (once for each probe)", asked)
	}
}

func TestNetLockProbeEndedAtItsLimitIsAskedAgain(t *testing.T) {
	if landlockABI() < 4 || seccompArch == 0 || sysSocket == 0 {
		t.Skip("this kernel cannot lock the network at all")
	}
	freshProbes(t)
	runProbe = func(arg string, ns uintptr) (bool, bool) { return true, false }
	busy, asked := true, 0
	runNetLockProbe = func() (string, error, bool) {
		asked++
		if busy {
			return "", errNoBinary, true
		}
		return "", nil, false
	}
	if ok, why := NetLockAvailable(); ok || why == "" {
		t.Fatalf("ok=%v why=%q after a time limit", ok, why)
	}
	if NetLockAvailable(); asked != 1 {
		t.Fatalf("asked again within the minute: %d", asked)
	}
	busy = false
	netLockMu.Lock()
	netLockNext = time.Now().Add(-time.Second)
	netLockMu.Unlock()
	if ok, why := NetLockAvailable(); !ok || why != "" {
		t.Fatalf("not asked again after a time limit: ok=%v why=%q", ok, why)
	}
	if NetLockAvailable(); asked != 2 {
		t.Errorf("a real answer must be kept: asked %d times", asked)
	}
}

// Only the probe that got no answer is asked again: an answer the machine already gave must not be lost to a
// second busy moment.
func TestProbeAnsweredOnceIsNotAskedAgain(t *testing.T) {
	freshProbes(t)
	var asked []string
	rootBusy := true
	runProbe = func(arg string, ns uintptr) (bool, bool) {
		asked = append(asked, arg)
		if arg == "--probe" {
			return len(asked) == 1, len(asked) > 1 // yes the first time; busy if it were ever asked again
		}
		return !rootBusy, rootBusy
	}
	if c := sandboxProbe(); !c.UserNetNS || c.Root {
		t.Fatalf("first round: %+v", c)
	}
	rootBusy = false
	capsMu.Lock()
	capsNext = time.Now().Add(-time.Second)
	capsMu.Unlock()
	if c := sandboxProbe(); !c.UserNetNS || !c.Root {
		t.Fatalf("second round lost or missed an answer: %+v", c)
	}
	if len(asked) != 3 || asked[2] != "--probe-root" {
		t.Errorf("probes run: %v, want --probe, --probe-root, --probe-root", asked)
	}
}

func TestNoAnswerTellsBusyFromNo(t *testing.T) {
	bg := context.Background()
	gone, cancel := context.WithCancel(bg)
	cancel()
	killed := exec.Command("sh", "-c", "kill -9 $$").Run()
	short := exec.Command("sh", "-c", "exit 75").Run()
	refused := exec.Command("sh", "-c", "exit 1").Run()
	for _, tc := range []struct {
		name string
		ctx  context.Context
		err  error
		want bool
	}{
		{"worked", bg, nil, false},
		{"time limit", gone, errors.New("signal: killed"), true},
		{"no memory to start it", bg, &os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOMEM}, true},
		{"no process to start it", bg, &os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.EAGAIN}, true},
		{"no open files left to start it", bg, &os.PathError{Op: "open", Path: os.DevNull, Err: syscall.EMFILE}, true},
		{"no open files left on the machine", bg, os.NewSyscallError("pipe2", syscall.ENFILE), true},
		{"no namespace left", bg, &os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOSPC}, true},
		{"the helper ran short itself", bg, short, true},
		{"killed while it ran", bg, killed, true},
		{"the kernel said no", bg, refused, false},
		{"not allowed", bg, &os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.EPERM}, false},
	} {
		if got := noAnswer(tc.ctx, tc.err); got != tc.want {
			t.Errorf("%s: noAnswer = %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestNamespacesTurnedOffIsAnAnswer(t *testing.T) {
	was := namespacesOff
	defer func() { namespacesOff = was }()
	for _, off := range []bool{true, false} {
		namespacesOff = func() bool { return off }
		if noAnswer(context.Background(), &os.PathError{Op: "fork/exec", Path: "/x", Err: syscall.ENOSPC}) == off {
			t.Errorf("turned off %v: asked again %v", off, off)
		}
	}
}

func TestHidesSockets(t *testing.T) {
	for _, tc := range []struct {
		abi  int
		p    Policy
		want bool
	}{
		{3, Policy{Root: true}, false}, {3, Policy{Root: true, NetNS: true}, true}, {6, Policy{Root: true}, true},
		{6, Policy{}, false}, {6, Policy{NetNS: true}, false}, {9, Policy{}, true}, {0, Policy{}, false},
	} {
		if got := hidesSockets(tc.abi, &tc.p); got != tc.want {
			t.Errorf("Landlock %d, private tree %v, own network %v: %v", tc.abi, tc.p.Root, tc.p.NetNS, got)
		}
	}
}
