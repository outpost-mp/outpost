package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Outpost restarts in the middle of a vLLM install: the half-built version and uv's cache go at the next start, the
// installed one stays, and the controller hears that the install ended.
func TestVLLMInstallCutOffByARestart(t *testing.T) {
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	sent := recordNodeSends(t, n)
	n.vllm.clearUnfinished()
	time.Sleep(50 * time.Millisecond)
	if got := statusesOf(sent(), "engine"); len(got) != 0 {
		t.Errorf("nothing was left, and the controller heard %q", got)
	}
	writeAt(t, filepath.Join(n.vllm.root(), "9.9.9", "venv", "lib", "torch.so"), "half")
	writeAt(t, filepath.Join(n.vllm.root(), ".uv-cache", "wheel"), "half")
	n.vllm.clearUnfinished()
	for _, left := range []string{"9.9.9", ".uv-cache"} {
		if _, err := os.Stat(filepath.Join(n.vllm.root(), left)); err == nil {
			t.Errorf("%s of the install that was cut off is still there", left)
		}
	}
	if rec, _ := n.vllm.installed(); rec == nil || rec.Version != vllmVersion {
		t.Errorf("the finished install is gone: %+v", rec)
	}
	waitFor(t, func() bool { return len(statusesOf(sent(), "engine")) > 0 })
	if got := statusesOf(sent(), "engine"); len(got) != 1 || !strings.Contains(got[0], "restarted") {
		t.Errorf("the controller heard %q", got)
	}
	if n.vllm.installing.Load() {
		t.Error("the node still says that it installs")
	}
}

// About 9 GB have to arrive within the limit, also on a slow line: 5 Mbit/s are 0.6 MB a second.
func TestVLLMInstallHasTimeOnASlowLine(t *testing.T) {
	if need := time.Duration(9e9*8/5e6) * time.Second; vllmInstallLimit < need {
		t.Errorf("an install ends after %v, and 9 GB at 5 Mbit/s take %v", vllmInstallLimit, need)
	}
}

// A machine that sleeps when idle stays awake while vLLM is installed: hardly any processor time goes into the download.
func TestVLLMInstallKeepsTheMachineAwake(t *testing.T) {
	n := newSleepRig(t).n
	n.vllm = newVLLMMgr(n)
	t0 := time.Now()
	n.sleepSet(10 * time.Minute)
	n.vllm.installing.Store(true)
	if n.sleepObserve(&Heartbeat{}, t0.Add(30*time.Minute)) {
		t.Error("the node asks to sleep in the middle of an install")
	}
	n.vllm.installing.Store(false)
	if n.sleepObserve(&Heartbeat{}, t0.Add(39*time.Minute)) || !n.sleepObserve(&Heartbeat{}, t0.Add(41*time.Minute)) {
		t.Error("the wait begins when the install has ended")
	}
}

// A small picture made after a big one on the same server reports its own memory, not the big one's: the controller
// keeps the figure for that size, and a node that "does not fit" is never asked again.
func TestAPictureReportsItsOwnMemory(t *testing.T) {
	n := sdTestNode(t, "b1")
	made := func(side int) int64 {
		spec := fluxSpec()
		spec.Width, spec.Height = side, side
		res, _ := runGenJob(t, n, spec)
		if res.Status != "succeeded" {
			t.Fatalf("%d pixels: %+v %v", side, res, res.Error)
		}
		return genOut(t, res).ComputeBytes
	}
	if got := made(2048); got != 8192<<20 {
		t.Fatalf("the big picture: %d MB", got>>20)
	}
	small := made(512)
	if small != 512<<20 {
		t.Errorf("the small picture after it: %d MB, want 512", small>>20)
	}
	sdxl := imageModel("sdxl-turbo")
	if fit, _ := genFit(sdxl, 512, 512, 0, small, 16<<30, 32<<30); fit != fitVRAM {
		t.Errorf("a picture of 512 pixels on a card with 16 GB is now %q", fit)
	}
}

// The message that asks for the install can be lost with its connection. The next click must not be turned away with
// "already being installed" for as long as the controller runs.
func TestVLLMInstallCanBeAskedForAgainAfterALostConnection(t *testing.T) {
	c := bestAllCtl()
	c.nodes["a"].Hello.Arch = "riscv64" // no uv for it: the request ends there, without a download
	c.nodes["a"].Hello.Engines = []EngineInfo{{Name: engineVLLM, Eligible: true}}
	post := func() (int, string) {
		w := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/api/nodes/a/engine", strings.NewReader(`{"engine":"vllm"}`))
		r.SetPathValue("id", "a")
		c.handleInstallEngine(w, r)
		return w.Code, w.Body.String()
	}
	c.setNodeOp("a", OpStatus{Op: "engine", Target: engineVLLM, State: "preparing"})
	if code, said := post(); code != 409 {
		t.Errorf("a second click on the same connection: %d %s", code, said)
	}
	c.mu.Lock()
	c.liveLocked("a").conn = &nodeConn{} // the node is back, and its hello says nothing of an install
	c.mu.Unlock()
	if code, said := post(); code != 202 {
		t.Errorf("after the node came back: %d %s", code, said)
	}
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return c.peekLiveLocked("a").op.State == "failed"
	})
}

