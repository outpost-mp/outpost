package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"outpost/transfer"
)

// Tests for faults a read of the node's code found on 2026-12-25: things kept too long or forgotten too soon.

// lastHello is the newest hello among what a node sent.
func lastHello(t *testing.T, sent []Envelope) (h Hello, count int) {
	t.Helper()
	for _, e := range sent {
		if e.Type == "node.hello_update" {
			h = Hello{}
			if err := json.Unmarshal(e.Body, &h); err != nil {
				t.Fatal(err)
			}
			count++
		}
	}
	return h, count
}

// ---- memory kept free, idle wait, errors that stay ----

func TestKeepFreeIsKnownBeforeTheSettingsArrive(t *testing.T) {
	n := testNode(t)
	start := func() int64 {
		again := &Node{dataDir: n.dataDir}
		again.loadKeepFree()
		return again.keepVRAM.Load()
	}
	if got := start(); got != 0 {
		t.Fatalf("a new node keeps %d bytes free", got)
	}
	n.applySettings(NodeSettings{KeepFreeVRAM: 4 << 30})
	if got := start(); got != 4<<30 {
		t.Errorf("after a restart %d bytes are kept free, want 4 GB", got)
	}
	n.applySettings(NodeSettings{})
	if got := start(); got != 0 {
		t.Errorf("the reserve was taken away, and a restart brings %d bytes back", got)
	}
	os.WriteFile(n.keepFreeFile(), []byte("4x"), 0o600)
	if got := start(); got != 0 {
		t.Errorf("a damaged file gives %d", got)
	}
}

func TestSameSettingsDoNotStartTheIdleWaitAgain(t *testing.T) {
	n := testNode(t)
	l := n.llama
	l.setIdleAfter(10 * time.Minute)
	l.mu.Lock()
	ago := time.Now().Add(-time.Hour)
	l.lastUsed = ago
	l.mu.Unlock()
	used := func() time.Time { l.mu.Lock(); defer l.mu.Unlock(); return l.lastUsed }
	if l.setIdleAfter(10 * time.Minute); !used().Equal(ago) {
		t.Error("the controller's settings came again unchanged, and the idle wait started over")
	}
	if l.setIdleAfter(20 * time.Minute); used().Equal(ago) {
		t.Error("another setting starts a fresh wait")
	}
}

func TestModelErrorGoesWithAnUnload(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.refuse("-m")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if e := s.lastErr(); !strings.Contains(e, "cannot use -m") {
		t.Fatalf("a failed load must show its error: %q", e)
	}
	s.unloadAsked(s.beginBoth())
	if e := s.lastErr(); e != "" {
		t.Errorf("still shown after the unload: %q", e)
	}

	// Refused while the node's model is unloaded for idleness: that model is fine. Its own wake says why it fails.
	s.refuse()
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if _, err := s.llama.unloadNow("test"); err != nil {
		t.Fatal(err)
	}
	s.llama.load(ModelLoad{Name: "gone"})
	if e := s.lastErr(); e != "" || s.llama.coldModel() != "m" {
		t.Errorf("refused beside an idle model: %q, idle model %q", e, s.llama.coldModel())
	}
	os.Remove(filepath.Join(s.modelsDir(), "m", "manifest.json"))
	if e := s.llama.wake("m"); e == nil || !strings.Contains(e.Message, "not on this node") {
		t.Errorf("the request that waited is not told why: %+v", e)
	}
}

// ---- loose split models ----

