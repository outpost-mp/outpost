package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"
)

// stillLoading makes node a run "earlier" while it loads the model of its load settings ("asked") since before this
// controller started.
func stillLoading(c *Controller) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, lv := c.nodes["a"], c.liveLocked("a")
	n.LoadPrefs = &ModelLoad{Name: "asked"}
	lv.hb = &Heartbeat{LoadedModel: "earlier", InferenceRdy: true, recv: time.Now()}
	lv.lastSeen = time.Now()
	c.noteLoadingLocked(n, &Hello{Ops: []string{opKey("model.load", "asked")}})
}

// The controller was restarted while a node was at a person's Load. Questions that went on to the model from before left
// the node no moment to start the load, and it was refused in the end.
func TestNoQuestionsForANodeStillLoadingAfterARestart(t *testing.T) {
	c := gapPool(t)
	c.mu.Lock()
	c.nodes["a"].Pool = nil
	c.models["asked"], c.models["earlier"] = &ModelRec{Name: "asked", Status: "ready"}, &ModelRec{Name: "earlier", Status: "ready"}
	c.mu.Unlock()
	stillLoading(c)
	counted := func() (works, served bool) {
		works = slices.Contains(c.workerNodes(), "a")
		c.mu.Lock()
		defer c.mu.Unlock()
		return works, c.modelServedLocked("earlier", time.Now())
	}
	if works, served := counted(); works || served {
		t.Errorf("while it loads another model: takes questions %v, counted on for its earlier model %v", works, served)
	}
	c.mu.Lock()
	if c.benchBlockedLocked("a") == "" {
		t.Error("a speed test may start in the middle of the load")
	}
	c.mu.Unlock()

	// A copy of a third model to it (Release) changes nothing about that.
	copying := newPipeline(func() {})
	copying.release = true
	c.mu.Lock()
	c.pipelines["a"] = copying
	c.mu.Unlock()
	if works, served := counted(); works || served {
		t.Errorf("with a copy to it as well: takes questions %v, counted on %v", works, served)
	}
	c.mu.Lock()
	delete(c.pipelines, "a")
	c.mu.Unlock()

	// A pool: the node looks for its helpers first, and its model answers until then.
	c.mu.Lock()
	c.nodes["a"].Pool, c.nodes["a"].Hello.Features = []string{"b"}, []string{featSaysPooled}
	c.mu.Unlock()
	if works, served := counted(); !works || !served {
		t.Errorf("a pooled load: takes questions %v, counted on %v", works, served)
	}

	c.mu.Lock()
	c.nodes["a"].Pool = nil
	c.recordNodeOpLocked("a", OpStatus{Op: "model.load", Target: "asked", State: "failed", Error: "no"})
	c.mu.Unlock()
	if works, served := counted(); !works || !served {
		t.Errorf("after a load that failed: takes questions %v, counted on %v", works, served)
	}
}

// A request for the model that such a node is loading waits for it, and does not have it loaded once more elsewhere.
func TestARequestWaitsForALoadFromBeforeTheRestart(t *testing.T) {
	c := gapPool(t)
	c.mu.Lock()
	c.nodes["a"].Pool = nil
	c.models["asked"] = &ModelRec{Name: "asked", Status: "ready"}
	c.liveLocked("a").conn.since = time.Now().Add(-time.Hour)
	c.mu.Unlock()
	stillLoading(c)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if err := c.ensureModelReady(ctx, "asked", false); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("the request did not wait: %v", err)
	}
	c.mu.Lock()
	c.recordNodeOpLocked("a", OpStatus{Op: "model.load", Target: "asked", State: "ready"})
	c.liveLocked("a").hb = &Heartbeat{LoadedModel: "asked", InferenceRdy: true, recv: time.Now()}
	c.mu.Unlock()
	if err := c.ensureModelReady(t.Context(), "asked", false); err != nil {
		t.Errorf("once it is loaded: %v", err)
	}
	// The node goes away in the middle: nobody waits for that load.
	stillLoading(c)
	c.mu.Lock()
	c.liveLocked("a").conn = nil
	if c.modelStillLoadingLocked("asked") {
		t.Error("a node that is offline counts as loading")
	}
	c.mu.Unlock()
}

// Release copies a model to a node, for hours if it is big. The model that runs there goes on answering.
func TestAModelAnswersWhileAnotherIsCopiedToItsNode(t *testing.T) {
	c := gapPool(t)
	copying := newPipeline(func() {})
	copying.release = true
	c.mu.Lock()
	c.nodes["a"].Pool, c.nodes["a"].LoadPrefs = nil, &ModelLoad{Name: "x"}
	c.models["x"] = &ModelRec{Name: "x"}
	lv := c.liveLocked("a")
	lv.lastSeen = time.Now()
	lv.hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true, recv: time.Now()}
	c.pipelines["a"] = copying
	served, waits := c.modelServedLocked("x", time.Now()), c.loadingLocked("x") != nil
	c.mu.Unlock()
	if works := slices.Contains(c.workerNodes(), "a"); !works || !served || waits {
		t.Errorf("takes questions %v, counted on %v, a request waits for the copy %v", works, served, waits)
	}
}

// A node that restarts deletes its jobs' folders, so it is not updated while the controller copies a command's big files.
func TestNoNodeUpdateWhileACommandsFilesAreCopied(t *testing.T) {
	c := gapPool(t)
	c.mu.Lock()
	c.nodes["a"].Hello.OS, c.nodes["a"].Hello.Arch = "linux", "amd64"
	c.releases = map[string]*Release{platformKey("linux", "amd64"): {Version: "99.0.0", Platform: platformKey("linux", "amd64"), SHA256: "s"}}
	ended := time.Now()
	j := &JobRec{ID: "j", NodeID: "a", Status: "succeeded", Ended: &ended, Files: jobFilesComing}
	c.jobs = map[string]*JobRec{"j": j}
	c.mu.Unlock()
	if err := c.startNodeUpdateTo("a", ""); !errors.Is(err, errNodeBusy) {
		t.Errorf("while the files are copied: %v", err)
	}
}

// The controller has an hour to copy a command's files, more than an unused folder is kept.
func TestAJobFolderThatIsReadFromIsInUse(t *testing.T) {
	n := workNode(t)
	long := time.Now().Add(-workspaceTTL - time.Minute)
	n.wsLastUsed = map[string]time.Time{"ws_j": long, "ws_k": long}
	n.artifacts = map[string]string{"j/big": "/x/big", "k/big": "/x/big"}
	if _, ok := n.resolveArtifact("art/j/big"); !ok {
		t.Fatal("the file is not found")
	}
	if idle := n.idleWorkspaces(time.Now()); !slices.Equal(idle, []string{"ws_k"}) {
		t.Errorf("deleted as unused: %v, want only ws_k", idle)
	}
	delete(n.wsLastUsed, "ws_j")
	_, _ = n.resolveArtifact("art/j/big")
	if n.workspaceCount() != 1 {
		t.Error("a folder that is gone is on the list again")
	}
}
