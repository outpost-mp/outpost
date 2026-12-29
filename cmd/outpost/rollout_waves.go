package main

// Waves: how a rollout (rollout.go) goes on after its first nodes. They used to be followed by all the others at once, so
// every copy of a model could be away together, and a build that fails only on some machines reached all of them.
//
//   - A wave is twice as big as the one before, and at most a third of the nodes being updated (at least 2). Three nodes
//     take two steps, ten take four, five hundred about ten.
//   - A wave is over when each of its nodes is back on the new version and passed the check a first node gets. One that
//     fails is rolled back, the version is held and the nodes still waiting are left alone.
//   - A node that serves a model waits while the only other copies are on nodes that this rollout has restarted. A model
//     with a single copy still pauses.
//   - The nodes of a pool go together: any one of them stops the pooled model, so one stop is enough. A pool node goes
//     first only when no other node of its system can, and the rest of its pool follows as soon as it passed. The
//     rollout ends when the pooled models are loaded again, because the controller restarts next.

import (
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"
)

// waveSize is how many nodes the next wave may have after one of prev, in an update of total nodes.
func waveSize(prev, total int) int {
	return min(2*max(prev, 1), max(2, (total+2)/3))
}

// rolloutRun is what a rollout remembers between its waves. Only its own goroutine uses it once it runs.
type rolloutRun struct {
	groups  map[string][]string // system -> nodes, best first node first
	waiting []string            // systems whose first node must wait for another copy of its model
	total   int
	serves  map[string]string // node -> the model it served when the rollout began (a pool counts as its main node)
	touched map[string]bool   // nodes (a pool: its main node) that this rollout restarted
	pools   map[string]bool   // main nodes of the pools that had their model loaded, or loading, when it began
	failing map[string]bool   // main nodes of pools that already failed to load before it began, also with another model in their place: that says nothing about the new version
	gaveUp  map[string]bool   // main nodes of pools whose model did not load in the time it may take
	tested  map[string]string // system -> SHA-256 of the build its first node passed with
	version map[string]string // system -> version of that build
	passed  int
	left    []string // nodes that were not updated, with the reason
}

// modelCopies counts, per model, the copies that answer now and those this rollout has taken away for the moment. It is
// built once per wave: counting for each node would go over all nodes for each of them, with c.mu held.
type modelCopies struct {
	run     *rolloutRun
	lenders map[string]string // helper -> main node of its pool
	model   map[string]string // node -> model it serves now
	ready   map[string]int
	away    map[string]int
}

// servesNowLocked is the model that calls can reach on this node now, or "".
func (c *Controller) servesNowLocked(id string) string {
	hb, stale := c.peekLiveLocked(id).hb, c.peekLiveLocked(id).poolStale
	if c.peekLiveLocked(id).conn == nil || hb == nil || hb.Paused || !hb.InferenceRdy {
		return ""
	}
	if c.updatingLocked(id) || c.settingUpLocked(id) {
		return "" // about to restart, or its model is being replaced
	}
	if n := c.nodes[id]; n != nil && len(n.Pool) > 0 && !stale.IsZero() && c.poolingOnLocked() && !c.poolRestsLocked(id) {
		return "" // its pool is about to be set up again
	}
	return hb.LoadedModel
}

// updatingLocked says whether the node was sent an update and has not restarted into it yet.
func (c *Controller) updatingLocked(id string) bool {
	u := c.peekLiveLocked(id).update
	return u != nil && slices.Contains([]string{"sent", "downloading", "installing", "restarting"}, u.State) && time.Since(u.Updated) < 10*time.Minute
}

// settingUpLocked says whether the controller is loading a model on the node.
func (c *Controller) settingUpLocked(id string) bool {
	p := c.pipelines[id]
	return p != nil && !p.release
}

func (c *Controller) modelCopiesLocked(run *rolloutRun) *modelCopies {
	mc := &modelCopies{run: run, lenders: map[string]string{}, model: map[string]string{}, ready: map[string]int{}, away: map[string]int{}}
	if c.poolingOnLocked() {
		mc.lenders = c.lendersLocked()
	}
	for id := range c.nodes {
		if m := c.servesNowLocked(id); m != "" {
			mc.model[id] = m
			mc.ready[m]++
		} else if m := run.serves[id]; m != "" && run.touched[id] {
			mc.away[m]++
		}
	}
	return mc
}

// main is the node whose model stops when id restarts: the main node of the pool it lends to, or itself.
func (mc *modelCopies) main(id string) string {
	if m := mc.lenders[id]; m != "" {
		return m
	}
	return id
}

