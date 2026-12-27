package main

// Chat caches on a node (encrypted KV cache offload).
//
// While a model reads a chat it builds a prompt cache (llama.cpp's KV cache)
// on a llama-server slot. That cache is lost when another request takes the
// slot or the model unloads, and the chat then has to be read again from the
// start. Here the node saves a chat's cache to a file at those two moments
// and loads it back when the chat returns.
//
// What makes that acceptable on a machine other people use:
//   - the file is sealed with a key that belongs to one chat and is kept only
//     on the controller (kvcrypt.go). The controller hands the key over with
//     each request of that chat; the node holds it in memory only while that
//     chat's cache sits on a slot, and never writes or logs it.
//   - llama-server can only write a plain file, so it is given anonymous
//     files in RAM that only it and the node hold open (memfd, one per slot:
//     node_kvcache_linux.go). The node seals from there to disk and empties
//     the RAM file. Nothing unsealed ever has a name on a file system. Nodes
//     without such files (Windows, macOS) do not offer the feature.
//   - deleting the chat deletes its key on the controller, which makes every
//     copy unreadable, and the controller also tells the nodes to delete the
//     file ("kv.drop").
//
// It does not hide a chat from an administrator of the node: while the model
// is answering, the cache (like the prompt itself) is plain in RAM and GPU
// memory.
//
// It is only ever a speed-up. Every failure here is logged and the request
// goes on without a cache; the controller holds the whole chat.

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// KVRef rides on a chat's inference request: which cache is this chat's, and
// the key that opens it.
type KVRef struct {
	ID      string   `json:"id"`                // 32 hex characters, random, not the chat's id
	Key     []byte   `json:"key"`               // 32 bytes; never stored or logged by a node
	Session bool     `json:"session,omitempty"` // delete the file when the model unloads or the node restarts
	Reclaim *Reclaim `json:"reclaim,omitempty"` // stored models the node may remove before it removes older chat caches
}

// KVDrop is "kv.drop": delete these chats' cache files (the chat was deleted,
// its history changed, or the setting was turned off).
type KVDrop struct {
	IDs []string `json:"ids,omitempty"`
	All bool     `json:"all,omitempty"`
}

const kvFeatureName = "kv.offload"

var (
	kvMinTokens    = 1000                // a smaller prompt is never worth a file
	kvMinSeconds   = 5.0                 // nor one the node can read again faster than this
	kvUnknownSpeed = 2000                // tokens that are worth it while the node's reading speed is unknown
	kvMaxAge       = 30 * 24 * time.Hour // a cache no chat came back for is deleted after this
	kvStopBudget   = 20 * time.Second    // the most an unload waits for caches to be saved, a llama-server that no longer answers included
	kvCallTimeout  = 3 * time.Minute     // one save or restore inside llama-server
	kvSpareRAM     = int64(1 << 30)      // RAM left free while a plain copy sits in its RAM file
	kvGuessPerTok  = int64(256 << 10)    // bytes of cache per token until a save has shown the real figure
	kvLooseWait    = 3 * time.Second     // how long a chat waits for requests on slots of llama-server's own choice while a slot is free
)

// kvFeatures is what this node adds to its feature list.
func kvFeatures() []string {
	if kvMemOK() {
		return []string{kvFeatureName}
	}
	return nil
}

// kvMemOK is kvMemSupported, tried once per process.
var kvMemOK = sync.OnceValue(kvMemSupported)

func validKVID(id string) bool {
	if len(id) != 32 {
		return false
	}
	_, err := hex.DecodeString(id)
	return err == nil && strings.ToLower(id) == id
}

// ---------- files ----------

func (n *Node) kvDir() string        { return filepath.Join(n.dataDir, "kvcache") }
func (n *Node) kvSessionDir() string { return filepath.Join(n.kvDir(), "session") }

func (n *Node) kvPath(id string, session bool) string {
	if session {
		return filepath.Join(n.kvSessionDir(), id+".kv")
	}
	return filepath.Join(n.kvDir(), id+".kv")
}

type kvFile struct {
	path string
	id   string
	size int64
	used time.Time
}

// kvFiles lists the cache files, least recently used first.
func (n *Node) kvFiles() []kvFile {
	var out []kvFile
	for _, dir := range []string{n.kvDir(), n.kvSessionDir()} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			id, ok := strings.CutSuffix(e.Name(), ".kv")
			if !ok || !e.Type().IsRegular() || !validKVID(id) {
				continue
			}
			if info, err := e.Info(); err == nil {
				out = append(out, kvFile{filepath.Join(dir, e.Name()), id, info.Size(), info.ModTime()})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if !out[i].used.Equal(out[j].used) {
			return out[i].used.Before(out[j].used)
		}
		return out[i].path < out[j].path
	})
	return out
}

