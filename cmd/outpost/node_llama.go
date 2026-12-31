package main

// Node side of models and inference: installs llama.cpp builds pushed by the
// controller, downloads models from the controller, supervises one
// llama-server process bound to 127.0.0.1, and runs "inference" jobs.

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"hash"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"outpost/internal/store"
	"outpost/transfer"
)

// ---------- paths ----------

func (n *Node) llamaDir() string  { return filepath.Join(n.dataDir, "llama") }
func (n *Node) modelsDir() string { return filepath.Join(n.dataDir, "models") }

type runtimeRecord struct {
	RuntimeInfo
	ServerPath string `json:"server_path"`
}

func (n *Node) currentRuntime() *runtimeRecord {
	var r runtimeRecord
	if !readRuntimeRecord(filepath.Join(n.llamaDir(), "current.json"), &r) || r.ServerPath == "" {
		return nil
	}
	if _, err := os.Stat(r.ServerPath); err != nil {
		return nil
	}
	return &r
}

var toldDamaged sync.Map // records whose damage is in the log already

// readRuntimeRecord reads which build is installed, from the second copy when the file is damaged: without it a node that has
// everything would say that nothing is installed.
func readRuntimeRecord(path string, r any) bool {
	usedBak, err := store.ReadEither(path, func(b []byte) error { return json.Unmarshal(b, r) })
	if usedBak {
		if _, told := toldDamaged.LoadOrStore(path, true); told {
			return err == nil
		}
		log.Printf("%s was damaged or missing; its second copy is used", path)
	}
	return err == nil
}

func (n *Node) opStatus(op, target, state string, done, total int64, errMsg string) {
	st := OpStatus{Op: op, Target: target, State: state, BytesDone: done, BytesTotal: total, Error: errMsg}
	if total > 0 {
		st.Progress = float64(done) / float64(total)
	}
	_ = n.send("node.op_status", st)
}

// vulkanAvailable reports whether a Vulkan loader is installed (Linux/Windows).
func vulkanAvailable() bool {
	switch runtime.GOOS {
	case "linux":
		if strings.Contains(cmdOut("ldconfig", "-p"), "libvulkan.so.1") {
			return true
		}
		for _, p := range []string{"/usr/lib/x86_64-linux-gnu/libvulkan.so.1", "/usr/lib64/libvulkan.so.1", "/usr/lib/libvulkan.so.1", "/usr/lib/aarch64-linux-gnu/libvulkan.so.1"} {
			if _, err := os.Stat(p); err == nil {
				return true
			}
		}
	case "windows":
		if _, err := os.Stat(filepath.Join(os.Getenv("SystemRoot"), "System32", "vulkan-1.dll")); err == nil {
			return true
		}
	}
	return false
}

// ---------- downloads from the controller ----------

func (n *Node) controllerClient(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: &http.Transport{TLSClientConfig: pinnedTLS(n.pin())}}
}

// fetchFile downloads path from the controller into dst, resuming a partial
// dst+".part" and verifying size and SHA-256. progress is called periodically.
func (n *Node) fetchFile(urlPath, dst, wantSHA string, wantBytes int64, progress func(done int64)) error {
	return n.fetchFileWatched(context.Background(), urlPath, dst, wantSHA, wantBytes, progress, watchRoom(dst), fetchGiveUp)
}

// fetchFileWatched is fetchFile with a choice of room: nil for a job's inputs and for Outpost's own updates, which may use what is kept free for them.
// giveUp is how long it may get nothing at all. It stops when ctx ends; the .part stays then too.
func (n *Node) fetchFileWatched(ctx context.Context, urlPath, dst, wantSHA string, wantBytes int64, progress func(done int64), room *roomWatch, giveUp time.Duration) error {
	defer n.oneCopy("file " + dst)() // two writers would mix their bytes in the .part
	part := dst + ".part"
	if err := transfer.SettlePart(part, wantSHA); err != nil { // of a copy from other nodes that stopped: it can have holes
		return err
	}
	h := sha256.New()
	var have int64
	if f, err := os.Open(part); err == nil {
		have, _ = io.Copy(h, f)
		f.Close()
		if wantBytes > 0 && have > wantBytes {
			os.Remove(part)
			h.Reset()
			have = 0
		}
	}
	if wantBytes > 0 && have == wantBytes {
		// Everything arrived earlier but the rename did not happen (the node was stopped just then).
		// Asking for the rest would get "416 Range Not Satisfiable", so finish here.
		if wantSHA == "" || strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA) {
			return renameSynced(part, dst)
		}
		os.Remove(part) // whole but wrong: fetch it again from the start
		h.Reset()
		have = 0
	}
	// A cut in the network does not end a download: it goes on where it stopped, until nothing has arrived for
	// giveUp. The .part stays for the next try even then.
	done := have
	last := time.Now()
	for try, moved := 1, time.Now(); ; try++ {
		before := done
		var again bool
		var err error
		done, again, err = n.fetchRest(ctx, urlPath, part, h, done, func(d int64) {
			if progress != nil && time.Since(last) > 2*time.Second {
				progress(d)
				last = time.Now()
			}
		}, room)
		if err == nil {
			break
		}
		if done > before {
			try, moved = 1, time.Now()
		}
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if !again || time.Since(moved) >= giveUp { // >=: the clock of Windows can stand still for a while
			return err
		}
		if try == 1 {
			log.Printf("download %s stopped at %s, trying again: %v", filepath.Base(dst), humanBytes(done), explainErr(err))
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(min(time.Duration(try)*time.Second, 10*time.Second)):
		}
	}
	if wantBytes > 0 && done != wantBytes {
		return fmt.Errorf("the copy is incomplete (%d of %d bytes): try again", done, wantBytes)
	}
	if wantSHA != "" && !strings.EqualFold(hex.EncodeToString(h.Sum(nil)), wantSHA) {
		os.Remove(part)
		return errors.New("the copy is damaged (its SHA-256 differs) and was not kept: try again")
	}
	if st, err := os.Stat(part); err != nil || st.Size() != done { // the hash is of what arrived, not of what is on the disk
		os.Remove(part)
		return errors.New("the copy was disturbed by another program and was not kept: try again")
	}
	return renameSynced(part, dst)
}

// fetchGiveUp is how long a download from the controller may get nothing at all before it fails. A connection that
// is silent for fetchSilent is replaced by a new one.
var fetchGiveUp, fetchSilent = 5 * time.Minute, 45 * time.Second

