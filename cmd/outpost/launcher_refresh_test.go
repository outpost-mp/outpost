package main

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestLauncherGenerationIsInTheProgram(t *testing.T) {
	if launcherGeneration() < 1 {
		t.Errorf("launcherInfo %q holds no number", launcherInfo)
	}
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	if g, err := launcherGenerationOf(self); err != nil || g != launcherGeneration() {
		t.Errorf("this program's generation reads as %d (%v): the marker is not in the binary", g, err)
	}
}

type swapRig struct {
	launcherSwap
	service string
}

const oldProgram, newProgram = "old program", "new program OUTPOST_LAUNCHER|2|"

func newSwapRig(t *testing.T) *swapRig {
	dir := t.TempDir()
	r := &swapRig{}
	r.exe, r.self = filepath.Join(dir, "outpost.exe"), filepath.Join(dir, "agent.exe")
	r.service = r.exe
	r.servicePath = func() (string, error) { return r.service, nil }
	r.setServicePath = func(p string) error { r.service = p; return nil }
	r.prepare = func(string) error { return nil }
	r.rename = os.Rename
	for p, s := range map[string]string{r.exe: oldProgram, r.self: newProgram} {
		if err := os.WriteFile(p, []byte(s), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return r
}

// bootable: the program the service would start now is there and whole.
func (r *swapRig) bootable(t *testing.T, when string) {
	t.Helper()
	b, err := os.ReadFile(r.service)
	if err != nil || (string(b) != oldProgram && string(b) != newProgram) {
		t.Errorf("%s: the service starts %s, which holds %q (%v)", when, filepath.Base(r.service), b, err)
	}
}

func (r *swapRig) finished(t *testing.T, when string) {
	t.Helper()
	b, _ := os.ReadFile(r.exe)
	left, _ := filepath.Glob(filepath.Join(filepath.Dir(r.exe), "outpost.*.exe"))
	if r.service != r.exe || string(b) != newProgram || len(left) != 0 {
		t.Errorf("%s: service %s, outpost.exe %q, left over %v", when, filepath.Base(r.service), b, left)
	}
}

func TestLauncherSwap(t *testing.T) {
	r := newSwapRig(t)
	if replaced, err := r.run(); err != nil || !replaced {
		t.Fatalf("replaced %v, err %v", replaced, err)
	}
	r.bootable(t, "after the swap")
	if replaced, err := r.run(); err != nil || replaced {
		t.Errorf("a second run: replaced %v, err %v", replaced, err)
	}
	r.finished(t, "after the next start")
}

// Power cut after every step, and then again during the repair.
func TestLauncherSwapCutOff(t *testing.T) {
	cut := func(r *swapRig, at int) {
		defer func() { _ = recover() }()
		r.done = func(n int) {
			if n == at {
				panic("power cut")
			}
		}
		_, _ = r.run()
	}
	for first := 1; first <= 5; first++ {
		for second := 0; second <= 5; second++ {
			when := fmt.Sprintf("cut after step %d, then %d", first, second)
			r := newSwapRig(t)
			cut(r, first)
			r.bootable(t, when)
			cut(r, second)
			r.bootable(t, when)
			r.done = nil
			for range 2 { // finish, then the clean-up at the start after that
				if _, err := r.run(); err != nil {
					t.Errorf("%s: %v", when, err)
				}
			}
			r.finished(t, when)
		}
	}
}

func TestLauncherSwapFailures(t *testing.T) {
	boom := errors.New("boom")
	for name, breakIt := range map[string]func(*swapRig){
		"the new file does not run":     func(r *swapRig) { r.prepare = func(string) error { return boom } },
		"the service cannot be changed": func(r *swapRig) { r.setServicePath = func(string) error { return boom } },
		"the service changes only once": func(r *swapRig) {
			n := 0
			r.setServicePath = func(p string) error {
				if n++; n > 1 {
					return boom
				}
				r.service = p
				return nil
			}
		},
		"the change is saved but reported as failed": func(r *swapRig) {
			r.setServicePath = func(p string) error { r.service = p; return boom }
		},
		"outpost.exe cannot be renamed": func(r *swapRig) { r.rename = func(string, string) error { return boom } },
		"nothing can be put at outpost.exe": func(r *swapRig) {
			n := 0
			r.prepare = func(string) error { // the first is outpost.new.exe, the second its copy
				if n++; n > 1 {
					return boom
				}
				return nil
			}
		},
	} {
		r := newSwapRig(t)
		breakIt(r)
		if _, err := r.run(); err == nil {
			t.Errorf("%s: no error", name)
		}
		r.bootable(t, name)
		// Next connection, with nothing in the way any more.
		r.prepare = func(string) error { return nil }
		r.setServicePath = func(p string) error { r.service = p; return nil }
		r.rename = os.Rename
		for range 2 {
			if _, err := r.run(); err != nil {
				t.Errorf("%s, next time: %v", name, err)
			}
		}
		r.finished(t, name)
	}
}

func TestLauncherSwapLeavesOthersAlone(t *testing.T) {
	r := newSwapRig(t)
	r.service = "" // the service's command is not one the installer writes
	if replaced, err := r.run(); err != nil || replaced {
		t.Errorf("replaced %v, err %v", replaced, err)
	}
	if b, _ := os.ReadFile(r.exe); string(b) != oldProgram {
		t.Errorf("outpost.exe was touched: %q", b)
	}
}

// A cut-off swap left outpost.new.exe, the service runs from it, and Windows will not let go of it.
func TestLauncherSwapMovesOldLeftoverAside(t *testing.T) {
	r := newSwapRig(t)
	left := r.newExe()
	if err := os.WriteFile(left, []byte("leftover"), 0o755); err != nil {
		t.Fatal(err)
	}
	var moved bool
	r.rename = func(from, to string) error { moved = moved || from == left; return os.Rename(from, to) }
	if replaced, err := r.run(); err != nil || !replaced || !moved {
		t.Errorf("replaced %v, err %v, leftover moved aside %v", replaced, err, moved)
	}
}

// The node must be started through its launcher also when the tray runs from the agent folder.
func TestNodeLauncher(t *testing.T) {
	root := t.TempDir()
	data := filepath.Join(root, "node")
	self := filepath.Join(data, "agent", "outpost-1.2.3.exe")
	if got := nodeLauncher(data, self); got != self {
		t.Errorf("without an installed program: %s", got)
	}
	exe := filepath.Join(root, "outpost.exe")
	if err := os.WriteFile(exe, nil, 0o755); err != nil {
		t.Fatal(err)
	}
	if got := nodeLauncher(data, self); got != exe {
		t.Errorf("got %s, want %s", got, exe)
	}
}

// A copy held earlier that cannot be removed (a tray runs from it) must not stop the next rollback.
func TestHeldNameWhenTheOldOneStays(t *testing.T) {
	agent := t.TempDir()
	stuck := filepath.Join(heldDir(agent), "outpost-2.0.0.exe")
	if err := os.MkdirAll(filepath.Join(stuck, "x"), 0o755); err != nil { // a folder with something in it: Remove fails
		t.Fatal(err)
	}
	if got := heldName(agent, filepath.Join(agent, "outpost-2.0.0.exe")); got == stuck {
		t.Error("the name that is still taken was chosen")
	}
	if got := heldName(agent, filepath.Join(agent, "outpost-3.0.0.exe")); got != filepath.Join(heldDir(agent), "outpost-3.0.0.exe") {
		t.Errorf("got %s", got)
	}
}

// Cut off without an outpost.exe, and the node was updated before it could go on: the new version finishes with a
// copy of itself (prepareLauncher accepts no other version).
func TestLauncherSwapGoesOnAsAnotherVersion(t *testing.T) {
	r := newSwapRig(t)
	func() {
		defer func() { recover() }()
		r.done = func(step int) {
			if step == 3 {
				panic("killed")
			}
		}
		r.run()
	}()
	r.done = nil
	r.bootable(t, "after the kill")
	const next = newProgram + " next version"
	if err := os.WriteFile(r.self, []byte(next), 0o755); err != nil {
		t.Fatal(err)
	}
	r.prepare = func(p string) error {
		if b, _ := os.ReadFile(p); string(b) != next {
			return fmt.Errorf("another version: %s", b)
		}
		return nil
	}
	for range 2 {
		if _, err := r.run(); err != nil {
			t.Fatal(err)
		}
	}
	if b, _ := os.ReadFile(r.exe); r.service != r.exe || string(b) != next {
		t.Errorf("service %s, outpost.exe %q", r.service, b)
	}
}
