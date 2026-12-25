//go:build !windows

package main

import (
	"path/filepath"
	"testing"
	"time"
)

// A model is being unloaded, which takes a while, when something else wants the graphics card or wants the program
// gone. The manager has let go of the program already, but its memory is still in use: whoever comes next waits for its
// end. Before, a load right after an unload started its model beside the old one, measured a full card, and put the
// new model into RAM until its next load; and a node that restarted in that moment left the old program running.
func TestNobodyGoesAheadWhileAModelIsStillBeingStopped(t *testing.T) {
	for _, x := range []struct {
		name string
		vllm bool // what is being stopped is a vLLM model
		next func(n *Node)
	}{
		{"a load", false, func(n *Node) { _, _ = n.takeGPU(gpuChat, n.llama.beginLoad("next")) }},
		{"a vLLM load", false, func(n *Node) { _ = n.takeGPUForVLLM(n.beginBoth()) }},
		{"tuning", false, func(n *Node) { _, _ = n.takeGPU(gpuTune, n.llama.begin()) }},
		{"a picture", false, func(n *Node) { _, _ = n.takeGPU(gpuPicture, 0) }},
		{"lending", false, func(n *Node) { _, _ = n.takeGPU(gpuLend, 0) }},
		{"the node leaves", false, func(n *Node) { n.stopServers(false) }},
		{"a load after vLLM", true, func(n *Node) { _, _ = n.takeGPU(gpuChat, n.llama.beginLoad("next")) }},
		{"a picture after vLLM", true, func(n *Node) { _, _ = n.takeGPU(gpuPicture, 0) }},
		{"tuning after vLLM", true, func(n *Node) { _, _ = n.takeGPU(gpuTune, n.llama.begin()) }},
	} {
		t.Run(x.name, func(t *testing.T) {
			t.Parallel()
			n := testNode(t)
			n.vllm, n.sd, n.rpc = newVLLMMgr(n), &sdMgr{n: n}, newRPCMgr(n)
			// It ends a moment after it was asked to, as a server that has something to save does.
			ready := filepath.Join(t.TempDir(), "ready")
			c := testChild(t, n, childStop{ask: 20 * time.Second}, "trap 'sleep 0.5; exit 0' INT TERM; : > '"+ready+"'; while :; do sleep 0.05; done")
			waitFor(t, func() bool { return fileExists(ready) })
			stop := func() { n.llama.stop() }
			if x.vllm {
				n.vllm.srv, n.vllm.model, n.vllm.ready = c, "old", true
				stop = func() { n.vllm.stop() }
			} else {
				n.llama.srv, n.llama.model, n.llama.ready = c, "old", true
			}
			done := make(chan struct{})
			go func() { stop(); close(done) }()
			waitFor(t, func() bool { return !n.vllm.running() && n.llama.loadedModel() == "" }) // let go of, not ended
			x.next(n)
			if !c.ended() {
				t.Error("went ahead while the old model's program was still running")
			}
			<-done
		})
	}
}

// A program that does not end holds up nobody for good, and nobody waits for it twice.
func TestAProgramThatDoesNotEndIsNotWaitedForTwice(t *testing.T) {
	old := endingLimit
	endingLimit = 200 * time.Millisecond
	defer func() { endingLimit = old }()
	c := testChild(t, &Node{}, childStop{}, "exec sleep 60")
	var l lastChild
	l.set(c)
	l.set(nil) // a stop that found no program changes nothing
	if !l.wait() || c.ended() {
		t.Error("did not wait for a program that runs")
	}
	if l.wait() {
		t.Error("waited a second time")
	}
	l.set(c)
	l.forget(c)
	if l.wait() {
		t.Error("waited for a program whose stop gave up on it")
	}
}