// lastCopy is the model nobody would serve if id restarted now although another copy is only away for its own restart.
func (mc *modelCopies) lastCopy(id string) string {
	m := mc.model[mc.main(id)]
	if m != "" && mc.ready[m] == 1 && mc.away[m] > 0 {
		return m
	}
	return ""
}

// take counts id as away. The update has not started yet: a node that then refuses it is counted afresh in the next wave.
func (mc *modelCopies) take(id string) {
	main := mc.main(id)
	if m := mc.model[main]; m != "" {
		mc.ready[m]--
		mc.away[m]++
		delete(mc.model, main)
	}
}

// nextWaveLocked picks up to size nodes of queue. When it picks none, why says which model each of them waits for.
func (c *Controller) nextWaveLocked(run *rolloutRun, queue []string, size int) (wave, rest []string, why map[string]string) {
	mc := c.modelCopiesLocked(run)
	pool := map[string][]string{} // main node -> the nodes of its pool in the queue
	for _, id := range queue {
		pool[mc.main(id)] = append(pool[mc.main(id)], id)
	}
	why = map[string]string{}
	in := map[string]bool{}
	for _, id := range queue {
		if in[id] || len(wave) >= size {
			continue
		}
		if m := mc.lastCopy(id); m != "" {
			why[id] = m
			continue
		}
		mc.take(id)
		for _, member := range pool[mc.main(id)] {
			in[member] = true
			wave = append(wave, member)
		}
	}
	for _, id := range queue {
		if !in[id] {
			rest = append(rest, id)
		}
	}
	return wave, rest, why
}

// waitWave is nextWaveLocked that waits for restarted nodes to have their models loaded again. After copiesBackWait
// it gives up and returns no wave.
func (c *Controller) waitWave(run *rolloutRun, queue []string, size int) (wave, rest []string, why map[string]string) {
	for start, said := time.Now(), false; ; time.Sleep(rolloutPoll) {
		c.mu.Lock()
		wave, rest, why = c.nextWaveLocked(run, queue, size)
		c.mu.Unlock()
		if len(wave) > 0 || time.Since(start) > c.copiesBackWait(run) {
			return wave, rest, why
		}
		if !said {
			said = true
			c.setRollout("rolling", fmt.Sprintf("Updated %d of %d; waiting for %s to be loaded again before its last copy restarts", run.passed, run.total, why[queue[0]]))
		}
	}
}

// copiesBackWait is how long the slowest of the models that this rollout stopped, and that are not back, may take to be loaded again.
func (c *Controller) copiesBackWait(run *rolloutRun) time.Duration {
	most := rolloutModelWait
	for id := range run.touched {
		c.mu.Lock()
		away := run.serves[id] != "" && c.servesNowLocked(id) == ""
		c.mu.Unlock()
		if away {
			most = max(most, c.reloadWait(id))
		}
	}
	return most
}

// startWave sends the update to the nodes of a wave and returns those that took it, and those that were busy.
func (c *Controller) startWave(run *rolloutRun, wave []string) (infos []canaryInfo, busy []string, replaced bool) {
	c.mu.Lock()
	c.poolsThatWorkAgainLocked(run) // before any node of the wave restarts
	c.mu.Unlock()
	for _, id := range wave {
		c.mu.Lock()
		info := c.canaryInfoLocked(id)
		info.hadModel = info.hadModel && (!run.failing[id] || c.poolRestsLocked(id))
		main := id
		if c.poolingOnLocked() {
			if m := c.lendingToLocked(id); m != "" {
				main = m
			}
		}
		n, version := c.nodes[id], run.version[info.platform]
		already := version != "" && n != nil && n.Hello != nil && compareVersions(n.Hello.AgentVersion, version) >= 0
		c.mu.Unlock()
		if already { // somebody updated it by hand meanwhile
			run.passed++
			continue
		}
		info.sum, info.version = run.tested[info.platform], version
		if version == "" { // it came back as another system: nothing tried a build for that one
			run.left = append(run.left, info.name+" (no node of its system tried the version)")
			continue
		}
		switch err := c.startNodeUpdateTo(id, info.sum); {
		case err == nil:
			run.touched[main] = true
			delete(run.gaveUp, main)
			infos = append(infos, info)
		case errors.Is(err, errNodeBusy):
			busy = append(busy, id)
		default:
			replaced = replaced || errors.Is(err, errReplaced)
			run.left = append(run.left, info.name+" ("+err.Error()+")")
		}
	}
	return infos, busy, replaced
}

// putOnHold says whether a node left the version being rolled out since the rollout began: a person rolled it back, or it
// could not connect on that version and went back by itself.
func (c *Controller) putOnHold(run *rolloutRun) (string, bool) {
	c.mu.Lock()
	back := c.rollout.wentBack
	c.mu.Unlock()
	for _, v := range run.version {
		if back != "" && compareVersions(v, back) <= 0 {
			return v, true
		}
	}
	return "", false
}

