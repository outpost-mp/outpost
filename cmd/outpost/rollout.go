package main

// Canary updates: Update on ticked nodes, Update everything and GitHub auto-install update one node per operating system and
// architecture first (a build that is fine on Linux can be broken on Windows or macOS), waits for each
// to come back on the new version, runs a quick check on it (a short model call if it had a model
// loaded, an echo command if commands are on), and only then updates the rest, in waves that get the same
// check (rollout_waves.go). If a node fails, it is rolled back, the rest are left alone and a notification says why.

import (
	"context"
	"errors"
	"fmt"
	"log"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

// rolloutCanary is one first node: Canary and CanaryName in rolloutState name the first of them.
type rolloutCanary struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Platform string `json:"platform"`
	Version  string `json:"version"`
}

type rolloutState struct {
	State      string          `json:"state"` // canary | checking | rolling | done | failed
	Canary     string          `json:"canary"`
	CanaryName string          `json:"canary_name"`
	Version    string          `json:"version"`
	Rest       int             `json:"rest"`               // nodes waiting for their turn
	Wave       []string        `json:"wave,omitempty"`     // ids of the nodes being updated now
	Canaries   []rolloutCanary `json:"canaries,omitempty"` // one first node per operating system and architecture
	Text       string          `json:"text"`
	Started    time.Time       `json:"started"`
	Ended      *time.Time      `json:"ended,omitempty"`

	Left     []string          `json:"left,omitempty"` // nodes that an ended rollout did not update, with the reason
	wentBack string            // the last version that a node left while this rollout ran
	tested   map[string]string // system -> SHA-256 of the build its first node runs
	checking []canaryInfo      // nodes of this step that are back on the new version
}

// skippedLocked says whether a rollout ran without a first node for this system, so nothing vouches for that system's build.
func (r *rolloutState) skippedLocked(system string) bool {
	if r == nil {
		return false
	}
	_, had := r.tested[system]
	return !had
}

var errReplaced = errors.New("a newer release replaced the tested one")

// untestedLocked says whether a rollout tested another build for rel's system than rel.
func (r *rolloutState) untestedLocked(rel *Release) bool {
	return r != nil && rel != nil && r.tested[rel.Platform] != "" && r.tested[rel.Platform] != rel.SHA256
}

// Timings, shortened by tests.
var (
	rolloutBackWait  = 15 * time.Minute       // for a node to reconnect on the new version, from its last word on
	rolloutModelWait = 20 * time.Minute       // for its model to be loaded again; a big one gets longer (reloadWait)
	rolloutPoll      = 250 * time.Millisecond // in-memory reads only, so a short poll costs nothing
	rolloutCallWait  = 3 * time.Minute        // for each check call
	rolloutBusyWait  = 10 * time.Minute       // for the jobs on nodes that were busy at their turn, once the others are done

	rollbackIdleWait   = 2 * time.Minute  // for the jobs on a node that is to go back; a busy node refuses
	rollbackAnswerWait = 15 * time.Second // for the node to say that it restarts, or why it does not
	rollbackPause      = 5 * time.Second  // before the second and last try
)

func (r *rolloutState) running() bool {
	return r != nil && r.Ended == nil
}

// rankCanariesLocked orders ids best first for the first update: an idle node, preferring one
// that can be checked (model loaded or commands on) and is in no pool, then by name.
func (c *Controller) rankCanariesLocked(ids []string) []string {
	type cand struct {
		id    string
		score int
		name  string
	}
	var cs []cand
	pooled := map[string]bool{}
	if c.poolingOnLocked() {
		for helper, main := range c.lendersLocked() {
			pooled[helper], pooled[main] = true, true
		}
	}
	for _, id := range ids {
		n := c.nodes[id]
		if n == nil {
			continue
		}
		s := 0
		if c.runningLocked(id) == 0 {
			s += 4
		}
		if hb := c.peekLiveLocked(id).hb; hb != nil && hb.LoadedModel != "" && !hb.GPUYielding { // its model cannot be asked during a game
			s += 2
		}
		if n.ExecEnabled {
			s++
		}
		if hb := c.peekLiveLocked(id).hb; hb != nil && hb.Paused {
			s -= 8 // a paused node takes no work, so the checks cannot run on it: first only when no other node can be
		}
		if pooled[id] {
			s -= 4 // it stops the model of its pool, and the rest of the pool may restart only after it passed
		}
		cs = append(cs, cand{id, s, displayName(n)})
	}
	sort.Slice(cs, func(i, j int) bool {
		if cs[i].score != cs[j].score {
			return cs[i].score > cs[j].score
		}
		return cs[i].name < cs[j].name
	})
	out := make([]string, len(cs))
	for i, x := range cs {
		out[i] = x.id
	}
	return out
}