// fetchRest appends what is missing after the first have bytes to part (hashed in h) and returns how many bytes part has
// then. again says that the link was the trouble, so that asking again can help.
func (n *Node) fetchRest(ctx context.Context, urlPath, part string, h hash.Hash, have int64, progress func(done int64), room *roomWatch) (done int64, again bool, err error) {
	// If the controller goes silent without closing the connection (powered off,
	// a dropped network path), no read would ever return. Drop the request after
	// fetchSilent without data.
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	stall := time.AfterFunc(fetchSilent, func() { cancel(errDownloadStalled) })
	defer stall.Stop()
	why := func(err error) error {
		if context.Cause(ctx) == errDownloadStalled {
			return fmt.Errorf("the controller sent nothing for %s, connection dropped", fetchSilent)
		}
		return err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", strings.TrimRight(n.config().Controller, "/")+urlPath, nil)
	if err != nil {
		return have, false, err
	}
	req.Header.Set("Authorization", "Bearer "+n.config().NodeKey)
	if have > 0 {
		req.Header.Set("Range", fmt.Sprintf("bytes=%d-", have))
	}
	client := n.controllerClient(0)
	defer client.CloseIdleConnections()
	resp, err := client.Do(req)
	if err != nil {
		return have, !strings.Contains(err.Error(), "fingerprint mismatch"), why(err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusPartialContent && have > 0:
	case resp.StatusCode == http.StatusOK:
		if have > 0 { // server ignored the range: start over
			h.Reset()
			have = 0
		}
	default:
		return have, resp.StatusCode >= 502 && resp.StatusCode <= 504, fmt.Errorf("the controller answered %s", resp.Status)
	}
	flags := os.O_CREATE | os.O_WRONLY
	if have > 0 && resp.StatusCode == http.StatusPartialContent {
		flags |= os.O_APPEND
	} else {
		flags |= os.O_TRUNC
	}
	f, err := os.OpenFile(part, flags, 0o644)
	if err != nil {
		return have, false, err
	}
	done = have
	buf := make([]byte, 1<<20)
	for {
		k, rerr := resp.Body.Read(buf)
		if k > 0 {
			stall.Reset(fetchSilent)
			if err := room.check(); err != nil {
				f.Close()
				return done, false, err
			}
			if _, werr := f.Write(buf[:k]); werr != nil {
				f.Close()
				return done, false, werr
			}
			h.Write(buf[:k])
			done += int64(k)
			progress(done)
		}
		if rerr == io.EOF {
			break
		}
		if rerr != nil {
			if cerr := f.Close(); cerr != nil {
				return done, false, cerr
			}
			return done, true, why(rerr) // keep .part for resume
		}
	}
	return done, false, f.Close()
}

// ---------- llama-server supervision ----------

type llamaMgr struct {
	noPics  map[string]string // model and llama.cpp build -> why its projector did not load there (node_pictures.go)
	n       *Node
	mu      sync.Mutex
	newest  string    // model named by the newest ticket when it was a load ("" for any other request)
	srv     *child    // the running llama-server; nil when there is none
	last    lastChild // the one that was stopped last
	port    int
	model   string
	opts    ModelLoad // what runs, with everything the node added
	asked   ModelLoad // the same load as it was asked for (askedLocked)
	ready   bool
	readyAt time.Time // when this process became ready
	hung    bool      // the watchdog killed this process because it stopped answering (killHung)
	busy    int
	served  int // requests ever taken by chatT: lets a timing run notice that something else used the server
	lastErr string
	ended   string // how the last server ended by itself (exitText), "" while there is one
	logTail *tailBuf
	gen     int           // bumps on every start/stop so stale watchers exit
	oomAt   uint64        // oomKills when this process started
	blind   bool          // the model was loaded while no graphics card was found (node_gpulook.go), or after a load on it failed (ModelLoad.GPUFailed)
	noRoom  bool          // it ran out of memory, and so did the try to start it again: nothing more is tried
	epoch   int           // bumps on every stop (not on a crash restart): a load that finds it changed was replaced
	seq     int           // the newest ticket of a request for this manager (begin; node_gpu.go)
	acted   int           // the newest ticket that stopped the server: older tickets are stale
	key     string        // random key this llama-server was started with (LLAMA_API_KEY); commands in the exec sandbox on the same node cannot read it
	fwds    []*rpcForward // loopback forwarders to the helpers of a TLS pool (node_rpc_forward.go)

	// idle unload: after idleAfter without a request the process is stopped and
	// cold remembers what to load again when the next request arrives.
	idleAfter time.Duration // 0 = never
	lastUsed  time.Time
	cold      *ModelLoad // as it was asked for (askedLocked)
	wakeMu    sync.Mutex // one reload at a time
	yieldMu   sync.Mutex // guards yield (gpu_yield.go)
	yield     gpuYield
	yieldTurn sync.Mutex // one look at the other programs, with the unload it may lead to, at a time

	rechecking atomic.Bool // afterQuietStop is looking at the server (node_watchdog.go)

	again     bool  // its port was taken: watch is starting it with another one, and waitReady waits for that
	againErr  error // why that start failed
	portTries int   // times that happened since the load began
	telling   int   // epoch of the load that still has to report how it ended: a start that fails meanwhile is its to report (notStarted)

	failed string // the last request's 500, "" once one was answered (failsAgain)

	collapses  int       // answers of a pooled model in a row that ended in endless repeats (node_poolcollapse.go)
	collapsing int       // what is known of that: collapseLooking, collapseModel, or 0
	reloadedAt time.Time // when it was last started again for that
	nonsense   bool      // and this process was ended for it (with hung)

	kv *kvState // chat caches of the running server (node_kvcache.go); nil when it has none

	locked   bool // the running server was started behind the network lock (node_quiet.go)
	loading  int  // loads in progress, including their speed checks (relockLoaded waits for them)
	checking int  // speed checks in progress (moeTrial, specTrial): the GPU yield, idle unload and Unload now leave them alone

	testing    int                  // the epoch of a pooled load whose server is still being tested (node_poolcheck.go); 0 for none
	poolProofs map[string]time.Time // when each pool answered the long test question (poolProof)

	pause func(point string) // nil outside tests: called at named points, so a test can let something else happen exactly there (at)
}

// at is a point where the order of two things matters. A test stops here and lets the other one happen first, so a rare
// order of events is replayed the same way every time (node_timing_test.go). Outside tests it does nothing.
func (l *llamaMgr) at(point string) {
	if l.pause != nil {
		l.pause(point)
	}
}

func newLlamaMgr(n *Node) *llamaMgr { return &llamaMgr{n: n} }

// draftModel is the draft model of the loaded (or idle-unloaded) model.
func (l *llamaMgr) draftModel() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.srv != nil || (l.cold != nil && l.cold.Name == l.opts.Name) {
		return l.opts.Draft // also one the node chose itself
	}
	if l.cold != nil {
		return l.cold.Draft
	}
	return ""
}

// loadedModel is the model that runs ("" when none does).
func (l *llamaMgr) loadedModel() string {
	model, _, _, _ := l.status()
	return model
}

// status is look for those who only ask about a model that runs.
func (l *llamaMgr) status() (model string, ready bool, busy int, lastErr string) {
	v := l.look()
	if v.state.running() {
		model = v.model
	}
	return model, v.state == llamaReady, v.busy, v.lastErr
}

// The rest of a model server's life with its port is in node_port.go.
func freePort() (int, error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer ln.Close()
	return ln.Addr().(*net.TCPAddr).Port, nil
}

// errSuperseded says a load was replaced by a newer request (another load, an unload, lending
// memory) while it was running. It stops quietly: the newer request owns the node now.
var errSuperseded = errors.New(opReplaced)

// opReplaced is the reason a load reports when a newer request replaced it. The controller treats
// exactly this text as quiet: it ends the load's waiter but is not a failure to show or notify about.
const opReplaced = "replaced by a newer request"

// begin takes a ticket for a new request: it is called in arrival order, before the work
// is handed to a goroutine. When two requests both reach the point of stopping the server,
// the newer ticket wins whatever order the goroutines run in. A request that fails early and
// never stops anything does not disturb a load that is already running.
func (l *llamaMgr) begin() int { return l.beginLoad("") }

// beginLoad is begin for a load of model name.
func (l *llamaMgr) beginLoad(name string) int {
	t := nextTicket()
	l.arrived(t, name)
	return t
}

// arrived puts a ticket down as the newest request, unless one with a newer ticket was quicker.
func (l *llamaMgr) arrived(ticket int, name string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if ticket > l.seq {
		l.seq, l.newest = ticket, name
	}
}

// newestLoadIs reports whether the newest request is a load of model name (it reports its own result).
func (l *llamaMgr) newestLoadIs(name string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.newest == name
}

// stop is a deliberate stop (unload, replace, shutdown): nothing is kept to reload. Every
// request that began before it is stale.
func (l *llamaMgr) stop() { l.stopCore(nil, true, staleAll) }

// stopIf is stop for a request that holds a ticket: it does nothing (and reports false) when
// a newer ticket has already stopped the server. On success it returns the new epoch.
func (l *llamaMgr) stopIf(ticket int) (int, bool) {
	return l.stopCore(func() bool { return ticket > l.acted }, true, ticket)
}

// makeWay is stopIf for a request that takes the model away to put another in its place (takeGPU).
// It also does nothing while a request is being answered (errAnswering). That look and the stop are one locked
// step, and a request counts itself under the same lock (takeTurn): the look a load takes when it begins is minutes
// old by the time its model has been hashed, and a request that began since was cut off in the middle of its answer.
func (l *llamaMgr) makeWay(ticket int) (epoch int, err error) {
	epoch, _ = l.stopCore(func() bool {
		switch {
		case ticket <= l.acted:
			err = errLoadReplaced
		case l.busy > 0:
			err = errAnswering
		}
		return err == nil
	}, true, ticket)
	return epoch, err
}

// actedSince reports whether a request with this ticket or a newer one has stopped the server already.
func (l *llamaMgr) actedSince(ticket int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return ticket <= l.acted
}

// epochOver reports whether something else has stopped or replaced the server since epoch.
func (l *llamaMgr) epochOver(epoch int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.epoch != epoch
}

// stopUnlessBusy is stop, except while a request is being answered: then it does nothing and reports false. The look and
// the stop are one locked step.
func (l *llamaMgr) stopUnlessBusy() bool {
	_, ok := l.stopCore(func() bool { return l.busy == 0 }, true, staleAll)
	return ok
}

// stopOwn is a load stopping its own server (to retry, or after a failure): it does nothing when
// something else has stopped or replaced the server since epoch. It returns the new epoch.
func (l *llamaMgr) stopOwn(epoch int) (int, bool) {
	return l.stopCore(func() bool { return l.epoch == epoch }, true, -1)
}

// staleAll is the ticket value stop() passes: see stopCore.
const staleAll = -2

// llamaStop is how llama-server is stopped.
var llamaStop = childStop{ask: 10 * time.Second}

// stopCore stops the process (and, with clearCold, forgets the idle-unloaded model) in one
// locked step when allowed (nil: always). ticket >= 0 records which request did it; staleAll marks every ticket issued so far stale; -1 changes nothing.
func (l *llamaMgr) stopCore(allowed func() bool, clearCold bool, ticket int) (int, bool) {
	l.mu.Lock()
	if allowed != nil && !allowed() {
		e := l.epoch
		l.mu.Unlock()
		return e, false
	}
	switch {
	case ticket == staleAll:
		l.acted = l.seq // an unconditional stop makes every request that began before it stale
		l.newest = ""   // and it is the newest request now: a load it replaces reports that itself (loadAsked)
	case ticket >= 0:
		l.acted = ticket
	}
	if clearCold {
		l.cold = nil
		if ticket != -1 { // somebody wants no model here, or another one: what was wrong with the last one is over
			l.lastErr = ""
		}
	}
	srv := l.srv
	l.last.set(srv)
	l.srv, l.ready, l.model = nil, false, ""
	l.gen++
	l.epoch++
	epoch := l.epoch
	fwds := l.fwds
	l.fwds = nil
	kv, kvSrv := l.kv, l.kvServerLocked()
	l.kv = nil // no request can take a slot from here on
	l.mu.Unlock()
	stopRPCForwards(fwds)
	if srv != nil {
		l.n.pushHeartbeat()
		l.n.kvBeforeStop(kv, kvSrv) // seal the chats' caches while the server can still write them
		srv.stop()
		l.n.noteGPUStop()
	} else if l.last.wait() {
		// Another request is still stopping the one before (an unload, and at once a load): with that beside it, the
		// next model would find the graphics card full and be put into RAM.
		l.n.noteGPUStop()
	}
	l.n.kvAfterStop(kv)
	return epoch, true
}

// beginCheck marks a load's speed checks as running and returns the call that ends them. No request is taken meanwhile
// (testingErrLocked): the checks stop and start the server. One that was taken before is seen by the first timing
// (specBench), which then leaves the server alone. Only the
// checks count, not the whole load: a load that is still hashing its model leaves the old one serving,
// and that one may still be unloaded.
func (l *llamaMgr) beginCheck() func() {
	l.mu.Lock()
	l.checking++
	l.mu.Unlock()
	return func() {
		l.mu.Lock()
		l.checking--
		ready := l.stateLocked() == llamaReady
		l.mu.Unlock()
		if ready { // also the model of a newer load, which was up before this check noticed that it was replaced
			l.n.pushHeartbeat()
		}
	}
}

// load is a request that takes its own ticket (boot autoload, idle wake).
func (l *llamaMgr) load(ml ModelLoad) { l.loadAt(ml, l.beginLoad(ml.Name)) }

// loadAt runs a load for the request that holds ticket want (from begin). It reports false when a newer
// request replaced it (nothing is reported to the controller then).
func (l *llamaMgr) loadAt(ml ModelLoad, want int) bool { return l.loadWith(ml, want, false) }

// loadWith is loadAt. waiting: a request waits for this load (an idle-unloaded model wakes), so what
// earlier speed checks found is used, but no new one is started.
func (l *llamaMgr) loadWith(ml ModelLoad, want int, waiting bool) bool {
	asked := ml
	l.mu.Lock()
	l.loading++
	l.mu.Unlock()
	defer func() {
		l.mu.Lock()
		l.loading--
		l.mu.Unlock()
	}()
	op := "model.load"
	fail := func(format string, a ...any) {
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("load %s: %s", ml.Name, msg)
		l.mu.Lock()
		// Not when the load was refused before it touched anything: the model that runs, or that is unloaded for
		// idleness, is still fine. A request that waits for its own model to come back (wake) reads the reason here.
		if l.srv == nil && (l.cold == nil || waiting) {
			l.lastErr = msg
		}
		l.mu.Unlock()
		l.n.opStatus(op, ml.Name, "failed", 0, 0, msg)
	}
	if err := l.n.leavingErr(); err != nil {
		fail("%v", err)
		return true
	}
	rt := l.n.currentRuntime()
	if rt == nil {
		fail("llama.cpp is not installed on this node yet: loading a model from the Models page installs it")
		return true
	}
	m, err := l.n.modelManifest(ml.Name)
	if err != nil {
		fail("model %s is not on this node: load it from the Models page, which copies it there", ml.Name)
		return true
	}
	defer l.n.markModelBusy(ml.Name)() // between the stop of the old server and the start of this one it is no server's model
	over := func() bool { return l.actedSince(want) }
	patience := answerPatience
	if waiting {
		patience = 0
	}
	if !l.n.waitAnswered(time.Now().Add(patience), over) {
		if over() {
			return false
		}
		fail("%v", errAnswering)
		return true
	}
	if l.n.tuning() {
		fail("%v", errTuning)
		return true
	}
	note := "" // what the person who picked the settings should know about this load
	if ml.CacheType == cacheF8 && !l.n.f8CacheOK(rt) {
		// Chosen in the Load dialog or by Tune on another build: this llama.cpp does not know the type, or (Vulkan)
		// knows it but aborts at load.
		log.Printf("load %s: this llama.cpp build (%s) cannot run the %s cache; using the 8-bit q8_0 cache instead", ml.Name, rt.Variant, cacheF8)
		ml.CacheType = "q8_0"
		note = "This node's llama.cpp build cannot run the 8-bit float cache, so the model runs with the 8-bit one instead."
	}
	if err := l.n.verifyModel(ml.Name); err != nil {
		if errors.Is(err, errFileGrew) { // it says what to do
			fail("model %s cannot be loaded: %v", ml.Name, err)
			return true
		}
		fail("model %s failed its integrity check: %v. Load it again to copy a good one", ml.Name, err)
		return true
	}
	now := detectHardware()
	blind := ml.GPUFailed || len(now.GPUs) == 0 || now.GPUTrouble != ""
	l.at("load:checked")
	var ok bool // is this still the newest request?
	if ml.pooled() {
		// Asked here as well as right before the start: a pool that cannot form leaves the model that runs now alone.
		if err := l.reachHelpers(ml.RPCPeers, over); err != nil {
			if over() {
				return false
			}
			fail("%v. %s", err, helperUnreached)
			return true
		}
	}
	epoch, err := l.n.takeGPU(gpuChat, want) // only now: a load that failed a check above has not touched what runs
	for end := time.Now().Add(patience); errors.Is(err, errAnswering) && l.n.waitAnswered(end, over) && time.Now().Before(end); {
		epoch, err = l.n.takeGPU(gpuChat, want) // a request had begun since the look above
	}
	if errors.Is(err, errLoadReplaced) || errors.Is(err, errAnswering) && over() {
		log.Printf("load %s: replaced by a newer request before it started", ml.Name)
		return false
	}
	if err != nil {
		fail("%v", err)
		return true
	}
	l.mu.Lock()
	if l.epoch == epoch {
		l.asked, l.blind = asked, blind
	}
	l.mu.Unlock()
	l.touch()
	l.n.touchModel(ml.Name)
	files := make([]string, 0, len(m.Files))
	ml.MMProj = ""
	for _, f := range m.Files {
		if strings.Contains(strings.ToLower(f.Path), "mmproj") {
			ml.MMProj = filepath.Join(l.n.modelsDir(), ml.Name, f.Path) // vision projector, passed as --mmproj
			continue
		}
		files = append(files, f.Path)
	}
	if len(files) == 0 {
		fail("model %s has no model file on this node: remove it in the node's details, then load it again", ml.Name)
		return true
	}
	// A model that wakes for a waiting request does not try again a projector that this llama.cpp could not read.
	if why := l.picturesKnownBad(ml.Name, rt.Build); waiting && ml.MMProj != "" && why != "" {
		ml.MMProj, ml.noPictures = "", true
		note = joinNotes(note, noPicturesNote(rt.Build, why))
	}
	sort.Strings(files) // split models: llama.cpp is given the first part
	modelPath := filepath.Join(l.n.modelsDir(), ml.Name, files[0])
	ml.DraftPath = ""
	if ml.Draft != "" {
		p, err := l.n.mainModelPath(ml.Draft)
		if err != nil {
			fail("draft model %s: %v", ml.Draft, err)
			return true
		}
		defer l.n.markModelBusy(ml.Draft)()
		l.n.touchModel(ml.Draft)
		ml.DraftPath = p
	}
	// A tensor split is an opt-in for two or more GPUs in this machine: it needs flash attention and a
	// 16-bit cache, and none of the automatic settings below. Anything else drops it. If llama-server
	// will not start with it, the load is repeated by layers.
	var beforeSplit *ModelLoad
	if ml.SplitMode != "" {
		if tensorSplitOK(ml, discreteGPUs(detectHardware().GPUs)) {
			orig := ml
			beforeSplit = &orig
			ml.FlashAttn, ml.CacheType = "on", ""
		} else {
			log.Printf("load %s: tensor split ignored (it needs two or more GPUs, no pool and a GPU run)", ml.Name)
			ml.SplitMode = ""
		}
	}
	// Nobody chose a draft model: use a small one of the same family that is already on this node.
	autoDraft := false
	if ml.Draft == "" && ml.GPULayers != "0" && !hasDraftArg(ml.ExtraArgs) && ml.SplitMode == "" {
		if d := autoDraftFor(l.n.listModels(), ml.Name); d != "" {
			if p, err := l.n.mainModelPath(d); err == nil {
				defer l.n.markModelBusy(d)()
				ml.Draft, ml.DraftPath, autoDraft = d, p, true
				l.n.touchModel(d)
				log.Printf("load %s: speculative decoding with %s", ml.Name, d)
			}
		}
	}
	c := l.n.ensureGPUCheck(rt, ml.Name, waiting, func() bool { return l.epochOver(epoch) })
	if l.epochOver(epoch) {
		log.Printf("load %s: replaced by a newer request", ml.Name)
		return false
	}
	if c != nil && (!ml.pooled() || c.Slower && c.GPUTPS == 0) && // "0" keeps a pool's helpers empty too: only for a GPU that did not work at all
		(ml.GPULayers == "" || ml.GPULayers == "auto") {
		switch {
		case c.Slower:
			ml.GPULayers = "0" // measured: this GPU is slower than the CPU (an explicit layer count is kept)
		case c.Skipped != "" && integratedOnly(detectHardware().checkGPUs()):
			ml.GPULayers = "0" // an integrated GPU is only used once it has been measured faster
		}
	}
	l.n.applyKeepFreeTo(&ml, rt)
	l.n.leaveOthersMemory(&ml, rt)
	// Settings chosen here, not by the user (the draft model, an 8-bit cache), are tried first;
	// if llama-server will not start with them, the load is repeated without them.
	plain := ml
	plain.SpecType = "" // the node alone decides this; a value from the controller is not trusted
	ml.SpecType = ""
	plain.MoECacheMiB, ml.MoECacheMiB = 0, 0 // likewise: only the node's own check sets the expert cache
	plain.MoECacheFit, ml.MoECacheFit = false, false
	plain.LoadNone, ml.LoadNone = false, false // and whether the weights are read into RAM (node_loadmode.go)
	plain.BigBatch, ml.BigBatch = false, false // and the bigger prompt batch that goes with it
	if autoDraft {
		plain.Draft, plain.DraftPath = "", ""
	}
	if beforeSplit != nil {
		plain.SplitMode, plain.FlashAttn, plain.CacheType = "", beforeSplit.FlashAttn, beforeSplit.CacheType
	}
	var weights int64
	for _, f := range m.Files {
		weights += f.Bytes
	}
	// Drafting without a draft model (MTP, n-gram): used where an earlier speed check found it faster,
	// and timed once after this load when there is no verdict yet.
	specTyp, specK := l.n.specCandidate(rt, ml, modelPath, weights)
	autoSpec, trySpec := false, false
	if specTyp != "" {
		if v := l.n.savedSpecVerdict(specK, rt.Build); v == nil {
			trySpec = !waiting
		} else if v.Keep {
			ml.SpecType, autoSpec = specTyp, true
		}
	}
	var moe moePlan
	if beforeSplit == nil {
		moe = l.n.applyKVFit(&ml, modelPath, weights, true)
	}
	// Where the experts of a big mixture-of-experts model go: Outpost's split, or whatever an earlier
	// speed check on this node found faster; timed once after this load when there is no verdict yet.
	var moeCands []moeCand
	moeK := ""
	if moeWanted(ml, moe.Shape, weights, l.n.hello().RAMBytes, moe.Auto) {
		moeK = moeKey(rt, detectHardware().checkGPUs(), ml.Name)
		fitFlag := l.n.hasServerFlag(rt.ServerPath, moeCacheFitFlag)
		v := l.n.savedMoeVerdict(moeK)
		recheck := v != nil && fitFlag && !v.tried(moeCacheFit) // made before this build could size the expert cache itself
		apply := func() {
			applyMoeVerdict(&ml, v, moe.Shape, weights, moe.Usable, (v.Winner == moeCache && l.n.hasServerFlag(rt.ServerPath, moeCacheFlag)) || (v.Winner == moeCacheFit && fitFlag))
		}
		switch {
		case v != nil && !recheck:
			apply()
		case !trySpec && !waiting: // no verdict yet, or a re-check; one check per load, so drafting is timed on the next one
			moeCands = l.n.moeCandidates(rt, ml, moe.Shape, weights, moe.Usable)
		}
		if recheck && len(moeCands) == 0 {
			apply() // no check on this load: keep what the last one measured until the re-check runs
		}
	}
	if moe.Shape != nil && loadNoneWanted(ml, moe.Shape, kvMemAvailable()) && l.n.hasServerFlag(rt.ServerPath, loadModeFlag) {
		ml.LoadNone = true
		log.Printf("load %s: experts kept in RAM: reading the weights into RAM (-lm none) instead of mapping the file, which reads long prompts faster", ml.Name)
		if !hasBatchArg(ml.ExtraArgs) {
			ml.BigBatch = true
			log.Printf("load %s: reading prompts in batches of %d tokens", ml.Name, bigBatch)
		}
	}
	autoKV := ml.CacheType != plain.CacheType || ml.CPUMoe != plain.CPUMoe || ml.MoECacheMiB != plain.MoECacheMiB || ml.MoECacheFit != plain.MoECacheFit // not LoadNone: taking only that away has its own retry below
	if ml.pooled() {
		if err := l.reachHelpers(ml.RPCPeers, func() bool { return l.epochOver(epoch) }); err != nil {
			l.forgetProof(rt, ml)
			if _, ok := l.stopOwn(epoch); !ok {
				return false
			}
			fail("%v", err)
			return true
		}
	}
	err = l.startAndWait(rt, ml, modelPath, op, epoch)
	l.at("load:started")
	if err != nil && errors.Is(err, errSuperseded) {
		log.Printf("load %s: replaced by a newer request", ml.Name)
		return false
	}
	// Only the picture part did not load: go on without it, and say so. Anything else that then fails is reported as itself.
	if why := l.picturesFailed(ml, err); why != "" {
		if epoch, ok = l.stopOwn(epoch); !ok { // first: its watch must not start it again while the files are checked
			return false
		}
		if verr := l.n.verifyAfterFailure(ml.Name); verr != nil { // a damaged file is not a model without pictures
			l.forgetProof(rt, ml)
			fail("model %s did not start because its file on this node is damaged: %v. Load it again to copy a good one", ml.Name, verr)
			return true
		}
		log.Printf("load %s: the picture part did not load (%s); loading without pictures", ml.Name, why)
		l.notePictures(ml.Name, rt.Build, why)
		note = joinNotes(note, noPicturesNote(rt.Build, why))
		ml.MMProj, ml.noPictures, plain.MMProj, plain.noPictures = "", true, "", true
		if beforeSplit != nil {
			beforeSplit.MMProj, beforeSplit.noPictures = "", true
		}
		err = l.startAndWait(rt, ml, modelPath, op, epoch)
		if errors.Is(err, errSuperseded) {
			return false
		}
	}
	if err != nil && ml.BigBatch && !errors.Is(err, errReadySlow) {
		// First only the bigger batch: it is what needs more GPU memory.
		log.Printf("load %s: did not start with prompt batches of %d (%v); trying again with llama.cpp's own", ml.Name, bigBatch, explainErr(err))
		if epoch, ok = l.stopOwn(epoch); !ok {
			return false
		}
		ml.BigBatch = false
		err = l.startAndWait(rt, ml, modelPath, op, epoch)
		if errors.Is(err, errSuperseded) {
			return false
		}
	}
	if err != nil && ml.LoadNone && !errors.Is(err, errReadySlow) {
		// Then only the load mode: the rest (Outpost's split of the experts, the 8-bit cache) worked before it was added.
		log.Printf("load %s: did not start with -lm none (%v); trying again with the file mapped", ml.Name, explainErr(err))
		if epoch, ok = l.stopOwn(epoch); !ok {
			return false
		}
		ml.LoadNone = false
		err = l.startAndWait(rt, ml, modelPath, op, epoch)
		if errors.Is(err, errSuperseded) {
			return false
		}
	}
	if err != nil && (autoDraft || autoKV || autoSpec || beforeSplit != nil || errors.Is(err, errReadySlow) && (ml.BigBatch || ml.LoadNone)) {
		log.Printf("load %s: failed with the automatic settings (%v); trying again without them", ml.Name, explainErr(err))
		if epoch, ok = l.stopOwn(epoch); !ok {
			return false
		}
		if beforeSplit != nil {
			log.Printf("load %s: tensor split did not start (%v); loading by layers instead", ml.Name, explainErr(err))
		}
		ml = plain
		l.n.applyKVFit(&ml, modelPath, weights, false)
		err = l.startAndWait(rt, ml, modelPath, op, epoch)
		if errors.Is(err, errSuperseded) {
			return false
		}
		if err == nil && autoSpec {
			// it started without drafting but not with it: stop trying until a newer llama.cpp build
			l.n.saveSpecVerdict(specK, specVerdict{Model: ml.Name, Type: specTyp, Note: specNoStart, Build: rt.Build, At: time.Now()})
		}
	} else if err == nil && len(moeCands) > 0 {
		var terr error
		done := l.beginCheck()
		ml, epoch, terr = l.moeTrial(rt, ml, modelPath, op, epoch, moeK, moeCands)
		done()
		if errors.Is(terr, errSuperseded) {
			log.Printf("load %s: replaced by a newer request", ml.Name)
			return false
		}
		err = terr
	} else if err == nil && trySpec { // only a server that started is timed: a failed start falls through to the report below
		var terr error
		done := l.beginCheck()
		ml, epoch, terr = l.specTrial(rt, ml, modelPath, op, epoch, specTyp, specK)
		done()
		if errors.Is(terr, errSuperseded) {
			log.Printf("load %s: replaced by a newer request", ml.Name)
			return false
		}
		err = terr
	}
	if err == nil && ml.pooled() {
		done := l.beginCheck()
		terr := l.testPool(rt, ml, op, epoch)
		done()
		if errors.Is(terr, errSuperseded) {
			log.Printf("load %s: replaced by a newer request", ml.Name)
			return false
		}
		if terr != nil { // the server did start: neither the build's files nor the model's are in doubt
			if _, ok := l.stopOwn(epoch); !ok {
				return false
			}
			fail("%v", terr)
			return true
		}
	}
	if err != nil {
		l.forgetProof(rt, ml)
		if _, ok := l.stopOwn(epoch); !ok {
			return false
		}
		if rerr := l.n.runtimeAfterFailure(rt); rerr != nil {
			fail("model %s did not start: %v", ml.Name, rerr)
			return true
		}
		if errors.Is(err, errReadySlow) { // it was reading the file well enough; hashing it would take as long again
			fail("%v", err)
			return true
		}
		if verr := l.n.verifyAfterFailure(ml.Name); verr != nil {
			fail("model %s did not start because its file on this node is damaged: %v. Load it again to copy a good one", ml.Name, verr)
			return true
		}
		fail("%v", err)
		return true
	}
	l.at("load:done")
	l.mu.Lock()
	current, down := l.epoch == epoch, l.againErr
	l.mu.Unlock()
	if !current {
		return false // replaced between "ready" and now
	}
	l.at("load:reporting")
	if down == nil {
		log.Printf("model %s loaded", ml.Name)
		l.touch()
		l.n.pushHeartbeat()
		_ = l.n.send("node.op_status", OpStatus{Op: op, Target: ml.Name, State: "ready", Detail: note})
		l.n.resendHello()
	}
	// The server can have ended since it was ready, and not have started again. Until here that is this load's to say
	// (telling), after its "ready" or in place of it; from here on it is said by the watch of the server (notStarted).
	l.mu.Lock()
	if current = l.epoch == epoch; current {
		l.telling, down = 0, l.againErr
	}
	l.mu.Unlock()
	if down != nil {
		if !current || errors.Is(down, errSuperseded) { // replaced, or the node is leaving
			return false
		}
		fail("%v", down)
	}
	return true
}

// tookEffect reports whether the load with this ticket is the one that put the running model there: a load that was
// refused has left the server of an earlier one running, maybe of the same model with other settings.
func (l *llamaMgr) tookEffect(name string, ticket int) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.srv != nil && l.model == name && l.acted == ticket
}