func TestLooseSplitModelIsOneModel(t *testing.T) {
	n := testNode(t)
	at := func(f string) string { return filepath.Join(n.modelsDir(), f) }
	for i := 1; i <= 3; i++ {
		writeBytes(t, at(fmt.Sprintf("Big-%05d-of-00003.gguf", i)), 100*i)
	}
	writeBytes(t, at("half-00001-of-00002.gguf"), 50) // its second part is not there
	writeBytes(t, at("solo.gguf"), 70)
	got := n.listStrays()
	if len(got) != 2 || got[0].Name != "big" || !got[0].Loose || got[0].Bytes != 600 || len(got[0].Files) != 3 ||
		got[0].Files[0].Path != "Big-00001-of-00003.gguf" || got[1].Name != "solo" {
		t.Fatalf("found %+v, want big with its three parts, and solo", got)
	}

	// The second part cannot be moved: everything stays where it was.
	os.MkdirAll(at("x/Big-00002-of-00003.gguf/in the way"), 0o755)
	if err := moveModelFiles(got[0].Files, n.modelsDir(), at("x")); err == nil {
		t.Fatal("moved over a folder")
	}
	os.RemoveAll(at("x"))
	if again := n.listStrays(); len(again) != 2 || len(again[0].Files) != 3 {
		t.Fatalf("after a move that failed: %+v", again)
	}

	// Power went after the first part was moved: that part must not count as a stopped download, which a clean-up deletes.
	os.MkdirAll(at("cut"), 0o755)
	writeBytes(t, at("cut/"+downloadingFile), 0)
	writeBytes(t, at("cut/Cut-00001-of-00002.gguf"), 10)
	if interruptedDownload(at("cut")) {
		t.Error("a model that was being moved counts as a stopped download")
	}
	os.RemoveAll(at("cut"))

	n.adoptModel("big")
	if _, err := os.Stat(at("big/" + downloadingFile)); err == nil {
		t.Error("the mark stayed")
	}
	mf, err := n.modelManifest("big")
	if err != nil || len(mf.Files) != 3 || mf.Files[2].SHA256 == "" {
		t.Fatalf("manifest %+v (%v)", mf, err)
	}
	if p, _ := n.mainModelPath("big"); filepath.Base(p) != "Big-00001-of-00003.gguf" {
		t.Errorf("llama.cpp is given %s", p)
	}
	if left := n.listStrays(); len(left) != 1 || left[0].Name != "solo" {
		t.Errorf("left: %+v", left)
	}
}

// ---- a program that is slow to print its help ----

func TestSlowHelpIsNotKeptAsNo(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	swap(t, serverTextLimit, 2*time.Second)
	n := testNode(t)
	dir := t.TempDir()
	server := filepath.Join(dir, "llama-server")
	os.WriteFile(server, []byte("#!/bin/sh\necho x >> \""+dir+"/runs\"\n[ -e \""+dir+"/slow\" ] && exec sleep 60\necho '--fit-target N'\necho '--spec-type none,ngram-mod'\n"), 0o755)
	writeBytes(t, filepath.Join(dir, "slow"), 1)
	runs := func() int { b, _ := os.ReadFile(filepath.Join(dir, "runs")); return bytes.Count(b, []byte("x")) }

	if n.hasServerFlag(server, "--fit-target") {
		t.Fatal("no answer cannot be a yes")
	}
	if n.hasServerFlag(server, "--other") || len(n.specSupport(server)) != 0 || runs() != 1 {
		t.Errorf("one load waited for it %d times", runs())
	}
	os.Remove(filepath.Join(dir, "slow"))
	helpMisses.mu.Lock() // the wait is over
	for k, m := range helpMisses.m {
		if strings.HasPrefix(k, server) {
			m.next = time.Now()
			helpMisses.m[k] = m
		}
	}
	helpMisses.mu.Unlock()
	if !n.hasServerFlag(server, "--fit-target") || !n.specSupport(server)[specTypeNgram] {
		t.Error("the slow answer was kept as: this build has no such option")
	}
	if before := runs(); !n.hasServerFlag(server, "--fit-target") || runs() != before {
		t.Error("a real answer is kept")
	}
}

func TestHelpMisses(t *testing.T) {
	now := time.Now()
	var m helpMiss
	for i, want := range []time.Duration{2 * time.Minute, 10 * time.Minute, 50 * time.Minute, 250 * time.Minute, 1250 * time.Minute, 24 * time.Hour, 24 * time.Hour} {
		if m = nextHelpMiss(m, now); m.wait != want || !m.next.Equal(now.Add(want)) {
			t.Errorf("miss %d: asked again after %s, want %s", i+1, m.wait, want)
		}
	}
	failed := errors.New("exit status 1")
	for _, tc := range []struct {
		out  string
		err  error
		want bool
	}{
		{"--model FILE", nil, true}, {"--model FILE", failed, true}, {"", nil, false}, {"", failed, false}, {"\n", nil, false},
		{"--model FILE", context.DeadlineExceeded, false}, {"error while loading shared libraries: libx.so", failed, false},
	} {
		if got := isHelp(tc.out, tc.err); got != tc.want {
			t.Errorf("%q, %v: %v", tc.out, tc.err, got)
		}
	}
}

// ---- copies from other nodes ----

