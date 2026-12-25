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

// poolMateWait is how long the end of a rollout waits for a pool with a node that is offline: without it nothing loads.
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

// poolSettledLocked says whether the pool that this node is the main node of answers, and nothing is about to stop it: no
// member is away or about to restart, and the model does not have to be loaded again. A node without a pool is settled.
func (c *Controller) poolSettledLocked(main string) bool {
	n := c.nodes[main]
	if n == nil || len(n.Pool) == 0 || !c.poolingOnLocked() {
		return true
	}
	return !n.PoolDue && !c.poolAwayLocked(main) && !slices.ContainsFunc(n.Pool, c.updatingLocked) && c.servesNowLocked(main) != ""
}

// poolAwayLocked says whether a node of this pool is offline.
func (c *Controller) poolAwayLocked(main string) bool {
	off := func(id string) bool { return c.peekLiveLocked(id).conn == nil }
	return off(main) || slices.ContainsFunc(c.nodes[main].Pool, off)
}

// modelLater takes the model check off the first nodes that are the main node of a pool with more nodes to update: loading
// the pooled model before those restart would be for nothing. It returns them; restOfPools does that check.
func (c *Controller) modelLater(run *rolloutRun, infos []canaryInfo, queue []string) (later []canaryInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	mains, due := c.poolMainsLocked(), map[string]bool{}
	for _, id := range queue {
		due[mains[id]] = true
	}
	for i, in := range infos {
		if in.hadModel && mains[in.id] == in.id && due[in.id] {
			infos[i].hadModel = false
			in.exec = false
			later = append(later, in)
		}
	}
	return later
}

// restOfPools updates the nodes of queue whose pool lost a first node, before anything else goes on. later are first nodes
// whose model is checked now. It returns the nodes that still wait, and why the rollout must stop, or "".
func (c *Controller) restOfPools(run *rolloutRun, queue []string, later []canaryInfo, waiting int) (rest []string, stopped string) {
	var mates []string
	c.mu.Lock()
	mains := c.poolMainsLocked()
	c.mu.Unlock()
	for _, id := range queue {
		if m := mains[id]; m != "" && run.touched[m] {
			mates = append(mates, id)
		} else {
			rest = append(rest, id)
		}
	}
	if len(mates) == 0 {
		return queue, ""
	}
	if v, held := c.putOnHold(run); held {
		return queue, fmt.Sprintf(wentBack, v)
	}
	infos, busy, replaced := c.startWave(run, mates)
	rest = append(rest, busy...) // they get another chance in the waves
	sort.Strings(rest)
	for i, in := range infos {
		infos[i].hadModel = in.hadModel || run.pools[in.id] // without its helper it may report no model any more
	}
	run.passed -= len(later) // counted again after this check
	infos = append(infos, later...)
	if len(infos) > 0 {
		c.setWave("rolling", infos, len(rest)+waiting, fmt.Sprintf("Updated %d of %d; updating the rest of a pool: %s", run.passed, run.total, someNames(infos)))
		stopped = c.judge(run, infos, c.followNodes(infos), false)
	}
	if stopped == "" && replaced {
		stopped = stoppedReplaced
	}
	return rest, stopped
}

// holdBusyPools takes the pools with a busy node out of a wave: their other nodes would stop the model now, and the busy one
// once more later.
func (c *Controller) holdBusyPools(wave []string) (ready, held []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	mains, busy := c.poolMainsLocked(), map[string]bool{}
	for _, id := range wave {
		if m := mains[id]; m != "" && c.runningLocked(id) > 0 {
			busy[m] = true
		}
	}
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
	waits := map[string]time.Duration{}
	for id := range run.pools {
		waits[id] = c.reloadWait(id)
	}
	for ; ; time.Sleep(rolloutPoll) {
		var names []string
		notLoaded = nil
		c.mu.Lock()
		for id := range run.pools {
			if !run.touched[id] || !c.poolComingBackLocked(id) {
				continue
			}
			wait := waits[id]
			if c.poolAwayLocked(id) {
				wait = poolMateWait
			}
			name := displayName(c.nodes[id])
			notLoaded = append(notLoaded, name)
			if time.Since(start) < wait {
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

// poolComingBackLocked says whether this pool's model is to be loaded again and is not ready yet. A pool that was taken
// apart or unloaded meanwhile, or whose main node is paused or makes room for a game, is not waited for.
func (c *Controller) poolComingBackLocked(main string) bool {
	n, hb := c.nodes[main], c.peekLiveLocked(main).hb
	if n == nil || len(n.Pool) == 0 || n.LoadPrefs == nil || hb != nil && (hb.Paused || hb.GPUYielding) {
		return false
	}
	return !c.poolSettledLocked(main)
}
