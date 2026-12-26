package main

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// Rare orders of events on a node, each replayed the same way every time. Two things that normally happen far apart
// (a model server ending, and the load that waits for it; a request, and the idle unload) are made to happen in the
// one order that went wrong, by stopping one of them at a named point (llamaMgr.at) or by calling the two steps one
// after the other where the code has them as separate steps (acceptJob and cancelJob). No test here waits for a
// time to pass in order to hit a gap: the gap is entered on purpose.

// statusesOf are the reports about one operation that a node has sent so far, as "state" or "state: error".
func statusesOf(sent []Envelope, op string) []string {
	var out []string
	for _, e := range sent {
		var st OpStatus
		if e.Type != "node.op_status" || json.Unmarshal(e.Body, &st) != nil || st.Op != op {
			continue
		}
		if st.Error != "" {
			out = append(out, st.State+": "+st.Error)
		} else {
			out = append(out, st.State)
		}
	}
	return out
}

// once runs f the first time the manager reaches point.
func once(point string, f func()) func(string) {
	var o sync.Once
	return func(p string) {
		if p == point {
			o.Do(f)
		}
	}
}

// A model server answers "ready" and ends before the node has written that down. The node must not take the
// answer of a server that is gone as the state of what is there now: it reported the model as loaded, and when the
// server had ended for lack of memory nothing ever corrected that.
func TestServerThatEndsAsItAnswersReadyIsNotReady(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	defer l.stop()
	sick := filepath.Join(t.TempDir(), "sick")
	t.Setenv("OUTPOST_FAKE_SICK", sick)
	epoch, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, epoch); err != nil {
		t.Fatal(err)
	}
	l.pause = once("ready:answered", func() {
		l.mu.Lock()
		proc := l.srv.cmd.Process
		l.mu.Unlock()
		// The node starts a server that ended by itself again two seconds later. On a machine that stalls for that
		// long, the load would find that next server instead of none: it never answers, so the load cannot take it
		// for the one that did.
		if err := os.WriteFile(sick, nil, 0o644); err != nil {
			t.Error(err)
		}
		proc.Kill()
		waitFor(t, func() bool { // until the node has seen it end
			l.mu.Lock()
			defer l.mu.Unlock()
			return l.srv != nil && l.srv.cmd.Process != proc || l.srv == nil
		})
	})
	err := l.waitReady(epoch, 4*time.Second)
	if err == nil {
		t.Fatal("a server that ended was taken as ready")
	}
	if model, ready, _, _ := l.status(); ready || model != "" {
		t.Errorf("after the server ended the node says model %q, ready %v", model, ready)
	}
	// The load that waited stops what is its own: the try to start the server again must not bring it back behind it.
	if _, ok := l.stopOwn(epoch); !ok {
		t.Fatal("the load could not stop its own server")
	}
	time.Sleep(100 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Errorf("a server is left running: %v", p)
	}
}

// A request arrives at the moment the model is unloaded for idleness: the request has looked (nothing to wake), then
// the idle check unloads the model, then the request goes on. It must wake the model and be answered. Before, it
// counted itself as busy first and then tried to wake the model, and the reload was refused because "the model is
// answering a request": the request failed, and the controller was told that the load had failed.
func TestRequestAtTheMomentOfIdleUnloadWakesTheModel(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	if m, ready, _, _ := s.llama.status(); m != "m" || !ready {
		t.Fatalf("the model did not load: %s", s.lastErr())
	}
	s.started()
	s.llama.setIdleAfter(time.Hour)
	s.llama.pause = once("chat:woke", func() {
		if !s.llama.idleCheck(time.Now().Add(2 * time.Hour)) {
			t.Error("the idle check did not unload the model")
		}
	})
	var text strings.Builder
	_, e := s.llama.chatT(context.Background(), InferenceSpec{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}},
		func(_ bool, w string) { text.WriteString(w) }, nil, nil)
	if e != nil {
		t.Fatalf("the request failed: %s", e.Message)
	}
	if text.String() != "hello" {
		t.Errorf("answer %q", text.String())
	}
	if again := s.started(); len(again) != 1 || again[0] == "" {
		t.Errorf("the model was started %d times for the request, want once: %v", len(again), again)
	}
	time.Sleep(50 * time.Millisecond)
	for _, st := range statusesOf(sent(), "model.load") {
		if strings.HasPrefix(st, "failed") {
			t.Errorf("the controller was told a load failed: %s", st)
		}
	}
	s.llama.mu.Lock()
	busy, cold := s.llama.busy, s.llama.cold
	s.llama.mu.Unlock()
	if busy != 0 || cold != nil {
		t.Errorf("after the answer: busy %d, cold %v", busy, cold)
	}
}

