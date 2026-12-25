package main

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// copyRig is byNameMux with byNameModel loaded and busy on "n" and an empty idle node "n2" that has it on disk.
func copyRig(t *testing.T) (*Controller, *atomic.Int32) {
	c, _, loads := byNameMux(t)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: byNameModel, Ctx: 32768}
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
	c.liveLocked("n").reserved = 1
	addNode(c, "n2", "")
	return c, loads
}

// addNode adds an idle node like "n"; c.mu must be held.
func addNode(c *Controller, id, loaded string) {
	h := *c.nodes["n"].Hello
	c.nodes[id] = &NodeRec{ID: id, Name: id, Hello: &h}
	c.liveLocked(id).conn = c.peekLiveLocked("n").conn
	c.liveLocked(id).hb = &Heartbeat{LoadedModel: loaded, InferenceRdy: loaded != ""}
}

func fastCopies(t *testing.T) {
	a, b := copyWait, apiWait
	copyWait, apiWait = 30*time.Millisecond, 20*time.Second
	t.Cleanup(func() { copyWait, apiWait = a, b })
}

// The whole path: a request waits for a busy model, a copy is loaded on the idle node, and the copy answers.
func TestBusyModelGetsASecondCopy(t *testing.T) {
	for name, model := range map[string]string{"by name": byNameModel, "auto": "auto", "a name that means auto": "claude-sonnet-4-5"} {
		t.Run(name, func(t *testing.T) {
			c, loads := copyRig(t)
			fastCopies(t)
			mark := c.loadStub
			var got chatLoadPlan
			c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { got = *p; return mark(ctx, p) }
			run, _, err := c.apiAcquire(context.Background(), model, false)
			if err != nil || run.node != "n2" || run.model != byNameModel || loads.Load() != 1 {
				t.Fatalf("%+v, %v, %d loads", run, err, loads.Load())
			}
			run.release()
			if got.Ctx != 32768 || got.Prev != "" || got.Download || len(got.Removals) != 0 {
				t.Errorf("plan: %+v", got)
			}
			copiesDone(t, c)
			if ev := c.placeEvents(); len(ev) != 1 || !strings.Contains(ev[0].Why, "second copy") || ev[0].Node != "n2" {
				t.Errorf("log: %+v", ev)
			}
		})
	}
}

func waitCopy(t *testing.T, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); !ok(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("timed out")
		}
	}
}

// A request that has its slot, or gave up, starts nothing; nor does losing the node to another load count as a failure.
func TestCopyAfterTheWaitIsOver(t *testing.T) {
	c, loads := copyRig(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.startCopy(ctx, byNameModel, 0)
	copiesDone(t, c)
	if loads.Load() != 0 {
		t.Fatal("a copy for nobody")
	}
	c.loadStub = func(context.Context, *chatLoadPlan) error { return errNodeSettingUp }
	c.startCopy(context.Background(), byNameModel, 0)
	copiesDone(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.copies.failed) != 0 || c.copies.settle.IsZero() {
		t.Fatalf("%+v", c.copies)
	}
}

// copiesDone waits until no copy is being loaded.
func copiesDone(t *testing.T, c *Controller) {
	t.Helper()
	waitCopy(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return !c.copies.loading && len(c.apiLoads) == 0 })
}

// A request that gets its slot soon never starts a copy.
func TestShortWaitStartsNoCopy(t *testing.T) {
	c, loads := copyRig(t)
	apiWaitOld := apiWait
	apiWait = 20 * time.Second
	defer func() { apiWait = apiWaitOld }()
	go func() { time.Sleep(50 * time.Millisecond); c.releaseNode("n") }()
	node, err := c.acquireAPINode(context.Background(), byNameModel)
	if err != nil || node != "n" || loads.Load() != 0 {
		t.Fatalf("%s, %v, %d loads", node, err, loads.Load())
	}
}

