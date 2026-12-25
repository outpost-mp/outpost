package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// poolBuildFixture: node "a" is pooled with "b", both on b200, and b300 is the settled build, so a load brings b300 to both.
func poolBuildFixture(t *testing.T) (c *Controller, a, b *loadNode, variant string) {
	t.Helper()
	c, a, variant = rollbackFixture(t)
	c.settings.LlamaBuild = ""
	c.rtCache.stLoaded = true
	c.rtCache.st = settledState{Build: "b300", Since: time.Now()}
	llamaReleases(t, nil, "b300", "b200")
	c.nodes["a"].Pool = []string{"b"}
	return c, a, playNode(t, c, "b"), variant
}

const poolBad = poolTestFailed + " (a question with a long text): no answer came for 20 minutes"

// A new build that loads on one node and hangs in a pool left the pool without its model: the keeper tried the same
// build again and again.
func TestPoolGoesBackToTheBuildItWorkedOn(t *testing.T) {
	c, a, b, _ := poolBuildFixture(t)
	a.loadsOnlyOn(poolBad, "b200")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "main", a, "runtime.install b300", "model.load m", "runtime.install b200", "model.load m")
	wantTold(t, "helper", b, "runtime.install b300", "rpc.start", "rpc.stop", "runtime.install b200", "rpc.start")
	waitFor(t, func() bool { return notified(c, "update_failed") == 1 })
	if c.nodes["a"].PoolBuild != "b200" || !strings.Contains(c.poolFailed("b300"), "no answer came") {
		t.Errorf("noted: %q, %q", c.nodes["a"].PoolBuild, c.poolFailed("b300"))
	}

	// The next load, also of another pool, stays on the old build and says nothing more.
	c.nodes["d"].Pool, c.nodes["a"].Pool = []string{"b"}, nil
	c.nodes["d"].Hello.Models = []ModelInfo{{Name: "m"}}
	d := playNode(t, c, "d")
	if err := c.loadPipeline(t.Context(), "d", ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "another pool", d, "model.load m")

	// After a week the build gets another chance.
	c.rtCache.st.PoolFailed["b300"] = poolFail{"old", time.Now().Add(-poolFailedFor - time.Hour)}
	if err := c.loadPipeline(t.Context(), "d", ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "a week later", d, "model.load m", "runtime.install b300", "model.load m")
}

// When the older build fails too, the build is not the cause: the first error stands, nothing is held against the
// build, and the next try of the pool keeper does not swap builds on every node again.
func TestPoolDoesNotSwapBuildsForNothing(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	a.loadsOnlyOn(poolBad)
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || !strings.Contains(err.Error(), "on b300") {
		t.Errorf("the first failure is the one to report: %v", err)
	}
	if c.poolFailed("b300") != "" || notified(c, "update_failed") != 0 || c.nodes["a"].PoolBuild != "b200" {
		t.Error("the build was blamed")
	}
	before := len(a.told())
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Error("no error")
	}
	if got, want := a.told()[before:], []string{"runtime.install b300", "model.load m"}; !slices.Equal(got, want) {
		t.Errorf("the next try sent %v, want %v", got, want)
	}

	// A failure that is not the build's, and a member that is gone, are no reason to go back.
	c, a, _, _ = poolBuildFixture(t)
	a.loadsOnlyOn(serverStoppedLoading + ": ErrorOutOfDeviceMemory")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Error("no error")
	}
	wantTold(t, "no room", a, "runtime.install b300", "model.load m")
	c, a, _, _ = poolBuildFixture(t)
	a.mu.Lock()
	a.answer["model.load"] = func(json.RawMessage) {
		c.mu.Lock()
		c.peekLiveLocked("b").conn = nil
		c.mu.Unlock()
		a.report("model.load", "m", "failed", serverStoppedLoading)
	}
	a.mu.Unlock()
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Error("no error")
	}
	wantTold(t, "a helper is gone", a, "runtime.install b300", "model.load m")
}