// The same moment on the vLLM engine: the request must not be turned away with "not ready" because the model was
// unloaded for idleness between its two looks.
func TestVLLMRequestAtTheMomentOfIdleUnload(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM, Ctx: 4096})
	n.vllm.setIdle(time.Hour)
	n.vllm.pause = once("chat:woke", func() {
		if !n.vllm.idleCheck(time.Now().Add(2 * time.Hour)) {
			t.Error("the idle check did not unload the model")
		}
	})
	var text strings.Builder
	if _, e := n.vllm.chat(context.Background(), InferenceSpec{Model: "folder-model", Messages: []ChatMessage{{Role: "user", Content: "hi"}}},
		func(_ bool, w string) { text.WriteString(w) }, nil, nil); e != nil || text.String() != "from folder-model" {
		t.Fatalf("the request must start the model again: %v %q", e, text.String())
	}
}

// A cancel arrives right behind its job. The reader of the connection makes the job known before it reads the next
// message (acceptJob), so the cancel finds it even when the job has not begun to run. Before, the job only became
// known when its own goroutine ran: a cancel that was read first found nothing, and the job ran to its end.
func TestCancelRightBehindItsJobIsNotLost(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("uses sleep")
	}
	n, got := listeningNode(t)
	n.jobs, n.wsLastUsed = map[string]context.CancelFunc{}, map[string]time.Time{}
	n.execEnabled, n.sandbox = true, sandboxOff
	n.workRoot = t.TempDir()
	marker := filepath.Join(t.TempDir(), "ran")
	spec, _ := json.Marshal(ExecSpec{Argv: []string{"sh", "-c", "touch " + marker + "; sleep 30"}})
	run := n.acceptJob(JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Spec: spec}) // the reader, at "job.dispatch"
	n.cancelJob("j")                                                                    // the reader, at "job.cancel"
	began := time.Now()
	run() // the job's own goroutine gets to run only now
	if took := time.Since(began); took > 10*time.Second {
		t.Errorf("the cancelled job ran for %s", took.Round(time.Second))
	}
	for {
		select {
		case env := <-got:
			if env.Type != "job.result" {
				continue
			}
			var res JobResult
			json.Unmarshal(env.Body, &res)
			if res.Status != "cancelled" {
				t.Errorf("status %q, want cancelled", res.Status)
			}
			if _, err := os.Stat(marker); err == nil {
				t.Error("the command of a cancelled job was run")
			}
			if n.runningCount() != 0 {
				t.Error("the job is still listed as running")
			}
			return
		case <-time.After(20 * time.Second):
			t.Fatal("no result")
		}
	}
}