func (n *Node) kvBytes(except string) int64 {
	var sum int64
	for _, f := range n.kvFiles() {
		if f.id != except {
			sum += f.size
		}
	}
	return sum
}

// kvNoteDrop remembers that the controller dropped a chat's cache (id "" means
// every chat), whatever server is or is not running, so nothing that was
// already under way writes its file afterwards.
func (n *Node) kvNoteDrop(id string) {
	n.kvDropMu.Lock()
	defer n.kvDropMu.Unlock()
	if id == "" {
		n.kvGoneAll = time.Now()
		n.kvGone = nil // covered by the time
		return
	}
	if n.kvGone == nil || len(n.kvGone) > 50000 {
		n.kvGone = map[string]bool{}
	}
	n.kvGone[id] = true
}

// kvIsDropped: the chat was dropped, or every chat was dropped after this
// chat's cache came onto its slot at since. The controller never uses a
// dropped id again.
func (n *Node) kvIsDropped(id string, since time.Time) bool {
	n.kvDropMu.Lock()
	defer n.kvDropMu.Unlock()
	return n.kvGone[id] || !n.kvGoneAll.Before(since)
}

// kvForget tells the model manager that a chat's file is gone, so a cache
// still on a slot is saved again when the slot is needed.
func (n *Node) kvForget(id string, drop bool) {
	if n.llama != nil {
		n.llama.kvFileGone(id, drop)
	}
}

// kvReclaim deletes cache files, least recently used first, until it has freed
// need bytes; it returns what it freed. except is a chat whose file stays.
func (n *Node) kvReclaim(need int64, except string) int64 {
	n.kvMu.Lock()
	defer n.kvMu.Unlock()
	var freed int64
	count := 0
	for _, f := range n.kvFiles() {
		if freed >= need {
			break
		}
		if f.id == except {
			continue
		}
		if os.Remove(f.path) == nil {
			freed += f.size
			count++
			n.kvForget(f.id, false)
		}
	}
	if count > 0 {
		log.Printf("chat caches: removed the %d least recently used (%s) to make room", count, humanBytes(freed))
		n.storageChanged()
	}
	return freed
}

// kvSweep deletes caches no chat has used for kvMaxAge and leftovers of
// interrupted saves.
func (n *Node) kvSweep() {
	n.kvMu.Lock()
	defer n.kvMu.Unlock()
	for _, f := range n.kvFiles() {
		if time.Since(f.used) > kvMaxAge && os.Remove(f.path) == nil {
			n.kvForget(f.id, false)
		}
	}
	for _, dir := range []string{n.kvDir(), n.kvSessionDir()} {
		ents, _ := os.ReadDir(dir)
		for _, e := range ents {
			if strings.HasPrefix(e.Name(), ".tmp-") {
				if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
					_ = os.Remove(filepath.Join(dir, e.Name()))
				}
			}
		}
	}
}

// kvWipeSession deletes every session-only cache: the model unloaded, or the
// node started.
func (n *Node) kvWipeSession() {
	n.kvMu.Lock()
	defer n.kvMu.Unlock()
	if err := os.RemoveAll(n.kvSessionDir()); err != nil {
		log.Printf("chat caches: could not delete the session-only caches: %v", explainErr(err))
	}
}

// kvDrop handles "kv.drop". The slots are disowned at once, in the order the
// controller's messages arrive, so a request that follows cannot save the old
// cache again; the files are deleted behind it (a save may hold the lock for
// a few seconds, and the node's message loop must not wait for that).
func (n *Node) kvDrop(d KVDrop) {
	var ids []string
	if d.All {
		n.kvNoteDrop("")
		n.kvForget("", true)
	} else {
		for _, id := range d.IDs {
			if validKVID(id) {
				ids = append(ids, id)
				n.kvNoteDrop(id)
				n.kvForget(id, true)
			}
		}
	}
	go func() {
		n.kvMu.Lock()
		defer n.kvMu.Unlock()
		if d.All {
			for _, f := range n.kvFiles() {
				_ = os.Remove(f.path)
			}
		}
		for _, id := range ids {
			_ = os.Remove(n.kvPath(id, false))
			_ = os.Remove(n.kvPath(id, true))
		}
		n.storageChanged()
	}()
}