// While one pool tries a new build, the others load on the one they know. Once it passed, they follow.
func TestOnePoolTriesANewBuildFirst(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	c.nodes["c"] = &NodeRec{ID: "c", Name: "node-c", Hello: gapPoolHello()}
	c.nodes["d"].Pool = []string{"c"}
	c.nodes["d"].Hello.Models = []ModelInfo{{Name: "m"}}
	d := playNode(t, c, "d")
	playNode(t, c, "c")
	loading, goOn := make(chan bool), make(chan bool)
	a.mu.Lock()
	ready := a.answer["model.load"]
	a.answer["model.load"] = func(b json.RawMessage) { loading <- true; <-goOn; ready(b) }
	a.mu.Unlock()
	first := make(chan error, 1)
	go func() { first <- c.loadPipeline(t.Context(), "a", ModelLoad{Name: "m"}) }()
	<-loading
	if err := runLoadOn(t, c, "d"); err != nil {
		t.Error(err)
	}
	wantTold(t, "the other pool meanwhile", d, "model.load m")
	close(goOn)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if c.poolTry != (poolTry{}) {
		t.Errorf("the try is still noted: %+v", c.poolTry)
	}
	if err := runLoadOn(t, c, "d"); err != nil {
		t.Error(err)
	}
	wantTold(t, "the other pool after it", d, "model.load m", "runtime.install b300", "model.load m")
	if c.nodes["a"].PoolBuild != "b300" || c.nodes["d"].PoolBuild != "b300" {
		t.Errorf("noted: %q %q", c.nodes["a"].PoolBuild, c.nodes["d"].PoolBuild)
	}
}

func runLoadOn(t *testing.T, c *Controller, id string) error {
	t.Helper()
	return c.loadPipeline(t.Context(), id, ModelLoad{Name: "m"})
}

// The failed builds are saved with the settled build and survive a restart of the controller.
func TestPoolFailedIsSaved(t *testing.T) {
	c, _, _, _ := poolBuildFixture(t)
	c.setPoolFailed("b300", "it hung")
	c.rtCache.st, c.rtCache.stLoaded = settledState{}, false
	if got := c.poolFailed("b300"); got != "it hung" {
		t.Errorf("after a restart: %q", got)
	}
}

// Which failures send a pool back, and which of them are held against the build.
func TestPoolGoesBackWithoutBlame(t *testing.T) {
	for _, tc := range []struct {
		why         string
		back, blame bool
	}{
		{serverStoppedLoading + ": GGML_ASSERT(n_dims > 0) failed", true, true},
		{serverStuckLoading + ": it neither read nor computed anything for 10 minutes", true, true},
		{poolTestFailed + " (a short question): the connection to node-b, " + helperLost, true, false},
		{"not enough memory", false, false},
	} {
		c, a, _, _ := poolBuildFixture(t)
		a.loadsOnlyOn(tc.why, "b200")
		if err := runLoad(t, c, ModelLoad{Name: "m"}); (err == nil) != tc.back {
			t.Errorf("%s: %v", tc.why, err)
		}
		if got := c.poolFailed("b300") != ""; got != tc.blame {
			t.Errorf("%s: held against the build: %v", tc.why, got)
		}
	}
	// A helper that dropped out and is back already: the keeper loads the pool again, on the same build.
	c, a, _, _ := poolBuildFixture(t)
	a.mu.Lock()
	a.answer["model.load"] = func(json.RawMessage) {
		c.mu.Lock()
		c.liveLocked("a").poolStale = time.Now()
		c.mu.Unlock()
		a.report("model.load", "m", "failed", serverStoppedLoading)
	}
	a.mu.Unlock()
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || c.poolFailed("b300") != "" {
		t.Errorf("a helper came back: %v, %q", err, c.poolFailed("b300"))
	}
	wantTold(t, "a helper came back", a, "runtime.install b300", "model.load m")
}

// A build that failed in one pool is no wall for a model that needs it, nor for an owner who holds the nodes to it.
func TestPoolStillGetsTheNewerBuildItNeeds(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	c.setPoolFailed("b300", "it hung")
	a.loadsOnlyOn(serverStoppedLoading+": unknown model architecture", "b300")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "a model that needs it", a, "model.load m", "runtime.install b300", "model.load m")
	if c.nodes["a"].PoolBuild != "b200" || c.poolFailed("b200") != "" || notified(c, "update_failed") != 0 {
		t.Errorf("noted %q; b200 blamed: %q", c.nodes["a"].PoolBuild, c.poolFailed("b200"))
	}

	// The next model goes back to the build that works in pools.
	a.loadsOnlyOn(serverStoppedLoading, "b200")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Error(err)
	}
	wantTold(t, "the next model", a, "model.load m", "runtime.install b300", "model.load m", "runtime.install b200", "model.load m")

	c, a, _, _ = poolBuildFixture(t)
	c.settings.LlamaBuild = "b300"
	c.setPoolFailed("b300", "it hung")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "held in Settings", a, "runtime.install b300", "model.load m")
}