const (
	stoppedReplaced = "A newer release replaced the tested one."
	wentBack        = "A node went back from v%s while the others were being updated."
)

// runWaves updates queue wave by wave after first nodes passed. It returns "" or why it stopped, and the nodes it did
// not get to.
func (c *Controller) runWaves(run *rolloutRun, queue []string, size int) (stopped string, untouched int) {
	var busy []string
	var until time.Time // when the busy nodes get their last chance
	for last := false; ; {
		if len(queue) == 0 {
			if last || len(busy) == 0 {
				return "", 0
			}
			if until.IsZero() {
				until = time.Now().Add(rolloutBusyWait)
			}
			queue, busy, last = c.waitBusy(run, busy, until) // a node with running jobs gets a second chance at the end
		}
		if v, held := c.putOnHold(run); held {
			return fmt.Sprintf(wentBack, v), len(queue) + len(busy)
		}
		size = waveSize(size, run.total)
		wave, rest, why := c.waitWave(run, queue, size)
		if len(wave) == 0 {
			for _, id := range queue {
				run.left = append(run.left, fmt.Sprintf("%s (the only node serving %s until another copy is loaded again)", c.nodeLabel(id), why[id]))
			}
			queue = nil
			continue
		}
		queue = rest
		wave, held := c.holdBusyPools(wave)
		infos, wereBusy, replaced := c.startWave(run, wave)
		wereBusy = append(wereBusy, held...)
		if last {
			for _, id := range wereBusy {
				run.left = append(run.left, c.nodeLabel(id)+" ("+errNodeBusy.Error()+")")
			}
		} else {
			busy = append(busy, wereBusy...)
		}
		if len(infos) > 0 {
			c.setWave("rolling", infos, len(queue)+len(busy), fmt.Sprintf("Updated %d of %d; updating %s", run.passed, run.total, someNames(infos)))
			if stopped = c.judge(run, infos, c.followNodes(infos), false); stopped != "" {
				return stopped, len(queue) + len(busy)
			}
		}
		if replaced {
			return stoppedReplaced, len(queue) + len(busy)
		}
	}
}

// waitBusy waits until some of the nodes that were busy at their turn have finished their jobs, and gives those and the
// others. At until, or once the version is on hold, it gives them all: the last try then says of each why it stays.
func (c *Controller) waitBusy(run *rolloutRun, busy []string, until time.Time) (idle, still []string, last bool) {
	for said := false; ; time.Sleep(rolloutPoll) {
		if _, held := c.putOnHold(run); held || !time.Now().Before(until) {
			return busy, nil, true
		}
		idle, still = nil, nil
		c.mu.Lock()
		mains := c.poolMainsLocked()
		pools, running := c.busyPoolsLocked(mains), c.runningByNodeLocked()
		for _, id := range busy {
			if running[id] > 0 || c.jobFilesComingLocked(id) || pools[mains[id]] {
				still = append(still, id)
			} else {
				idle = append(idle, id)
			}
		}
		c.mu.Unlock()
		if len(idle) > 0 {
			return idle, still, false
		}
		if !said {
			said = true
			names := c.nodeLabel(still[0])
			if len(still) > 1 {
				names += fmt.Sprintf(" and %d more", len(still)-1)
			}
			c.setWave("rolling", nil, len(still), fmt.Sprintf("Updated %d of %d; waiting for the jobs on %s to finish", run.passed, run.total, names))
		}
	}
}

// setWave shows which nodes are being updated now and how many still wait.
func (c *Controller) setWave(state string, infos []canaryInfo, rest int, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.rollout != nil {
		c.rollout.State, c.rollout.Text, c.rollout.Wave, c.rollout.Rest = state, text, idsOf(infos), rest
		c.rollout.checking = nil
	}
}

func idsOf(infos []canaryInfo) []string {
	ids := make([]string, len(infos))
	for i, in := range infos {
		ids[i] = in.id
	}
	return ids
}

// leftText names the nodes that were left as they are, the first ten of them.
func (run *rolloutRun) leftText() string {
	if n := len(run.left); n > 10 {
		return strings.Join(run.left[:10], "; ") + fmt.Sprintf("; and %d more", n-10)
	}
	return strings.Join(run.left, "; ")
}

// someNames is up to three names, the rest counted.
func someNames(infos []canaryInfo) string {
	names := make([]string, len(infos))
	for i, in := range infos {
		names[i] = in.name
	}
	sort.Strings(names)
	if len(names) > 4 {
		return strings.Join(names[:3], ", ") + fmt.Sprintf(" and %d more", len(names)-3)
	}
	return strings.Join(names, ", ")
}