// kvMakeRoom makes room for a cache file of need bytes, under the node's
// storage limit and on its disk. Stored models that are not in use and can be
// restored go first, by the rules a model copy follows (the per-node limit's
// own choice, and Settings' disk-full cleanup); then other chats' caches,
// least recently used first. When that would still not be enough it deletes
// nothing and returns an error: the cache is simply not kept.
func (n *Node) kvMakeRoom(need int64, rp *Reclaim, except string) error {
	n.roomMu.Lock()
	defer n.roomMu.Unlock()
	limit, full := n.storageLimit()
	pending := n.pendingBytes("")
	var overLimit, overDisk int64
	if limit > 0 {
		if used := n.refreshStorage().Total + pending; used+need > limit {
			overLimit = used + need - limit
		}
	}
	if free := int64(modelsDiskFree(n.dataDir)); free > 0 {
		headroom := max(need/20, reclaimHeadroomMin)
		if short := need + headroom + pending - free; short > 0 {
			overDisk = short
		}
	}
	over := max(overLimit, overDisk)
	if over <= 0 {
		return nil
	}
	modelsOK := rp != nil && (overLimit == 0 || full != "refuse") && (overDisk == 0 || rp.Enabled)
	var cands []reclaimCand
	var reclaimable int64
	if modelsOK {
		cands, reclaimable = n.reclaimCands("", rp.Names, rp.Direct)
	}
	if reclaimable+n.kvBytes(except) < over {
		return fmt.Errorf("no room for a chat cache of %s", humanBytes(need))
	}
	freed := n.removeUntil(cands, func(freed int64) bool { return freed >= over }, "a chat's cache", need, " to keep a chat's cache")
	if freed < over {
		freed += n.kvReclaim(over-freed, except)
	}
	if freed < over {
		return fmt.Errorf("no room for a chat cache of %s after cleanup", humanBytes(need))
	}
	return nil
}

// ---------- slots ----------

// kvSlot is what the node knows about one llama-server slot.
type kvSlot struct {
	owner   string // the chat cache on it ("" none, or unknown content)
	key     []byte // that chat's key, in memory only, to seal the cache when the slot is needed
	session bool
	rp      *Reclaim
	dirty   bool // the cache changed since it was last saved or loaded
	tokens  int
	busy    bool
	last    time.Time
	since   time.Time // when this chat's cache came onto the slot
}

// kvState belongs to one llama-server process. Everything in it is guarded by llamaMgr.mu.
type kvState struct {
	// mem are the anonymous files in RAM, one per slot, that llama-server writes plain
	// caches to and reads them from. It inherited them at start as its files 3, 4, ...
	mem []*os.File
	// bad marks a slot whose save or restore call ended without llama-server's answer (a
	// timeout, a broken connection): llama-server may still be writing to or reading from
	// the slot's RAM file, so nothing more is saved or loaded on that slot until the model
	// is loaded again. Reusing the file could mix two chats' caches.
	bad    []atomic.Bool
	model  string
	sig    string
	slots  []kvSlot
	active bool // a chat cache has been used: from then on the node chooses the slot of every request
	loose  int  // requests running on a slot llama-server chose itself (before active)
	// looseOn are the slots that the loose requests run on, once llama-server was asked (askLoose); nil until then.
	looseOn  []bool
	looseAsk time.Time
	perTok   atomic.Int64 // bytes per token seen in the last save
	saveNs   atomic.Int64 // nanoseconds per token the last save took, without the waits for room and for other saves
	slow     int          // caches in a row that were not kept only because the last save was slow (keepNow)
	speed    float64      // prompt tokens per second seen while reading
}

// kvSaveFactor: a cache is kept only when reading the chat again would take
// this many times as long as saving it. A save makes the request that needs
// the slot wait, and is wasted when the chat never comes back (the lab's GPU
// node spent 3 to 4 seconds on each of seven saves and loaded none of them),
// and coming back costs a load of about the same length.
const kvSaveFactor = 4

// worth reports whether a cache of tokens is worth a file on this node.
func (st *kvState) worth(tokens int) bool {
	if tokens < kvMinTokens {
		return false
	}
	if st.speed <= 0 {
		return tokens >= kvUnknownSpeed
	}
	again := float64(tokens) / st.speed
	return again >= kvMinSeconds && again >= kvSaveFactor*st.saveSecs(tokens)
}

// kvSlowTries is how many caches in a row the last save's time may refuse. The next one is saved all the same and measured
// again: that save can have been slow for a passing reason (a download on the same disk), and nothing else corrects it.
const kvSlowTries = 8

// keepNow is worth for a cache that is about to lose its slot. llamaMgr.mu must be held.
func (st *kvState) keepNow(tokens int) bool {
	if st.worth(tokens) {
		st.slow = 0
		return true
	}
	if tokens < kvMinTokens || st.speed <= 0 || float64(tokens)/st.speed < kvMinSeconds {
		return false // not worth a file however quick the save is
	}
	if st.slow++; st.slow <= kvSlowTries {
		return false
	}
	st.slow = 0
	return true
}

