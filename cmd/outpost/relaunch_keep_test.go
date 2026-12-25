package main

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The first update after an install must have a version to go back to: the service starts the installed outpost.exe,
// and nothing else puts a copy of that into the agent folder.
func TestFirstUpdateCanGoBack(t *testing.T) {
	dir := t.TempDir()
	keepRunningVersion(dir)
	mine := filepath.Join(dir, agentBinaryName(Version))
	self, _ := os.Executable()
	a, _, err := fileSHA256(self)
	b, _, err2 := fileSHA256(mine)
	if err != nil || err2 != nil || a != b {
		t.Fatalf("no whole copy of the running version: %v %v", err, err2)
	}
	next := filepath.Join(dir, agentBinaryName("99.0.0"))
	os.WriteFile(next, nil, 0o755)
	beginTrial(dir, Version, "99.0.0")
	for i := 1; i <= trialMaxStarts; i++ {
		if _, back := trialRollbackTarget(dir, "99.0.0"); back {
			t.Fatalf("went back at start %d", i)
		}
	}
	// The real new version judges by its own number; here the running one is older than it, so only the copy is looked for.
	if !slicesHas(installedCopies(dir), Version) {
		t.Fatal("the copy to go back to is gone")
	}
}

func slicesHas(copies []agentCopy, version string) bool {
	for _, c := range copies {
		if c.version == version {
			return true
		}
	}
	return false
}

func TestKeepRunningVersion(t *testing.T) {
	old := trustedCopy
	defer func() { trustedCopy = old }()
	dir := t.TempDir()
	mine := filepath.Join(dir, agentBinaryName(Version))

	os.WriteFile(mine, []byte("kept"), 0o755)
	keepRunningVersion(dir)
	if b, _ := os.ReadFile(mine); string(b) != "kept" {
		t.Error("a copy that was there was written again")
	}

	// One the service does not trust is no way back.
	trustedCopy = func(p string) bool { b, _ := os.ReadFile(p); return !bytes.Equal(b, []byte("kept")) }
	keepRunningVersion(dir)
	if b, _ := os.ReadFile(mine); len(b) < 1<<20 {
		t.Errorf("the untrusted copy stayed: %d bytes", len(b))
	}

	// The copy cannot be made (here a folder is in its place): the start goes on, and nothing half made is left to pick.
	os.Remove(mine)
	os.MkdirAll(filepath.Join(dir, ".selfcopy", "x"), 0o755)
	keepRunningVersion(dir)
	if got := installedCopies(dir); len(got) != 0 {
		t.Errorf("after a failed copy: %v", got)
	}
	keepRunningVersion(filepath.Join(mine, "not", "there")) // must only return

	// Someone went back to an older version, and this program only stands in because that one did not start.
	dir = t.TempDir()
	os.WriteFile(filepath.Join(dir, agentBinaryName("0.0.1")), []byte("old"), 0o755)
	os.WriteFile(pinPath(dir), []byte("0.0.1"), 0o644)
	keepRunningVersion(dir)
	if got, ok := selectTarget(dir); slicesHas(installedCopies(dir), Version) || readPin(dir) != "0.0.1" {
		t.Errorf("the rollback was ended: %v %v, pin %q", got, ok, readPin(dir))
	}
}