// canaryInfo is what the check needs to know about a node, read before its update starts
// (an update restarts the node and clears its heartbeat).
type canaryInfo struct {
	id       string
	name     string
	platform string
	version  string // the version it is updated to
	sum      string // SHA-256 of that build; the other nodes of its system get that one or none
	hadModel bool
	exec     bool
	passed   bool // it was counted as updated already: only its model is checked now
	strict   bool // a model that does not load in time counts against the build, as with a first node
}

// platformGroupsLocked splits ids by operating system and architecture: a build that is fine on
// Linux can still be broken on Windows or macOS, so each kind gets its own first node. Groups come
// back in a stable order, each member list in canary order.
func (c *Controller) platformGroupsLocked(ids []string) (keys []string, groups map[string][]string) {
	groups = map[string][]string{}
	for _, id := range ids {
		n := c.nodes[id]
		if n == nil || n.Hello == nil {
			continue
		}
		k := platformKey(n.Hello.OS, n.Hello.Arch)
		groups[k] = append(groups[k], id)
	}
	for k, g := range groups {
		groups[k] = c.rankCanariesLocked(g)
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys, groups
}

// canaryInfoLocked describes a node for the update that is about to start.
func (c *Controller) canaryInfoLocked(id string) canaryInfo {
	hb := c.peekLiveLocked(id).hb
	info := canaryInfo{id: id, name: id, hadModel: hb != nil && hb.LoadedModel != ""}
	if n := c.nodes[id]; n != nil {
		info.name, info.exec = displayName(n), n.ExecEnabled
		if n.Hello != nil {
			info.platform = platformKey(n.Hello.OS, n.Hello.Arch)
		}
	}
	return info
}

// startRollout updates ids one node per system first. It returns the id of the first of those nodes.
func (c *Controller) startRollout(ids []string) (string, error) {
	r, err := c.beginRollout(ids)
	if err != nil {
		return "", err
	}
	return r.Canary, nil
}

// beginRollout is startRollout for a caller that waits for the end: it must look at the rollout returned here, because
// c.rollout may be somebody else's by then. The fields are written under c.mu.
func (c *Controller) beginRollout(ids []string) (*rolloutState, error) {
	if len(ids) == 0 {
		return nil, errors.New("no node needs an update")
	}
	c.mu.Lock()
	if c.rollout.running() {
		c.mu.Unlock()
		return nil, errors.New("an update is already rolling out; wait for it to finish")
	}
	keys, groups := c.platformGroupsLocked(ids)
	if len(keys) == 0 {
		c.mu.Unlock()
		return nil, errors.New("no node needs an update")
	}
	run := &rolloutRun{groups: groups, serves: map[string]string{}, touched: map[string]bool{},
		tested: map[string]string{}, version: map[string]string{}, pools: map[string]bool{}, failing: map[string]bool{}, gaveUp: map[string]bool{}}
	for _, g := range groups {
		run.total += len(g)
	}
	for id := range c.nodes {
		if m := c.servesNowLocked(id); m != "" {
			run.serves[id] = m
		}
		hb := c.peekLiveLocked(id).hb
		failed := c.peekLiveLocked(id).poolFails > 0 || c.nodes[id].PoolGave != nil
		if len(c.nodes[id].Pool) > 0 && c.poolingOnLocked() && failed && (c.servesNowLocked(id) == "" || c.poolRestsLocked(id)) {
			run.failing[id] = true // a retry that runs right now looks like a pool that is being loaded
		} else if len(c.nodes[id].Pool) > 0 && c.poolingOnLocked() && (c.settingUpLocked(id) || hb != nil && hb.LoadedModel != "") {
			run.pools[id] = true
		}
	}
	// A placeholder claims the rollout so a second click cannot start another while the first updates begin.
	prev := c.rollout
	c.rollout = &rolloutState{State: "canary", Started: time.Now(), Text: "Starting the first updates"}
	c.mu.Unlock()

	infos, failures := c.startFirstNodes(run, keys)
	if len(infos) == 0 {
		c.mu.Lock()
		c.rollout = prev // keep the last run's record on the page
		c.mu.Unlock()
		return nil, errors.New("could not start the first update: " + strings.Join(failures, "; "))
	}
	text := "Updating " + strings.Join(namesOf(infos), ", ") + " first"
	if len(failures) > 0 {
		text += ". Not started: " + strings.Join(failures, "; ")
	}
	run.left = append(run.left, failures...) // the text below is soon overwritten: the end of the run names them
	rest := len(run.queue(infos))
	for _, k := range run.waiting {
		rest += len(groups[k])
	}
	c.mu.Lock()
	r := &rolloutState{State: "canary", Canary: infos[0].id, CanaryName: infos[0].name, Version: infos[0].version, Rest: rest, Wave: idsOf(infos),
		Started: c.rollout.Started, Text: text, tested: map[string]string{}}
	c.rollout = r
	c.addCanariesLocked(infos)
	c.mu.Unlock()
	go c.runRollout(run, infos)
	return r, nil
}

// addCanariesLocked notes first nodes in the state the page shows.
func (c *Controller) addCanariesLocked(infos []canaryInfo) {
	for _, in := range infos {
		c.rollout.tested[in.platform] = in.sum
		c.rollout.Canaries = append(c.rollout.Canaries, rolloutCanary{ID: in.id, Name: in.name, Platform: in.platform, Version: in.version})
	}
}

// startFirstNodes starts one node of each of these systems. A system whose every candidate holds the last copy of a
// model while another first node takes the other copy away goes to run.waiting; failures are the systems where no node
// could start.
func (c *Controller) startFirstNodes(run *rolloutRun, keys []string) (infos []canaryInfo, failures []string) {
	run.waiting = nil
	c.mu.Lock()
	mains := c.poolMainsLocked()
	busy := c.busyPoolsLocked(mains)
	c.poolsThatWorkAgainLocked(run)
	c.mu.Unlock()
	for _, k := range keys {
		started, waits := false, false
		var lastErr error
		for _, id := range run.groups[k] {
			c.mu.Lock()
			n := c.nodes[id]
			var rel *Release
			if n != nil {
				rel = c.updateCandidateLocked(n)
			}
			info := c.canaryInfoLocked(id)
			info.platform, info.hadModel = k, info.hadModel && (!run.failing[id] || c.poolRestsLocked(id))
			mc := c.modelCopiesLocked(run)
			main, last := mc.main(id), mc.lastCopy(id)
			c.mu.Unlock()
			if rel == nil {
				lastErr = errors.New("there is no newer release for this node's system")
				continue
			}
			if last != "" {
				waits = true
				lastErr = fmt.Errorf("%s is the only node serving %s until another copy is loaded again", info.name, last)
				continue
			}
			if m := mains[id]; busy[m] && !run.touched[m] { // it would stop the pool's model in the middle of that work
				lastErr = errNodeBusy
				continue
			}
			info.sum, info.version = rel.SHA256, rel.Version
			if err := c.startNodeUpdateTo(id, info.sum); err != nil {
				lastErr = err
				continue // busy or refused by the preflight: not a sign the build is bad, so try the next node
			}
			run.touched[main] = true
			run.tested[k], run.version[k] = info.sum, info.version
			infos = append(infos, info)
			started = true
			break
		}
		if !started && waits {
			run.waiting = append(run.waiting, k)
		}
		if !started && !waits {
			failures = append(failures, fmt.Sprintf("%s (%v)", k, lastErr))
		}
	}
	return infos, failures
}

// queue is the other nodes of the systems whose first nodes these are, by name. Nodes of a system where no first update
// could start are left alone: nothing vouches for the build there.
func (run *rolloutRun) queue(first []canaryInfo) []string {
	var rest []string
	for _, in := range first {
		for _, id := range run.groups[in.platform] {
			if id != in.id {
				rest = append(rest, id)
			}
		}
	}
	sort.Strings(rest)
	return rest
}

func namesOf(infos []canaryInfo) []string {
	names := make([]string, len(infos))
	for i, in := range infos {
		names[i] = in.name
	}
	return names
}

func (c *Controller) setRollout(state, text string) {
	c.mu.Lock()
	if c.rollout != nil {
		c.rollout.State, c.rollout.Text = state, text
	}
	c.mu.Unlock()
}

func (c *Controller) endRollout(state, text string) {
	c.mu.Lock()
	if c.rollout != nil {
		now := time.Now()
		c.rollout.State, c.rollout.Text, c.rollout.Ended = state, text, &now
	}
	c.mu.Unlock()
	log.Printf("rollout %s: %s", state, text)
}

// followed is how the update of one node went.
type followed struct {
	err    error
	failed string // "back" or "check"
	tried  bool   // "back": the node had restarted into the new version
}

// followNodes waits, side by side, for each node to be back on its new version and to pass its check.
func (c *Controller) followNodes(infos []canaryInfo) []followed {
	results := make([]followed, len(infos))
	var wg sync.WaitGroup
	for i := range infos {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in := infos[i]
			began := time.Now()
			if in.passed {
				if err := c.checkCanary(in.id, in.hadModel, in.exec, began); err != nil {
					results[i] = followed{err: err, failed: "check"}
				}
				return
			}
			if tried, err := c.waitCanaryBack(in.id, in.version); err != nil {
				results[i] = followed{err, "back", tried}
				return
			}
			log.Printf("rollout: node %s back on v%s after %s", in.name, in.version, time.Since(began).Round(time.Millisecond))
			c.setRolloutChecking(in)
			if err := c.checkCanary(in.id, in.hadModel, in.exec, time.Now()); err != nil {
				results[i] = followed{err: err, failed: "check"}
			}
		}(i)
	}
	wg.Wait()
	return results
}

