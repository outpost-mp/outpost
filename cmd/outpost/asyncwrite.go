package main

// State files saved while c.mu is held used to be written and flushed to disk inside the lock. On a slow or busy disk one
// flush can take a second, and on a disk that stalls half a minute, and every web request and node message waited for c.mu
// meanwhile. Callers now encode under the lock (so the saved copy is consistent) and hand the bytes to asyncFiles, which
// writes them outside the lock: one writer per file, newest content wins, so saves never land out of order.
// TestNoSavingUnderMainLock keeps it that way.
//
// flush waits for every pending write; it runs before a backup, a restart and shutdown. A handler that tells a person their
// change is done waits for it first (signInsSavedNow and the like), after it gave c.mu back: a crash in the moment between
// the answer and the write lost a new API token and brought a revoked one back (testing/crash_drill.py). A handler that
// answers with c.mu held defers that wait before it takes the lock: the web server keeps a short answer until the handler
// has returned. Anything else that must not happen before a save is on disk waits the same way, such as deleting files
// that the record on disk still names.
//
// Two kinds of save: write is for changes that stay in effect whether or not the disk takes them (it tries again later),
// writeOrFail for one that is only put in effect once it is on disk (saveSettings).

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
	busy map[string]*pendingWrite // what the writer goroutine of this path is writing
	last map[string]*saveResult   // of the newest content handed over for this path
}

type pendingWrite struct {
	running bool // run has taken it; until then busy[path] may only hold its place
	b       []byte
	mode    os.FileMode
	how     store.Kept
	orFail  bool          // writeOrFail: not kept for later when it cannot be written
	before  *pendingWrite // orFail: what waited here and was never written; it still has to be if this one fails
	gone    bool          // drop: what it belongs to was deleted meanwhile
	done    []*saveResult
}

// saveResult is how a save went, once it has.
type saveResult struct {
	done chan struct{}
	err  error
}

// wait returns once the save, or a newer one of the same file, is on disk or has failed. No lock that others need may be
// held. It is nil when there was nothing to save.
func (r *saveResult) wait() error {
	if r == nil {
		return nil
	}
	<-r.done
	return r.err
}

// write saves b to path in the background, replacing any save of the same path that has not started yet. What the disk
// does not take is kept in memory and saved later.
func (a *asyncFiles) write(path string, b []byte, mode os.FileMode, how store.Kept) *saveResult {
	return a.start(path, &pendingWrite{b: b, mode: mode, how: how})
}

// writeOrFail is write for contents that are not in effect yet: when they cannot be written, nothing of them is kept.
func (a *asyncFiles) writeOrFail(path string, b []byte, mode os.FileMode) *saveResult {
	return a.start(path, &pendingWrite{b: b, mode: mode, orFail: true})
}

func (a *asyncFiles) start(path string, p *pendingWrite) *saveResult {
	r := &saveResult{done: make(chan struct{})}
	p.done = []*saveResult{r}
	if asyncStateWrites.get() {
		a.queue(path, p)
	} else {
		p.finish(a.writePending(path, p))
	}
	return r
}

func (a *asyncFiles) queue(path string, p *pendingWrite) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.pend == nil {
		a.pend, a.busy, a.last = map[string]*pendingWrite{}, map[string]*pendingWrite{}, map[string]*saveResult{}
	}
	a.last[path] = p.done[0]
	if old := a.pend[path]; old != nil { // never written itself: this newer content holds what it had
		p.done = append(p.done, old.done...)
		p.how.Twice = p.how.Twice || old.how.Twice // what that one removed must still leave the second copy
		if p.orFail {
			if p.before = old; old.orFail {
				p.before = old.before
			}
		}
	}
	a.pend[path] = p
	if a.busy[path] == nil {
		a.busy[path] = p // until run takes it
		go a.run(path)
	}
}

