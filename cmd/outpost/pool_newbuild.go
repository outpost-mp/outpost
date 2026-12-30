package main

// Which llama.cpp build a pool runs, when a newer one is out (poolBuild says which). A build that works on one node
// can still fail in a pool, and all pools moved to it at their next load. So each pool remembers the last build it
// passed its test on (NodeRec.PoolBuild), and:
//   - one pool tries a newer build; while it does, the others load on the build they know;
//   - when it fails there and works on the build before it, the pool stays on that one, and so do the others, for
//     poolFailedFor;
//   - once a pool has passed on it, the others follow at their next load.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"strings"
	"time"
)

const (
	poolFailedFor = 7 * 24 * time.Hour // how long a build that failed in a pool is not used for pools
	poolBackEvery = time.Hour          // after a pool failed on both builds, it goes back at most this often: the pool keeper tries again every 90 seconds
)

// poolFail is a build that a pool could not use, while the build before it worked.
type poolFail struct {
	Why string    `json:"why"`
	At  time.Time `json:"at"`
}

// poolTry is the pool that loads on a build no pool has passed on yet. Guarded by c.mu.
type poolTry struct{ main, build string }

// poolRun is what one pooled load tells its caller about the build (loadPipeline).
type poolRun struct {
	force string    // load on this build, whatever is out
	need  llamaNeed // what the model asks of the build (model_needs.go)
	build string    // what it loaded on; "" when it did not get that far
	good  string    // the build to try when that one fails; "" when there is none
	once  bool      // with force: for this load only, the pool goes on knowing the other build
	kept  bool      // it stayed on the build it knew, and good is the newer one that failed in a pool before
	done  func()    // ends the note that this pool tries a build first; nil when there is none
	stage string    // how far it got: "" (nothing sent yet), "install", "helpers", "files", "load"
}

func (c *Controller) poolFailed(build string) string {
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	f, ok := c.settledLockedLoad().PoolFailed[build]
	if age := time.Since(f.At); !ok || age > poolFailedFor || age < -clockFuture {
		return ""
	}
	return f.Why
}

func (c *Controller) setPoolFailed(build, why string) {
	rc := c.rtCache
	rc.stMu.Lock()
	defer rc.stMu.Unlock()
	st := c.settledLockedLoad()
	if st.PoolFailed == nil || len(st.PoolFailed) >= 20 {
		st.PoolFailed = map[string]poolFail{}
	}
	st.PoolFailed[build] = poolFail{why, time.Now()}
	c.settledSaveLocked()
}

// poolBuildNow is the build the pool of main loads on now, when build is the one it should have (poolBuild). It notes a
// first try of build; pr.done ends that and must be called when the outcome is noted.
func (c *Controller) poolBuildNow(ctx context.Context, main string, members []string, build string, pr *poolRun) string {
	if build == "" || c.llamaPin() == build {
		return build // the owner holds the nodes to it: no other build is put in its place
	}
	failed := c.poolFailed(build)
	var variants, others []string
	own, passed := "", false
	noCUDA := map[string]bool{}
	for _, m := range members {
		noCUDA[m] = c.cudaBlocked(m)
	}
	c.mu.Lock()
	shared := c.sharedBuildLocked(members)
	for id, n := range c.nodes {
		if n == nil {
			continue
		}
		switch {
		case id == main:
			own = n.PoolBuild
		case n.PoolBuild != "" && n.PoolBuild != build && !slices.Contains(others, n.PoolBuild):
			others = append(others, n.PoolBuild)
		}
		passed = passed || n.PoolBuild == build
		if slices.Contains(members, id) && n.Hello != nil {
			h := *n.Hello
			h.CUDABlocked = noCUDA[id]
			if v, _ := nodeVariant(&h); v != "" && !slices.Contains(variants, v) {
				variants = append(variants, v)
			}
		}
	}
	c.mu.Unlock()
	good := firstNonEmpty(own, shared)
	if own == "" && good == build && failed != "" {
		good = highestBuild(others) // its nodes came to the build that failed one by one: what another pool worked on
	}
	if good == "" || good == build {
		return build
	}
	if good != shared { // a member has another build: is there a file of this one for all?
		rels, _ := c.latestReleases(ctx, false)
		if len(variants) == 0 || !c.releaseHasAll(ctx, rels, variants, good, false) {
			return build
		}
	}
	if have, ok := llamaNumber(good); ok && have < pr.need.top() {
		switch {
		case have < pr.need.load:
			return build // the model cannot load on the older one: there is nothing to go back to
		case failed == "":
			if n, known := llamaNumber(build); !known || n >= pr.need.pictures {
				pr.good = good // pictures need build; when it fails here, the model loads without them
				return build
			}
		}
	}
	if own == "" && good == shared {
		c.notePoolBuild(main, good) // before the nodes change builds: a try without a verdict must not lose it
	}
	if failed != "" {
		log.Printf("the pool of %s stays on llama.cpp %s: %s failed in a pool (%s)", c.nodeLabel(main), good, build, failed)
		pr.good, pr.kept = build, true // a model that needs the newer build still gets it
		return good
	}
	pr.good = good
	if passed {
		return build
	}
	label := c.nodeLabel(main)
	c.mu.Lock()
	defer c.mu.Unlock()
	if t := c.poolTry; t.main != "" && t.main != main {
		if t.build == build {
			log.Printf("the pool of %s stays on llama.cpp %s while another pool tries %s", label, good, build)
			pr.good = ""
			return good
		}
		return build // one try is noted at a time
	}
	c.poolTry = poolTry{main, build}
	pr.done = func() {
		c.mu.Lock()
		if c.poolTry == (poolTry{main, build}) {
			c.poolTry = poolTry{}
		}
		c.mu.Unlock()
	}
	return build
}