// judge counts the nodes that passed and returns what went wrong with the build, or "". A node that failed its check is
// rolled back. For first nodes every failure counts. A later node that never got as far as the new version (its download
// broke off, it was switched off or removed), or whose model is only still loading, is named and does not stop the
// others: that says nothing about a build other nodes run. A node that was removed during its check says nothing either: a
// first one stops the rollout, because nothing vouches for the build, but no hold. One that went offline during its check
// and stayed away may have been switched off, or killed by the build: that stops the rollout and holds the version.
func (c *Controller) judge(run *rolloutRun, infos []canaryInfo, results []followed, first bool) string {
	var problems []string
	for i, r := range results {
		in := infos[i]
		switch {
		case r.failed == "":
			run.count(in)
		case r.failed == "check" && leftCheck(r.err) && in.passed:
			run.count(in) // it passed by itself; only its pooled model was still to be checked
		case r.failed == "check" && errors.Is(r.err, errNodeOff):
			// Its trial ended when it connected, so nothing on the node takes it back. Without the hold every automatic
			// check would send the same version to one more node.
			problems = append(problems, fmt.Sprintf("%s (%s) went offline while v%s was being checked on it and has not come back.", in.name, in.platform, in.version))
			c.mu.Lock()
			c.holdAfterRollbackLocked(in.version)
			c.mu.Unlock()
		case r.failed == "check" && leftCheck(r.err) && first:
			problems = append(problems, fmt.Sprintf("%s (%s) did not finish its check on v%s: %v.", in.name, in.platform, in.version, r.err))
		case r.failed == "check" && leftCheck(r.err):
			run.left = append(run.left, in.name+" ("+r.err.Error()+" during its check)")
		case r.failed == "check" && errors.Is(r.err, errPoolAway):
			run.count(in)
		case !first && !in.strict && r.failed == "check" && errors.Is(r.err, errStillLoading):
			run.count(in) // it runs the new version; modelCopies knows that its model is not back
			run.gaveUp[in.id] = true
		case !first && r.failed == "back" && !r.tried:
			run.left = append(run.left, in.name+" ("+r.err.Error()+")")
		case r.failed == "back":
			problems = append(problems, fmt.Sprintf("%s (%s) did not come back on v%s: %v.", in.name, in.platform, in.version, r.err))
			if r.tried {
				// It restarted into the version and is gone: held like a failed check, or every automatic check would
				// send the same version to another node again. A refusal before the restart says nothing about the build.
				c.mu.Lock()
				c.holdAfterRollbackLocked(in.version)
				c.mu.Unlock()
			}
		default:
			if in.passed {
				run.passed--
			}
			rolled := c.rollBackCanary(in.id, in.version)
			problems = append(problems, fmt.Sprintf("%s (%s) failed its check on v%s: %v. %s", in.name, in.platform, in.version, r.err, rolled))
		}
	}
	return strings.Join(problems, " ")
}