// saveSecs is how long saving tokens would take, going by the last save; 0 before any.
func (st *kvState) saveSecs(tokens int) float64 {
	return float64(tokens) * float64(st.saveNs.Load()) / 1e9
}

// whyNot says why worth refused a cache of tokens, for the log.
func (st *kvState) whyNot(tokens int) string {
	if st.speed > 0 && tokens >= kvMinTokens {
		again := float64(tokens) / st.speed
		if save := st.saveSecs(tokens); again >= kvMinSeconds && save > 0 {
			return fmt.Sprintf("%d tokens, which this node reads again in %.1fs, and saving them takes about %.1fs (kept when reading takes %d times as long)", tokens, again, save, kvSaveFactor)
		}
		return fmt.Sprintf("%d tokens, which this node reads again in %.1fs (kept from %.0fs)", tokens, again, kvMinSeconds)
	}
	return fmt.Sprintf("%d tokens is too few to be worth a file", tokens)
}

// kvModelSig names the model file and the settings a cache depends on.
func kvModelSig(ml ModelLoad, modelPath string, rt *runtimeRecord) string {
	h := sha256.New()
	fmt.Fprintf(h, "%s\n%s\n%d\n%s\n", ml.Name, modelPath, ml.Ctx, ml.CacheType)
	fmt.Fprintf(h, "%s\n%d\n%s\n%s\n%s\n%q\n", ml.FlashAttn, ml.Parallel, ml.DraftPath, ml.SpecType, ml.SplitMode, ml.ExtraArgs)
	if st, err := os.Stat(modelPath); err == nil {
		fmt.Fprintf(h, "%d %d\n", st.Size(), st.ModTime().UnixNano())
	}
	if rt != nil {
		fmt.Fprintf(h, "%s\n", rt.ServerPath)
	}
	return hex.EncodeToString(h.Sum(nil)[:16])
}

// kvArgBlocks: the owner's own arguments already decide about slot files.
func kvArgBlocks(args []string) bool {
	for _, a := range args {
		switch {
		case a == "--slot-save-path", strings.HasPrefix(a, "--slot-save-path="), a == "--no-slots":
			return true
		case a == "-np", a == "--parallel", strings.HasPrefix(a, "--parallel="):
			return true // the node would not know how many slots there are
		}
	}
	return false
}

// kvStartup deletes, once per run of the node, the session-only caches an
// earlier run left behind. The storage loop calls it when the node starts; a
// load calls it too in case it comes first.
func (n *Node) kvStartup() {
	n.kvOnce.Do(n.kvWipeSession)
}

// kvNew prepares chat caches for a llama-server about to start, or returns nil
// when this node, model or load cannot have them (no RAM files on this
// system, a pooled or vision model, the owner's own slot arguments, a
// llama.cpp build that does not list --slot-save-path). The caller passes
// st.mem to llama-server as its extra files and kvSlotDir as the slot folder.
func (n *Node) kvNew(ml ModelLoad, modelPath string, rt *runtimeRecord, parallel int) *kvState {
	if why := n.kvWhyOff(ml, rt); why != "" {
		// Said once per load: without it nothing shows why a chat is read again from the start.
		log.Printf("chat caches are off for %s: %s", ml.Name, why)
		return nil
	}
	n.kvStartup()
	n.kvSweep()
	st := &kvState{model: ml.Name, sig: kvModelSig(ml, modelPath, rt), slots: make([]kvSlot, parallel), bad: make([]atomic.Bool, parallel)}
	for i := 0; i < parallel; i++ {
		f, err := kvMemFile()
		if err != nil {
			log.Printf("chat caches are off for this load: %v", explainErr(err))
			st.closeMem()
			return nil
		}
		st.mem = append(st.mem, f)
	}
	return st
}

// kvWhyOff says why a load cannot have chat caches, or "" when it can.
func (n *Node) kvWhyOff(ml ModelLoad, rt *runtimeRecord) string {
	switch {
	case !kvMemOK():
		return "this system has no files in RAM that only the node and llama-server can reach (they exist on Linux), and an unencrypted copy is never put on a disk"
	case ml.pooled():
		return "the model is pooled over several nodes"
	case ml.MMProj != "":
		return "it is loaded with an image projector (vision), and llama-server cannot save the cache of such a model"
	case kvArgBlocks(ml.ExtraArgs):
		return "its extra arguments set the slots or the slot folder themselves"
	case rt != nil && !n.hasServerFlag(rt.ServerPath, "--slot-save-path"):
		return "this llama.cpp build has no --slot-save-path" // such a build must still load
	}
	return ""
}

func (st *kvState) closeMem() {
	for _, f := range st.mem {
		_ = f.Close()
	}
}

// kvSlotFile is the name llama-server knows a slot's RAM file by: its own
// file number. Go passes extra files to a child starting at 3.
func kvSlotFile(slot int) string { return strconv.Itoa(3 + slot) }

