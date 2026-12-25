package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// Background saves of one file land in order: after a flush the file holds
// the newest content, and its .bak a previous one.
func TestAsyncFilesNewestWins(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "nodes.json")
	var a asyncFiles
	var wg sync.WaitGroup
	var order sync.Mutex
	n := 0
	// The file must already exist, or a run in which every save coalesces into one write leaves no .bak.
	a.queue(path, []byte(`{"n":0}`), 0o600, keepBackup)
	a.flush()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 25; k++ {
				order.Lock() // the callers' c.mu: contents are handed over in order
				n++
				a.queue(path, []byte(fmt.Sprintf(`{"n":%d}`, n)), 0o600, keepBackup)
				order.Unlock()
			}
		}()
	}
	wg.Wait()
	a.flush()
	got, err := os.ReadFile(path)
	if err != nil || string(got) != `{"n":200}` {
		t.Fatalf("file %q, %v", got, err)
	}
	if bak, err := os.ReadFile(path + ".bak"); err != nil || len(bak) == 0 {
		t.Fatalf("no backup copy: %v", err)
	}
	a.mu.Lock()
	left := len(a.pend) + len(a.busy)
	a.mu.Unlock()
	if left != 0 {
		t.Fatalf("%d writes still pending after flush", left)
	}
	// A zero asyncFiles flushes at once.
	var z asyncFiles
	z.flush()
}

// A save that takes something out of both copies can be overtaken by an ordinary one before it is written. The
// ordinary one must then do the same, or the second copy keeps what was removed.
func TestAsyncFilesKeepARemovalThatIsOvertaken(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nodes.json")
	if err := os.WriteFile(path, []byte("with the key"), 0o600); err != nil {
		t.Fatal(err)
	}
	var a asyncFiles
	a.busy, a.pend, a.last = map[string]bool{path: true}, map[string]*pendingWrite{}, map[string]chan struct{}{} // the writer is held up
	a.queue(path, []byte("removed"), 0o600, keepNoOld)
	a.queue(path, []byte("newer"), 0o600, keepBackup)
	a.run(path)
	for _, p := range []string{path, path + ".bak"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "newer" {
			t.Errorf("%s: %q, %v", filepath.Base(p), b, err)
		}
	}
}