// count counts a node as updated, once.
func (run *rolloutRun) count(in canaryInfo) {
	if !in.passed {
		run.passed++
	}
}

// runRollout follows every first node in parallel. Only when all of them are back on the new version
// and pass their check are the other nodes updated, in waves; one failure rolls that node back and stops the rest.
func (c *Controller) runRollout(run *rolloutRun, infos []canaryInfo) {
	stop := func(msg string, rest int, notify bool) {
		if run.passed > 0 {
			msg += fmt.Sprintf(" Updated: %s.", countOf(run.passed, "node"))
		}
		if rest > 0 {
			msg += fmt.Sprintf(" Not updated: the other %s.", countOf(rest, "node"))
		}
		if len(run.left) > 0 {
			msg += " Left out: " + run.leftText() + "."
		}
		if !notify {
			msg += " Start the update again to test the newer release on one node first."
		}
		c.endRollout("failed", msg)
		if notify {
			go c.deliverNotification("update_failed", "Update stopped", msg, "")
		}
	}
	var queue []string
	var all []canaryInfo // every first node
	for {
		all = append(all, infos...)
		queue = append(queue, run.queue(infos)...)
		waiting := 0
		for _, k := range run.waiting {
			waiting += len(run.groups[k])
		}
		var stopped string
		if queue, stopped = c.firstStep(run, infos, queue, waiting); stopped != "" {
			stop(stopped, len(queue)+waiting, stopped != stoppedReplaced)
			return
		}
		if len(run.waiting) == 0 {
			break
		}
		// Systems whose first node had to wait until another copy of its model is back.
		var failures []string
		systems := run.waiting
		c.setRollout("canary", "Waiting for a model to be loaded again before "+strings.Join(systems, ", ")+" gets its first update")
		for start := time.Now(); ; time.Sleep(rolloutPoll) {
			infos, failures = c.startFirstNodes(run, systems)
			if len(infos) > 0 || len(run.waiting) == 0 || time.Since(start) > c.copiesBackWait(run) {
				break
			}
		}
		run.left = append(run.left, failures...)
		if len(infos) == 0 {
			for _, k := range run.waiting {
				run.left = append(run.left, k+" (its nodes are the only ones serving a model until another copy is loaded again)")
			}
			break
		}
		rest := len(queue) + len(run.queue(infos))
		for _, k := range run.waiting {
			rest += len(run.groups[k])
		}
		c.setWave("canary", infos, rest, "Updating "+strings.Join(namesOf(infos), ", ")+" first")
		c.mu.Lock()
		c.addCanariesLocked(infos)
		c.mu.Unlock()
	}
	if stopped, rest := c.runWaves(run, queue, len(all)); stopped != "" {
		stop(stopped, rest, stopped != stoppedReplaced)
		return
	}
	notLoaded := c.waitPools(run)
	msg := fmt.Sprintf("%s passed the check on v%s; %s updated after that.", strings.Join(namesOf(all), ", "), all[0].version, countOf(run.passed-len(all), "other node"))
	if len(run.left) > 0 {
		msg += " Not updated: " + run.leftText() + "."
	}
	if names := c.poolsUnchecked(run); len(names) > 0 {
		msg += " Not checked: the pooled model on " + strings.Join(names, ", ") + ", which did not load before the update either."
	}
	if len(notLoaded) > 0 {
		msg += " Not loaded again yet: the pooled model on " + strings.Join(notLoaded, ", ") + "."
	}
	c.mu.Lock()
	c.rollout.Left = run.left
	c.mu.Unlock()
	c.endRollout("done", msg)
}