// kvFileGone: a chat's file was deleted. With drop the chat itself is gone
// (or changed), so its cache on a slot is disowned too; id "" means every chat.
func (l *llamaMgr) kvFileGone(id string, drop bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kv == nil {
		return
	}
	for i := range l.kv.slots {
		s := &l.kv.slots[i]
		if s.owner == "" || (id != "" && s.owner != id) {
			continue
		}
		if drop {
			// The slot keeps what it holds (llama-server reuses only the part that
			// matches the next prompt); the node just no longer saves it for anyone.
			s.owner, s.key, s.rp, s.dirty, s.tokens = "", nil, nil, false, 0
		} else {
			s.dirty = true
		}
	}
}

// kvCurrent reports whether st still belongs to the running server.
func (l *llamaMgr) kvCurrent(st *kvState) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.kv == st
}

// kvServer is how to reach the llama-server a kvState belongs to.
type kvServer struct {
	base, key string
}

func (l *llamaMgr) kvServerLocked() kvServer {
	return kvServer{fmt.Sprintf("http://127.0.0.1:%d", l.port), l.key}
}

// kvAcquire picks the slot for a request and gets it ready: the cache that is
// on it is saved if another chat owns it, and this chat's cache is loaded if
// it has a file. It returns -1 when llama-server should choose the slot
// itself. The caller must call kvRelease with the same state and slot.
func (l *llamaMgr) kvAcquire(ctx context.Context, ref *KVRef) (*kvState, int) {
	if ref != nil && (!validKVID(ref.ID) || len(ref.Key) != kvKeyLen) {
		ref = nil
	}
	var (
		st   *kvState
		slot int
		prev kvSlot
		srv  kvServer
		keep bool // the cache now on the slot is worth saving
	)
	for began := time.Now(); ; {
		l.mu.Lock()
		st = l.kv
		if st == nil || !l.stateLocked().answers() {
			l.mu.Unlock()
			return nil, -1
		}
		if ref == nil && !st.active {
			st.loose++
			l.mu.Unlock()
			return st, -1
		}
		st.active = true
		slot = -1
		if st.loose == 0 || st.looseOn != nil {
			slot = st.pick(ref)
		}
		if slot < 0 && st.looseUnclear() && time.Since(began) > kvLooseWait && time.Since(st.looseAsk) > kvLooseWait {
			// A long request on a slot nobody here knows would hold every other one up beside a free slot.
			st.looseAsk = time.Now()
			srv = l.kvServerLocked()
			l.mu.Unlock()
			l.askLoose(ctx, st, srv)
			continue
		}
		if slot >= 0 {
			prev = st.slots[slot]
			keep = prev.owner != "" && prev.dirty && (ref == nil || prev.owner != ref.ID) && st.keepNow(prev.tokens)
			st.slots[slot].busy = true
			l.lastUsed = time.Now() // a save or load can take a while: not idle
			srv = l.kvServerLocked()
			l.mu.Unlock()
			break
		}
		l.mu.Unlock()
		select {
		case <-ctx.Done():
			return nil, -1
		case <-time.After(100 * time.Millisecond):
		}
	}
	next := kvSlot{busy: true, last: time.Now()}
	if ref != nil {
		next.owner, next.key, next.session, next.rp = ref.ID, ref.Key, ref.Session, ref.Reclaim
	}
	next.since = next.last
	switch {
	case ref != nil && prev.owner == ref.ID:
		next.dirty, next.tokens, next.since = prev.dirty, prev.tokens, prev.since
	default:
		if prev.owner != "" && prev.dirty && keep {
			if err := l.n.kvSave(ctx, st, srv, slot, prev); err != nil {
				log.Printf("chat cache %s… was not saved: %v", prev.owner[:8], explainErr(err))
			}
		} else if prev.owner != "" && prev.dirty {
			log.Printf("chat cache %s… was not kept: %s", prev.owner[:8], st.whyNot(prev.tokens))
		}
		if ref != nil {
			if tokens, err := l.n.kvRestore(ctx, st, srv, slot, ref); err != nil {
				log.Printf("chat cache %s… was not loaded: %v", ref.ID[:8], explainErr(err))
				if ctx.Err() != nil {
					// The request was stopped and never runs, so nothing of this chat is on the slot. Noted as its
					// owner, its next message would not load the file that is there.
					next.owner, next.key, next.rp = "", nil, nil
				}
			} else {
				next.tokens = tokens
			}
		}
	}
	if next.owner != "" && l.n.kvIsDropped(next.owner, next.since) {
		// Dropped while the slot was being prepared: answer, but keep nothing for it.
		next.owner, next.key, next.rp = "", nil, nil
	}
	l.mu.Lock()
	if l.kv == st {
		st.slots[slot] = next
	}
	l.mu.Unlock()
	return st, slot
}