// When a copy may be loaded, and where. Each case changes the plain rig, in which a copy goes to n2.
func TestWhenACopyIsLoaded(t *testing.T) {
	const other = "qwen2.5-coder-7b-q4km"
	idle := func(c *Controller) { // n2's own model was stopped for idleness
		libModel(c, other, false)
		c.liveLocked("n2").hb.LoadedModel, c.liveLocked("n2").hb.InferenceRdy, c.liveLocked("n2").hb.IdleUnloaded = other, true, true
	}
	both := func(c *Controller) { idle(c); addNode(c, "n3", other) } // and n3 has that model too
	for name, tc := range map[string]struct {
		change func(c *Controller)
		want   string // the node that gets the copy, "" for none
		waited time.Duration
	}{
		"plain":                       {func(c *Controller) {}, "n2", 0},
		"a node is free":              {func(c *Controller) { c.peekLiveLocked("n").reserved = 0 }, "", 0},
		"one of two slots is free":    {func(c *Controller) { c.nodes["n"].LoadPrefs.Parallel = 2 }, "", 0},
		"both slots taken":            {func(c *Controller) { c.nodes["n"].LoadPrefs.Parallel = 2; c.liveLocked("n").reserved = 2 }, "n2", 0},
		"only a benchmark is running": {func(c *Controller) { c.nodes["n"].Benching = true; c.liveLocked("n").reserved = exclusive }, "", 0},
		"another copy is free":        {func(c *Controller) { addNode(c, "n3", byNameModel) }, "", 0},
		"ask first":                   {func(c *Controller) { c.settings.Placement = placeAsk }, "", 0},
		"loaded only":                 {func(c *Controller) { c.settings.Placement = placeLoaded }, "", 0},
		"a copy is loading":           {func(c *Controller) { c.copies.loading = true }, "", 0},
		"a copy was just loaded":      {func(c *Controller) { c.copies.settle = time.Now().Add(time.Minute) }, "", 0},
		"the last copy failed":        {func(c *Controller) { c.copies.failed = map[string]time.Time{byNameModel: time.Now().Add(time.Minute)} }, "", 0},
		"the failure is long ago":     {func(c *Controller) { c.copies.failed = map[string]time.Time{byNameModel: time.Now().Add(-time.Second)} }, "n2", 0},
		"someone is loading it": {func(c *Controller) {
			setPlacing(c, map[string]*placing{"x": {model: byNameModel, done: make(chan struct{})}})
		}, "", 0},
		"manual":    {func(c *Controller) { c.nodes["n2"].setModelControl("manual") }, "", 0},
		"offline":   {func(c *Controller) { c.peekLiveLocked("n2").conn = nil }, "", 0},
		"paused":    {func(c *Controller) { c.peekLiveLocked("n2").hb.Paused = true }, "", 0},
		"busy":      {func(c *Controller) { c.liveLocked("n2").reserved = 1 }, "", 0},
		"claimed":   {func(c *Controller) { setPlacing(c, map[string]*placing{"n2": {model: "x"}}) }, "", 0},
		"in a pool": {func(c *Controller) { c.nodes["n"].Pool = []string{"n2"} }, "", 0},
		"loading its model back": {func(c *Controller) {
			c.nodes["n2"].LoadPrefs = &ModelLoad{Name: other}
			c.liveLocked("n2").conn = &nodeConn{since: time.Now()}
		}, "", 0},
		"too little memory":            {func(c *Controller) { c.nodes["n2"].Hello.RAMBytes = 1 * tgb }, "", 0},
		"memory in use":                {func(c *Controller) { c.peekLiveLocked("n2").hb.RAMUsedBytes = 126 * tgb }, "", 0},
		"too slow":                     {func(c *Controller) { c.nodes["n2"].Hello.MemBWGBs = 5 }, "", 0},
		"slow, but the owner is fine":  {func(c *Controller) { c.nodes["n2"].Hello.MemBWGBs = 5; c.nodes["n2"].TargetTPS = 1 }, "n2", 0},
		"its model is in memory":       {func(c *Controller) { both(c); c.peekLiveLocked("n2").hb.IdleUnloaded = false }, "", 0},
		"it has the only copy":         {idle, "", 0},
		"its idle model is elsewhere":  {both, "n2", 0},
		"the other holder is changing": {func(c *Controller) { both(c); setPlacing(c, map[string]*placing{"n3": {model: "x"}}) }, "", 0},
		"the other holder is offline":  {func(c *Controller) { both(c); c.peekLiveLocked("n3").conn = nil }, "", 0},
		"a chat is waking its model":   {func(c *Controller) { both(c); c.liveLocked("n2").warmed = time.Now() }, "", 0},
		"a holder is restarting": {func(c *Controller) {
			addNode(c, "n3", "")
			c.nodes["n3"].LoadPrefs = &ModelLoad{Name: byNameModel}
			c.liveLocked("n3").restarts = time.Now()
			c.peekLiveLocked("n3").conn = nil
		}, "", 0},
		"it changed models just now": {func(c *Controller) { both(c); c.chatSw.noteSwitch("n2") }, "", 0},
		"an empty node goes first":   {func(c *Controller) { both(c); addNode(c, "n4", "") }, "n4", 0},
		"download, too early":        {func(c *Controller) { c.nodes["n2"].Hello.Models = nil }, "", 0},
		"download":                   {func(c *Controller) { c.nodes["n2"].Hello.Models = nil }, "n2", copyDownloadWait},
		"download over the limit":    {func(c *Controller) { c.nodes["n2"].Hello.Models = nil; c.settings.PlacementAutoGB = 1 }, "", copyDownloadWait},
		"no room for the download":   {func(c *Controller) { c.nodes["n2"].Hello.Models = nil; c.nodes["n2"].Hello.ModelsFreeBytes = 1 << 20 }, "", copyDownloadWait},
		"on disk before a download":  {func(c *Controller) { both(c); addNode(c, "n4", ""); c.nodes["n4"].Hello.Models = nil }, "n2", copyDownloadWait},
		"a sleeping node does not wake": {func(c *Controller) {
			at := time.Now()
			addNode(c, "n3", byNameModel)
			c.nodes["n3"].AsleepSince = &at
			c.nodes["n3"].Hello.MACs = []string{"02:00:00:00:00:01"}
			c.peekLiveLocked("n3").conn = nil
			c.liveLocked("n3").woken = at
			c.liveLocked("n3").wakeTry = at.Add(-copyWakeWait)
		}, "n2", 0},
		"a sleeping node has it": {func(c *Controller) {
			at := time.Now()
			addNode(c, "n3", byNameModel)
			c.nodes["n3"].AsleepSince = &at
			c.nodes["n3"].Hello.MACs = []string{"02:00:00:00:00:01"}
			c.peekLiveLocked("n3").conn = nil
		}, "", 0},
	} {
		t.Run(name, func(t *testing.T) {
			c, _ := copyRig(t)
			var got atomic.Value
			got.Store("")
			done := make(chan struct{}, 1)
			c.loadStub = func(_ context.Context, p *chatLoadPlan) error { got.Store(p.Node); done <- struct{}{}; return nil }
			c.mu.Lock()
			tc.change(c)
			c.mu.Unlock()
			c.startCopy(context.Background(), byNameModel, tc.waited)
			c.mu.Lock()
			started := c.apiLoads[byNameModel] != nil || len(done) > 0
			c.mu.Unlock()
			if started || tc.want != "" {
				select {
				case <-done:
				case <-time.After(10 * time.Second):
					t.Fatal("no copy was loaded")
				}
			}
			if got.Load() != tc.want {
				t.Fatalf("copy on %q, want %q", got.Load(), tc.want)
			}
			if tc.want != "" {
				copiesDone(t, c) // its log line is written into the test's folder
			}
		})
	}
}