// setRolloutChecking marks the rollout as checking once a first node is back, and names all that are.
func (c *Controller) setRolloutChecking(in canaryInfo) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r := c.rollout; r != nil && r.State != "rolling" { // a wave keeps its own line
		r.checking = append(r.checking, in)
		r.State, r.Text = "checking", fmt.Sprintf("%s is on v%s; checking it", in.name, in.version)
		if len(r.checking) > 1 {
			r.Text = someNames(r.checking) + " are updated; checking them"
		}
	}
}

// waitCanaryBack waits for the node to reconnect on version.
// tried says whether the node got as far as restarting into the new version: only then does its not coming back say
// something about the build. A refusal before that (a job that came in, a download that broke off, no room) does not.
func (c *Controller) waitCanaryBack(id, version string) (tried bool, err error) {
	for last := time.Now(); time.Since(last) < rolloutBackWait; {
		c.mu.Lock()
		n := c.nodes[id]
		online := c.peekLiveLocked(id).conn != nil
		u := c.peekLiveLocked(id).update
		ver, failed, failMsg := "", false, "" // read under the lock: a reconnect replaces Hello and the update status
		if n != nil && n.Hello != nil {
			ver = n.Hello.AgentVersion
		}
		if u != nil && u.State == "failed" {
			failed, failMsg = true, u.Error
		}
		tried = tried || u != nil && u.State == "restarting"
		if u != nil && u.Updated.After(last) {
			last = u.Updated // a download over a slow link reports as it goes on
		}
		c.mu.Unlock()
		if n == nil {
			return false, errors.New("the node was removed")
		}
		if online && ver == version {
			return tried, nil
		}
		if failed {
			return tried, errors.New(firstNonEmpty(failMsg, "the update failed: see the node's details for the reason"))
		}
		time.Sleep(rolloutPoll)
	}
	return tried, fmt.Errorf("no answer after %s", rolloutBackWait)
}