// looseUnclear: llama-server can tell which slots are free of loose requests: nobody asked yet, or some of them ended since.
func (st *kvState) looseUnclear() bool {
	if st.loose == 0 || st.looseOn == nil {
		return st.loose > 0 && st.loose < len(st.slots)
	}
	n := 0
	for _, on := range st.looseOn {
		if on {
			n++
		}
	}
	return n > st.loose
}

// askLoose asks llama-server which slots the loose requests run on, so that others can use the rest. New requests wait
// or take a slot of the node's choice since the first chat came, so the loose ones only become fewer. l.mu is not held.
func (l *llamaMgr) askLoose(ctx context.Context, st *kvState, srv kvServer) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second) // it answers between two batches of its work
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, "GET", srv.base+"/slots", nil)
	if err != nil {
		return
	}
	if srv.key != "" {
		req.Header.Set("Authorization", "Bearer "+srv.key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return
	}
	defer resp.Body.Close()
	var slots []struct {
		ID   int  `json:"id"`
		Busy bool `json:"is_processing"`
	}
	if resp.StatusCode != 200 || json.NewDecoder(io.LimitReader(resp.Body, 64<<20)).Decode(&slots) != nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	on, n := make([]bool, len(st.slots)), 0
	for _, s := range slots {
		// Asked again, only those from before count: the node may have given out the others itself.
		if s.Busy && s.ID >= 0 && s.ID < len(on) && !on[s.ID] && (st.looseOn == nil || st.looseOn[s.ID]) {
			on[s.ID] = true
			n++
		}
	}
	// Fewer than there are: one has not reached its slot yet.
	if l.kv == st && st.loose > 0 && n >= st.loose && n < len(on) {
		st.looseOn = on
	}
}

// pick chooses an idle slot: the one this chat's cache is on, else one nobody
// owns, else one whose cache is already saved, else the least recently used.
func (st *kvState) pick(ref *KVRef) int {
	best, bestRank := -1, 0
	for i, s := range st.slots {
		if s.busy || st.looseOn != nil && st.looseOn[i] {
			continue
		}
		rank := 1
		switch {
		case ref != nil && s.owner == ref.ID:
			return i
		case s.owner == "":
			rank = 3
		case !s.dirty:
			rank = 2
		}
		if best < 0 || rank > bestRank || (rank == bestRank && s.last.Before(st.slots[best].last)) {
			best, bestRank = i, rank
		}
	}
	return best
}

// kvRelease ends a request's hold on its slot.
func (l *llamaMgr) kvRelease(st *kvState, slot int, out *InferenceOutput, prog promptProgress) {
	if st == nil {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.kv != st {
		return // that server is gone
	}
	if d := prog.Processed - prog.Cache; d >= 200 && prog.TimeMs > 0 {
		st.speed = float64(d) * 1000 / float64(prog.TimeMs)
	}
	if slot < 0 {
		if st.loose--; st.loose <= 0 {
			st.looseOn = nil
		}
		return
	}
	s := &st.slots[slot]
	s.busy, s.last = false, time.Now()
	if s.owner == "" {
		return
	}
	s.dirty = true // the request ran, or was cut off part way: either way the slot changed
	// An answer that was stopped or cut off has no counts of its own; what it had read by then is on the slot.
	if out != nil && out.PromptTokens > 0 {
		s.tokens = out.PromptTokens + out.OutputTokens
	} else if prog.Processed > 0 {
		s.tokens = prog.Processed
	}
}

// kvBeforeStop saves the caches of idle slots before llama-server is stopped
// (an unload, an idle unload, another model replacing this one). The caller
// has already taken st out of the manager, so no request can start on it.
func (n *Node) kvBeforeStop(st *kvState, srv kvServer) {
	if st == nil {
		return
	}
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), kvStopping{}, true), kvStopBudget)
	defer cancel()
	for i, s := range st.slots {
		if s.busy || s.owner == "" || !s.dirty || s.session {
			continue
		}
		if !st.worth(s.tokens) {
			log.Printf("chat cache %s… was not kept at the unload: %s", s.owner[:8], st.whyNot(s.tokens))
			continue
		}
		if ctx.Err() != nil {
			log.Printf("chat caches: out of time while unloading; the rest are not kept")
			break
		}
		// No stored model is removed for a cache here: the model being unloaded
		// and the one about to load are not protected at this moment. Only
		// older chat caches make room.
		s.rp = nil
		if err := n.kvSave(ctx, st, srv, i, s); err != nil {
			log.Printf("chat cache %s… was not saved before the unload: %v", s.owner[:8], explainErr(err))
		}
	}
}