// smallAsks is one request to each of the small servers of a node that has the model "small".
func smallAsks(t *testing.T) (*startNode, map[string]func(context.Context) *ErrInfo) {
	s := newStartNode(t)
	s.model("small", "small.gguf", "mmproj-small.gguf")
	s.embed, s.speech, s.rerank, s.decide = newEmbedMgr(s.Node), newSpeechMgr(s.Node), newRerankMgr(s.Node), newDecideMgr(s.Node)
	t.Cleanup(s.stopSmallServers)
	return s, map[string]func(context.Context) *ErrInfo{
		"embed": func(ctx context.Context) *ErrInfo {
			_, ei := s.embed.embed(ctx, "small", []string{"a barn"})
			return ei
		},
		"speech": func(ctx context.Context) *ErrInfo { _, ei := s.speech.transcribe(ctx, "small", "QUJD"); return ei },
		"rerank": func(ctx context.Context) *ErrInfo {
			_, ei := s.rerank.rerankDocs(ctx, "small", "where?", []string{"a barn"})
			return ei
		},
		"decide": func(ctx context.Context) *ErrInfo {
			_, ei := s.decide.decideOne(ctx, DecideSpec{Model: "small", State: "s", Instructions: "i", Options: []DecideOption{{Key: "yes"}, {Key: "no"}}})
			return ei
		},
	}
}

// A new llama.cpp build or a vLLM load stops the small servers, also in the middle of a request. The request is made
// again on a new server: else one such moment fails a whole document, or the transcript of an hour of audio.
func TestSmallServerStoppedUnderARequest(t *testing.T) {
	s, asks := smallAsks(t)
	for name, ask := range asks {
		dir := t.TempDir()
		t.Setenv("OUTPOST_FAKE_ASKED", dir)
		ended := make(chan *ErrInfo, 1)
		go func() { ended <- ask(context.Background()) }()
		waitFor(t, func() bool { _, err := os.Stat(filepath.Join(dir, "asked")); return err == nil })
		s.stopSmallServers()
		select {
		case ei := <-ended:
			if ei != nil {
				t.Errorf("%s: %v", name, ei)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("%s: no end", name)
		}
	}
}

// Two answers are about the server and not about the text: "Compute error.", which one that lost its graphics card gives
// to every request for as long as it runs, and the 503 of one that was asked to end. Both get a new server and a second try.
func TestSmallServerInTroubleIsReplaced(t *testing.T) {
	for _, trouble := range []string{"card", "stop"} {
		s, asks := smallAsks(t)
		t.Setenv("OUTPOST_FAKE_TROUBLE", trouble)
		for name, ask := range asks {
			t.Setenv("OUTPOST_FAKE_ASKED", t.TempDir())
			if ei := ask(context.Background()); ei != nil {
				t.Errorf("%s, %s: %v", trouble, name, ei)
			}
			if ei := ask(context.Background()); ei != nil {
				t.Errorf("%s, %s, the request after it: %v", trouble, name, ei)
			}
		}
		s.stopSmallServers()
	}
}

// A search gives up after half a minute, and a big model on a slow disk takes longer to load. The server goes on loading,
// and the next request waits for it: started anew each time, it would never be ready.
func TestSmallServerGoesOnLoadingAfterACancel(t *testing.T) {
	s, asks := smallAsks(t)
	sick := filepath.Join(t.TempDir(), "sick")
	writeAt(t, sick, "")
	t.Setenv("OUTPOST_FAKE_SICK", sick)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	if ei := asks["embed"](ctx); ei == nil || ei.Code != "cancelled" {
		t.Fatalf("the request that was stopped: %v", ei)
	}
	if ei := asks["embed"](ctx); ei == nil || ei.Code != "cancelled" { // was in the row when it was stopped
		t.Fatalf("the second one: %v", ei)
	}
	if s.embed.modelName() != "small" {
		t.Fatal("the server that was loading was stopped with the request")
	}
	ended := make(chan *ErrInfo, 1)
	go func() { ended <- asks["embed"](context.Background()) }()
	time.Sleep(time.Second)
	os.Remove(sick)
	if ei := <-ended; ei != nil {
		t.Errorf("the next request: %v", ei)
	}
	if b, _ := os.ReadFile(filepath.Join(s.dir, "started")); strings.Count(string(b), "\n") != 1 {
		t.Errorf("servers started:\n%s", b)
	}
}

// After a failed answer a node rests for some seconds. Dictation in that time was told that no node has llama.cpp.
func TestSpeechOnARestingNode(t *testing.T) {
	c := bestAllCtl()
	c.nodes = map[string]*NodeRec{"a": c.nodes["a"]}
	c.nodes["a"].Hello.Runtime = &RuntimeInfo{Build: "b14000", Variant: "linux-x64-cpu"}
	c.nodes["a"].Hello.Features = []string{"job.transcribe"}
	c.liveLocked("a").cooldown = time.Now().Add(5 * time.Second)
	if _, err := c.auxNode(&ModelRec{Name: "asr"}, "job.transcribe"); err == nil || retryIn(err) == 0 || !strings.Contains(err.Error(), "resting") {
		t.Errorf("got %v", err)
	}
}

func genOut(t *testing.T, res JobResult) (out GenOutput) {
	t.Helper()
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