// checkCanary runs the quick checks on the updated node. The model call (after its model is
// loaded again) and the test command do not depend on each other, so they run side by side.
func (c *Controller) checkCanary(id string, hadModel, exec bool, since time.Time) error {
	// A paused node refuses every job, the checks' included. That says nothing about the build, so a
	// paused first node (the only node of its system, say) passes by coming back on the new version.
	c.mu.Lock()
	hb := c.peekLiveLocked(id).hb
	paused := hb != nil && hb.Paused
	c.mu.Unlock()
	if paused {
		log.Printf("rollout: first node %s is paused; its model and command checks are skipped", id)
		return nil
	}
	var wg sync.WaitGroup
	var modelErr, execErr error
	if hadModel {
		wg.Add(1)
		go func() {
			defer wg.Done()
			modelErr = c.checkCanaryModel(id, since)
		}()
	}
	if exec {
		wg.Add(1)
		go func() {
			defer wg.Done()
			execErr = c.checkCanaryExec(id)
		}()
	}
	wg.Wait()
	if modelErr == nil || noVerdict(modelErr) && execErr != nil && !noVerdict(execErr) {
		return execErr // what does say something about the build comes first
	}
	return modelErr
}

// noVerdict says whether this end of a check may be no fault of the build.
func noVerdict(err error) bool {
	return leftCheck(err) || errors.Is(err, errPoolAway) || errors.Is(err, errStillLoading)
}

var (
	errNodeRemoved = errors.New("it was removed")
	errNodeOff     = errors.New("it went offline")
)

func leftCheck(err error) bool { return errors.Is(err, errNodeRemoved) || errors.Is(err, errNodeOff) }

// wentAway says whether the node being checked was removed, or is offline and stays so for poolMateWait. It returns nil
// at once for a node that is online, and as soon as one that lost its connection is back.
func (c *Controller) wentAway(id string) error {
	for start := time.Now(); ; time.Sleep(rolloutPoll) {
		c.mu.Lock()
		removed, off := c.nodes[id] == nil, c.peekLiveLocked(id).conn == nil
		c.mu.Unlock()
		switch {
		case removed:
			return errNodeRemoved
		case !off:
			return nil
		case time.Since(start) > poolMateWait:
			return errNodeOff
		}
	}
}