func TestPeerCopyCountsWhatHasArrived(t *testing.T) {
	n := storageNode(t)
	old := modelsDiskFree
	modelsDiskFree = func(string) uint64 { return 1500 }
	defer func() { modelsDiskFree = old }()
	release, err := n.reserveRoom(1000, 1000, "a", nil)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	part := filepath.Join(n.modelsDir(), "a", "f.gguf.part") // as transfer.Fetch makes it: the whole size at once
	writeBytes(t, part, 1000)
	os.WriteFile(part+".done", []byte("sha256:"+strings.Repeat("a", 64)+":100\n0\n5\n"), 0o644)
	if runtime.GOOS == "windows" { // there the file has its room already
		return
	}
	list := int64(len("sha256:") + 64 + len(":100\n0\n5\n")) // the list itself lies in the folder too
	if got := n.pendingBytes(""); got != 800-list {
		t.Errorf("%d bytes are still to come, want %d", got, 800-list)
	}
	if r, err := n.reserveRoom(1000, 1000, "b", nil); err == nil {
		r()
		t.Error("a second copy was given the room the first one still needs")
	}
	if got := storedBytes(strings.TrimSuffix(part, ".part")); got != 200 {
		t.Errorf("a copy that is taken up again counts %d bytes as there, want 200", got)
	}
	if got := arrivedBytesOn("windows", part, 1000); got != 1000 {
		t.Errorf("Windows: %d, the file takes its whole room from the start", got)
	}
	os.Remove(part + ".done")
	if got := arrivedBytes(part, 1000); got != 1000 {
		t.Errorf("an ordinary download: %d", got)
	}
}

// The controller's own copy takes over after one from other nodes has stopped, and is cut itself.
func TestDownloadGoesOnAfterAPeerCopy(t *testing.T) {
	const chunk = 1000
	data := bytes.Repeat([]byte("0123456789abcdef"), 500) // 8 chunks
	var rng atomic.Value
	var cut atomic.Bool
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rng.Store(r.Header.Get("Range"))
		if cut.Load() {
			http.Error(w, "no", http.StatusForbidden)
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.NodeKey, n.cfg.Fingerprint = srv.URL, "node-key", certFingerprint(srv.Certificate().Raw)
	dst := filepath.Join(n.modelsDir(), "m", "f.gguf")
	os.MkdirAll(filepath.Dir(dst), 0o755)
	holes := slices.Clone(data)
	clear(holes[3*chunk : 5*chunk])
	os.WriteFile(dst+".part", holes, 0o644)
	os.WriteFile(dst+".part.done", fmt.Appendf(nil, "sha256:%s:%d\n0\n1\n2\n5\n6\n7\n", sumHex(data), chunk), 0o644)

	cut.Store(true)
	if err := n.fetchFile("/f", dst, sumHex(data), int64(len(data)), nil); err == nil {
		t.Fatal("refused, and yet it arrived")
	}
	if rng.Load() != "bytes=3000-" {
		t.Errorf("asked for %q, want the rest after the three chunks at the start", rng.Load())
	}
	if _, _, ok := transfer.PartDone(dst + ".part"); ok {
		t.Error("the list is still there: the next copy from a node would take its chunks for this file's")
	}
	cut.Store(false)
	if err := n.fetchFile("/f", dst, sumHex(data), int64(len(data)), nil); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); !bytes.Equal(got, data) {
		t.Error("the file differs")
	}
}

func TestRunningBuildInAFolderOfItsOwnIsKept(t *testing.T) {
	n := testNode(t)
	n.rpc = newRPCMgr(n)
	b1 := filepath.Join(n.llamaDir(), "b1-x")
	for _, b := range []string{"b1-x", "b2-x", "b3-x"} {
		os.MkdirAll(filepath.Join(n.llamaDir(), b, "llama-b"), 0o755)
	}
	n.rpc.srv = &child{cmd: &exec.Cmd{Dir: filepath.Join(b1, "llama-b")}}
	pruneLlamaBuilds(n.llamaDir(), filepath.Join(n.llamaDir(), "b3-x"), filepath.Join(n.llamaDir(), "b2-x"), n.runningBuildDirs()...)
	if _, err := os.Stat(filepath.Join(b1, "llama-b")); err != nil {
		t.Error("the build of a running program was deleted")
	}
}

// ---- a job that is stopped while its files arrive ----

