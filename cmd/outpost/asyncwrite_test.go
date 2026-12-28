package main

import (
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"outpost/internal/store"
)

func saveOf(b string, how store.Kept) *pendingWrite {
	return &pendingWrite{b: []byte(b), mode: 0o600, how: how, done: []*saveResult{{done: make(chan struct{})}}}
}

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
	a.queue(path, saveOf(`{"n":0}`, keepBackup))
	a.flush()
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for k := 0; k < 25; k++ {
				order.Lock() // the callers' c.mu: contents are handed over in order
				n++
				a.queue(path, saveOf(fmt.Sprintf(`{"n":%d}`, n), keepBackup))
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
	a.busy, a.pend, a.last = map[string]*pendingWrite{path: {}}, map[string]*pendingWrite{}, map[string]*saveResult{} // the writer is held up
	a.queue(path, saveOf("removed", keepNoOld))
	a.queue(path, saveOf("newer", keepBackup))
	a.run(path)
	for _, p := range []string{path, path + ".bak"} {
		if b, err := os.ReadFile(p); err != nil || string(b) != "newer" {
			t.Errorf("%s: %q, %v", filepath.Base(p), b, err)
		}
	}
}

// A change that is only in effect once it is on disk leaves nothing behind when the disk does not take it, and what it
// replaced in the line, which is in effect, is still saved.
func TestAsyncFilesStrictSaveThatFails(t *testing.T) {
	swap(t, asyncStateWrites, true)
	dir := filepath.Join(t.TempDir(), "d")
	p := filepath.Join(dir, "x.json")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	reached, release := stallDisk(t, "x.json")
	var a asyncFiles
	t.Cleanup(func() { release(); a.flush() }) // before the folder is removed
	a.write(p, []byte(`"first"`), 0o600, keepPlain)
	waitChan(t, reached, "the first save")
	kept := a.write(p, []byte(`"in effect"`), 0o600, keepPlain)
	s1 := a.writeOrFail(p, []byte(`"refused"`), 0o600)
	s2 := a.writeOrFail(p, []byte(`"refused too"`), 0o600)
	if err := os.Rename(dir, dir+".away"); err != nil {
		t.Skip("this system moves no folder with an open file in it") // Windows
	}
	release()
	for _, r := range []*saveResult{kept, s1, s2} {
		if r.wait() == nil {
			t.Error("a save that failed was called done")
		}
	}
	a.flush()
	if err := os.Rename(dir+".away", dir); err != nil {
		t.Fatal(err)
	}
	store.RetryUnsaved()
	if b, _ := os.ReadFile(p); string(b) != `"in effect"` {
		t.Errorf("have %s", b)
	}
}

// What is being saved of a thing that is deleted meanwhile does not come back once the disk takes files again.
func TestAsyncFilesDrop(t *testing.T) {
	swap(t, asyncStateWrites, true)
	dir := filepath.Join(t.TempDir(), "d")
	p := filepath.Join(dir, "x.json")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	reached, release := stallDisk(t, "x.json")
	var a asyncFiles
	t.Cleanup(func() { release(); a.flush() }) // before the folder is removed
	a.write(p, []byte(`1`), 0o600, keepPlain)
	waitChan(t, reached, "the first save")
	waits := a.write(p, []byte(`2`), 0o600, keepPlain)
	a.drop(p)
	if err := os.Rename(dir, dir+".trash"); err != nil {
		t.Skip("this system moves no folder with an open file in it") // Windows
	}
	settled := make(chan struct{})
	go func() { a.settle(p); close(settled) }()
	select {
	case <-settled:
		t.Error("did not wait for the write that was still under way")
	case <-time.After(50 * time.Millisecond):
	}
	release()
	waitChan(t, settled, "the write that was under way")
	waitChan(t, waits.done, "the save that was dropped") // nobody may wait for ever for a save that is not made
	a.flush()
	if err := os.Mkdir(dir, 0o700); err != nil { // the same name again
		t.Fatal(err)
	}
	store.RetryUnsaved()
	if b, err := os.ReadFile(p); err == nil {
		t.Errorf("came back: %s", b)
	}
}
