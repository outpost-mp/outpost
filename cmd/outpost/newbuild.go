package main

// A llama.cpp build that is new on a node can load a model and still crash when it is asked something: other projects
// report builds that end on the first question. The node starts the server again, and it crashes at the next question,
// for good. So a load that brought a new build is followed by one short question, and the build is watched until it has
// answered newBuildAnswers times. A crash of the model server before that counts like a load that failed: the node goes
// back to the build it had (rollBackRuntime). Pools are not covered here: a pool has one build on every member.

import (
	"context"
	"log"
	"strings"
	"time"
)

// newBuildAnswers is how many good answers end the watch: a later crash is more likely the model's or the machine's.
const newBuildAnswers = 5

// newBuildSettle is how long after a failed first question the node's report is still waited for.
var newBuildSettle = 15 * time.Second

// buildWatch is a node's llama.cpp build that has not answered enough yet. Guarded by c.mu (nodeLive.newBuild).
type buildWatch struct {
	freshBuild
	ml      ModelLoad // what runs on it, as the node was sent it
	crashes int       // the node's count of crashes before the first question
	answers int
	asking  bool   // the load still waits for the first answer, and goes back itself
	crashed string // what the crash was, when asking
}

// watchNewBuild notes that ml just loaded on node id. fresh is the build this load brought, or nil: then the watch of an
// earlier load goes on when the node still has that build.
func (c *Controller) watchNewBuild(id string, ml ModelLoad, fresh *freshBuild) *buildWatch {
	c.mu.Lock()
	defer c.mu.Unlock()
	w := c.peekLiveLocked(id).newBuild
	switch n := c.nodes[id]; {
	case fresh != nil && !ml.pooled():
		w = &buildWatch{freshBuild: *fresh, asking: true}
	case w == nil:
		return nil
	case ml.pooled() || n == nil || n.Hello == nil || n.Hello.Runtime == nil || n.Hello.Runtime.Build != w.build:
		c.peekLiveLocked(id).newBuild = nil
		return nil
	}
	w.ml = ml
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		w.crashes = hb.ServerCrashes
	}
	c.liveLocked(id).newBuild = w
	return w
}

// firstAnswer asks a model that just loaded on a new build one short question. It returns what the crash was when the
// model server ended over it, or "". Any other failure says nothing about the build.
func (c *Controller) firstAnswer(ctx context.Context, id string, w *buildWatch) string {
	c.askNewBuild(ctx, id, w)
	c.mu.Lock()
	defer c.mu.Unlock()
	w.asking = false
	return w.crashed // also when it was somebody else's question that ended it meanwhile
}

func (c *Controller) askNewBuild(ctx context.Context, id string, w *buildWatch) {
	c.mu.Lock()
	hb := c.peekLiveLocked(id).hb
	ready := hb != nil && hb.InferenceRdy && hb.LoadedModel == w.ml.Name && hb.Engine == "" && !isAuxName(w.ml.Name) // the node reports this before it says that the load is done
	c.mu.Unlock()
	if !ready {
		return
	}
	ask, cancel := context.WithTimeout(ctx, rolloutCallWait)
	defer cancel()
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "Reply with the single word OK."}}, Params: InferenceParams{MaxTokens: 16}}
	_, err := c.runInferenceJob(ask, id, spec, "llama.cpp first answer", rolloutCallWait)
	if err == nil {
		return
	}
	// The node says in its next reports whether its server crashed.
	for failed := time.Now(); ctx.Err() == nil && time.Since(failed) < newBuildSettle; time.Sleep(100 * time.Millisecond) {
		c.mu.Lock()
		crashed, hb := w.crashed, c.peekLiveLocked(id).hb
		c.mu.Unlock()
		if crashed != "" {
			return
		}
		if hb != nil && hb.recv.Sub(failed) > time.Second {
			break // a report from after the failure, and no crash in it
		}
	}
	log.Printf("%s: the first question on llama.cpp %s was not answered (%v), but the model server did not crash", c.nodeLabel(id), w.build, explainErr(err))
}

// newBuildAnswered counts a good answer of node id.
func (c *Controller) newBuildAnswered(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if w := c.peekLiveLocked(id).newBuild; w != nil {
		if w.answers++; w.answers >= newBuildAnswers {
			c.peekLiveLocked(id).newBuild = nil
		}
	}
}

// noteNewBuildLocked looks in a node's report for a crash of the model server on a build that is still watched, and
// takes the node back to the build before it. c.mu must be held.
func (c *Controller) noteNewBuildLocked(id string, hb *Heartbeat) {
	w, n := c.peekLiveLocked(id).newBuild, c.nodes[id]
	if w == nil || n == nil {
		return
	}
	if hb.ServerCrashes <= w.crashes {
		w.crashes = hb.ServerCrashes // lower after a restart of Outpost there
		return
	}
	w.crashes = hb.ServerCrashes
	if !strings.HasPrefix(hb.LastCrash, w.ml.Name+": ") || crashOfNoRoom(hb.LastCrash) {
		return // another program, or no room: not the build
	}
	if w.asking {
		w.crashed = hb.LastCrash
		return
	}
	if p := c.pipelines[id]; p != nil && p.release {
		return // files are being copied to it, which can take hours: the next crash after that counts
	}
	c.peekLiveLocked(id).newBuild = nil
	if c.pipelines[id] != nil || n.LoadPrefs == nil || n.LoadPrefs.Name != w.ml.Name || len(n.Pool) > 0 ||
		n.Hello == nil || n.Hello.Runtime == nil || n.Hello.Runtime.Build != w.build {
		return // something else is being set up there, or it was unloaded
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPipeline(cancel)
	c.pipelines[id] = p
	go func() {
		defer c.endPipeline(id, p)
		if c.rollBackRuntime(ctx, id, w.ml, &w.freshBuild, hb.LastCrash, true) || ctx.Err() != nil {
			return
		}
		if err := c.loadAgain(ctx, id, w.ml); err != nil && ctx.Err() == nil {
			c.setNodeOp(id, OpStatus{Op: "model.load", Target: w.ml.Name, State: "failed", Error: explainErr(err)})
		}
	}()
}

// crashOfNoRoom says whether the node's words for a crash tell of memory that ran out: the machine's, or the GPU's in
// the words of llama.cpp and the drivers. Only Linux says when its system killed a program for memory, so a bare kill counts.
func crashOfNoRoom(crash string) bool {
	crash = strings.ToLower(crash)
	for _, s := range []string{noRAMText, "signal: killed", "out of memory", "outofdevicememory", "outofhostmemory", "out_of_memory", "bad_alloc", "insufficient memory",
		"memory allocation", "failed to allocate", "unable to allocate", "cannot allocate"} {
		if strings.Contains(crash, strings.ToLower(s)) {
			return true
		}
	}
	return false
}

// loadAgain sends a model to its node once more, after a change of llama.cpp there, and waits for it.
func (c *Controller) loadAgain(ctx context.Context, id string, ml ModelLoad) error {
	nc, err := c.nodeConnSoon(ctx, id)
	if err != nil {
		return err
	}
	c.setNodeOp(id, OpStatus{Op: "model.load", Target: ml.Name, State: "loading"})
	c.loanSent(id)
	if err := nc.send("model.load", ml); err != nil {
		return err
	}
	return c.waitNodeOp(ctx, id, "model.load", ml.Name, c.loadWait(ml))
}