// startAndWait starts llama-server for a load and waits until it answers.
func (l *llamaMgr) startAndWait(rt *runtimeRecord, ml ModelLoad, modelPath, op string, epoch int) error {
	l.mu.Lock()
	if l.epoch == epoch {
		l.portTries, l.telling = 0, epoch
		l.collapsing, l.reloadedAt = 0, time.Time{}
		if l.testing = 0; ml.pooled() {
			l.testing = epoch // before the server runs: nobody may ask it ahead of the test
		}
	}
	l.mu.Unlock()
	if err := l.start(rt, ml, modelPath, 0, epoch); err != nil {
		return err
	}
	l.n.opStatus(op, ml.Name, "loading", 0, 0, "")
	l.n.pushHeartbeat()
	return l.waitReady(epoch, l.n.loadLimitOf(ml))
}

// hasDraftArg reports whether the extra arguments already choose a draft model.
func hasDraftArg(args []string) bool {
	for _, a := range args {
		if a == "-md" || a == "--model-draft" || a == "--spec-type" || strings.HasPrefix(a, "--model-draft=") {
			return true
		}
	}
	return false
}

// servingArgs are the cache, flash attention and draft model arguments.
func servingArgs(ml ModelLoad) []string {
	var a []string
	if ml.CacheType != "" {
		a = append(a, "-ctk", ml.CacheType, "-ctv", ml.CacheType)
	}
	if ml.FlashAttn != "" {
		a = append(a, "-fa", ml.FlashAttn)
	}
	if !hasMoeArg(ml.ExtraArgs) {
		switch {
		case ml.CPUMoe == "all":
			a = append(a, "--cpu-moe")
			if ml.MoECacheMiB > 0 {
				a = append(a, "--moe-cache-mib", strconv.Itoa(ml.MoECacheMiB))
			} else if ml.MoECacheFit {
				a = append(a, moeCacheFitFlag)
			}
		case ml.CPUMoe != "" && ml.CPUMoe != moeOff:
			a = append(a, "--n-cpu-moe", ml.CPUMoe)
		}
	}
	if ml.SplitMode == "tensor" {
		a = append(a, "-sm", "tensor")
	}
	if ml.LoadNone {
		a = append(a, "-lm", "none")
	}
	if ml.BigBatch {
		a = append(a, "-b", strconv.Itoa(bigBatch), "-ub", strconv.Itoa(bigBatch))
	}
	if ml.SpecType != "" && ml.DraftPath == "" {
		a = append(a, "--spec-type", ml.SpecType)
		if ml.SpecType == specTypeMTP {
			a = append(a, "--spec-draft-n-max", "3")
		}
	}
	if ml.DraftPath != "" {
		a = append(a, "-md", ml.DraftPath)
		if ml.GPULayers != "0" {
			a = append(a, "-ngld", "99") // the draft is small: keep it on the GPU when there is one
		}
	}
	return a
}

