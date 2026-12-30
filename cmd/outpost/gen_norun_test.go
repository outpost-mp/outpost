package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const notHereMsg = "sd-server does not run here: exit status 127 ./sd-server: CPU ISA level is lower than required"

// twoGenNodes: node "n" makes pictures; "old" has the bigger card and no program yet, and its processor cannot run it.
// installs counts what "old" was sent.
func twoGenNodes(t *testing.T, wait time.Duration) (c *Controller, installs func() int) {
	t.Helper()
	genWait(t, wait) // how long pictures wait for a busy node before they go to the other
	c = sdPrepController(t)
	srv, _, _ := sdCloud(t)
	c.settings.ModelSource = srv.URL
	def := imageModel("flux1-schnell-q8")
	h := *c.nodes["n"].Hello
	h.SDRuntime, h.Models = &RuntimeInfo{Build: "master-abc", Variant: "linux-x64-vulkan"}, []ModelInfo{{Name: def.Dir()}}
	old := h
	old.SDRuntime, old.Models, old.RunID, old.GPUs = nil, nil, "r1", []GPUInfo{{Vendor: "amd", VRAMBytes: 24 << 30}}
	c.nodes["n"].Hello = &h
	c.nodes["old"] = &NodeRec{ID: "old", Name: "old", Hello: &old}
	var specs []GenSpec
	var mu sync.Mutex
	fakeGenNode(t, c, "n", []byte("\x89PNG\r\n\x1a\nimage"), &specs, &mu, func(GenSpec) *ErrInfo { return nil })
	seen := sdNode(t, c, "old", func(string) string { return notHereMsg })
	nodesUp(t, c, "n", "old")
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() { defer close(done); c.genLoop(stop) }()
	t.Cleanup(func() { close(stop); <-done; c.gens.making.Wait() })
	return c, func() int { return len(seen()) }
}

func nodesUp(t *testing.T, c *Controller, ids ...string) {
	t.Helper()
	waitUntil(t, "the nodes to connect", func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return !slices.ContainsFunc(ids, func(id string) bool { return c.peekLiveLocked(id).conn == nil })
	})
}

func askPicture(t *testing.T, c *Controller, count int) string {
	t.Helper()
	rec, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "a cat", Count: count}, "ui")
	if err != nil {
		t.Fatal(err)
	}
	return rec.ID
}

func nodeBusy(c *Controller, id string, busy int) {
	c.mu.Lock()
	c.liveLocked(id).hb = &Heartbeat{InferenceBusy: busy}
	c.mu.Unlock()
	c.genKick()
}

// The fault from a real cluster: while the good node was busy, every picture went to a node whose processor cannot run
// the program, and failed there.
func TestPictureComesBackFromANodeThatCannotRunTheProgram(t *testing.T) {
	c, installs := twoGenNodes(t, 0)
	nodeBusy(c, "n", 1)
	first := askPicture(t, c, 1)
	waitUntil(t, "the other node to be tried", func() bool { return installs() == 1 })
	waitGen(t, c, first, "queued") // it waits for the good node
	second := askPicture(t, c, 2)
	time.Sleep(100 * time.Millisecond)
	if n := installs(); n != 1 {
		t.Fatalf("the node that cannot run it was tried %d times", n)
	}
	nodeBusy(c, "n", 0)
	for _, id := range []string{first, second} {
		for _, it := range waitGen(t, c, id, "done").Items {
			if it.Node != "n" || it.Error != "" {
				t.Errorf("made on %q, error %q", it.Node, it.Error)
			}
		}
	}
}