// since is when the node came back on the new version: only a status report received after it counts.
// The controller keeps a node's last report across its restart, and that stale one still says the model
// is ready while the node is in fact reloading it, so a call sent on it fails with inference_unavailable.
func (c *Controller) checkCanaryModel(id string, since time.Time) error {
	start := time.Now()
	var failing time.Time // since when it has reported an error and no model
	var away time.Time    // since when a node of its pool is offline
	for {
		if err := c.wentAway(id); err != nil {
			return err
		}
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		settled := c.poolSettledLocked(id)
		if n := c.nodes[id]; settled || n == nil || !c.poolAwayLocked(id) {
			away = time.Time{}
		} else if away.IsZero() {
			away = time.Now()
		}
		if n := c.nodes[id]; !settled && n != nil && slices.ContainsFunc(n.Pool, c.updatingLocked) {
			start = time.Now() // the load has its time from when the last node of the pool restarted
		}
		c.mu.Unlock()
		if fresh := hb != nil && hb.recv.After(since); fresh && hb.InferenceRdy && hb.LoadedModel != "" && settled {
			break
		} else if fresh && (hb.Paused || hb.GPUYielding) {
			return nil // paused meanwhile, or a game has the GPU: that says nothing about the build either
		}
		if hb == nil || !hb.recv.After(since) || hb.LlamaError == "" || hb.LoadedModel != "" {
			failing = time.Time{}
		} else if failing.IsZero() {
			failing = time.Now()
		}
		if !away.IsZero() && time.Since(away) > poolMateWait {
			return errPoolAway
		}
		// A load that has failed for good does not get the time of a slow one. An error alone may be from before a retry.
		if time.Since(start) > c.reloadWait(id) || !failing.IsZero() && time.Since(failing) > rolloutModelWait {
			c.mu.Lock()
			n := c.nodes[id]
			pooled := n != nil && len(n.Pool) > 0 && c.poolingOnLocked() // its helpers may have been away as well
			c.mu.Unlock()
			if hb != nil && hb.LlamaError != "" && !pooled {
				return errors.New(modelNotBack)
			}
			return errStillLoading
		}
		time.Sleep(rolloutPoll)
	}
	loaded := time.Since(start)
	ctx, cancel := context.WithTimeout(context.Background(), rolloutCallWait)
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "Reply with the single word OK."}}, Params: InferenceParams{MaxTokens: 16}}
	_, err := c.runInferenceJob(ctx, id, spec, updateCheckLabel, rolloutCallWait)
	cancel()
	if err != nil && c.busyWithOthers(id) && timedOut(err) {
		log.Printf("rollout: %s is answering other calls, so the test call got no turn in %s", id, rolloutCallWait)
		return nil
	}
	if err != nil && (c.refusesWork(id, err) || c.isYielding(id)) {
		return nil
	}
	if err != nil {
		if gone := c.wentAway(id); gone != nil {
			return gone
		}
		return fmt.Errorf("a model call failed: %w", err)
	}
	log.Printf("rollout: canary %s model reloaded in %s, test call %s", id, loaded.Round(time.Millisecond), (time.Since(start) - loaded).Round(time.Millisecond))
	return nil
}

const modelNotBack = "its model did not load again after the update: load it from the Nodes page, or roll the node back"

// errStillLoading: the node reports no error, its model is just not loaded yet.
var errStillLoading = errors.New(modelNotBack)

// errPoolAway: a node of its pool is offline, so the pooled model cannot load. That says nothing about the build.
var errPoolAway = errors.New("a node of its pool is offline")

// busyWithOthers says whether the node works on anything but a check of its Outpost or llama.cpp version. A node that is back gets work at once, and
// the check then waits in line behind it.
func (c *Controller) busyWithOthers(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, j := range c.jobs {
		if j.NodeID == id && j.Command != updateCheckLabel && j.Command != trialCheckLabel && j.active() {
			return true
		}
	}
	return false
}

// refusesWork says whether a check failed because the node takes no work now: it was paused or unplugged after
// its last report, which may be from before its restart. That says nothing about the build.
func (c *Controller) refusesWork(id string, err error) bool {
	var e *ErrInfo
	c.mu.Lock()
	hb := c.peekLiveLocked(id).hb
	c.mu.Unlock()
	if errors.As(err, &e) && e.Code == "busy" || hb != nil && hb.Paused {
		log.Printf("rollout: %s takes no work now, so the check says nothing about the build: %v", id, err)
		return true
	}
	return false
}

// isYielding says whether the node's model made room for a game or another program.
func (c *Controller) isYielding(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	hb := c.peekLiveLocked(id).hb
	return hb != nil && hb.GPUYielding
}

// reloadWait is how long this node's model may take to be loaded again: rolloutModelWait and the extra time that the
// node itself gives the start of a big or pooled model (loadLimit). With less than the node's own limit, a slow load looks
// like a bad build.
func (c *Controller) reloadWait(id string) time.Duration {
	var names []string
	pooled := false
	c.mu.Lock()
	hb := c.peekLiveLocked(id).hb
	if n := c.nodes[id]; n != nil {
		pooled = len(n.Pool) > 0 && c.poolingOnLocked()
		if n.LoadPrefs != nil {
			names = append(names, n.LoadPrefs.Name, n.LoadPrefs.Draft)
		}
	}
	if hb != nil && !slices.Contains(names, hb.LoadedModel) {
		names = append(names, hb.LoadedModel)
	}
	c.mu.Unlock()
	return rolloutModelWait + loadLimit(c.loadBytes(names...), pooled) - loadLimit(0, pooled)
}

func timedOut(err error) bool {
	var e *ErrInfo
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &e) && e.Code == "timeout" || strings.Contains(err.Error(), "timed_out") || strings.Contains(err.Error(), "timed out")
}

const updateCheckLabel = "Update check"