// A load is under way when the node is told to do something that stops the model server without a ticket of its
// own (lending its memory to a pool, a new llama.cpp build, a server the owner attaches). The load gives way, and the
// controller must hear that: it waits for a last word about every load. Before, the node took the load for one that a
// newer load of the same model had replaced, said nothing, and the controller waited until its own time limit.
func TestLoadReplacedByAStopIsReported(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	ml := ModelLoad{Name: "m", GPULayers: "0"}
	want := s.llama.beginLoad(ml.Name) // the reader, at "model.load"
	s.llama.stop()                     // what rpc.start, a llama.cpp install and an attached server do
	s.loadAsked(ml, want)              // the load's own goroutine gets to run only now
	waitFor(t, func() bool { return len(statusesOf(sent(), "model.load")) > 0 })
	if got := statusesOf(sent(), "model.load"); !slices.Equal(got, []string{"failed: " + opReplaced}) {
		t.Errorf("the controller heard %q, want that the load was replaced", got)
	}
	if p := s.started(); len(p) != 1 || p[0] != "" {
		t.Errorf("a replaced load started the server: %v", p)
	}

	// A newer load of the same model still says nothing for the older one: its own result answers both.
	old := s.llama.beginLoad(ml.Name)
	newer := s.llama.beginLoad(ml.Name)
	before := len(statusesOf(sent(), "model.load"))
	if _, ok := s.llama.stopIf(newer); !ok { // the newer one gets there first
		t.Fatal("the newer load could not go ahead")
	}
	s.loadAsked(ml, old)
	time.Sleep(50 * time.Millisecond)
	if got := statusesOf(sent(), "model.load"); len(got) != before {
		t.Errorf("the older of two loads of one model reported for itself: %q", got[before:])
	}
}

// A request to start a server program arrives while the node is on its way out (an update is installed, a restart).
// stopServers has passed, so nobody would stop what is started now, and it would outlive the process: a model server
// that keeps its memory and its port with no node that knows it. Every kind of server refuses from the moment
// stopServers begins.
func TestNothingStartsOnceTheNodeIsLeaving(t *testing.T) {
	s := newStartNode(t)
	n := s.Node
	n.embed, n.speech, n.rerank, n.decide, n.sd = newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newDecideMgr(n), newSDMgr(n)
	sent := recordNodeSends(t, n)
	s.model("m", "m.gguf")
	s.started()
	n.stopServers(false)

	n.loadAsked(ModelLoad{Name: "m", GPULayers: "0"}, n.llama.beginLoad("m"))
	waitFor(t, func() bool { return len(statusesOf(sent(), "model.load")) > 0 })
	if got := statusesOf(sent(), "model.load"); len(got) != 1 || !strings.Contains(got[0], "restarting") {
		t.Errorf("a load while leaving: %q", got)
	}
	if _, e := n.embed.ensure(context.Background(), "m"); e == nil || !e.Retryable || !strings.Contains(e.Message, "restarting") {
		t.Errorf("the embedding server while leaving: %+v", e)
	}
	n.rpc.start(RPCStart{TLS: true, Token: "t"})
	waitFor(t, func() bool { return len(statusesOf(sent(), "rpc")) > 0 })
	if got := statusesOf(sent(), "rpc"); !strings.Contains(got[0], "restarting") {
		t.Errorf("lending while leaving: %q", got)
	}
	if err := n.sd.ensure(context.Background(), GenSpec{}, t.TempDir()); err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Errorf("the picture server while leaving: %v", err)
	}
	if p := s.started(); len(p) != 1 || p[0] != "" {
		t.Errorf("a server was started while the node was leaving: %v", p)
	}

	// The restart did not happen (the new program could not be started): the node stays and works again.
	n.leaving.Store(false)
	n.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if m, ready, _, _ := n.llama.status(); m != "m" || !ready {
		t.Errorf("after the node stayed, a load did not work: %s", s.lastErr())
	}
}

// The stop of a leaving node passes while a model server is being started: the process exists, and its manager does
// not know it yet. It must not be kept.
func TestServerStartedAsTheNodeLeavesIsNotKept(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	n := l.n
	n.embed, n.speech, n.rerank, n.decide, n.sd, n.vllm = newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newDecideMgr(n), newSDMgr(n), newVLLMMgr(n)
	epoch, _ := l.stopIf(l.begin())
	// Only the flag, not the whole stopServers: that also takes a newer ticket, which start notices by itself. The
	// flag is what covers a request that took its ticket after the stop had passed.
	l.pause = once("start:spawned", func() { n.leaving.Store(true) })
	err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, epoch)
	if err == nil || !strings.Contains(err.Error(), "restarting") {
		t.Fatalf("start while leaving: %v", err)
	}
	if !errors.Is(err, errSuperseded) { // or a speed check writes down that the setting it tried does not start
		t.Error("a start refused because the node leaves must count as replaced, not as a server that would not start")
	}
	time.Sleep(100 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Errorf("a server outlives the node: %v", p)
	}
	if m, _, _, _ := l.status(); m != "" {
		t.Errorf("the node counts %q as loaded", m)
	}
}

