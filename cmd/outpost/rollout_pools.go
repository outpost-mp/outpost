package main

// Pools in a rollout: any node of a pool that restarts stops the pooled model, and loading it again takes minutes. So the
// nodes of a pool restart in one go, and the rollout waits for the model before it ends.

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// poolMateWait is how long a rollout waits for a pool with a node that stays offline (without it nothing loads), and for a
// job on a node whose pool is stopped already.
var poolMateWait = 2 * time.Minute

// poolMainsLocked gives the main node of each node that is in a pool, a main node included.
func (c *Controller) poolMainsLocked() map[string]string {
	if !c.poolingOnLocked() {
		return map[string]string{}
	}
	mains := c.lendersLocked()
	for id, n := range c.nodes {
		if len(n.Pool) > 0 {
			mains[id] = id
		}
	}
	return mains
}

// poolsThatWorkAgainLocked takes the pools that answer by now off the failing ones: from here on the new version is judged
// by them, too.
func (c *Controller) poolsThatWorkAgainLocked(run *rolloutRun) {
	for id := range run.failing {
		if c.servesNowLocked(id) != "" && !c.poolRestsLocked(id) {
			delete(run.failing, id)
			run.pools[id] = true
		}
	}
}

// poolSettledLocked says whether the pool that this node is the main node of answers, and nothing is about to stop it: no
// member is away or about to restart, and the model does not have to be loaded again. A node without a pool is settled, and
// so is one where another model answers in the place of a pool that failed.
func (c *Controller) poolSettledLocked(main string) bool {
	n := c.nodes[main]
	if n == nil || len(n.Pool) == 0 || !c.poolingOnLocked() {
		return true
	}
	if c.poolRestsLocked(main) {
		return c.servesNowLocked(main) != ""
	}
	return !n.PoolDue && !c.poolAwayLocked(main) && !slices.ContainsFunc(n.Pool, c.updatingLocked) && c.servesNowLocked(main) != ""
}

// poolAwayLocked says whether a node of this pool is offline.
func (c *Controller) poolAwayLocked(main string) bool {
	off := func(id string) bool { return c.peekLiveLocked(id).conn == nil }
	return off(main) || slices.ContainsFunc(c.nodes[main].Pool, off)
}

// poolCurrentLocked says whether every node of this pool is online, on the version this rollout brings to its system.
func (c *Controller) poolCurrentLocked(run *rolloutRun, main string) bool {
	if c.nodes[main] == nil || c.poolAwayLocked(main) {
		return false
	}
	for _, id := range append([]string{main}, c.nodes[main].Pool...) {
		n := c.nodes[id]
		if n == nil || n.Hello == nil {
			return false
		}
		if v := run.version[platformKey(n.Hello.OS, n.Hello.Arch)]; v != "" && !n.Hello.Container && compareVersions(n.Hello.AgentVersion, v) < 0 {
			return false
		}
	}
	return true
}

// firstStep follows first nodes until they passed. When one of them stopped a pool, the nodes of that pool in queue follow
// as soon as it and the first nodes of their systems passed. They do not wait for the first nodes of other systems: one
// that loads a big model would leave the pool time to load, only to be stopped again. The pooled model is checked after
// that. firstStep returns the nodes that still wait, and what went wrong, or "".
func (c *Controller) firstStep(run *rolloutRun, first []canaryInfo, queue []string, waiting int) (rest []string, stopped string) {
	c.mu.Lock()
	mains := c.poolMainsLocked()
	c.mu.Unlock()
	var mates []string
	due, needed := map[string]bool{}, map[string]bool{} // pools with nodes to update, and the systems of those nodes
	for _, id := range queue {
		if m := mains[id]; m != "" && run.touched[m] {
			mates = append(mates, id)
			due[m] = true
			needed[run.systemOf(id)] = true
		} else {
			rest = append(rest, id)
		}
	}
	if len(mates) == 0 {
		return queue, c.judge(run, first, c.followNodes(first), true)
	}

	var now, later, others []canaryInfo // later: main nodes whose model is checked once the rest of the pool is back
	for _, in := range first {
		m := mains[in.id]
		switch {
		case !due[m] && !needed[in.platform]:
			others = append(others, in)
			continue
		case due[m] && m == in.id && in.hadModel:
			again := in
			again.passed, again.exec = true, false
			later = append(later, again)
			in.hadModel = false
		}
		now = append(now, in)
	}
	othersDone := make(chan []followed, 1)
	go func() { othersDone <- c.followNodes(others) }()
	end := func(rest []string, problem string) ([]string, string) {
		if more := c.judge(run, others, <-othersDone, true); more != "" {
			problem = strings.TrimSpace(problem + " " + more)
		}
		return rest, problem
	}

	if problem := c.judge(run, now, c.followNodes(now), true); problem != "" {
		return end(queue, problem)
	}
	if v, held := c.putOnHold(run); held {
		return end(queue, fmt.Sprintf(wentBack, v))
	}
	step, busy, replaced := c.startWave(run, mates)
	for start := time.Now(); len(busy) > 0 && !replaced && time.Since(start) < poolMateWait; { // a short job: the pool is stopped already, so wait for it
		time.Sleep(rolloutPoll)
		var more []canaryInfo
		more, busy, replaced = c.startWave(run, busy)
		step = append(step, more...)
	}
	rest = append(rest, busy...) // they get another chance in the waves
	sort.Strings(rest)
	for i, in := range step {
		step[i].hadModel = in.hadModel || run.pools[in.id] // without its helper it may report no model any more
	}
	step = append(step, later...)
	problem := ""
	if len(step) > 0 {
		c.setWave("rolling", append(step[:len(step):len(step)], others...), len(rest)+waiting,
			fmt.Sprintf("Updated %d of %d; updating the rest of a pool: %s", run.passed, run.total, someNames(step)))
		results := c.followNodes(step)
		c.mu.Lock()
		for i, in := range step {
			// The first try of the new version with this pool: a model that does not load then counts as with a first node.
			// So does the model that answered there in the place of a pool that had failed.
			step[i].strict = (run.pools[in.id] || run.failing[in.id] && in.hadModel) && c.poolCurrentLocked(run, in.id)
		}
		c.mu.Unlock()
		problem = c.judge(run, step, results, false)
	}
	if problem == "" && replaced {
		problem = stoppedReplaced
	}
	if len(others) > 0 {
		c.setWave("canary", others, len(rest)+waiting, "Updating "+strings.Join(namesOf(others), ", ")+" first")
	}
	return end(rest, problem)
}