func (c *Controller) checkCanaryExec(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), rolloutCallWait)
	out, status, err := c.runExecJob(ctx, id, c.execArgv(id, "echo outpost-check"), nil, updateCheckLabel, rolloutCallWait)
	cancel()
	if err != nil && c.busyWithOthers(id) && timedOut(err) {
		return nil // its turn did not come
	}
	if err != nil && c.refusesWork(id, err) {
		return nil
	}
	if err != nil {
		if gone := c.wentAway(id); gone != nil {
			return gone
		}
		return fmt.Errorf("running a command failed: %w", err)
	}
	if out == nil || out.ExitCode != 0 {
		return fmt.Errorf("running a command failed (%s)", status)
	}
	return nil
}

// rollBackCanary sends the node back to its previous version and holds the
// failed version so auto-install does not try it again. A node with running jobs refuses to go back, so it waits for
// them, for a while, and tries a second time when the node refused. It says what came of it.
func (c *Controller) rollBackCanary(id, version string) string {
	const byHand = "It could not be rolled back automatically; use Roll back on the Updates page."
	c.mu.Lock()
	to, ran := "", ""
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		to, ran = n.Hello.RollbackTo, n.Hello.AgentVersion // once: after a rollback by hand it names a still older version
	}
	c.holdAfterRollbackLocked(version)
	c.mu.Unlock()
	if to == "" {
		return byHand
	}
	refused := ""
	for try := 0; try < 2; try++ {
		if try > 0 {
			time.Sleep(rollbackPause)
		}
		c.waitIdle(id)
		c.mu.Lock()
		n, nc := c.nodes[id], c.peekLiveLocked(id).conn
		if n == nil || nc == nil {
			c.mu.Unlock()
			c.endNoWork(id)
			return byHand
		}
		if n.Hello != nil && n.Hello.AgentVersion != ran { // somebody was faster
			now := n.Hello.AgentVersion
			c.mu.Unlock()
			return "It is on v" + now + " now."
		}
		before, sent := c.peekLiveLocked(id).update, &UpdateStatus{Version: to, State: "sent", Updated: time.Now()}
		c.liveLocked(id).update = sent
		c.mu.Unlock()
		if err := nc.send("node.rollback", NodeRollback{Version: to}); err != nil {
			c.updateNotSent(id, sent, before)
			c.endNoWork(id)
			return "Rolling it back failed (" + err.Error() + "); use Roll back on the Updates page."
		}
		if refused = c.rollbackRefused(id, nc); refused == "" {
			return "It is being rolled back to v" + to + "."
		}
	}
	c.endNoWork(id)
	return "It could not be rolled back to v" + to + " (" + refused + "); use Roll back on the Updates page."
}

// waitIdle waits until the node has no running job, at most rollbackIdleWait. New work goes to other nodes meanwhile, as
// for a node that was asked to restart (restartingLocked), or a busy cluster would never leave it idle.
func (c *Controller) waitIdle(id string) {
	c.mu.Lock()
	if c.peekLiveLocked(id).conn != nil {
		c.liveLocked(id).restarts = time.Now()
	}
	c.mu.Unlock()
	for start := time.Now(); time.Since(start) < rollbackIdleWait; time.Sleep(rolloutPoll) {
		c.mu.Lock()
		idle := c.peekLiveLocked(id).conn == nil || c.runningLocked(id) == 0
		c.mu.Unlock()
		if idle {
			return
		}
	}
}

// endNoWork lets the node have work again: it does not restart.
func (c *Controller) endNoWork(id string) {
	c.mu.Lock()
	c.peekLiveLocked(id).restarts = time.Time{}
	c.mu.Unlock()
}

// rollbackRefused waits a moment for the node's answer to a rollback sent on nc. It returns the reason when the node
// refused, and "" when it restarts, has left already, or says nothing.
func (c *Controller) rollbackRefused(id string, nc *nodeConn) string {
	for start := time.Now(); time.Since(start) < rollbackAnswerWait; time.Sleep(rolloutPoll) {
		c.mu.Lock()
		u, same := c.peekLiveLocked(id).update, c.peekLiveLocked(id).conn == nc
		state, why := "", ""
		if u != nil {
			state, why = u.State, u.Error
		}
		c.mu.Unlock()
		switch {
		case !same || state == "restarting":
			return ""
		case state == "failed":
			return firstNonEmpty(why, "the node gave no reason")
		}
	}
	return ""
}