// mainModelPath is the file llama.cpp is given for a stored model.
func (n *Node) mainModelPath(name string) (string, error) {
	m, err := n.modelManifest(name)
	if err != nil {
		return "", fmt.Errorf("not on this node")
	}
	var files []string
	for _, f := range m.Files {
		if !strings.Contains(strings.ToLower(f.Path), "mmproj") {
			files = append(files, f.Path)
		}
	}
	if len(files) == 0 {
		return "", fmt.Errorf("no model file on this node")
	}
	sort.Strings(files)
	return filepath.Join(n.modelsDir(), name, files[0]), nil
}

// mmprojPath is the audio or vision projector file of a stored model, or "" when it has none.
func (n *Node) mmprojPath(name string) string {
	m, err := n.modelManifest(name)
	if err != nil {
		return ""
	}
	for _, f := range m.Files {
		if strings.Contains(strings.ToLower(f.Path), "mmproj") {
			return filepath.Join(n.modelsDir(), name, f.Path)
		}
	}
	return ""
}

// hasMoeArg is true when the extra arguments already choose where experts go.
func hasMoeArg(args []string) bool {
	for _, a := range args {
		if a == "--cpu-moe" || a == "-cmoe" || a == "--n-cpu-moe" || a == "-ncmoe" || strings.HasPrefix(a, "--n-cpu-moe=") {
			return true
		}
	}
	return false
}

const noMMProjOffload = "--no-mmproj-offload"

// projectorOnCPU says whether the picture part (mmproj) is to stay off the graphics card: the model runs on the
// processor. -ngl 0 alone does not do that, and a card that is not used for the model may crash on the projector (an old
// Mac's on a BF16 one). The extra arguments come later on the command line, so what they say about layers or the
// projector wins.
func projectorOnCPU(layers string, extra []string) bool {
	for i, a := range extra {
		name, value, joined := strings.Cut(a, "=")
		switch name {
		case "--mmproj-offload", noMMProjOffload:
			return false
		case "-ngl", "--gpu-layers", "--n-gpu-layers":
			if joined {
				layers = value
			} else if i+1 < len(extra) {
				layers = extra[i+1]
			}
		}
	}
	return layers == "0"
}

// hasThreadsArg is true when the extra arguments already choose the thread count.
func hasThreadsArg(args []string) bool {
	for _, a := range args {
		if a == "-t" || a == "--threads" || strings.HasPrefix(a, "--threads=") {
			return true
		}
	}
	return false
}

func hasJinjaArg(args []string) bool {
	for _, a := range args {
		if a == "--jinja" || a == "--no-jinja" {
			return true
		}
	}
	return false
}