// kvAfterStop runs once llama-server has exited.
func (n *Node) kvAfterStop(st *kvState) {
	if st == nil {
		return
	}
	st.closeMem()
	n.kvWipeSession()
}

// ---------- save and load ----------

// kvStopping marks the context of the saves made before llama-server is stopped.
type kvStopping struct{}

// errKVUnfinished: the call ended without llama-server's answer, so it may still be at work on the slot's file.
var errKVUnfinished = errors.New("llama-server did not answer")

// kvSlotCall asks llama-server to save, restore or erase a slot. It does not
// stop when the request that needed the slot is cancelled: llama-server would
// carry on with the file regardless, and the node must know when it is done.
//
// The one exception is the unload (kvBeforeStop): there the server is stopped
// whatever the call does, so the call ends with the unload's own budget and a
// llama-server that no longer answers cannot hold the unload for minutes.
func kvSlotCall(ctx context.Context, srv kvServer, slot int, action, file string) (int, error) {
	limit := kvCallTimeout
	if dl, ok := ctx.Deadline(); ok && ctx.Value(kvStopping{}) != nil {
		limit = min(limit, max(time.Until(dl), time.Second))
	}
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), limit)
	defer cancel()
	body, _ := json.Marshal(map[string]string{"filename": file})
	req, err := http.NewRequestWithContext(ctx, "POST", srv.base+"/slots/"+strconv.Itoa(slot)+"?action="+action, bytes.NewReader(body))
	if err != nil {
		return 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	if srv.key != "" {
		req.Header.Set("Authorization", "Bearer "+srv.key)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("%w: %v", errKVUnfinished, err)
	}
	defer resp.Body.Close()
	raw, rerr := io.ReadAll(io.LimitReader(resp.Body, 8192))
	if rerr != nil {
		return 0, fmt.Errorf("%w: %v", errKVUnfinished, rerr)
	}
	if resp.StatusCode != 200 {
		return 0, fmt.Errorf("llama-server %s: %s", resp.Status, strings.TrimSpace(string(raw)))
	}
	var r struct {
		Saved    int `json:"n_saved"`
		Restored int `json:"n_restored"`
	}
	_ = json.Unmarshal(raw, &r)
	return max(r.Saved, r.Restored), nil
}

// kvRAMRoom checks that a plain copy of size bytes fits in RAM for a moment.
func kvRAMRoom(size int64) error {
	if avail := kvMemAvailable(); avail > 0 && avail < size+kvSpareRAM {
		return fmt.Errorf("only %s of RAM is free, the cache needs about %s for a moment", humanBytes(avail), humanBytes(size))
	}
	return nil
}

// kvSave seals the cache on a slot into its owner's file.
func (n *Node) kvSave(ctx context.Context, st *kvState, srv kvServer, slot int, s kvSlot) error {
	perTok := st.perTok.Load()
	if perTok <= 0 {
		perTok = kvGuessPerTok
	}
	if st.bad[slot].Load() {
		return errors.New("an earlier save or load on this slot did not finish; chat caches are off for it until the model is loaded again")
	}
	if err := kvRAMRoom(int64(s.tokens) * perTok); err != nil {
		return err
	}
	mem := st.mem[slot]
	start := time.Now()
	saved, err := kvSlotCall(ctx, srv, slot, "save", kvSlotFile(slot))
	work := time.Since(start)
	if errors.Is(err, errKVUnfinished) {
		st.bad[slot].Store(true) // llama-server may still be writing: leave the file alone
		return err
	}
	defer mem.Truncate(0) // llama-server is done with it: give the RAM back
	if err != nil {
		return err
	}
	info, err := mem.Stat()
	if err == nil && info.Size() == 0 {
		err = errors.New("llama-server wrote nothing")
	}
	if err != nil {
		return err
	}
	if saved <= 0 {
		saved = s.tokens
	}
	if saved > 0 {
		st.perTok.Store(info.Size() / int64(saved))
	}
	if err := n.kvMakeRoom(info.Size(), s.rp, s.owner); err != nil {
		return err
	}
	n.kvMu.Lock()
	defer n.kvMu.Unlock()
	if n.kvIsDropped(s.owner, s.since) {
		return errors.New("the chat was deleted or changed meanwhile")
	}
	if s.session && (n.llama == nil || !n.llama.kvCurrent(st)) {
		return errors.New("the model unloaded meanwhile, and this chat's cache is session only")
	}
	sealing := time.Now()
	final := n.kvPath(s.owner, s.session)
	if err := os.MkdirAll(filepath.Dir(final), 0o700); err != nil {
		return err
	}
	tmp := filepath.Join(filepath.Dir(final), ".tmp-"+randHex(8))
	out, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	err = kvSeal(out, io.NewSectionReader(mem, 0, info.Size()), s.key, kvHeader{Model: st.model, Sig: st.sig, Tokens: saved, Created: time.Now().Unix()})
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err == nil {
		err = os.Rename(tmp, final)
	}
	if err != nil {
		_ = os.Remove(tmp)
		return err
	}
	took := time.Since(start)
	if work += time.Since(sealing); saved > 0 {
		st.saveNs.Store(work.Nanoseconds() / int64(saved))
	}
	log.Printf("chat cache %s… saved: %d tokens, %s, %.1fs", s.owner[:8], saved, humanBytes(info.Size()), took.Seconds())
	n.storageChanged()
	return nil
}

