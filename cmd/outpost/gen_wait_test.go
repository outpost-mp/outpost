package main

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

func genWait(t *testing.T, d time.Duration) {
	t.Helper()
	old := genWaitFor
	genWaitFor = d
	t.Cleanup(func() { genWaitFor = old })
}

func TestWhichBusyNodeAPictureWaitsFor(t *testing.T) {
	home := GenNode{ID: "home", Fit: fitVRAM, CanRun: true, Busy: true, brief: true, HasModel: true}
	with := func(f func(*GenNode)) GenNode { n := home; f(&n); return n }
	card := GenNode{ID: "free", Fit: fitVRAM, CanRun: true, HasModel: true}
	slow := GenNode{ID: "free", Fit: fitRAM, CanRun: true, HasModel: true}
	empty := GenNode{ID: "free", Fit: fitVRAM, CanRun: true, VRAM: 48 << 30}
	for _, tc := range []struct {
		name string
		busy GenNode
		free GenNode
		want bool
	}{
		{"the free node must download the model", home, empty, true},
		{"the free node has the model, on its processor", home, slow, true},
		{"the free node is as good", home, card, false},
		{"both on the processor", with(func(n *GenNode) { n.Fit = fitRAM }), slow, false},
		{"a slow one has the model", with(func(n *GenNode) { n.Fit = fitRAM }), empty, true},
		{"a game runs there", with(func(n *GenNode) { n.brief = false }), empty, false},
		{"paused", with(func(n *GenNode) { n.CanRun = false }), empty, false},
		{"it restarts", with(func(n *GenNode) { n.CanRun, n.Busy, n.brief, n.restarts = false, false, false, true }), empty, true},
		{"it restarts, and the free node is as good", with(func(n *GenNode) { n.CanRun, n.Busy, n.brief, n.restarts = false, false, false, true }), card, false},
		{"the busy one has no model either", with(func(n *GenNode) { n.HasModel = false }), empty, false},
	} {
		g, nodes, now := &genStore{}, []GenNode{tc.busy, tc.free}, time.Now()
		held := map[string]bool{}
		if got := g.waitLocked(nodes, &nodes[1], held, now); got != tc.want || held["home"] != tc.want {
			t.Errorf("%s: waits %v, held %v", tc.name, got, held)
		}
		if g.waitLocked(nodes, &nodes[1], held, now.Add(genWaitFor)) {
			t.Errorf("%s: waits for good", tc.name)
		}
	}
}

// The fault from a real cluster: the node with the model was busy for less than a minute, and the pictures went to nodes
// that downloaded the model first and then took minutes on their processors.
func TestPictureWaitsForTheNodeWithTheModel(t *testing.T) {
	c, installs := twoGenNodes(t, time.Minute)
	nodeBusy(c, "n", 1)
	id := askPicture(t, c, 3)
	time.Sleep(200 * time.Millisecond)
	c.genKick()
	waitGen(t, c, id, "queued")
	nodeBusy(c, "n", 0)
	for _, it := range waitGen(t, c, id, "done").Items {
		if it.Node != "n" {
			t.Errorf("picture %d was made on %s", it.Index, it.Node)
		}
	}
	if n := installs(); n != 0 {
		t.Errorf("the other node was prepared %d times", n)
	}
	waitUntil(t, "the wait to be forgotten", func() bool {
		c.genKick()
		c.gens.mu.Lock()
		defer c.gens.mu.Unlock()
		return len(c.gens.waits) == 0
	})
}

func TestPictureGoesElsewhereAfterALongWait(t *testing.T) {
	c, installs := twoGenNodes(t, 300*time.Millisecond)
	nodeBusy(c, "n", 1)
	asked := time.Now()
	askPicture(t, c, 1)
	waitUntil(t, "the other node to be tried", func() bool { c.genKick(); return installs() == 1 })
	if d := time.Since(asked); d < genWaitFor {
		t.Errorf("after %v", d)
	}
}