// start launches llama-server for the request that holds epoch. When another request or a stop
// got in first, the new process is killed again and errSuperseded returned.
func (l *llamaMgr) start(rt *runtimeRecord, ml ModelLoad, modelPath string, restarts, epoch int) error {
	if bad := outboundArg(ml.ExtraArgs); bad != "" { // before anything below is opened, so nothing is left open
		return fmt.Errorf("the extra argument %s makes llama-server fetch or run things on its own, which Outpost does not allow: download the model on the Models page instead", bad)
	}
	if bad := tellingArg(ml.ExtraArgs); bad != "" {
		return fmt.Errorf("the extra argument %s would make llama-server write prompts to this node's log or disk, or replace the key Outpost gives it, which Outpost does not allow: remove it from the model's extra arguments", bad)
	}
	if len(ml.RPC) > 0 { // as the helper's side refuses plain lending (node_rpc.go)
		return errors.New("this controller asked to pool memory without TLS, which this node no longer does: update the controller")
	}
	if l.n.leavingErr() != nil {
		return errLeavingLoad
	}
	port, err := l.n.newPort()
	if err != nil {
		return err
	}
	args := []string{"-m", modelPath, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--no-webui", "-a", ml.Name}
	if ml.MMProj != "" {
		args = append(args, "--mmproj", ml.MMProj)
	}
	parallel := ml.Parallel
	if parallel <= 0 {
		parallel = 1
	}
	if ml.Ctx > 0 {
		// llama-server splits the context between slots: give each the full size.
		args = append(args, "-c", strconv.Itoa(ml.Ctx*parallel))
	}
	args = append(args, "-np", strconv.Itoa(parallel))
	kv := l.n.kvNew(ml, modelPath, rt, parallel)
	if kv != nil {
		// llama-server's slot files are anonymous files in RAM it inherits below (cmd.ExtraFiles).
		args = append(args, "--slot-save-path", kvSlotDir)
	}
	// With a card that cannot be used and no other, nothing goes to a software renderer in its place. Decided at every
	// start, also one after a crash, and only for the command line: ml keeps what was asked, for when the card works.
	asRun := ml
	if hw := detectHardware(); hw.GPUTrouble != "" && len(hw.checkGPUs()) == 0 && !ml.pooled() {
		asRun.GPULayers = "0"
	}
	args = append(args, servingArgs(asRun)...)
	args = append(args, l.n.cacheRAMArgs(rt.ServerPath, ml.ExtraArgs, machineRAM())...)
	if ml.Threads > 0 {
		args = append(args, "-t", strconv.Itoa(ml.Threads))
	} else if t := vmThreads(); t > 0 && !hasThreadsArg(ml.ExtraArgs) {
		args = append(args, "-t", strconv.Itoa(t))
	}
	if asRun.GPULayers != "" {
		args = append(args, "-ngl", asRun.GPULayers)
	}
	if ml.MMProj != "" && projectorOnCPU(asRun.GPULayers, ml.ExtraArgs) && l.n.hasServerFlag(rt.ServerPath, noMMProjOffload) {
		args = append(args, noMMProjOffload)
	}
	if ml.FitTargetMiB > 0 {
		args = append(args, "--fit-target", strconv.Itoa(ml.FitTargetMiB))
	}
	var rpcAddrs []string
	var fwds []*rpcForward
	if len(ml.RPCPeers) > 0 { // TLS helpers: llama-server talks to loopback forwarders
		f, addrs, err := startRPCForwards(ml.RPCPeers)
		if err != nil {
			l.n.kvAfterStop(kv)
			return err
		}
		fwds, rpcAddrs = f, addrs
	}
	if len(rpcAddrs) > 0 {
		args = append(args, "--rpc", strings.Join(rpcAddrs, ","))
	}
	if !hasJinjaArg(ml.ExtraArgs) {
		args = append(args, "--jinja") // the model's own chat template, which tool calling needs
	}
	args = append(args, ml.ExtraArgs...)
	cmd := exec.Command(rt.ServerPath, args...)
	cmd.Dir = filepath.Dir(rt.ServerPath)
	key := randHex(16)
	cmd.Env = llamaServerEnv(filepath.Dir(rt.ServerPath), key)
	if kv != nil {
		cmd.ExtraFiles = kv.mem
	}
	tail := &tailBuf{}
	cmd.Stdout, cmd.Stderr = tail, tail
	locked := l.n.lockEngineNet(cmd, addrPorts(rpcAddrs)...) // it may still reach the pooling helpers
	oomAt := oomKills()
	srv, err := l.n.startChild(cmd, llamaStop)
	if err != nil {
		stopRPCForwards(fwds)
		l.n.kvAfterStop(kv)
		if errors.Is(err, errLeaving) {
			return errLeavingLoad
		}
		return err
	}
	endFirstWhenOutOfMemory(cmd.Process.Pid)
	log.Printf("llama-server started (pid %d, port %d): %s", cmd.Process.Pid, port, strings.Join(args, " "))
	l.at("start:spawned")
	l.mu.Lock()
	leaving := srv.keep()
	if l.epoch != epoch || leaving != nil {
		l.mu.Unlock()
		srv.kill()
		stopRPCForwards(fwds)
		l.n.kvAfterStop(kv)
		if leaving != nil {
			return errLeavingLoad
		}
		return errSuperseded
	}
	l.collapses, l.failed = 0, ""
	l.hung, l.nonsense, l.readyAt, l.again, l.againErr = false, false, time.Time{}, false, nil
	l.srv, l.port, l.model, l.opts, l.ready, l.lastErr, l.ended, l.logTail = srv, port, ml.Name, ml, false, "", "", tail
	l.locked = locked
	l.key = key
	l.oomAt, l.noRoom = oomAt, false
	oldFwds := l.fwds
	l.fwds = fwds
	oldKV := l.kv // a server that crashed: its caches went with it
	l.kv = kv
	l.gen++
	gen := l.gen
	l.mu.Unlock()
	stopRPCForwards(oldFwds)
	l.n.kvAfterStop(oldKV)
	go l.watch(srv, gen, epoch, rt, ml, modelPath, restarts)
	return nil
}

// crashForget is how long a model server must have worked for its earlier crashes to stop counting against it.
// Without it a model that crashes once a week stayed down after the fourth week.
var crashForget = 30 * time.Minute

// crashesBefore is how many earlier crashes still count when a server that worked for ran ends by itself.
func crashesBefore(restarts int, ran time.Duration) int {
	if ran >= crashForget {
		return 0
	}
	return restarts
}

// watch restarts llama-server if it exits unexpectedly: 3 tries, counted anew after a good run (crashForget).
func (l *llamaMgr) watch(srv *child, gen, epoch int, rt *runtimeRecord, ml ModelLoad, modelPath string, restarts int) {
	<-srv.exited
	err := srv.err
	l.n.noteGPUStop()
	l.mu.Lock()
	if l.gen != gen { // stopped or replaced on purpose
		if l.srv == nil {
			l.hung = false
		}
		l.mu.Unlock()
		return
	}
	tail := ""
	if l.logTail != nil {
		tail = l.logTail.String()
	}
	l.ended = exitText(err, tail, 4)
	nonsense := l.nonsense
	l.nonsense = false
	wasUp, hung := l.ready, l.hung // one that never got ready is a failed load, reported as that
	seq := l.seq
	if !l.readyAt.IsZero() { // it did work
		restarts = crashesBefore(restarts, time.Since(l.readyAt))
	}
	l.srv, l.ready, l.hung = nil, false, false
	delete(l.poolProofs, poolProof(rt, ml)) // it hung, crashed, lost a helper or lost its way: the next load tests all of it
	// Started again at once with another port, by this watch alone, and not as a failure: a load that waits for this
	// server goes on waiting (waitReady), or it would hold the failure against the settings it is trying.
	// Also one that counted as ready: then the program that has the port answered in its place.
	again := !hung && l.portTries < maxPorts-1 && l.logTail != nil && strings.Contains(l.logTail.String(), portTaken)
	if l.again = again; again {
		l.portTries++
	}
	fwds := l.fwds
	kv := l.kv // its chat caches went with it: let go of the chats' keys and the RAM files now, not at the next load
	l.kv = nil
	lastErr := "llama-server exited" + l.ended
	noRAM := !hung && killedForMemory(err, l.oomAt) // a hung server was killed by the watchdog, whatever the count says
	if noRAM {
		lastErr = noRAMText
	}
	if a := absentHelper(l.fwds, true); a != nil && !hung { // it may have ended for that: the model did not fit without the helper, say
		lastErr = fmt.Sprintf("%v%s", a, l.ended)
	} else if h := cutHelper(l.fwds); h != "" {
		lastErr = fmt.Sprintf("the connection to %s, "+helperLost+", and llama-server stops then (%v)", h, err)
	}
	l.lastErr = lastErr
	l.mu.Unlock()
	l.n.kvAfterStop(kv)
	if again {
		log.Printf("%s: another program took the port chosen for llama-server; trying another one", ml.Name)
		// One that counted as ready has no load waiting for it any more: this watch looks after the new one itself, or it
		// would stay "loading" for good.
		start := l.start
		if wasUp {
			start = l.startAlone
		}
		if err := start(rt, ml, modelPath, restarts, epoch); err != nil {
			l.notStarted(ml.Name, gen, epoch, seq, err)
		}
		return
	}
	switch {
	case nonsense:
		l.n.noteCrash(ml.Name + ": its answers became endless repeats, so the pooled model was loaded again")
	case hung:
		l.n.noteCrash(ml.Name + ": llama-server stopped answering, so it was stopped and started again")
	case wasUp:
		l.n.noteCrash(ml.Name + ": " + lastErr)
	}
	log.Printf("%s", lastErr)
	if restarts >= 3 && rt != nil && rt.Variant == "macos-x64-compat-metal" {
		// The Metal build keeps failing: stop asking for it, so the next load installs the CPU build.
		l.n.mu.Lock()
		l.n.metalFailed = "the Metal build did not work on this Mac"
		l.n.mu.Unlock()
		lastErr += ". The Metal build did not work on this Mac, so Outpost switched this node back to the CPU build; load the model again"
		l.mu.Lock()
		l.lastErr = lastErr
		l.mu.Unlock()
		log.Printf("%s", lastErr)
		l.n.resendHello()
	}
	if noRAM && !wasUp { // no room: trying the same again ends the same way
		if restarts == 0 {
			return // the load is waiting for this server: it tries other settings, or reports the failure itself
		}
		l.mu.Lock()
		l.noRoom = l.gen == gen
		l.mu.Unlock()
		restarts = 3
	}
	if restarts >= 3 {
		stopRPCForwards(fwds) // nothing uses them any more; l.fwds keeps them, so an answer cut off by this can still name the helper
		l.n.opStatus("model.load", ml.Name, "failed", 0, 0, lastErr)
		return
	}
	time.Sleep(2 * time.Second)
	// An unload, another load or a switch to lending memory during the wait
	// bumps gen: do not bring this model back behind its back.
	l.mu.Lock()
	replaced := l.gen != gen
	l.mu.Unlock()
	if replaced {
		return
	}
	if err := l.startAlone(rt, ml, modelPath, restarts+1, epoch); err != nil {
		if !errors.Is(err, errSuperseded) {
			err = fmt.Errorf("llama-server stopped and could not be started again: %w", err)
		}
		l.notStarted(ml.Name, gen, epoch, seq, err)
	}
}

// notStarted notes that the server that ended (the one of gen) could not be started again, and tells the controller as
// for a load that failed: nothing else would, and the node just showed no model. A load that is still under way hears
// it instead and reports it itself (telling), so the controller never hears "failed" and then "ready" for one load.
// seq is what it was when the server ended: after a newer request, this failure is not the result to show.
func (l *llamaMgr) notStarted(name string, gen, epoch, seq int, err error) {
	l.mu.Lock()
	if l.gen != gen { // stopped or replaced meanwhile
		l.mu.Unlock()
		return
	}
	l.again, l.againErr, l.lastErr = false, err, err.Error()
	report := l.telling != epoch && l.seq == seq && !errors.Is(err, errSuperseded)
	fwds := l.fwds
	l.mu.Unlock()
	stopRPCForwards(fwds) // of the server that ended
	log.Printf("%s: %v", name, explainErr(err))
	if report {
		l.n.opStatus("model.load", name, "failed", 0, 0, err.Error())
	}
	l.n.pushHeartbeat() // also when it is not this failure to report: the controller should not count on the model until the next heartbeat
}

// cardLook looks for the graphics card before a server is started again by itself. A server often ends because its
// card went away (a driver that restarts, a card that fell off the bus), and the one started in its place then runs on
// the processor. Only a load noted that (loadWith), so this model stayed on the processor for good: the node goes on
// looking for the card (node_gpulook.go), and its reports say that the model runs without it once it is back, so the
// controller loads it again (gpu_unused.go).
func (l *llamaMgr) cardLook(epoch int) {
	hw := detectHardware()
	if len(hw.GPUs) > 0 && hw.GPUTrouble == "" {
		return
	}
	l.mu.Lock()
	if l.epoch == epoch {
		l.blind = true
	}
	l.mu.Unlock()
	l.n.gpus.said(l.n, hw.GPUs, hw.GPUTrouble) // look again, and tell the controller when it is back
}

// startAlone starts the server again when no load waits for it (after a crash, or with another port once it counted
// as ready), and stays with it until it answers. The error is that of the start.
func (l *llamaMgr) startAlone(rt *runtimeRecord, ml ModelLoad, modelPath string, restarts, epoch int) error {
	l.cardLook(epoch)
	if err := l.reachHelpers(ml.RPCPeers, func() bool { return l.epochOver(epoch) }); err != nil {
		return err
	}
	if err := l.start(rt, ml, modelPath, restarts, epoch); err != nil {
		return err
	}
	// A server that runs but never answers would stay "loading" for good: nothing else looks at it again, and
	// Unload in the tray refuses a model that is loading. One that ends by itself has its own watch.
	err := l.waitReady(epoch, l.n.loadLimitOf(ml))
	why, end := " was started again after it stopped, and did not answer: ", errors.Is(err, errReadyTimeout)
	if err == nil { // it answers, but maybe without a helper
		l.mu.Lock()
		if l.epoch == epoch && l.ready {
			err, why = absentHelper(l.fwds, false), " was started again after it stopped: "
			end = err != nil
		}
		l.mu.Unlock()
	}
	if end {
		l.mu.Lock()
		seq := l.seq
		l.mu.Unlock()
		if stopped, ok := l.stopOwn(epoch); ok {
			msg := ml.Name + why + err.Error()
			log.Printf("%s", msg)
			// The stop can take ten seconds. A request that came meanwhile (a load of this same model, say) has
			// the node now: this failure is not its result, and must not be reported under its name.
			l.mu.Lock()
			mine := l.epoch == stopped && l.seq == seq
			if mine {
				l.lastErr = msg
			}
			l.mu.Unlock()
			if mine {
				l.n.opStatus("model.load", ml.Name, "failed", 0, 0, msg)
				l.n.pushHeartbeat()
			}
		}
	}
	return nil
}

// errLeavingLoad is what start answers on a node that is leaving. It counts as replaced (errSuperseded) for a load
// and its speed checks: they stop quietly and write nothing down. Taken for a server that would not start, it made a
// speed check save "does not start with this setting" for good, and the load look for a damaged file.
var errLeavingLoad = fmt.Errorf("%w (%w)", errLeaving, errSuperseded)

// llamaServerEnv is the environment of a llama-server child: the library path
// plus a random API key. The key goes in the environment, not on the command
// line, because a command in the exec sandbox can read /proc/<pid>/cmdline of
// the node's processes but not their environment. Without it a command could
// call the server on 127.0.0.1 directly (free inference, other people's
// prompts in flight, the RPC protocol).
func llamaServerEnv(dir, key string) []string {
	return append(llamaEnv(dir), "LLAMA_API_KEY="+key)
}

// authorize adds the server's key to a request the node makes to it.
func (l *llamaMgr) authorize(req *http.Request) {
	l.mu.Lock()
	key := l.key
	l.mu.Unlock()
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
}

func (l *llamaMgr) baseURL() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return fmt.Sprintf("http://127.0.0.1:%d", l.port)
}

