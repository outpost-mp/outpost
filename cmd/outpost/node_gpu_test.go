package main

import (
	"errors"
	"testing"
	"time"
)

// gpuNode is a node that serves a vLLM model (a stand-in program).
func gpuNode(t *testing.T) *Node {
	t.Helper()
	n := vllmNode(t)
	if err := n.vllm.doInstall(EngineInstall{Engine: engineVLLM, Version: vllmVersion}); err != nil {
		t.Fatal(err)
	}
	hfFolder(t, n, "folder-model")
	vload(n, ModelLoad{Name: "folder-model", Engine: engineVLLM, Ctx: 4096})
	if !n.vllm.running() || n.savedAutoload() == nil {
		t.Fatalf("the vLLM model did not load: %s", n.vllm.lastError())
	}
	return n
}

// A llama.cpp load is still checking its files when a vLLM load is asked for. The older one must give way when it gets
// to the graphics card. Before, the two engines counted their requests apart: it stopped vLLM and took the newer load down.
func TestOlderLlamaLoadGivesWayToANewerVLLMLoad(t *testing.T) {
	n := gpuNode(t)
	older := n.llama.beginLoad("m")
	newer := n.beginBoth() // its load is checking the folder now
	if _, err := n.takeGPU(gpuChat, older); !errors.Is(err, errLoadReplaced) {
		t.Errorf("the older load got the card: %v", err)
	}
	if !n.vllm.running() || !n.vllm.newest(newer) || n.savedAutoload() == nil {
		t.Errorf("the older load touched vLLM: running %v, newest %v, autoload %v", n.vllm.running(), n.vllm.newest(newer), n.savedAutoload())
	}
	if _, err := n.takeGPU(gpuChat, n.llama.beginLoad("m")); err != nil {
		t.Errorf("a load that is the newest one: %v", err)
	}
	if n.vllm.active() || n.savedAutoload() != nil {
		t.Error("vLLM still has its model after a newer llama.cpp load took the card")
	}
	if err := n.takeGPUForVLLM(newer); !errors.Is(err, errLoadReplaced) {
		t.Errorf("the vLLM load is the older one now: %v", err)
	}
}

// A vLLM load that comes to nothing, and the removal of vLLM, leave a llama.cpp load alone that came before them.
func TestFailedVLLMLoadLeavesAnOlderLlamaLoadAlone(t *testing.T) {
	n := vllmNode(t)
	for what, f := range map[string]func(){
		"a vLLM load that is refused": func() { vload(n, ModelLoad{Name: "not-here", Engine: engineVLLM}) },
		"vLLM is removed":             n.vllm.remove,
	} {
		older := n.llama.beginLoad("m")
		f()
		if _, err := n.takeGPU(gpuChat, older); err != nil {
			t.Errorf("%s: the older llama.cpp load heard %v", what, err)
		}
	}
}

// A server that the owner attached while a load was checking its files has the card: the load must not start beside it.
func TestLoadStopsWhenAServerWasAttachedMeanwhile(t *testing.T) {
	n := vllmNode(t)
	n.ext.mu.Lock()
	n.ext.cfg = &engineConfig{URL: "http://127.0.0.1:1", Label: "x"}
	n.ext.mu.Unlock()
	if _, err := n.takeGPU(gpuChat, n.llama.beginLoad("m")); !errors.Is(err, errAttached) {
		t.Errorf("a llama.cpp load: %v", err)
	}
	if err := n.takeGPUForVLLM(n.beginBoth()); !errors.Is(err, errAttached) {
		t.Errorf("a vLLM load: %v", err)
	}
}

// An unload ends a llama.cpp load that came before it also when a vLLM model is what runs.
func TestUnloadOfAVLLMModelEndsAnOlderLlamaLoad(t *testing.T) {
	n := gpuNode(t)
	older := n.llama.beginLoad("m")
	n.beginBoth() // the unload
	if _, err := n.takeGPU(gpuChat, older); !errors.Is(err, errLoadReplaced) {
		t.Errorf("a load went ahead after the unload that followed it: %v", err)
	}
}

// Nobody who may be refused cuts off an answer that vLLM is writing, and what runs stays.
func TestTakeGPULeavesAnAnswerAlone(t *testing.T) {
	n := gpuNode(t)
	n.vllm.mu.Lock()
	n.vllm.busy = 1
	n.vllm.mu.Unlock()
	if _, err := n.takeGPU(gpuChat, n.llama.beginLoad("m")); !errors.Is(err, errAnswering) {
		t.Errorf("a llama.cpp load: %v", err)
	}
	if err := n.takeGPUForVLLM(n.beginBoth()); !errors.Is(err, errAnswering) {
		t.Errorf("a vLLM load: %v", err)
	}
	if _, err := n.takeGPU(gpuPicture, 0); !errors.Is(err, errVLLMHolds) {
		t.Errorf("a picture: %v", err)
	}
	n.ext.mu.Lock()
	n.ext.since = time.Now()
	n.ext.mu.Unlock()
	if _, err := n.takeGPU(gpuOwn, 0); !errors.Is(err, errAnswering) {
		t.Errorf("an attached server: %v", err)
	}
	if !n.vllm.running() || n.savedAutoload() == nil {
		t.Fatal("the model was taken away in the middle of an answer")
	}
	// Lending does not ask: the controller chose this helper.
	if _, err := n.takeGPU(gpuLend, 0); err != nil || n.vllm.active() || n.savedAutoload() != nil {
		t.Errorf("lending: %v, vLLM active %v", err, n.vllm.active())
	}
}

// The picture server gives its memory back to a model that is loaded, but not in the middle of a picture.
func TestTakeGPUStopsAnIdlePictureServer(t *testing.T) {
	n := testNode(t)
	n.vllm, n.sd = newVLLMMgr(n), &sdMgr{n: n, srv: fakeChild(), loaded: "x", busy: 1}
	if _, err := n.takeGPU(gpuChat, n.llama.beginLoad("m")); err != nil || !n.sd.running() {
		t.Errorf("a picture was being made: %v, server running %v", err, n.sd.running())
	}
	n.sd.busy = 0
	if _, err := n.takeGPU(gpuChat, n.llama.beginLoad("m")); err != nil || n.sd.running() {
		t.Errorf("an idle picture server: %v, still running %v", err, n.sd.running())
	}
}

// Tickets are one row, and a manager never goes back to an older one.
func TestTicketsAreOneRow(t *testing.T) {
	n := testNode(t)
	n.vllm = newVLLMMgr(n)
	a, b, c := n.llama.begin(), n.beginBoth(), n.vllm.begin()
	if a >= b || b >= c {
		t.Errorf("tickets %d, %d, %d", a, b, c)
	}
	n.llama.arrived(a, "late")
	n.vllm.arrived(b)
	if n.llama.newestLoadIs("late") || !n.vllm.newest(c) {
		t.Error("a ticket put down late replaced a newer one")
	}
}