// crashCluster has two nodes with the program and the model; "bad" has the bigger card, and its sd-server crashes.
func crashCluster(t *testing.T) (c *Controller, tried func() int) {
	t.Helper()
	genWait(t, 0)
	c = sdPrepController(t)
	c.gens.argsStub = func(*ImageModelDef) []GenArg { return nil }
	h := *c.nodes["n"].Hello
	h.SDRuntime, h.Models, h.RunID = &RuntimeInfo{Build: "b1", Variant: "linux-x64-vulkan"}, []ModelInfo{{Name: imageModel("flux1-schnell-q8").Dir()}}, "r1"
	bad := h
	bad.GPUs = []GPUInfo{{Vendor: "amd", VRAMBytes: 24 << 30}}
	c.nodes["n"].Hello, c.nodes["bad"] = &h, &NodeRec{ID: "bad", Name: "bad", Hello: &bad}
	var good, crashed []GenSpec
	var mu sync.Mutex
	fakeGenNode(t, c, "n", []byte("\x89PNG\r\n\x1a\nimage"), &good, &mu, func(GenSpec) *ErrInfo { return nil })
	fakeGenNode(t, c, "bad", nil, &crashed, &mu, func(GenSpec) *ErrInfo { return errf(sdCrashCode, true, "sd-server crashed") })
	nodesUp(t, c, "n", "bad")
	stop, done := make(chan struct{}), make(chan struct{})
	go func() { defer close(done); c.genLoop(stop) }()
	t.Cleanup(func() { close(stop); <-done; c.gens.making.Wait() })
	return c, func() int { mu.Lock(); defer mu.Unlock(); return len(crashed) }
}

func TestCrashSendsThePictureToAnotherNode(t *testing.T) {
	c, tried := crashCluster(t)
	for range 2 {
		rec := waitGen(t, c, askPicture(t, c, 1), "done")
		if rec.Items[0].Node != "n" {
			t.Errorf("made on %s", rec.Items[0].Node)
		}
	}
	if n := tried(); n != 1 {
		t.Errorf("the node that crashes was tried %d times", n)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	h := *c.nodes["bad"].Hello
	if !c.sdCrashesLocked("bad", "flux1-schnell-q8", &h) || c.sdCrashesLocked("bad", "sdxl-turbo", &h) {
		t.Error("the mark is for that model")
	}
	h.SDRuntime = &RuntimeInfo{Build: "b2", Variant: h.SDRuntime.Variant}
	if c.sdCrashesLocked("bad", "flux1-schnell-q8", &h) {
		t.Error("a new build does not end the mark")
	}
}

// A request that crashes the program on a node that works must not take that node from everybody.
func TestOneBadRequestDoesNotRuleOutAGoodNode(t *testing.T) {
	c := genController(t)
	h := c.nodes["n"].Hello
	const m = "wan2.2-5b" // clips count, too
	c.gens.recs["old"] = &GenRec{ID: "old", Model: m, Items: []*GenItem{{Status: "done", Node: "n"}}}
	marked := func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.gens.mu.Lock()
		defer c.gens.mu.Unlock()
		return c.sdCrashesLocked("n", m, h)
	}
	for i, tc := range []struct {
		rec  string
		want bool
	}{{"r1", false}, {"r1", false}, {"r2", true}} {
		if got := c.noteSDCrash("n", &GenRec{ID: tc.rec, Model: m}); got != tc.want || marked() != tc.want {
			t.Errorf("crash %d with %s: ruled out %v", i+1, tc.rec, got)
		}
	}
	if left := time.Until(c.gens.noRun[sdCrashKey("n", m)].until); left > blockedFor {
		t.Errorf("for %v", left)
	}
}

// While pictures wait for coding tasks they do not wait for a node.
func TestTasksStopTheWaitForANode(t *testing.T) {
	c := genController(t)
	c.gens.settings.PauseForTasks = true
	c.gens.waits = map[string]time.Time{"n": time.Now().Add(-time.Hour)}
	c.tasks = map[string]*Task{"t": {ID: "t", Status: "running"}}
	if !c.anyTaskWorking() {
		t.Fatal("no task is working")
	}
	c.dispatchGens()
	if len(c.gens.waits) != 0 {
		t.Error("the clock went on")
	}
}

func TestWhatIsACrashOfThePictureProgram(t *testing.T) {
	for _, tc := range []struct {
		err, out string
		want     bool
	}{
		{"signal: segmentation fault (core dumped)", "loading vae", true},
		{"signal: abort trap", "GGML_ASSERT failed", true},
		{"exit status 0xc0000005", "", true},
		{"signal: aborted", "ggml_vulkan: Device memory allocation of size 1 failed", false},
		{"signal: killed", "", false},
		{"exit status 1", "cannot open file", false},
	} {
		if got := sdCrash(errors.New(tc.err), tc.out) != ""; got != tc.want {
			t.Errorf("%s, %s: %v", tc.err, tc.out, got)
		}
	}
	if sdCrash(nil, "") != "" {
		t.Error("a good end is a crash")
	}
}