func TestStoppedJobStopsItsDownload(t *testing.T) {
	for _, how := range []string{"cancelled", "timed_out"} {
		asked, gone := make(chan struct{}, 10), make(chan struct{}, 10)
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Length", "1000000")
			w.Write(make([]byte, 1000))
			w.(http.Flusher).Flush()
			asked <- struct{}{}
			<-r.Context().Done()
			gone <- struct{}{}
		}))
		n := testNode(t)
		n.workRoot, n.execEnabled = filepath.Join(n.dataDir, "work"), true
		n.cfg.Controller, n.cfg.NodeKey, n.cfg.Fingerprint = srv.URL, "node-key", certFingerprint(srv.Certificate().Raw)
		sent := recordNodeSends(t, n)
		jd := JobDispatch{JobID: "j", Kind: "exec", TimeoutS: 60, Inputs: []FileEntry{{Path: "big.bin", Blob: true, Bytes: 1000000, SHA256: strings.Repeat("0", 64)}}}
		if how == "timed_out" {
			jd.TimeoutS = 2
		}
		ended := make(chan struct{})
		run := n.acceptJob(jd)
		go func() { run(); close(ended) }()
		select {
		case <-asked:
		case <-ended: // a very busy machine: the time was up before the request
			srv.Close()
			continue
		case <-time.After(testPatience):
			t.Fatalf("%s: the file was never asked for", how)
		}
		if how == "cancelled" {
			n.cancelJob("j")
		}
		for _, c := range []chan struct{}{ended, gone} {
			select {
			case <-c:
			case <-time.After(testPatience):
				t.Fatalf("%s: the download goes on", how)
			}
		}
		waitFor(t, func() bool {
			return slices.ContainsFunc(sent(), func(e Envelope) bool {
				return e.Type == "job.result" && strings.Contains(string(e.Body), `"status":"`+how+`"`)
			})
		})
		srv.Close()
	}
}

// ---- pictures, vLLM, attached servers ----

func TestPictureWaitsForAServerThatIsStillLoading(t *testing.T) {
	n := sdTestNode(t, "b1")
	sd := filepath.Join(n.sdDir(), "b1-linux-x64-cpu")
	writeAt(t, filepath.Join(sd, "loading"), "")
	started := func() int {
		n.sd.mu.Lock()
		defer n.sd.mu.Unlock()
		if n.sd.srv == nil {
			return 0
		}
		return n.sd.srv.cmd.Process.Pid
	}
	ctx, cancel := context.WithCancel(t.Context())
	b, _ := json.Marshal(fluxSpec())
	ended := make(chan struct{})
	go func() {
		var res JobResult
		n.runGenerate(ctx, JobDispatch{JobID: "job_1", Kind: "generate", Spec: b}, &res, t.TempDir())
		close(ended)
	}()
	waitFor(t, func() bool { return started() != 0 })
	cancel() // Stop, while the model loads
	<-ended
	pid := started()
	if pid == 0 {
		t.Fatal("the server that is loading was stopped")
	}
	n.sd.mu.Lock()
	n.sd.started = time.Now().Add(-time.Minute) // it has been at it for longer than a loaded one may take to answer
	answered := n.sd.answered
	n.sd.mu.Unlock()
	if answered {
		t.Fatal("it has not answered yet")
	}
	go func() { time.Sleep(time.Second); os.Remove(filepath.Join(sd, "loading")) }()
	if res, _ := runGenJob(t, n, fluxSpec()); res.Status != "succeeded" || started() != pid {
		t.Errorf("the next picture: %+v %+v, server %d then %d", res, res.Error, pid, started())
	}

	// One whose time is over is stopped, whoever waits for it.
	n.sd.stop()
	old := sdReadyLimit
	sdReadyLimit = 1500 * time.Millisecond
	defer func() { sdReadyLimit = old }()
	writeAt(t, filepath.Join(sd, "loading"), "")
	short, stop := context.WithTimeout(t.Context(), 200*time.Millisecond)
	defer stop()
	_ = n.sd.ensure(short, fluxSpec(), n.modelsDir())
	if started() == 0 {
		t.Fatal("stopped with the picture")
	}
	if err := n.sd.ensure(t.Context(), fluxSpec(), n.modelsDir()); !errors.Is(err, errSDNotReady) || started() != 0 {
		t.Errorf("a server that never gets ready: %v, still running: %v", err, started() != 0)
	}
}