// What the node says when a load ends without a model. The controller reads these words to tell whether a new llama.cpp
// build may be the cause (loadBuildFault), also those of nodes on another Outpost version: do not change them.
const (
	serverStoppedLoading = "llama-server stopped while loading"
	serverStuckLoading   = "llama-server was stuck"
	helperLost           = "which lends this model memory, was lost"
)

// waitReady waits until the server started for the request that holds epoch answers. It
// gives up with errSuperseded as soon as another request or a stop has come in, so it
// never reports another load's server as its own.
func (l *llamaMgr) waitReady(epoch int, timeout time.Duration) error {
	start := time.Now()
	deadline := start.Add(timeout)
	client := &http.Client{Timeout: 3 * time.Second}
	var own ownCheck // of the process ownOf
	var ownOf *child
	var work loadWatch
	var still time.Duration
	for time.Now().Before(deadline) {
		l.mu.Lock()
		if l.epoch != epoch {
			l.mu.Unlock()
			return errSuperseded
		}
		srv, tail, port, lastErr, ended := l.srv, l.logTail, l.port, l.lastErr, l.ended
		if srv != ownOf {
			own, ownOf, work = ownCheck{}, srv, loadWatch{}
		}
		again, againErr := l.again, l.againErr
		l.mu.Unlock()
		if srv == nil && againErr != nil { // as it is: a node that is leaving is not a model that does not start
			return againErr
		}
		if srv == nil && again { // watch starts it with another port
			time.Sleep(20 * time.Millisecond)
			continue
		}
		if srv == nil {
			if lastErr == noRAMText {
				return errors.New(noRAMText)
			}
			if strings.Contains(lastErr, helperLost) || strings.Contains(lastErr, helperAbsent) { // says more than the server's last lines
				return errors.New(lastErr)
			}
			return errors.New(serverStoppedLoading + ended)
		}
		resp, err := client.Get(fmt.Sprintf("http://127.0.0.1:%d/health", port))
		if err == nil {
			ok := resp.StatusCode == 200
			resp.Body.Close()
			// Ours refuses a request without its key. A program that does not has the port that ours was to have:
			// its "ready" is not the model's, and ours is about to end and be started with another port (watch).
			// When ours does not end, it has the port after all (ownAfter).
			if ok && own.ours(client, fmt.Sprintf("http://127.0.0.1:%d", port), "llama-server", tail != nil && strings.Contains(tail.String(), portTaken)) {
				l.at("ready:answered")
				l.mu.Lock()
				if l.epoch != epoch {
					l.mu.Unlock()
					return errSuperseded
				}
				if l.srv != srv {
					// The server that answered has ended since (or ended and was started again): its answer says nothing
					// about what is there now. Marked ready, a dead server would be reported as a loaded model.
					l.mu.Unlock()
					continue
				}
				l.ready, l.readyAt = true, time.Now()
				l.lastUsed = l.readyAt // whoever asked for it gets a moment before it may make room for a game
				l.mu.Unlock()
				return nil
			}
		}
		// Small models load in a second or two: check often at first so the
		// first request is not held up to a second longer than needed.
		if time.Since(start) < 30*time.Second {
			time.Sleep(250 * time.Millisecond)
		} else {
			time.Sleep(time.Second)
		}
		// A big model has more time than the plain limit, but only while its server does something with it.
		if still = work.look(loadProgress(srv.cmd.Process.Pid), time.Now()); still >= readyStuck && time.Since(start) >= min(timeout, readyLimit) {
			break
		}
	}
	return loadLimitErr(time.Since(start), still, work.seen)
}

// promptProgress is llama-server's report while it reads the prompt
// (return_progress; older builds ignore the request and send none).
type promptProgress struct {
	Total     int   `json:"total"`
	Cache     int   `json:"cache"`
	Processed int   `json:"processed"`
	TimeMs    int64 `json:"time_ms"`
}

// maxToolCalls bounds the tool calls of one answer.
const maxToolCalls = 128

// maxThinkKeep caps how much thinking text is kept with an answer.
const maxThinkKeep = 64 << 10

// chatT runs one OpenAI-style chat completion against llama-server, streaming
// tokens through emit, and returns the final text and usage. emit gets reasoning
// (thinking models) with reasoning true, the answer with false; prog, when set,
// gets the prompt progress. tool, when set, gets every streamed
// tool_calls fragment as llama-server sends it (OpenAI delta shape), so the
// controller can pass them on to /v1 clients while the model is still writing.
func (l *llamaMgr) chatT(ctx context.Context, spec InferenceSpec, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	// Chat caches (node_kvcache.go): choose the slot, save what another chat left
	// on it and load this chat's saved cache, before the request runs.
	// The node counts as busy from here to the end of the request. That includes
	// saving and loading chat caches, which can take a while and happens before
	// the request itself, so a load, an unload or the idle unload does not take
	// the server away in the middle.
	l.awaitCollapse(ctx)
	if e := l.takeTurn(spec.Model); e != nil {
		return nil, e
	}
	defer func() {
		l.mu.Lock()
		l.busy--
		l.lastUsed = time.Now()
		l.mu.Unlock()
	}()
	emit, ended := l.watchCollapse(emit)
	defer ended() // before the turn is given back
	st, slot := l.kvAcquire(ctx, spec.KV)
	if st == nil {
		out, e := l.chatSlot(ctx, spec, emit, prog, tool, nil, -1)
		return out, l.afterServerError(out, e, nil, -1)
	}
	var last promptProgress
	out, e := l.chatSlot(ctx, spec, emit, func(p promptProgress) {
		last = p
		if prog != nil {
			prog(p)
		}
	}, tool, st, slot)
	e = l.afterServerError(out, e, st, slot) // while the slot is still this request's
	l.kvRelease(st, slot, out, last)
	return out, e
}

// takeTurn loads an idle-unloaded model again and counts the request as busy. That nothing is to be woken is seen in
// the same locked step that counts it, and the idle unload looks at the count under that lock too: so a model cannot
// be unloaded for idleness between the two. It could before, and the request then tried to wake the model while it
// was itself the reason the reload was refused ("the model is answering a request").
func (l *llamaMgr) takeTurn(model string) *ErrInfo {
	for try := 0; ; try++ {
		if e := l.wake(model); e != nil {
			return e
		}
		l.at("chat:woke")
		l.mu.Lock()
		if e := l.testingErrLocked(); e != nil {
			l.mu.Unlock()
			return e
		}
		if l.cold == nil || (model != "" && model != l.cold.Name) || try == 3 {
			l.busy++
			l.mu.Unlock()
			return nil
		}
		l.mu.Unlock() // unloaded for idleness since wake looked: wake it
	}
}