// With no other node the pictures fail with the reason, also those behind the first; Retry tries the node again.
func TestPicturesFailWhenOnlyThatNodeIsLeft(t *testing.T) {
	c, installs := twoGenNodes(t, 0)
	c.mu.Lock()
	c.nodes["n"].Hello.GPUs, c.nodes["n"].Hello.RAMBytes = nil, 1<<30 // too small now
	c.mu.Unlock()
	id := askPicture(t, c, 3)
	for _, it := range waitGen(t, c, id, "failed").Items {
		if !strings.Contains(it.Error, "not run") {
			t.Errorf("picture %d: %q", it.Index, it.Error)
		}
	}
	if n := installs(); n != 1 {
		t.Errorf("tried %d times", n)
	}
	if _, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "a cat", Count: 1}, "ui"); err == nil || !strings.Contains(err.Error(), "The picture program does not run there: old") {
		t.Errorf("a new picture: %v", err)
	}
	if code, body := genAsk(t, c, "POST", "/api/images/"+id+"/retry", ""); code != 200 {
		t.Fatal(code, body)
	}
	waitUntil(t, "Retry to try the node again", func() bool { return installs() == 2 })
	waitGen(t, c, id, "failed")
}

func TestWhatEndsTheMarkOfANode(t *testing.T) {
	const v = "linux-x64-vulkan"
	for name, change := range map[string]func(*Controller, *Hello){
		"":                        func(*Controller, *Hello) {},
		"a new build":             func(c *Controller, _ *Hello) { c.runtimes["sd-"+v] = &RuntimeRec{Build: "b2"} },
		"a restart of the node":   func(_ *Controller, h *Hello) { h.RunID = "r2" },
		"another Outpost version": func(_ *Controller, h *Hello) { h.AgentVersion = "9.9.9" },
		"an old program is there": func(_ *Controller, h *Hello) { h.SDRuntime = &RuntimeInfo{Build: "master-5-a", Variant: v} },
		"the program is there":    func(_ *Controller, h *Hello) { h.SDRuntime = &RuntimeInfo{Build: "b1", Variant: v} },
		"an install that worked":  func(c *Controller, h *Hello) { c.noteSDRuns("n", v, "b1", h, nil) },
		"a day later": func(c *Controller, _ *Hello) {
			k := c.gens.noRun["n|"+v]
			k.until = k.until.Add(-sdNoRunFor)
			c.gens.noRun["n|"+v] = k
		},
	} {
		c := genController(t)
		c.runtimes["sd-"+v] = &RuntimeRec{Build: "b1"}
		h := &Hello{RunID: "r1", AgentVersion: "1.0.0"}
		c.noteSDRuns("n", v, "b1", h, errors.New(notHereMsg))
		change(c, h)
		if got := c.sdNoRunLocked("n", v, h, &ImageModelDef{MinBuild: 900}); got != (name == "" || name == "an old program is there") {
			t.Errorf("%q: marked %v", name, got)
		}
	}
}

func TestWhichInstallErrorsAreAboutTheNode(t *testing.T) {
	for msg, want := range map[string]bool{
		notHereMsg: true,
		glibcTooOldMarker + ": this build needs glibc 2.38 or newer, this machine has glibc 2.31":                                      true,
		"stable-diffusion.cpp needs libvulkan.so.1, which this machine does not have. Install it with: sudo apt install -y libvulkan1": true,
		"download: connection reset":       false,
		"extract: no space left on device": false,
		"timed out waiting for runtime.sd": false,
	} {
		if got := saysNotHere(errors.New(msg)); got != want {
			t.Errorf("%q: %v", msg, got)
		}
	}
	if saysNotHere(fmt.Errorf("%w: Outpost restarted there", errNodeAway)) {
		t.Error("a node that went away says nothing about the program")
	}
	// A failed download on the node is no mark, and the picture is not sent elsewhere for it.
	c := sdPrepController(t)
	srv, _, _ := sdCloud(t)
	c.settings.ModelSource = srv.URL
	sdNode(t, c, "n", func(string) string { return "download: connection reset" })
	if err := c.ensureSDOnNode(context.Background(), "n", imageModel("flux1-schnell-q8")); err == nil || isSDNotHere(err) || len(c.gens.noRun) != 0 {
		t.Errorf("%v, marks %v", err, c.gens.noRun)
	}
}