// A second update message that is refused at once (the wrong system, a version that is not newer) arrives while the
// first update is downloading. It must not clear the mark of the first: jobs, a rollback or a restart were let in
// during the install.
func TestRefusedUpdateLeavesARunningUpdateAlone(t *testing.T) {
	n := testNode(t)
	sent := recordNodeSends(t, n)
	n.mu.Lock()
	n.updating = true // the first update is at work
	n.mu.Unlock()
	updates := func() int {
		k := 0
		for _, e := range sent() {
			if e.Type == "node.update_status" {
				k++
			}
		}
		return k
	}
	n.applyUpdate(NodeUpdate{Version: "99.0.0", Platform: "plan9/mips"})
	waitFor(t, func() bool { return updates() == 1 })
	n.applyUpdate(NodeUpdate{Version: "0.0.1", Platform: thisPlatform()})
	waitFor(t, func() bool { return updates() == 2 })
	n.mu.Lock()
	still := n.updating
	n.mu.Unlock()
	if !still {
		t.Fatal("a refused update cleared the mark of the update that is running")
	}
	// What that mark is for: a job that comes now is turned away, and so is a rollback.
	res := JobResult{}
	n.jobs["x"] = func() {}
	n.applyRollback("0.0.1")
	delete(n.jobs, "x")
	_ = res
	n.mu.Lock()
	still = n.updating
	n.mu.Unlock()
	if !still {
		t.Error("a refused rollback cleared the mark of the update that is running")
	}
}

// A model server that is started again after it ended by itself runs but never answers. It must not stay "loading"
// for good: nothing looked at it again, and Unload in the tray refuses a model that is loading.
func TestRestartedServerThatNeverAnswersIsGivenUp(t *testing.T) {
	l, rt, pids := fakeLlamaProc(t)
	defer l.stop()
	sent := recordNodeSends(t, l.n)
	sick := filepath.Join(t.TempDir(), "sick")
	t.Setenv("OUTPOST_FAKE_SICK", sick)
	old := readyLimit
	readyLimit = time.Second
	defer func() { readyLimit = old }()

	epoch, _ := l.stopIf(l.begin())
	if err := l.start(rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", 0, epoch); err != nil {
		t.Fatal(err)
	}
	if err := l.waitReady(epoch, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sick, nil, 0o644); err != nil { // from now on a server starts and never becomes ready
		t.Fatal(err)
	}
	l.mu.Lock()
	proc := l.srv.cmd.Process
	l.mu.Unlock()
	proc.Kill() // it ends by itself; the node starts it again
	waitFor(t, func() bool {
		return slices.ContainsFunc(statusesOf(sent(), "model.load"), func(st string) bool {
			return strings.HasPrefix(st, "failed") && strings.Contains(st, "did not answer")
		})
	})
	if m, ready, _, _ := l.status(); m != "" || ready {
		t.Errorf("the node still shows %q (ready %v)", m, ready)
	}
	time.Sleep(100 * time.Millisecond)
	if p := fakeAlive(t, pids); len(p) != 0 {
		t.Errorf("the server that never answered is left running: %v", p)
	}
}

