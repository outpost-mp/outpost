package main

// State files saved while c.mu is held (nodes, sessions, API tokens) used to
// be written and flushed to disk inside the lock. On a slow or busy disk one
// fsync can take a second or more, and every web request and node message
// waited for c.mu meanwhile. Callers now encode under the lock (so the saved
// copy is consistent) and hand the bytes to asyncFiles, which writes them
// outside the lock: one writer per file, newest content wins, so saves never
// land out of order. flush waits for every pending write; it runs before a
// backup, a restart and shutdown. A handler that tells a person their change is done calls settle first (signInsSavedNow and the like),
// after it gave c.mu back: a crash in the moment between the answer and the write lost a new API token and brought a
// revoked one back (testing/crash_drill.py). Model records are still written in place:
// a model's folder can be deleted, and a late write would bring it back.

import (
	"os"
	"path/filepath"
	"sync"
	"time"

	"outpost/internal/store"
)

// asyncStateWrites is false in tests, which write in place (see TestMain).
var asyncStateWrites = swappableOf(true)

type asyncFiles struct {
	mu   sync.Mutex
	pend map[string]*pendingWrite // newest content not yet written, by path
	busy map[string]bool          // a writer goroutine is running for this path
	last map[string]chan struct{} // closed when the newest content handed over for this path has been dealt with
}

type pendingWrite struct {
	b    []byte
	mode os.FileMode
	how  store.Kept
	done []chan struct{}
}

// write saves b to path in the background, replacing any save of the same
// path that has not started yet.
func (a *asyncFiles) write(path string, b []byte, mode os.FileMode, how store.Kept) {
	if !asyncStateWrites.get() {
		writePending(path, &pendingWrite{b: b, mode: mode, how: how})
		return
	}
	a.queue(path, b, mode, how)
}

func (a *asyncFiles) queue(path string, b []byte, mode os.FileMode, how store.Kept) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pend == nil {
		a.pend, a.busy, a.last = map[string]*pendingWrite{}, map[string]bool{}, map[string]chan struct{}{}
	}
	p := &pendingWrite{b: b, mode: mode, how: how, done: []chan struct{}{make(chan struct{})}}
	a.last[path] = p.done[0]
	if old := a.pend[path]; old != nil { // never written itself: this newer content holds what it had
		p.done = append(p.done, old.done...)
		p.how.Twice = p.how.Twice || old.how.Twice // what that one removed must still leave the second copy
	}
	a.pend[path] = p
	if !a.busy[path] {
		a.busy[path] = true
		go a.run(path)
	}
}

func (a *asyncFiles) run(path string) {
	for {
		a.mu.Lock()
		p := a.pend[path]
		delete(a.pend, path)
		if p == nil {
			delete(a.busy, path)
			a.mu.Unlock()
			return
		}
		a.mu.Unlock()
		writePending(path, p)
		for _, d := range p.done {
			close(d)
		}
	}
}

// settle returns once what was handed over for these paths before the call is on disk (or, on a full disk, kept in
// memory to be saved later). Later saves of the same files are not waited for.
func (a *asyncFiles) settle(paths ...string) {
	for _, p := range paths {
		a.mu.Lock()
		d := a.last[p]
		a.mu.Unlock()
		if d != nil {
			<-d
		}
	}
}

// These wait for the node list, the sign-ins and API tokens, and the share links: call the one that fits before
// answering a person who changed one of them. c.mu must not be held.
func (c *Controller) nodesSavedNow()   { c.files.settle(c.nodesPath()) }
func (c *Controller) signInsSavedNow() { c.files.settle(c.sessionsPath(), c.apiTokensPath()) }
func (c *Controller) sharesSavedNow()  { c.files.settle(c.taskSharesPath()) }

func writePending(path string, p *pendingWrite) {
	_ = keepFile(filepath.Base(path), path, p.b, p.mode, p.how)
}

// flushState writes every booked state save now and returns once it is on disk: the node list and node history
// (saved a moment after a change, see saveNodesSoonLocked and nodeEvents.saveLocked), then every queued file.
// c.mu must not be held.
func (c *Controller) flushState() {
	c.flushNodes()
	c.flushNodeEvents()
	c.files.flush()
	c.retryUnsaved()
}

// flush returns once every write handed over so far is on disk (or failed).
func (a *asyncFiles) flush() {
	for {
		a.mu.Lock()
		n := len(a.busy)
		a.mu.Unlock()
		if n == 0 {
			return
		}
		time.Sleep(2 * time.Millisecond)
	}
}