// A program that was stopped for being slow is another matter than one that cannot run: an hour, not a day.
func TestSlowProgramIsMarkedForAnHour(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("a shell script stands in for the program")
	}
	was := binaryCheckWait
	binaryCheckWait = 50 * time.Millisecond
	t.Cleanup(func() { binaryCheckWait = was })
	prog := filepath.Join(t.TempDir(), "sd-server")
	if err := os.WriteFile(prog, []byte("#!/bin/sh\nexec sleep 5\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	msg := checkSDRuns(prog)
	c := genController(t)
	if !saysNotHere(errors.New(msg)) {
		t.Fatalf("not taken for the node's verdict: %q", msg)
	}
	c.noteSDRuns("n", "v", "b1", &Hello{}, errors.New(msg))
	if left := time.Until(c.gens.noRun["n|v"].until); left > blockedFor {
		t.Errorf("%q: marked for %v", msg, left)
	}
}

// Another node is paused: Retry still tries the one that was put right, and a new picture is refused with what helps.
func TestRetryAndRefusalWithAPausedNode(t *testing.T) {
	c, installs := twoGenNodes(t, 0)
	pause := func() {
		c.mu.Lock()
		c.liveLocked("n").hb = &Heartbeat{Paused: true}
		c.mu.Unlock()
	}
	pause()
	id := askPicture(t, c, 1)
	waitUntil(t, "the other node to be tried", func() bool { return installs() == 1 })
	waitGen(t, c, id, "queued")
	if _, err := c.newGen(GenRequest{Model: "flux1-schnell-q8", Prompt: "a cat", Count: 1}, "ui"); err == nil || !strings.Contains(err.Error(), "right now. Paused: ") {
		t.Errorf("a new picture: %v", err)
	}
	if code, body := genAsk(t, c, "POST", "/api/images/"+id+"/retry", ""); code != 200 {
		t.Fatal(code, body)
	}
	waitUntil(t, "Retry to try the node again", func() bool { return installs() == 2 })
	waitGen(t, c, id, "queued")
	// The paused node cannot make pictures at all: nothing to wait for.
	c.mu.Lock()
	h := *c.nodes["n"].Hello
	h.Features = nil
	c.nodes["n"].Hello = &h
	c.mu.Unlock()
	c.genKick()
	waitGen(t, c, id, "failed")
}

// A refused picture names every node and what keeps it from making one.
func TestARefusedPictureNamesEveryNode(t *testing.T) {
	c := genController(t)
	c.mu.Lock()
	base := *c.nodes["n"].Hello
	node := func(id, name string, online bool, hb *Heartbeat, h Hello) {
		c.nodes[id] = &NodeRec{ID: id, Name: name, Hello: &h}
		lv := c.liveLocked(id)
		if lv.conn, lv.hb = nil, hb; online {
			lv.conn = &nodeConn{}
		}
	}
	h := base
	h.Models = []ModelInfo{{Name: imageModel("z-image-turbo-q4").Dir()}}
	node("n", "gaming", false, &Heartbeat{}, h)
	node("n2", "server", true, &Heartbeat{Paused: true, PausedBy: "web"}, base)
	node("n3", "desk", true, &Heartbeat{Paused: true, PausedBy: "tray"}, base)
	node("n4", "laptop", true, &Heartbeat{Paused: true, PausedBy: restBattery}, base)
	h = base
	h.Arch = "arm64"
	node("n5", "pi", true, &Heartbeat{}, h)
	h = base
	h.GPUs = []GPUInfo{base.GPUs[0]}
	h.GPUs[0].VRAMBytes = 1 << 30
	node("n6", "old", true, &Heartbeat{}, h)
	c.mu.Unlock()
	_, err := c.newGen(GenRequest{Model: "z-image-turbo-q4", Prompt: "a cat", Width: 512, Height: 512}, "web")
	want := "no node can run Z-Image Turbo (Q4) at 512x512 right now. Paused: desk, server. Paused while on battery: laptop. Offline: gaming. Not enough memory for it: old. There is no picture program for this kind of machine: pi."
	if err == nil || err.Error() != want {
		t.Errorf("got  %v\nwant %s", err, want)
	}
	// The chat tool does not send the person to download a model that is there.
	if model, why := c.readyImageModel(); model != "" || !strings.Contains(why, "Paused: desk, server.") {
		t.Errorf("chat: %q %q", model, why)
	}
	if got := whyNoNode(nil); got != "There are no nodes yet." {
		t.Error(got)
	}
}