// A copy that fails is not tried again at once, and does not make the model itself count as failed.
func TestFailedCopyIsLeftAlone(t *testing.T) {
	c, _ := copyRig(t)
	c.loadStub = func(context.Context, *chatLoadPlan) error { return errors.New("out of memory") }
	c.startCopy(context.Background(), byNameModel, 0)
	copiesDone(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	if !time.Now().Before(c.copies.failed[byNameModel]) || !time.Now().Before(c.copies.settle) || len(c.apiFails) != 0 {
		t.Fatalf("%+v, %v", c.copies, c.apiFails)
	}
}

// Many waiting requests start one copy.
func TestManyWaitersStartOneCopy(t *testing.T) {
	c, loads := copyRig(t)
	fastCopies(t)
	c.mu.Lock()
	addNode(c, "n3", "")
	addNode(c, "n4", "")
	c.mu.Unlock()
	mark, release := c.loadStub, make(chan struct{})
	c.loadStub = func(ctx context.Context, p *chatLoadPlan) error { <-release; return mark(ctx, p) }
	ctx, cancel := context.WithCancel(context.Background())
	got := make(chan error, 8)
	for range 8 {
		go func() {
			node, err := c.acquireAPINode(ctx, byNameModel)
			if err == nil {
				c.releaseNode(node)
			}
			got <- err
		}()
	}
	waitCopy(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.copies.loading })
	time.Sleep(5 * copyWait) // every one of them has looked by now, and gets nothing more while this copy loads
	cancel()
	for range 8 {
		if err := <-got; !errors.Is(err, context.Canceled) {
			t.Fatal(err)
		}
	}
	close(release)
	copiesDone(t, c)
	if loads.Load() != 1 {
		t.Fatalf("%d copies", loads.Load())
	}
}

// Of two copies the clearly faster machine goes first; a small difference does not reorder them.
func TestFasterCopyGoesFirst(t *testing.T) {
	c, _ := copyRig(t)
	order := func(a, b float64) []string {
		c.mu.Lock()
		c.liveLocked("n2").hb = &Heartbeat{LoadedModel: byNameModel, InferenceRdy: true}
		c.nodes["n"].Bench = &NodeBench{Model: byNameModel, TokPerSec: a}
		c.nodes["n2"].Bench = &NodeBench{Model: byNameModel, TokPerSec: b}
		c.mu.Unlock()
		return c.workerNodes()
	}
	if got := order(9, 70); !slices.Equal(got, []string{"n2", "n"}) {
		t.Errorf("faster second node: %v", got)
	}
	if got := order(15.9, 16.1); !slices.Equal(got, []string{"n", "n2"}) {
		t.Errorf("alike nodes on either side of 16: %v", got)
	}
	if got := order(0, 70); !slices.Equal(got, []string{"n", "n2"}) {
		t.Errorf("a node that is not measured yet: %v", got)
	}
	if got := order(20, 24); !slices.Equal(got, []string{"n", "n2"}) {
		t.Errorf("alike nodes: %v", got)
	}
}

// A copy goes to a node where the model did not fail before one where it did.
func TestCopyAvoidsANodeWhereItFailed(t *testing.T) {
	c, _ := copyRig(t)
	c.mu.Lock()
	addNode(c, "n3", "")
	c.mu.Unlock()
	c.loadStub = func(context.Context, *chatLoadPlan) error { return errors.New("out of memory") }
	c.startCopy(context.Background(), byNameModel, 0)
	copiesDone(t, c)
	c.mu.Lock()
	defer c.mu.Unlock()
	if p := c.planCopyLocked(byNameModel, false); p == nil || p.Node != "n3" {
		t.Errorf("%+v", p)
	}
}
