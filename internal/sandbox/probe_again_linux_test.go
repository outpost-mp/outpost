//go:build linux

package sandbox

import (
	"testing"
	"time"
)

// A probe that was ended at its time limit says that the machine was busy, not what it can do. Its answer used to be
// kept until the node restarted: no network namespace, no private file tree, no network lock for model programs.

func freshProbes(t *testing.T) {
	t.Helper()
	capsMu.Lock()
	oc, od, on := capsVal, capsDone, capsNext
	capsVal, capsDone, capsNext = sandboxCaps{}, false, time.Time{}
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