var errKVNone = errors.New("no file")

// kvRestore loads a chat's cache file onto a slot and returns its token
// count. A chat with no file is not an error (0, nil).
func (n *Node) kvRestore(ctx context.Context, st *kvState, srv kvServer, slot int, ref *KVRef) (int, error) {
	if st.bad[slot].Load() {
		return 0, nil // see kvState.bad: the chat is read from the start
	}
	if ctx.Err() != nil {
		return 0, ctx.Err() // the request was stopped: do not start a load nobody waits for
	}
	mem := st.mem[slot]
	start := time.Now()
	h, err := n.kvOpenTo(mem, st, ref)
	if errors.Is(err, errKVNone) {
		return 0, nil
	}
	if err != nil {
		_ = mem.Truncate(0)
		return 0, err
	}
	restored, err := kvSlotCall(ctx, srv, slot, "restore", kvSlotFile(slot))
	if errors.Is(err, errKVUnfinished) {
		st.bad[slot].Store(true) // llama-server may still be reading: leave the file alone
		return 0, err
	}
	defer mem.Truncate(0) // llama-server is done with it: give the RAM back
	if err != nil {
		// llama-server may have loaded part of it: empty the slot rather than trust it.
		_, _ = kvSlotCall(context.Background(), srv, slot, "erase", "")
		if ctx.Err() == nil {
			// It refused the file itself (not a cancelled request): it would refuse it every time.
			n.kvMu.Lock()
			_ = os.Remove(n.kvPath(ref.ID, ref.Session))
			n.kvMu.Unlock()
		}
		return 0, err
	}
	if restored <= 0 {
		restored = h.Tokens
	}
	log.Printf("chat cache %s… loaded: %d tokens, %.1fs", ref.ID[:8], restored, time.Since(start).Seconds())
	return restored, nil
}

// kvOpenTo unseals a chat's file into mem (a slot's file in RAM). A file that
// cannot be used (another model, a wrong key, damage) is deleted.
func (n *Node) kvOpenTo(mem *os.File, st *kvState, ref *KVRef) (kvHeader, error) {
	n.kvMu.Lock()
	defer n.kvMu.Unlock()
	path := n.kvPath(ref.ID, ref.Session)
	in, err := os.Open(path)
	if err != nil {
		return kvHeader{}, errKVNone
	}
	defer in.Close()
	// unusable: the file itself is no good (damaged, another model, a wrong
	// key) and is deleted. Any other failure (no RAM, the RAM file closed
	// because the model is unloading) keeps it for next time.
	unusable := func(err error) (kvHeader, error) {
		_ = os.Remove(path)
		n.storageChanged()
		return kvHeader{}, err
	}
	h, _, _, err := kvReadHeader(in)
	if err != nil {
		return unusable(err)
	}
	if h.Model != st.model || h.Sig != st.sig {
		return unusable(errors.New("it was made with another model or other load settings"))
	}
	var size int64
	if info, serr := in.Stat(); serr == nil {
		size = info.Size()
	}
	if err := kvRAMRoom(size); err != nil {
		return h, err
	}
	if _, err := in.Seek(0, io.SeekStart); err != nil {
		return h, err
	}
	if err := mem.Truncate(0); err != nil {
		return h, err
	}
	var werr error
	_, err = kvOpen(&kvErrWriter{w: io.NewOffsetWriter(mem, 0), err: &werr}, in, ref.Key)
	if err != nil {
		if werr != nil {
			return h, err // writing the RAM copy failed: not the file's fault
		}
		return unusable(err)
	}
	now := time.Now()
	_ = os.Chtimes(path, now, now) // last used: cleanup removes the oldest first
	return h, nil
}

// kvErrWriter remembers a write error, to tell "the RAM copy could not be
// written" apart from "the file does not open".
type kvErrWriter struct {
	w   io.Writer
	err *error
}

func (e *kvErrWriter) Write(p []byte) (int, error) {
	n, err := e.w.Write(p)
	if err != nil {
		*e.err = err
	}
	return n, err
}