// The node says that its picture server crashed, and not only that it stopped.
func TestNodeReportsACrashOfThePictureServer(t *testing.T) {
	unixOnly(t)
	n := sdTestNode(t, "b1")
	prog := filepath.Join(n.sdDir(), "b1-linux-x64-cpu", "sd-server")
	os.Remove(prog)
	writeAt(t, prog, "#!/bin/sh\ncase \"$*\" in *--listen-port*) ;; *) exit 0;; esac\necho loading vae\nkill -SEGV $$\n")
	if err := os.Chmod(prog, 0o755); err != nil {
		t.Fatal(err)
	}
	res, _ := runGenJob(t, n, fluxSpec())
	if res.Status != "failed" || res.Error == nil || res.Error.Code != sdCrashCode || !strings.Contains(res.Error.Message, "loading vae") {
		t.Fatalf("%+v %v", res, res.Error)
	}
}

// Which offline nodes count as restarting.
func TestWhichNodeIsOnlyRestarting(t *testing.T) {
	for name, tc := range map[string]struct {
		set  func(c *Controller, lv *nodeLive)
		want bool
	}{
		"just gone":        {func(*Controller, *nodeLive) {}, true},
		"gone for a while": {func(_ *Controller, lv *nodeLive) { lv.lastSeen = time.Now().Add(-genRestartFor) }, false},
		"paused":           {func(_ *Controller, lv *nodeLive) { lv.hb = &Heartbeat{Paused: true} }, false},
		"during a game":    {func(_ *Controller, lv *nodeLive) { lv.hb = &Heartbeat{GPUGame: true} }, false},
		"too small":        {func(c *Controller, _ *nodeLive) { c.nodes["n"].Hello.GPUs, c.nodes["n"].Hello.RAMBytes = nil, 1<<30 }, false},
		"too old":          {func(c *Controller, _ *nodeLive) { c.nodes["n"].Hello.Features = nil }, false},
	} {
		c := genController(t)
		c.mu.Lock()
		lv := c.liveLocked("n")
		lv.conn, lv.lastSeen = nil, time.Now()
		tc.set(c, lv)
		c.gens.mu.Lock()
		nodes := c.genNodesFramesLocked(imageModel("flux1-schnell-q8"), 1024, 1024, 0)
		c.gens.mu.Unlock()
		c.mu.Unlock()
		for _, n := range nodes {
			if n.ID == "n" && n.restarts != tc.want {
				t.Errorf("%s: %v, want %v", name, n.restarts, tc.want)
			}
		}
	}
}

// A node that restarts for an update while a picture is being prepared on it does not cost the picture, and no other
// node downloads the model for it meanwhile.
func TestPictureOutlivesARestartWhileItIsPrepared(t *testing.T) {
	c, installs := twoGenNodes(t, time.Minute)
	var mu sync.Mutex
	tries := 0
	c.gens.prepStub = func(_ context.Context, id string, _ *ImageModelDef) error {
		mu.Lock()
		defer mu.Unlock()
		if id != "n" {
			t.Errorf("prepared on %s", id)
		}
		if tries++; tries > 1 {
			return nil
		}
		c.mu.Lock()
		lv := c.liveLocked("n")
		conn := lv.conn
		lv.conn, lv.lastSeen = nil, time.Now()
		c.mu.Unlock()
		time.AfterFunc(300*time.Millisecond, func() { c.mu.Lock(); c.liveLocked("n").conn = conn; c.mu.Unlock(); c.genKick() })
		return fmt.Errorf("downloading: %w", errNodeAway)
	}
	c.gens.argsStub = func(*ImageModelDef) []GenArg { return nil }
	if it := waitGen(t, c, askPicture(t, c, 1), "done").Items[0]; it.Node != "n" || installs() != 0 {
		t.Errorf("made on %s", it.Node)
	}
}

// What made the picture program crash while the graphics card was missing says nothing about it with the card.
func TestCardThatIsBackEndsTheMarksOfItsNode(t *testing.T) {
	c := genController(t)
	c.gens.noRun = map[string]sdNoRun{sdCrashKey("n", "m"): {}, "n|linux-x64-vulkan": {}, "n2|linux-x64-vulkan": {}}
	card := []GPUInfo{testCard}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.noteGPUsLocked("n", &Hello{GPUs: card}, &Hello{GPUs: card})
	if len(c.gens.noRun) != 3 {
		t.Error("a card that was there all along ends the marks")
	}
	c.noteGPUsLocked("n", &Hello{MissingGPUs: card}, &Hello{GPUs: card})
	if _, ok := c.gens.noRun["n2|linux-x64-vulkan"]; !ok || len(c.gens.noRun) != 1 {
		t.Errorf("left: %v", c.gens.noRun)
	}
}