// systemOf is the system that a node was sorted under when the rollout began.
func (run *rolloutRun) systemOf(id string) string {
	for k, g := range run.groups {
		if slices.Contains(g, id) {
			return k
		}
	}
	return ""
}

// busyPoolsLocked gives the main nodes of the pools in which a node has running jobs.
func (c *Controller) busyPoolsLocked(mains map[string]string) map[string]bool {
	running, busy := c.runningByNodeLocked(), map[string]bool{}
	for id, m := range mains {
		if running[id] > 0 {
			busy[m] = true
		}
	}
	return busy
}

// holdBusyPools takes the pools with a busy node out of a wave: their other nodes would stop the model, and the busy one
// once more later.
func (c *Controller) holdBusyPools(wave []string) (ready, held []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	mains := c.poolMainsLocked()
	busy := c.busyPoolsLocked(mains)
	for _, id := range wave {
		if busy[mains[id]] {
			held = append(held, id)
		} else {
			ready = append(ready, id)
		}
	}
	return ready, held
}

// waitPools waits until the pooled models that this rollout stopped are loaded again. The controller restarts after the
// rollout, and a pool that is being set up then has to start over. It returns the main nodes whose model did not come back
// in the time a load may take.
func (c *Controller) waitPools(run *rolloutRun) (notLoaded []string) {
	start, said := time.Now(), ""
	waits, away := map[string]time.Duration{}, map[string]time.Time{}
	for id := range run.pools {
		if !run.gaveUp[id] { // else its check waited that long already
			waits[id] = c.reloadWait(id)
		}
	}
	for ; ; time.Sleep(rolloutPoll) {
		var names []string
		notLoaded = nil
		c.mu.Lock()
		for id := range run.pools {
			if !run.touched[id] || !c.poolComingBackLocked(id) {
				continue
			}
			if !c.poolAwayLocked(id) {
				delete(away, id)
			} else if away[id].IsZero() {
				away[id] = time.Now()
			}
			gone := !away[id].IsZero() && time.Since(away[id]) >= poolMateWait
			name := displayName(c.nodes[id])
			notLoaded = append(notLoaded, name)
			if !gone && time.Since(start) < waits[id] {
				names = append(names, name)
			}
		}
		c.mu.Unlock()
		if len(names) == 0 {
			sort.Strings(notLoaded)
			return notLoaded
		}
		sort.Strings(names)
		if text := fmt.Sprintf("Updated %d of %d; waiting for the pooled model on %s to be loaded again", run.passed, run.total, strings.Join(names, ", ")); text != said {
			said = text
			c.setWave("rolling", nil, 0, text)
		}
	}
}

// poolsUnchecked names the main nodes of pools that failed before this rollout restarted one of their nodes and are still
// not loaded. Their nodes count as updated, but no pooled model was tried on the new version.
func (c *Controller) poolsUnchecked(run *rolloutRun) (names []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for id := range run.failing {
		if n := c.nodes[id]; run.touched[id] && n != nil && len(n.Pool) > 0 && (c.poolRestsLocked(id) || !c.poolSettledLocked(id)) {
			names = append(names, displayName(n))
		}
	}
	sort.Strings(names)
	return names
}

// poolComingBackLocked says whether this pool's model is to be loaded again and is not ready yet. A pool that was taken
// apart or unloaded meanwhile, or whose main node is paused or makes room for a game, is not waited for.
func (c *Controller) poolComingBackLocked(main string) bool {
	n, hb := c.nodes[main], c.peekLiveLocked(main).hb
	if n == nil || len(n.Pool) == 0 || n.LoadPrefs == nil || hb != nil && (hb.Paused || hb.GPUYielding) {
		return false
	}
	return !c.poolSettledLocked(main)
}