func TestRemovedVLLMIsNotInstalling(t *testing.T) {
	n := vllmNode(t)
	n.stats = newStatSampler()
	sent := recordNodeSends(t, n)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	n.vllm.remove()
	n.opStatus("test", "end", "done", 0, 0, "")
	waitFor(t, func() bool {
		return slices.ContainsFunc(sent(), func(e Envelope) bool { return strings.Contains(string(e.Body), `"op":"test"`) })
	})
	h, _ := lastHello(t, sent())
	if len(h.Engines) != 1 || h.Engines[0].Installing || h.Engines[0].Version != "" {
		t.Errorf("the last hello after a removal says %+v", h.Engines)
	}
}

func TestAttachByCommandReachesTheController(t *testing.T) {
	old := engineProbeEvery
	engineProbeEvery = 50 * time.Millisecond
	f := &fakeOpenAI{models: []string{"org/model"}}
	srv := f.serve(t)
	n := testNode(t)
	n.rpc, n.vllm = newRPCMgr(n), newVLLMMgr(n)
	n.ext = newExtEngine(n)
	sent := recordNodeSends(t, n)
	ctx, cancel := context.WithCancel(t.Context())
	ended := make(chan struct{})
	go func() { n.ext.loop(ctx); close(ended) }()
	defer func() { cancel(); <-ended; engineProbeEvery = old }()

	b, _ := json.Marshal(engineConfig{URL: srv.URL, Label: "mine"}) // what outpost engine attach writes
	os.WriteFile(engineConfigPath(n.dataDir), b, 0o600)
	waitFor(t, func() bool { h, _ := lastHello(t, sent()); return h.Attach != nil && h.Attach.URL == srv.URL })
	waitFor(t, func() bool { n.ext.mu.Lock(); defer n.ext.mu.Unlock(); return n.ext.ready })
	_, before := lastHello(t, sent())
	srv.Close() // it goes away: a heartbeat tells that
	waitFor(t, func() bool { n.ext.mu.Lock(); defer n.ext.mu.Unlock(); return !n.ext.ready })
	time.Sleep(300 * time.Millisecond)
	if _, after := lastHello(t, sent()); after != before {
		t.Errorf("%d hellos because the server went away", after-before)
	}
	os.Remove(engineConfigPath(n.dataDir))
	waitFor(t, func() bool { h, _ := lastHello(t, sent()); return h.Attach == nil })
}

// ---- the GPU speed check ----

func TestGPUCheckAgain(t *testing.T) {
	bench := filepath.Join(t.TempDir(), "llama-bench")
	writeBytes(t, bench, 1)
	now := time.Now()
	const small, other = "/models/small/s.gguf", "/models/other/o.gguf"
	for _, tc := range []struct {
		name  string
		c     GPUCheck
		bench string
		model string
		want  bool
	}{
		{"a result is a result", GPUCheck{GPUTPS: 9, CPUTPS: 3, At: now.AddDate(0, -1, 0)}, bench, small, false},
		{"a card that did not run", GPUCheck{Slower: true, Note: "the GPU run failed", At: now.AddDate(0, -1, 0)}, bench, small, false},
		{"still no small model", GPUCheck{Skipped: gpuCheckNoModel, At: now.AddDate(0, -1, 0)}, bench, "", false},
		{"there is one now", GPUCheck{Skipped: gpuCheckNoModel, At: now}, bench, small, true},
		{"still no llama-bench", GPUCheck{Skipped: "no llama-bench", At: now}, bench + "x", small, false},
		{"failed an hour ago", GPUCheck{Skipped: "the CPU run failed", Model: "small", At: now.Add(-time.Hour)}, bench, small, false},
		{"failed yesterday", GPUCheck{Skipped: "the CPU run failed", Model: "small", At: now.Add(-25 * time.Hour)}, bench, small, true},
		{"failed with another model", GPUCheck{Skipped: "the CPU run failed", Model: "small", At: now.Add(-time.Hour)}, bench, other, true},
		{"failed at a time that is still to come", GPUCheck{Skipped: "the CPU run failed", Model: "small", At: now.Add(time.Hour)}, bench, small, true},
	} {
		if got := gpuCheckAgain(&tc.c, tc.bench, tc.model, now); got != tc.want {
			t.Errorf("%s: tried again %v, want %v", tc.name, got, tc.want)
		}
	}
}
