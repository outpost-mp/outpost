package main

import (
	"bytes"
	"io/fs"
	"log"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func filesBelow(t *testing.T, dir string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && p != dir {
			rel, _ := filepath.Rel(dir, p)
			out = append(out, filepath.ToSlash(rel))
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// A second controller on a data folder that is in use ends before it writes or removes anything there: not its
// certificate, and not the first one's files that look like leftovers.
func TestSecondControllerIsRefusedAndTouchesNothing(t *testing.T) {
	t.Setenv("OUTPOST_CHILD", "1") // on Windows only the launcher's child takes the lock this early
	dir := t.TempDir()
	for _, p := range []string{".users.json.tmp-123456789", "releases/.upload-123", "tasks/task_1/artifacts.new/app", "projects/p1/artifacts.outpost-old/a", "packs/old.pack"} {
		if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, p), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	first, err := lockControllerData(dir)
	if err != nil {
		t.Fatal(err)
	}
	before := filesBelow(t, dir)
	old, wait := log.Writer(), controllerLockWait
	var said bytes.Buffer
	log.SetOutput(&said)
	controllerLockWait = 300 * time.Millisecond
	defer func() {
		log.SetOutput(old)
		controllerLockWait = wait
	}()
	start := time.Now()
	err = runController([]string{"--data", dir, "--listen", "127.0.0.1:0"})
	if err == nil || !strings.Contains(err.Error(), "another Outpost controller is already running with the data folder "+dir) {
		t.Fatalf("the second controller: %v", err)
	}
	if d := time.Since(start); d < 250*time.Millisecond {
		t.Errorf("it gave up after %s, without waiting for the first to end", d)
	}
	if !strings.Contains(said.String(), "waiting up to") {
		t.Errorf("the log does not say what it waits for: %q", said.String())
	}
	if after := filesBelow(t, dir); !slices.Equal(before, after) {
		t.Errorf("the data folder changed:\nbefore %v\nafter  %v", before, after)
	}

	// When the first has stopped, the next start gets the folder; the file that is left blocks nobody.
	first()
	if _, err := os.Stat(filepath.Join(dir, "controller.lock")); err != nil {
		t.Fatal(err)
	}
	l := &controllerLock{dir: dir}
	if err := l.take(false); err != nil {
		t.Fatalf("after the first one stopped: %v", err)
	}
	if err := l.take(true); err != nil { // the second place it is taken at does nothing then
		t.Fatal(err)
	}
	if _, err := lockControllerData(dir); err == nil {
		t.Error("a running controller's folder was given to another")
	}
	l.release()
	l.release()
	again, err := lockControllerData(dir)
	if err != nil {
		t.Fatalf("after an ordinary stop: %v", err)
	}
	again()
}

// A folder whose lock cannot be tried at all (here: the lock file cannot be made) does not keep the controller from
// starting: the log says that nothing guards the folder.
func TestControllerStartsWhereNoLockCanBeTaken(t *testing.T) {
	old := log.Writer()
	var said bytes.Buffer
	log.SetOutput(&said)
	defer log.SetOutput(old)
	dir := filepath.Join(t.TempDir(), "missing")
	unlock, err := lockControllerData(dir)
	if err != nil {
		t.Fatalf("it refused to start: %v", err)
	}
	unlock()
	if !strings.Contains(said.String(), "could not be locked") || !strings.Contains(said.String(), dir) {
		t.Errorf("the log says %q", said.String())
	}
}
