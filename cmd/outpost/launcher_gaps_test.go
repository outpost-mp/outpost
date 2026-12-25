package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// When the new program cannot be put in place, the old one is back under its name, the service starts it, and the
// half-finished file is gone. Windows is the only system this runs on; here only its steps are checked.
func TestFailedLauncherSwapIsUndone(t *testing.T) {
	boom := errors.New("boom")
	rig := func() *swapRig {
		r := newSwapRig(t)
		n := 0
		r.prepare = func(string) error {
			if n++; n > 1 { // the copy that becomes outpost.exe
				return boom
			}
			return nil
		}
		return r
	}
	r := rig()
	if replaced, err := r.run(); replaced || !errors.Is(err, boom) {
		t.Fatalf("replaced %v, %v", replaced, err)
	}
	if b, _ := os.ReadFile(r.exe); string(b) != oldProgram || r.service != r.exe {
		t.Errorf("outpost.exe holds %q and the service starts %s", b, filepath.Base(r.service))
	}
	if _, err := os.Stat(r.newExe()); err == nil {
		t.Error("the new copy stayed although nothing starts it")
	}
	// It cannot be undone either: the service keeps the new copy, which must stay.
	r = rig()
	renames := 0
	r.rename = func(from, to string) error {
		if renames++; renames > 1 {
			return boom
		}
		return os.Rename(from, to)
	}
	if replaced, err := r.run(); replaced || err == nil {
		t.Fatalf("replaced %v, %v", replaced, err)
	}
	if r.service != r.newExe() {
		t.Errorf("the service starts %s", filepath.Base(r.service))
	}
	r.bootable(t, "after a swap that could not be undone")
	// The service cannot be set back: again the new copy is all there is.
	r = rig()
	sets := 0
	r.setServicePath = func(p string) error {
		if sets++; sets > 1 {
			return boom
		}
		r.service = p
		return nil
	}
	if _, err := r.run(); err == nil {
		t.Fatal("no error")
	}
	r.bootable(t, "after the service could not be set back")
}
