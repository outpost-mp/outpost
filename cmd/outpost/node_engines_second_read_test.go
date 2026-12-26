package main

import (
	"encoding/json"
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

func genOut(t *testing.T, res JobResult) (out GenOutput) {
	t.Helper()
	if err := json.Unmarshal(res.Output, &out); err != nil {
		t.Fatal(err)
	}
	return out
}