// chatSlot is chatT on a slot the node chose (slot >= 0), or on one llama-server chooses. The caller has taken its
// turn (takeTurn), so the model is not unloaded for idleness from under it.
func (l *llamaMgr) chatSlot(ctx context.Context, spec InferenceSpec, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta), st *kvState, slot int) (*InferenceOutput, *ErrInfo) {
	l.mu.Lock()
	if s := l.stateLocked(); !s.answers() {
		l.mu.Unlock()
		if s == llamaNoRoom {
			return nil, errf("inference_unavailable", true, "no model is loaded any more: %s", noRAMText)
		}
		return nil, errf("inference_unavailable", true, "no model is loaded and ready on this node: load one from the Nodes page")
	}
	if spec.Model != "" && spec.Model != l.model {
		cur := l.model
		l.mu.Unlock()
		return nil, errf("model_missing", true, "the node has %s loaded, not %s: load it there, or pick a node that has it", cur, spec.Model)
	}
	if l.kv != st {
		slot = -1 // another server than the one the slot was chosen on (a crash and restart)
	}
	l.served++
	l.lastUsed = time.Now()
	model := l.model
	l.mu.Unlock()

	body := map[string]any{"messages": chatPayload(spec.Messages), "stream": true, "stream_options": map[string]bool{"include_usage": true},
		"cache_prompt": true} // reuse the processed start of the prompt when it matches the last call on a slot
	if prog != nil {
		body["return_progress"] = true
	}
	if slot >= 0 {
		body["id_slot"] = slot
	}
	if spec.Params.Temperature != nil {
		body["temperature"] = *spec.Params.Temperature
	}
	if spec.Params.MaxTokens > 0 {
		body["max_tokens"] = spec.Params.MaxTokens
	}
	if len(spec.Params.Stop) > 0 {
		body["stop"] = spec.Params.Stop
	}
	if len(spec.Tools) > 0 {
		body["tools"] = spec.Tools
		if len(spec.Params.ToolChoice) > 0 {
			body["tool_choice"] = spec.Params.ToolChoice
		}
	}
	if p := spec.Params; p.TopP != nil {
		body["top_p"] = *p.TopP
	}
	if spec.Params.Seed != nil {
		body["seed"] = *spec.Params.Seed
	}
	if spec.Params.PresencePenalty != nil {
		body["presence_penalty"] = *spec.Params.PresencePenalty
	}
	if spec.Params.FrequencyPenalty != nil {
		body["frequency_penalty"] = *spec.Params.FrequencyPenalty
	}
	if spec.Params.TopK != nil {
		body["top_k"] = *spec.Params.TopK
	}
	if spec.Params.MinP != nil {
		body["min_p"] = *spec.Params.MinP
	}
	applySampling(body, model, spec.Params.NoThink) // the model maker's sampler settings, for what the caller left out
	if spec.Params.NoThink {
		body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
	}
	if len(spec.Params.ResponseFormat) > 0 && len(spec.Params.JSONSchema) == 0 {
		body["response_format"] = spec.Params.ResponseFormat
	}
	if len(spec.Params.JSONSchema) > 0 {
		body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "answer", "schema": spec.Params.JSONSchema}}
	}
	b, _ := json.Marshal(body)
	// The watchdog cancels this request (and restarts llama-server) if the
	// server goes quiet and stops answering its health check.
	outer := ctx
	ctx, cancelReq := context.WithCancel(ctx)
	defer cancelReq()
	dog := l.startWatchdog(ctx, cancelReq, len(spec.Tools) > 0)
	req, err := http.NewRequestWithContext(ctx, "POST", l.baseURL()+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, errf("bad_request", false, "%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	l.authorize(req)
	start := time.Now()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if dog.hung() {
			return nil, dog.err()
		}
		if ctx.Err() != nil {
			return nil, nil // cancelled or timed out; caller sets status
		}
		log.Printf("llama-server took the request and did not answer: %v", err)
		return nil, errf("inference_unavailable", true, "the model server closed the connection without answering")
	}
	defer resp.Body.Close()
	if resp.StatusCode == 400 && len(spec.Params.JSONSchema) > 0 {
		// An older llama.cpp build (or a schema it cannot turn into a grammar):
		// answer without the constraint instead of failing.
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		resp.Body.Close()
		log.Printf("llama-server refused the JSON schema (%s); answering without it", strings.TrimSpace(string(msg)))
		spec.Params.JSONSchema = nil
		cancelReq()
		return l.chatSlot(outer, spec, emit, prog, tool, st, slot)
	}
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		return nil, refusedErr("llama-server", resp.Status, resp.StatusCode, msg)
	}
	return readChatStream(outer, ctx, cancelReq, resp.Body, chatStreamOpts{model: model, thinkBudget: spec.Params.ThinkBudget, maxTokens: spec.Params.MaxTokens, start: start, alive: dog.alive,
		hung: func() *ErrInfo {
			if dog.hung() {
				return dog.err()
			}
			return nil
		},
		cut: func() string {
			l.mu.Lock()
			defer l.mu.Unlock()
			return cutHelper(l.fwds)
		}}, emit, prog, tool)
}

// serverGoingAway reports whether an error the model server sent in its stream
// means it is being stopped (llama-server says "server is shutting down").
func serverGoingAway(msg string) bool {
	// Only this exact case: a refusal that merely says "unavailable" (an attached
	// engine's "tool choice unavailable") would be retried on every node, and a
	// task would requeue on it forever.
	return strings.Contains(strings.ToLower(msg), "shutting down")
}

// errModelStopped says why an answer stopped halfway when the model server went away.
const errModelStopped = "the model server stopped in the middle of the answer"

// minPromptForSpeed is the fewest newly read prompt tokens whose reading speed is kept: a turn that reuses
// the cache and reads a dozen new tokens gives a speed that says nothing about the node.
const minPromptForSpeed = 64

// minGenForSpeed is the fewest written tokens whose speed is kept. A word or two says nothing about the node.
const minGenForSpeed = 8

// genSpeed is the writing speed in tokens a second, 0 when too little was written to tell. n counts every token
// (thinking, answer and tool calls) and secs runs from the first of them, so n tokens span n-1 steps.
func genSpeed(n int, secs float64) float64 {
	if n < minGenForSpeed || secs < minGenSecs.Seconds() {
		return 0
	}
	return math.Round(10*float64(n-1)/secs) / 10
}

// chatStreamOpts is what readChatStream needs to know about the request it reads the answer of.
type chatStreamOpts struct {
	model       string
	thinkBudget int             // stop when thinking passes this many chunks with no answer (0 = no limit)
	maxTokens   int             // the length limit the server was given (0 = none): one that ignores it is cut off
	start       time.Time       // when the request was sent
	alive       func(bool)      // called for every piece of data the server sends (the hung-model watchdog), true once the model has begun to write; may be nil
	hung        func() *ErrInfo // non-nil once the watchdog gave up on the server; may be nil
	cut         func() string   // the pooled node whose connection was just lost, or ""; may be nil
}

// stopped says why an answer stopped halfway: errModelStopped, and the pooled node that went away if one did.
func (o chatStreamOpts) stopped() string {
	if o.cut != nil {
		if h := o.cut(); h != "" {
			return errModelStopped + ", because the connection to " + h + ", which lends it memory, was lost"
		}
	}
	return errModelStopped
}