// notePoolBuild remembers that the pool of main passed its test on build.
func (c *Controller) notePoolBuild(main, build string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[main]; n != nil && build != "" && n.PoolBuild != build {
		n.PoolBuild = build
		c.saveNodesSoonLocked()
	}
}

// poolBuildFault says whether a failed pooled load may be the fault of its llama.cpp build, and sure whether the build is
// to blame when the other one works. A helper that was lost, or was never used, may have crashed on the build or just dropped out.
func poolBuildFault(stage string, err error) (may, sure bool) {
	absent := strings.Contains(err.Error(), helperAbsent) // then memory ran out for that, if it did
	lost := absent || strings.Contains(err.Error(), helperLost)
	may = stage == "load" && (absent || !crashOfNoRoom(err.Error())) && (lost || loadBuildFault(err) || strings.Contains(err.Error(), poolTestFailed))
	return may, may && !lost
}

// poolGoesBack loads a pooled model that failed on a newer build once more, on the build the pool worked on before.
// It returns nil when that worked, else the first error: then the build was not the cause.
func (c *Controller) poolGoesBack(ctx context.Context, id string, ml ModelLoad, pr *poolRun, first error) error {
	fault, sure := poolBuildFault(pr.stage, first)
	if pr.good == "" || pr.build == "" || pr.good == pr.build || ctx.Err() != nil || errors.Is(first, errNodeAway) ||
		(!fault && pr.stage != "install" && pr.stage != "helpers") {
		return first
	}
	c.mu.Lock()
	n := c.nodes[id]
	ok := n != nil && len(n.Pool) > 0 && poolNow().Sub(c.peekLiveLocked(id).poolBack) > poolBackEvery &&
		c.peekLiveLocked(id).poolStale.IsZero() // a member came back meanwhile: the pool keeper loads it again anyway
	if ok {
		for _, m := range append([]string{id}, n.Pool...) {
			ok = ok && c.peekLiveLocked(m).conn != nil // a pool that lost a member says nothing about the build
		}
	}
	c.mu.Unlock()
	if !ok {
		return first
	}
	label := c.nodeLabel(id)
	if pr.stage != "install" {
		c.waitHelloBuild(ctx, id, pr.build)
	}
	log.Printf("the pool of %s could not load %s on llama.cpp %s (%v); trying %s", label, ml.Name, pr.build, explainErr(first), pr.good)
	if err := c.loadPipelineOn(ctx, id, ml, &poolRun{force: pr.good, once: pr.kept}); err != nil {
		if ctx.Err() == nil {
			log.Printf("the pool of %s did not load %s on llama.cpp %s either: %v", label, ml.Name, pr.good, explainErr(err))
			c.mu.Lock()
			c.liveLocked(id).poolBack = poolNow()
			c.mu.Unlock()
		}
		return first
	}
	if !sure || pr.kept {
		return nil // it is tried again at the next load, or it was the older build that did not suit the model
	}
	c.setPoolFailed(pr.build, fmt.Sprintf("on the pool of %s: %v", label, first))
	go c.deliverNotification("update_failed", "llama.cpp went back to "+pr.good+" for pooled models",
		fmt.Sprintf("The pool of %s could not run %s on llama.cpp %s, so its nodes went back to %s. Pools that have not passed on the newer build do not use it for a week.", label, ml.Name, pr.build, pr.good), "")
	return nil
}

// waitHelloBuild waits until node id says that it runs build, which it reported as installed: a node sends that a moment
// later, and until then an install of the build before it would be skipped as already there.
func (c *Controller) waitHelloBuild(ctx context.Context, id, build string) {
	for end := time.Now().Add(5 * time.Second); time.Now().Before(end) && ctx.Err() == nil; time.Sleep(50 * time.Millisecond) {
		c.mu.Lock()
		n := c.nodes[id]
		there := n != nil && n.Hello != nil && n.Hello.Runtime != nil && n.Hello.Runtime.Build == build
		c.mu.Unlock()
		if there {
			return
		}
	}
}