// The node begins to leave while a load is starting its server. The load must give way quietly: no other settings are
// tried, the model's file is not looked over as if it were damaged, and the controller hears "replaced".
func TestLoadGivesWayQuietlyWhenTheNodeLeaves(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	s.started()
	s.llama.pause = once("start:spawned", func() { s.leaving.Store(true) })
	s.loadAsked(ModelLoad{Name: "m", GPULayers: "0"}, s.llama.beginLoad("m"))
	waitFor(t, func() bool { return len(statusesOf(sent(), "model.load")) > 0 })
	if got := statusesOf(sent(), "model.load"); !slices.Equal(got, []string{"failed: " + opReplaced}) {
		t.Errorf("the controller heard %q, want only that the load was replaced", got)
	}
	if p := s.started(); len(p) != 1 {
		t.Errorf("the server was started %d times, want once: %v", len(p), p)
	}
	if m, _, _, _ := s.llama.status(); m != "" {
		t.Errorf("the node counts %q as loaded", m)
	}
}

// A model file that cannot be read for a moment is not a damaged model: the model must stay. Only a file whose
// contents are wrong, or that is gone, has the model deleted so that a good copy is fetched.
func TestModelThatCannotBeReadIsKept(t *testing.T) {
	s := newStartNode(t)
	recordNodeSends(t, s.Node)
	s.model("m", "m.gguf", "other.gguf")
	dir := filepath.Join(s.modelsDir(), "m")
	// A folder where the file should be: it opens and cannot be read, as a file on a disk that is away would.
	os.Remove(filepath.Join(dir, "other.gguf"))
	if err := os.Mkdir(filepath.Join(dir, "other.gguf"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := s.verifyModel("m"); err == nil || !strings.Contains(err.Error(), "left as it is") {
		t.Fatalf("a model that cannot be read: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "m.gguf")); err != nil {
		t.Fatal("the model was deleted because one file could not be read")
	}
	// Damaged for real: deleted, as before.
	os.Remove(filepath.Join(dir, "other.gguf"))
	os.WriteFile(filepath.Join(dir, "other.gguf"), []byte("dota"), 0o644)
	if err := s.verifyModel("m"); err == nil {
		t.Fatal("a damaged model passed its check")
	}
	if _, err := os.Stat(dir); err == nil {
		t.Error("a damaged model was kept")
	}
}

// A request begins while a load of another model is still checking that model's files, which takes minutes for a big
// one. The load looked for running requests when it began and found none; it must look again in the step that stops
// the server. Before, it stopped the server and the request was cut off in the middle of its answer.
func TestRequestThatBeginsWhileALoadChecksIsNotCutOff(t *testing.T) {
	impatient(t)
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	s.model("m", "m.gguf")
	s.model("b", "b.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	if m, ready, _, _ := s.llama.status(); m != "m" || !ready {
		t.Fatalf("the model did not load: %s", s.lastErr())
	}
	s.started()
	s.llama.pause = once("load:checked", func() {
		if e := s.llama.takeTurn("m"); e != nil { // a request for m has begun
			t.Errorf("the request was turned away: %s", e.Message)
		}
	})
	s.llama.load(ModelLoad{Name: "b", GPULayers: "0", Ctx: 2048})
	if m, ready, busy, _ := s.llama.status(); m != "m" || !ready || busy != 1 {
		t.Errorf("after the load of b: model %q, ready %v, busy %d; want m still serving its request", m, ready, busy)
	}
	if again := strings.Join(s.started(), ""); again != "" {
		t.Errorf("a server was started while a request was being answered: %s", again)
	}
	waitFor(t, func() bool { // the report travels over the connection
		st := statusesOf(sent(), "model.load")
		return len(st) != 0 && strings.Contains(st[len(st)-1], "answering a request")
	})
	s.llama.mu.Lock()
	s.llama.busy-- // the request ends
	s.llama.mu.Unlock()
	// With the request over, the same load goes through.
	s.llama.load(ModelLoad{Name: "b", GPULayers: "0", Ctx: 2048})
	if m, ready, _, _ := s.llama.status(); m != "b" || !ready {
		t.Errorf("after the request ended the load of b gave model %q, ready %v: %s", m, ready, s.lastErr())
	}
}

// Another program takes the port between Outpost choosing it and llama-server opening it: the load goes on with another
// port. Before, it failed, or it was held against the automatic settings that were being tried.
func TestLoadGoesOnWhenItsPortIsTaken(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	held, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	go func() {
		for {
			c, err := held.Accept()
			if err != nil {
				return
			}
			c.Close()
		}
	}()
	taken, asked := held.Addr().(*net.TCPAddr).Port, 0
	s.pickPort = func() (int, error) {
		if asked++; asked <= 2 {
			return taken, nil
		}
		return freePort()
	}
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0", Ctx: 2048})
	if m, ready, _, _ := s.llama.status(); m != "m" || !ready || asked != 3 {
		t.Errorf("model %q, ready %v after %d ports: %s", m, ready, asked, s.lastErr())
	}
	// It does not try for ever.
	s.pickPort = func() (int, error) { asked++; return taken, nil }
	asked = 0
	e, _ := s.llama.stopIf(s.llama.begin())
	err = s.llama.startAndWait(s.rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", "model.load", e)
	if err == nil || asked != 3 || !strings.Contains(err.Error(), "couldn't bind") {
		t.Errorf("after %d ports: %v", asked, err)
	}
	s.llama.stop()
}

// The program that has the port may be a model server too and say that it is ready: that is not the end of the load's
// server by a crash either.
func TestPortTakenByAnotherModelServer(t *testing.T) {
	s := newStartNode(t)
	other := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer other.Close()
	var asked atomic.Int32
	s.pickPort = func() (int, error) {
		if asked.Add(1) == 1 {
			return other.Listener.Addr().(*net.TCPAddr).Port, nil
		}
		return freePort()
	}
	e, _ := s.llama.stopIf(s.llama.begin())
	if err := s.llama.startAndWait(s.rt, ModelLoad{Name: "m"}, "/nonexistent.gguf", "model.load", e); err != nil {
		t.Fatal(err)
	}
	waitUntil(t, "the server on its own port", func() bool {
		s.llama.mu.Lock()
		defer s.llama.mu.Unlock()
		return asked.Load() == 2 && s.llama.srv != nil
	})
	if err := s.llama.waitReady(e, 20*time.Second); err != nil {
		t.Fatal(err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.crashes != 0 {
		t.Errorf("counted as a crash: %s", s.lastCrash)
	}
}

// Pause and Resume pressed right after each other: what a restart finds is what the node says.
func TestPauseFileEndsAsTheStateDoes(t *testing.T) {
	n := newStartNode(t)
	for i := range 200 {
		var wg sync.WaitGroup
		for _, p := range []bool{true, false} {
			wg.Add(1)
			go func() { defer wg.Done(); n.setPausedBy(p, "web", time.Time{}) }()
		}
		wg.Wait()
		if _, err := os.Stat(pausedPath(n.dataDir)); (err == nil) != n.isPaused() {
			t.Fatalf("round %d: paused %v, but its file says otherwise (%v)", i, n.isPaused(), err)
		}
	}
}

// A clean-up comes by while a model is being loaded. The old server is gone and the new one is not written down yet, so
// no server has the model: only the load itself says that its files are in use. Before, they were deleted.
func TestModelBeingLoadedIsNotCleanedUp(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.model("d", "d.gguf")
	came := false
	s.llama.pause = once("start:spawned", func() {
		came = true
		s.removeModel("m")
		s.removeModel("d") // the draft model that is loaded with it
	})
	s.llama.load(ModelLoad{Name: "m", Draft: "d", GPULayers: "0", Ctx: 2048})
	if !came {
		t.Fatal("the load did not come by the point this test stops it at")
	}
	for _, m := range []string{"m", "d"} {
		if _, err := os.Stat(filepath.Join(s.modelsDir(), m, m+".gguf")); err != nil {
			t.Errorf("%s was deleted while it was being loaded: %v", m, err)
		}
	}
	s.llama.stop()
	if p := s.protectedModels(); p["m"] || p["d"] {
		t.Error("the files are still marked as in use after the load")
	}
}