func (a *asyncFiles) run(path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	for {
		p := a.pend[path]
		delete(a.pend, path)
		if p == nil {
			delete(a.busy, path)
			return
		}
		a.busy[path], p.running = p, true
		a.mu.Unlock()
		err := a.writePending(path, p)
		a.mu.Lock()
		p.finish(err) // with a.mu held: drop may hand it more to finish until then
	}
}

func (p *pendingWrite) finish(err error) {
	for _, r := range p.done {
		r.err = err
		close(r.done)
	}
}

func (a *asyncFiles) writePending(path string, p *pendingWrite) error {
	if p.orFail {
		err := writeFileAtomicBackup(path, p.b, p.mode)
		if err == nil {
			refreshCopy(path) // a key, token or address that was just cleared must not stay readable in the previous copy
		} else if p.before != nil {
			_ = keepFile(filepath.Base(path), path, p.before.b, p.before.mode, p.before.how)
		}
		return err
	}
	if a.isGone(p) {
		return nil
	}
	again, err := store.WriteFileKept(path, p.b, p.mode, p.how)
	if err == nil {
		return nil
	}
	if a.isGone(p) { // its folder was moved away while it was being written: nothing to keep
		forgetUnsaved(path)
		return err
	}
	noteUnsaved(filepath.Base(path), err, again)
	return err
}

func (a *asyncFiles) isGone(p *pendingWrite) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	return p.gone
}

// drop forgets what waits to be saved for path, because the thing it belongs to is being deleted. A write that is under way
// goes on; when it fails, because its folder was moved away, it is not tried again. forgetUnsaved goes with it.
func (a *asyncFiles) drop(path string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	p, w := a.pend[path], a.busy[path]
	delete(a.pend, path)
	if w != nil {
		w.gone = true
	}
	switch {
	case p == nil:
	case w != nil && w != p && w.running: // settle must still wait for the write under way
		w.done = append(w.done, p.done...)
	default: // run has not taken it yet
		p.finish(nil)
	}
}

// settle returns once what was handed over for these paths before the call is on disk (or, on a full disk, kept in
// memory to be saved later). Later saves of the same files are not waited for.
func (a *asyncFiles) settle(paths ...string) {
	for _, p := range paths {
		a.mu.Lock()
		r := a.last[p]
		a.mu.Unlock()
		if r != nil {
			<-r.done
		}
	}
}

// These wait until what they are named after is on disk, as it was when they were called: call the one that fits before
// answering a person who changed it. c.mu must not be held.
func (c *Controller) nodesSavedNow() { c.files.settle(c.nodesPath()) }
func (c *Controller) signInsSavedNow() {
	c.files.settle(c.sessionsPath(), c.apiTokensPath(), c.messagingPath())
}
func (c *Controller) sharesSavedNow()   { c.files.settle(c.taskSharesPath()) }
func (c *Controller) settingsSavedNow() { c.files.settle(c.settingsPath()) }

// These, and prefsSavedNow, also run deferred.
func (c *Controller) templatesSavedNow() {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("waiting for a saved task to be saved", p)()
	}
	c.files.settle(c.templatesPath())
}

func (c *Controller) usersSavedNow() {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("waiting for an account to be saved", p)()
	}
	c.files.settle(c.usersPath(), c.adminPath())
}

func (c *Controller) messagingSavedNow() {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("waiting for the messaging settings to be saved", p)()
	}
	c.files.settle(c.messagingPath())
}

func (c *Controller) modelSavedNow(name string) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("waiting for a model to be saved", p)()
	}
	c.files.settle(c.modelRecordPath(name))
}

// flushState writes every booked state save now and returns once it is on disk: the node list and node history
// (saved a moment after a change, see saveNodesSoonLocked and nodeEvents.saveLocked), then every queued file.
// c.mu must not be held.
func (c *Controller) flushState() {
	c.flushNodes()
	c.flushNodeEvents()
	c.flushShares()
	c.files.flush()
	c.clk.files.flush()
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