// readChatStream reads a streamed /v1/chat/completions answer (server-sent events) into an
// InferenceOutput. It is shared by llama-server (chatSlot) and an attached server (node_engine.go):
// the fields only llama-server sends (prompt_progress, timings) are simply absent from the others.
// outer is the caller's context and ctx the request's own, which cancelReq ends.
func readChatStream(outer, ctx context.Context, cancelReq context.CancelFunc, body io.Reader, o chatStreamOpts, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	if o.alive == nil {
		o.alive = func(bool) {}
	}
	if o.hung == nil {
		o.hung = func() *ErrInfo { return nil }
	}
	out := &InferenceOutput{Model: o.model}
	cacheSource := "not reported"
	var text strings.Builder
	var calls []WireToolCall
	var firstAny time.Time        // first token of any kind (the wait the person sees)
	promptN := 0                  // the prompt's length, from the progress reports
	genN, genMS := 0, 0.0         // llama-server's own count and time of what it wrote
	reasonN, thinkCut := 0, false // thinking chunks seen (about one token each); budget spent
	var think strings.Builder     // the thinking text, kept with the answer (capped)
	var thinkStart, thinkEnd time.Time
	done := false                     // the server said [DONE]
	var inline thinkSplitter          // thinking the server left in the answer
	pieces, size, over := 0, 0, false // pieces and characters written; past the limit, so the server ignores it
	maxSize := answerBytes(o.maxTokens)
	events, torn, junk := 0, 0, 0 // pieces of data read, ones that were no JSON, and characters that were no data
	var whole strings.Builder     // a reply that is no stream but one JSON object
	addThink := func(s string) {
		if s == "" {
			return
		}
		emit(true, s)
		if thinkStart.IsZero() {
			thinkStart = time.Now()
		}
		thinkEnd = time.Now()
		if think.Len() < maxThinkKeep {
			think.WriteString(s)
		}
		reasonN++
		if b := o.thinkBudget; b > 0 && reasonN > b && text.Len() == 0 && len(calls) == 0 {
			thinkCut = true
		}
	}
	addText := func(s string) {
		if s != "" {
			text.WriteString(s)
			emit(false, s)
		}
	}
	sc := bufio.NewScanner(body)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	type delta struct {
		Content    *string `json:"content"`
		Reasoning  *string `json:"reasoning_content"` // thinking models: shown live, never part of the answer
		Reasoning2 *string `json:"reasoning"`         // the same under the name newer vLLM versions use
		ToolCalls  []struct {
			Index    int    `json:"index"`
			ID       string `json:"id"`
			Function struct {
				Name      string          `json:"name"`
				Arguments json.RawMessage `json:"arguments"`
			} `json:"function"`
		} `json:"tool_calls"`
	}
	for eof := false; !eof; {
		data, isData := "", false
		if sc.Scan() {
			line := sc.Text()
			if data, isData = sseData(line); !isData {
				if events == 0 && (whole.Len() > 0 || strings.HasPrefix(strings.TrimSpace(line), "{")) && whole.Len() < maxAnswerBytes {
					whole.WriteString(line + "\n")
				} else if !strings.HasPrefix(line, ":") { // a comment: the server's keep-alive
					junk += len(strings.TrimSpace(line))
				}
				continue
			}
		} else {
			eof = true
			if events > 0 || sc.Err() != nil || !json.Valid([]byte(whole.String())) {
				break
			}
			data, done = whole.String(), true // the server does not stream
		}
		if data == "" {
			continue
		}
		events++
		if data == "[DONE]" {
			done = true
			break
		}
		var chunk struct {
			Choices []struct {
				Delta        delta   `json:"delta"`
				Message      *delta  `json:"message"` // the whole answer at once
				FinishReason *string `json:"finish_reason"`
			} `json:"choices"`
			Usage *struct {
				PromptTokens        int `json:"prompt_tokens"`
				CompletionTokens    int `json:"completion_tokens"`
				PromptTokensDetails *struct {
					Cached int `json:"cached_tokens"`
				} `json:"prompt_tokens_details"`
			} `json:"usage"`
			Progress *promptProgress `json:"prompt_progress"`
			// An error the server sends in the stream (llama-server does, then stops).
			Error json.RawMessage `json:"error"`
			// llama-server's timings block (final chunk): cache_n is the prompt
			// tokens reused, prompt_n the ones it had to read.
			Timings *struct {
				CacheN    int     `json:"cache_n"`
				PromptN   int     `json:"prompt_n"`
				PromptTPS float64 `json:"prompt_per_second"`
				GenN      int     `json:"predicted_n"`
				GenMS     float64 `json:"predicted_ms"`
			} `json:"timings"`
		}
		// A field of the wrong kind is left out and the rest is used; text that is no JSON at all is lost.
		if err := json.Unmarshal([]byte(data), &chunk); err != nil && !errors.As(err, new(*json.UnmarshalTypeError)) {
			torn, junk = torn+1, junk+len(data)
			continue
		}
		if e := string(chunk.Error); e != "" && e != "null" && e != `""` {
			said := streamError(chunk.Error)
			if serverGoingAway(said) {
				// llama-server being stopped mid-answer (unload, restart) says so
				// in the stream: the server is gone, so another node may answer.
				return nil, errf("inference_unavailable", true, "%s (%s)", o.stopped(), said)
			}
			// The model's own refusal (context full, bad request): not a node
			// problem, so it is not retried elsewhere; the error carries its words.
			e := errf("inference_failed", false, "model server: %s", firstNonEmpty(said, "error in the answer stream"))
			if streamFault(chunk.Error) {
				e.fault = firstNonEmpty(said, "error 500")
			}
			return nil, e
		}
		if chunk.Progress != nil {
			if chunk.Progress.Total > 0 {
				out.CachedTokens, cacheSource = chunk.Progress.Cache, "progress"
				promptN = chunk.Progress.Total
			}
			if prog != nil {
				prog(*chunk.Progress)
			}
		}
		for _, c := range chunk.Choices {
			if c.Message != nil {
				c.Delta = *c.Message
				for i := range c.Delta.ToolCalls {
					c.Delta.ToolCalls[i].Index = i
				}
			}
			if c.Delta.Reasoning == nil {
				c.Delta.Reasoning = c.Delta.Reasoning2
			}
			was := size
			if c.Delta.Reasoning != nil {
				size += len(*c.Delta.Reasoning)
				addThink(*c.Delta.Reasoning)
			}
			if c.Delta.Content != nil && *c.Delta.Content != "" {
				size += len(*c.Delta.Content)
				inThink, inText := inline.feed(*c.Delta.Content)
				addThink(inThink)
				addText(inText)
			}
			for _, tc := range c.Delta.ToolCalls { // arrives in pieces, keyed by index
				if tc.Index < 0 || tc.Index >= maxToolCalls {
					continue // the server may be any program the node's owner attached: its number must not end this one
				}
				args := argPiece(tc.Function.Arguments)
				size += len(args) + len(tc.Function.Name) + 1
				if tool != nil {
					tool(ToolDelta{Index: tc.Index, ID: tc.ID, Name: tc.Function.Name, Args: args})
				}
				for len(calls) <= tc.Index {
					calls = append(calls, WireToolCall{Type: "function"})
				}
				w := &calls[tc.Index]
				if tc.ID != "" {
					w.ID = tc.ID
				}
				w.Function.Name += tc.Function.Name
				w.Function.Arguments += args
			}
			if size > was {
				if pieces++; firstAny.IsZero() {
					firstAny = time.Now()
				}
			}
			if c.FinishReason != nil {
				out.FinishReason = *c.FinishReason
			}
		}
		o.alive(pieces > 0)
		if thinkCut {
			cancelReq() // stop generating; the caller asks again without thinking
			break
		}
		if size > maxSize || o.maxTokens > 0 && pieces > o.maxTokens+answerSlack {
			over = true
			cancelReq()
			log.Printf("the model server went on past the length limit (%d tokens, %d characters so far); cut off", o.maxTokens, size)
			break
		}
		if t := chunk.Timings; t != nil && t.PromptN >= minPromptForSpeed && t.PromptTPS > 0 {
			out.PromptTPS = math.Round(t.PromptTPS*10) / 10
		}
		if t := chunk.Timings; t != nil && t.GenN > 0 {
			genN, genMS = t.GenN, t.GenMS
		}
		if t := chunk.Timings; t != nil && t.CacheN > 0 {
			out.CachedTokens, cacheSource = t.CacheN, "timings"
			if out.PromptTokens == 0 {
				out.PromptTokens = t.CacheN + t.PromptN
			}
		}
		if chunk.Usage != nil {
			out.PromptTokens, out.OutputTokens = chunk.Usage.PromptTokens, chunk.Usage.CompletionTokens
			if d := chunk.Usage.PromptTokensDetails; d != nil && d.Cached > 0 {
				out.CachedTokens, cacheSource = d.Cached, "usage"
			}
		}
	}
	if thinkCut && outer.Err() == nil {
		out.FinishReason, out.Reasoning = "think_limit", think.String()
		// The server counts at the end of an answer, which does not come: about one token a piece.
		out.PromptTokens, out.OutputTokens = max(out.PromptTokens, promptN), max(out.OutputTokens, genN, pieces)
		log.Printf("chat thinking used its %d token budget with no answer; asking the caller to answer without thinking", o.thinkBudget)
		return out, nil
	}
	if e := o.hung(); e != nil {
		return nil, e
	}
	inThink, inText := inline.end()
	addThink(inThink)
	addText(inText)
	if over && outer.Err() == nil {
		out.FinishReason, out.OutputTokens, done = "length", max(out.OutputTokens, pieces), true
	} else if err := sc.Err(); errors.Is(err, bufio.ErrTooLong) {
		return nil, errf("inference_failed", false, "the model server sent a single piece of more than 16 MB, which is no answer: load the model again")
	} else if err != nil && ctx.Err() == nil {
		// The model server went away mid-answer (crashed, or was killed for
		// memory). A node problem, so a chat or task tries another node.
		return nil, errf("inference_unavailable", true, "%s (%v)", o.stopped(), err)
	}
	if outer.Err() != nil || ctx.Err() != nil && !over {
		return nil, nil
	}
	if size == 0 && len(calls) == 0 && (torn > 0 || events == 0 && junk+whole.Len() > 0) {
		return nil, notAnAnswer(o.model, junk+whole.Len())
	}
	if torn > 0 {
		log.Printf("%d pieces of the answer could not be read and are missing from it", torn)
	}
	if !done && out.FinishReason == "" {
		// The stream just ended: no [DONE] and no finish reason. A server
		// that closes the connection when it dies looks like this, and keeping
		// the text would save half an answer as if it were whole.
		return nil, errf("inference_unavailable", true, "%s", o.stopped())
	}
	out.Text = text.String()
	out.Reasoning = think.String()
	if out.Reasoning == "" {
		out.Reasoning, out.Text = splitClosedThink(out.Text)
	}
	if !thinkStart.IsZero() {
		out.ThinkSecs = max(int(thinkEnd.Sub(thinkStart).Seconds()+0.5), 1)
	}
	// One line per call so a missing reuse count can be told apart from a real miss in node.log.
	log.Printf("chat prompt %d tokens, %d reused from cache (%s)", out.PromptTokens, out.CachedTokens, cacheSource)
	for _, w := range calls {
		if !over || json.Valid([]byte(w.Function.Arguments)) { // the call that ran past the limit is no use to anybody
			out.ToolCalls = append(out.ToolCalls, w)
		}
	}
	if !firstAny.IsZero() && !o.start.IsZero() {
		out.FirstTokenMS = max(1, int(firstAny.Sub(o.start).Milliseconds()))
	}
	switch {
	case genN > 0:
		out.TokensPerSec = genSpeed(genN, genMS/1000)
	case !firstAny.IsZero():
		out.TokensPerSec = genSpeed(out.OutputTokens, time.Since(firstAny).Seconds())
	}
	tidyOutput(out)
	return out, nil
}

// runInference handles a job with kind "inference".
func (n *Node) runInference(ctx context.Context, jd JobDispatch, res *JobResult) {
	n.sd.stopIdle() // an image model holds GPU memory the chat model needs
	var spec InferenceSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil || len(spec.Messages) == 0 {
		res.Status, res.Error = "failed", errf("bad_request", false, "inference spec needs messages")
		return
	}
	sw := newStreamer(n, jd.JobID, spec.Stream)
	w, rw := sw.writer("tokens"), sw.writer("reasoning")
	pw := sw.writer("progress")
	var tool func(ToolDelta)
	if spec.StreamTools {
		// One JSON line per fragment; a controller that did not ask never gets this stream.
		tw := sw.writer("tools")
		tool = func(d ToolDelta) {
			b, _ := json.Marshal(d)
			_, _ = tw.Write(append(b, '\n'))
		}
	}
	chat := n.llama.chatT
	if n.vllm.active() {
		chat = n.vllm.chat // a Hugging Face folder model served by vLLM (node_vllm.go)
	} else if n.engineInUse() {
		chat = n.ext.chat // a server the machine's owner attached answers while llama-server has no model
	}
	out, e := chat(ctx, spec, func(reasoning bool, s string) {
		if reasoning {
			_, _ = rw.Write([]byte(s))
		} else {
			_, _ = w.Write([]byte(s))
		}
		sw.token()
	}, func(p promptProgress) {
		// "processed total cached ms" per report; the controller reads the last line
		fmt.Fprintf(pw, "%d %d %d %d\n", p.Processed, p.Total, p.Cache, p.TimeMs)
	}, tool)
	sw.close()
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Status = "timed_out"
	case errors.Is(ctx.Err(), context.Canceled) && n.restartingNow():
		// Cut off by this node's own restart, not stopped by the person: a node
		// problem, so the chat tries another node instead of saying "cancelled".
		res.Status, res.Error = "failed", errf("lost", true, "the node restarted in the middle of the answer")
	case errors.Is(ctx.Err(), context.Canceled):
		res.Status = "cancelled"
	case e != nil:
		res.Status, res.Error = "failed", e
	default:
		res.Status = "succeeded"
		res.Output, _ = json.Marshal(out)
	}
}

// restartingNow reports whether this node is restarting (restartSelf) or ending (quit).
func (n *Node) restartingNow() bool {
	n.mu.Lock()
	defer n.mu.Unlock()
	return n.restarting
}

// discreteGPUs are the GPUs a llama.cpp build can use for a split: not integrated, not Apple, with a backend.
func discreteGPUs(gpus []GPUInfo) []GPUInfo {
	var out []GPUInfo
	for _, g := range gpus {
		if !g.Integrated && g.Vendor != "apple" && g.Backend != "" {
			out = append(out, g)
		}
	}
	return out
}

// tensorSplitOK says whether a tensor split makes sense for this load: two or more GPUs, a run on the
// GPUs, no pool, and no compressed cache or flash attention switched off.
func tensorSplitOK(ml ModelLoad, gpus []GPUInfo) bool {
	return ml.SplitMode == "tensor" && len(gpus) >= 2 && ml.GPULayers != "0" && !ml.pooled() && ml.FlashAttn != "off" && ml.CacheType == "" && !hasMoeArg(ml.ExtraArgs)
}
