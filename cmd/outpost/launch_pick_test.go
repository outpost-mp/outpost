package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func pickerWith(t *testing.T, versions ...string) (*startPicker, func(v string) string) {
	t.Helper()
	agent := t.TempDir()
	at := func(v string) string { return filepath.Join(agent, agentBinaryName(v)) }
	for _, v := range versions {
		if err := os.WriteFile(at(v), []byte("x"), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	p := newStartPicker(agent)
	p.self = filepath.Join(agent, "installed.exe")
	return p, at
}

// UP-3: a newest copy that cannot be started is given up after three tries, and the node runs the next older
// one instead of trying the same file for ever.
func TestLauncherFallsBackToAnOlderCopy(t *testing.T) {
	p, at := pickerWith(t, "99.2.0", "99.1.0", "0.9.0")
	blocked := map[string]bool{at("99.2.0"): true}
	var started []string
	for len(started) < 5 {
		c, ok := p.next()
		if !ok {
			t.Fatal("nothing left to start")
		}
		started = append(started, c.path)
		if !blocked[c.path] {
			break
		}
		p.failed(c)
	}
	want := []string{at("99.2.0"), at("99.2.0"), at("99.2.0"), at("99.1.0")}
	if !slices.Equal(started, want) {
		t.Fatalf("started %v, want %v", started, want)
	}
	// The older version tells the controller, in the form a failed update trial uses.
	ver, msg, _ := strings.Cut(takeTrialFailed(p.agentDir), "\n")
	if ver != "99.2.0" || !strings.Contains(msg, "runs 99.1.0") || len(msg) > 300 {
		t.Errorf("note %q %q", ver, msg)
	}
	// It crashes later and is started again: same copy, reported once.
	if c, _ := p.next(); c.path != at("99.1.0") {
		t.Errorf("then %s", c.path)
	}
	if n := takeTrialFailed(p.agentDir); n != "" {
		t.Errorf("reported twice: %q", n)
	}
	// An update was installed or a restart asked for: the newest gets its chance again.
	p.reset()
	if c, _ := p.next(); c.path != at("99.2.0") {
		t.Errorf("after a reset %s", c.path)
	}
	if n := takeTrialFailed(p.agentDir); n != "" {
		t.Errorf("a normal start was reported: %q", n)
	}
}

func TestLauncherCandidates(t *testing.T) {
	names := func(p *startPicker) (out []string) {
		for _, c := range p.candidates() {
			out = append(out, filepath.Base(c.path))
		}
		return
	}
	bin := agentBinaryName
	check := func(what string, p *startPicker, want ...string) {
		t.Helper()
		if got := names(p); !slices.Equal(got, want) {
			t.Errorf("%s: %v, want %v", what, got, want)
		}
	}
	p, _ := pickerWith(t)
	check("no copies", p, "installed.exe")
	p, _ = pickerWith(t, "0.9.0", "99.1.0", Version)
	check("newest first, the launcher's own version in its place", p, bin("99.1.0"), bin(Version), "installed.exe", bin("0.9.0"))
	// Rolled back: a version newer than the pinned one is not started before every older one has failed.
	p, _ = pickerWith(t, "0.9.0", "0.8.0")
	if err := os.WriteFile(pinPath(p.agentDir), []byte("0.9.0"), 0o644); err != nil {
		t.Fatal(err)
	}
	check("rolled back", p, bin("0.9.0"), bin("0.8.0"), "installed.exe")
	// A copy the service does not trust is never a fallback.
	defer func(f func(string) bool) { trustedCopy = f }(trustedCopy)
	trustedCopy = func(path string) bool { return filepath.Base(path) != bin("99.1.0") }
	p, _ = pickerWith(t, "99.2.0", "99.1.0")
	check("untrusted", p, bin("99.2.0"), "installed.exe")
}

// When nothing starts, the count begins again, so a passing cause (the disk was not ready) is not final.
func TestLauncherStartsOverWhenNothingStarts(t *testing.T) {
	p, at := pickerWith(t, "99.2.0")
	for range 2 * launchTries {
		c, ok := p.next()
		if !ok {
			t.Fatal("gave up too early")
		}
		p.failed(c)
	}
	if takeTrialFailed(p.agentDir) == "" {
		t.Error("the fallback was not noted")
	}
	noteTrialFailed(p.agentDir, p.note) // no program ran, so nothing has read it
	if c, ok := p.next(); ok || c.path != at("99.2.0") {
		t.Errorf("%s %v, want the newest and false", c.path, ok)
	}
	if c, ok := p.next(); !ok || c.path != at("99.2.0") {
		t.Errorf("then %s %v", c.path, ok)
	}
	if n := takeTrialFailed(p.agentDir); n != "" {
		t.Errorf("the newest would report itself as failed: %q", n)
	}
}

// Only failures in a row count, and when the first fallback cannot be started either, the note names the one that runs.
func TestLauncherCountsFailuresInARow(t *testing.T) {
	p, at := pickerWith(t, "99.2.0", "99.1.0", "99.0.0")
	fail := func(want string, n int) {
		t.Helper()
		for range n {
			c, _ := p.next()
			if c.path != at(want) {
				t.Fatalf("starting %s, want %s", c.path, want)
			}
			p.failed(c)
		}
	}
	fail("99.2.0", launchTries-1)
	c, _ := p.next()
	p.started(c)
	fail("99.2.0", launchTries)
	fail("99.1.0", launchTries)
	if c, _ := p.next(); c.path != at("99.0.0") {
		t.Fatalf("then %s", c.path)
	}
	if n := takeTrialFailed(p.agentDir); !strings.Contains(n, "runs 99.0.0") {
		t.Errorf("note %q", n)
	}
}