// Until the pool that tries a build has its verdict, which takes a second load, no other pool takes that build.
func TestOtherPoolsWaitForTheVerdict(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	c.nodes["c"] = &NodeRec{ID: "c", Name: "node-c", Hello: gapPoolHello()}
	c.nodes["d"].Pool = []string{"c"}
	c.nodes["d"].Hello.Models = []ModelInfo{{Name: "m"}}
	d := playNode(t, c, "d")
	playNode(t, c, "c")
	again, goOn := make(chan bool), make(chan bool)
	n := 0
	a.mu.Lock()
	a.answer["model.load"] = func(json.RawMessage) {
		if n++; n == 1 {
			a.report("model.load", "m", "failed", serverStoppedLoading)
			return
		}
		again <- true
		<-goOn
		a.report("model.load", "m", "ready", "")
	}
	a.mu.Unlock()
	first := make(chan error, 1)
	go func() { first <- runLoadOn(t, c, "a") }()
	<-again
	if err := runLoadOn(t, c, "d"); err != nil {
		t.Error(err)
	}
	wantTold(t, "the other pool meanwhile", d, "model.load m")
	close(goOn)
	if err := <-first; err != nil {
		t.Error(err)
	}
	if c.poolFailed("b300") == "" || c.poolTry != (poolTry{}) {
		t.Errorf("no verdict: %+v", c.poolTry)
	}
}

// Another pool that passed on the build does not make it good for the one it failed on: that would swap builds and send
// a notification at every load.
func TestPoolThatFailedStaysOffTheBuildOthersUse(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	c.nodes["d"].PoolBuild = "b300"
	a.loadsOnlyOn(poolBad, "b200")
	for range 3 {
		if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
			t.Fatal(err)
		}
	}
	wantTold(t, "three loads", a, "runtime.install b300", "model.load m", "runtime.install b200", "model.load m", "model.load m", "model.load m")
}

// A try that ends without a verdict leaves every node on the newer build. The pool still knows the one before it.
func TestPoolKnowsItsBuildAfterATryWithoutVerdict(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	a.loadsOnlyOn("not enough memory")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil {
		t.Fatal("no error")
	}
	a.loadsOnlyOn(poolBad, "b200")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "both loads", a, "runtime.install b300", "model.load m", "model.load m", "runtime.install b200", "model.load m")
}

// A new pool of nodes that already run the failed build takes the one another pool worked on.
func TestNewPoolOnAFailedBuild(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	for _, g := range []string{"a", "b"} {
		c.nodes[g].Hello.Runtime = &RuntimeInfo{Build: "b300", Variant: c.nodes[g].Hello.Runtime.Variant}
	}
	c.nodes["d"].PoolBuild = "b200"
	c.setPoolFailed("b300", "it hung")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	wantTold(t, "new pool", a, "runtime.install b200", "model.load m")
}

// A pool does not leave a build that is held in Settings.
func TestPoolStaysOnAHeldBuild(t *testing.T) {
	c, a, _, _ := poolBuildFixture(t)
	c.settings.LlamaBuild = "b200"
	c.nodes["a"].PoolBuild = "b300"
	a.loadsOnlyOn(poolBad, "b300")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err == nil || c.poolFailed("b200") != "" {
		t.Errorf("%v", err)
	}
	wantTold(t, "held", a, "model.load m")
}

// A helper that could not be reached says nothing about the build. One that did not take part may, as a lost one.
func TestAbsentHelperAndTheBuild(t *testing.T) {
	f := &rpcForward{peer: RPCPeer{Name: "a-helper"}}
	may, sure := poolBuildFault("load", fmt.Errorf("%s: %w", poolTestFailed, absentHelper([]*rpcForward{f}, false)))
	if !may || sure {
		t.Errorf("a helper that does not take part: may %v, sure %v", may, sure)
	}
	if may, _ := poolBuildFault("load", fmt.Errorf("%w: failed to allocate buffer", absentHelper([]*rpcForward{f}, false))); !may {
		t.Error("memory that ran out because a helper took no part speaks against going back")
	}
	if absentHelper([]*rpcForward{f}, true) != nil {
		t.Error("a server that ended before it tried the helper blames it")
	}
	if may, _ := poolBuildFault("load", errors.New("this node cannot reach a-helper, which is to lend this model memory, on port 8444")); may {
		t.Error("a firewall is taken for a fault of the build")
	}
}
