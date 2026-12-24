package main

// Canary updates: Update on ticked nodes, Update everything and GitHub auto-install update one node per operating system and
// architecture first (a build that is fine on Linux can be broken on Windows or macOS), waits for each
// to come back on the new version, runs a quick check on it (a short model call if it had a model
// loaded, an echo command if commands are on), and only then updates the rest. If any first node
// fails, it is rolled back, the rest are left alone and a notification says why.

import (
	"context"
	"errors"
	"fmt"
	"log"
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
	Rest       int             `json:"rest"`               // nodes waiting for the first nodes
	Canaries   []rolloutCanary `json:"canaries,omitempty"` // one first node per operating system and architecture
	Text       string          `json:"text"`
	Started    time.Time       `json:"started"`
	Ended      *time.Time      `json:"ended,omitempty"`

	tested map[string]string // system -> SHA-256 of the build its first node runs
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
	rolloutBackWait  = 15 * time.Minute       // for the canary to reconnect on the new version
	rolloutModelWait = 10 * time.Minute       // for its model to be loaded again
	rolloutPoll      = 250 * time.Millisecond // in-memory reads only, so a short poll costs nothing
	rolloutCallWait  = 3 * time.Minute        // for each check call
)

func (r *rolloutState) running() bool {
	return r != nil && r.Ended == nil
}

// rankCanariesLocked orders ids best first for the first update: an idle node, preferring one
// that can be checked (model loaded or commands on), then by name.
func (c *Controller) rankCanariesLocked(ids []string) []string {
	type cand struct {
		id    string
		score int
		name  string
	}
	var cs []cand
	for _, id := range ids {
		n := c.nodes[id]
		if n == nil {
			continue
		}
		s := 0
		if c.runningLocked(id) == 0 {
			s += 4
		}
		if hb := c.peekLiveLocked(id).hb; hb != nil && hb.LoadedModel != "" {
			s += 2
		}
		if n.ExecEnabled {
			s++
		}
		if hb := c.peekLiveLocked(id).hb; hb != nil && hb.Paused {
			s -= 8 // a paused node takes no work, so the checks cannot run on it: first only when no other node can be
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

// canaryInfo is what the check needs to know about a first node, read before its update starts
// (an update restarts the node and clears its heartbeat).
type canaryInfo struct {
	id       string
	name     string
	platform string
	sum      string // SHA-256 of the build it tests; the other nodes of its system get that one or none
	hadModel bool
	exec     bool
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

// startRollout updates ids one node per system first. It returns the id of the first of those nodes.
func (c *Controller) startRollout(ids []string) (string, error) {
	if len(ids) == 0 {
		return "", errors.New("no node needs an update")
	}
	c.mu.Lock()
	if c.rollout.running() {
		c.mu.Unlock()
		return "", errors.New("an update is already rolling out; wait for it to finish")
	}
	keys, groups := c.platformGroupsLocked(ids)
	if len(keys) == 0 {
		c.mu.Unlock()
		return "", errors.New("no node needs an update")
	}
	// A placeholder claims the rollout so a second click cannot start another while the first updates begin.
	prev := c.rollout
	c.rollout = &rolloutState{State: "canary", Started: time.Now(), Text: "Starting the first updates"}
	c.mu.Unlock()

	var infos []canaryInfo
	var versions []string
	var failures []string // groups where no node could start
	for _, k := range keys {
		started := false
		var lastErr error
		for _, id := range groups[k] {
			c.mu.Lock()
			n := c.nodes[id]
			var rel *Release
			if n != nil {
				rel = c.updateCandidateLocked(n)
			}
			hb := c.peekLiveLocked(id).hb
			info := canaryInfo{id: id, platform: k, hadModel: hb != nil && hb.LoadedModel != ""}
			if n != nil {
				info.name, info.exec = displayName(n), n.ExecEnabled
			}
			c.mu.Unlock()
			if rel == nil {
				lastErr = errors.New("there is no newer release for this node's system")
				continue
			}
			info.sum = rel.SHA256
			if err := c.startNodeUpdateTo(id, info.sum); err != nil {
				lastErr = err
				continue // busy or refused by the preflight: not a sign the build is bad, so try the next node
			}
			infos = append(infos, info)
			versions = append(versions, rel.Version)
			started = true
			break
		}
		if !started {
			failures = append(failures, fmt.Sprintf("%s (%v)", k, lastErr))
		}
	}
	if len(infos) == 0 {
		c.mu.Lock()
		c.rollout = prev // keep the last run's record on the page
		c.mu.Unlock()
		return "", errors.New("could not start the first update: " + strings.Join(failures, "; "))
	}
	inFirst := map[string]bool{}
	for _, in := range infos {
		inFirst[in.id] = true
	}
	// Nodes of a system where no first update could start are left alone: nothing vouches for the build there.
	skipGroup := map[string]bool{}
	for _, k := range keys {
		ok := false
		for _, in := range infos {
			if in.platform == k {
				ok = true
			}
		}
		skipGroup[k] = !ok
	}
	var rest []string
	for _, k := range keys {
		if skipGroup[k] {
			continue
		}
		for _, id := range groups[k] {
			if !inFirst[id] {
				rest = append(rest, id)
			}
		}
	}
	sort.Strings(rest)
	names := make([]string, len(infos))
	for i, in := range infos {
		names[i] = in.name
	}
	text := "Updating " + strings.Join(names, ", ") + " first"
	if len(infos) == 1 {
		text = "Updating " + infos[0].name + " first"
	}
	if len(failures) > 0 {
		text += ". Not started: " + strings.Join(failures, "; ")
	}
	c.mu.Lock()
	c.rollout = &rolloutState{State: "canary", Canary: infos[0].id, CanaryName: infos[0].name, Version: versions[0], Rest: len(rest),
		Started: c.rollout.Started, Text: text}
	c.rollout.tested = map[string]string{}
	for i, in := range infos {
		c.rollout.tested[in.platform] = in.sum
		c.rollout.Canaries = append(c.rollout.Canaries, rolloutCanary{ID: in.id, Name: in.name, Platform: in.platform, Version: versions[i]})
	}
	c.mu.Unlock()
	go c.runRollout(infos, versions, rest)
	return infos[0].id, nil
}

func (c *Controller) nodePlatform(id string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		return platformKey(n.Hello.OS, n.Hello.Arch)
	}
	return ""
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

// runRollout follows every first node in parallel. Only when all of them are back on the new version
// and pass their check are the other nodes updated; one failure rolls that node back and stops the rest.
func (c *Controller) runRollout(infos []canaryInfo, versions []string, rest []string) {
	type result struct {
		err    error
		failed string // "back" or "check"
		tried  bool   // "back": the node had restarted into the new version
	}
	results := make([]result, len(infos))
	var wg sync.WaitGroup
	for i := range infos {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			in, version := infos[i], versions[i]
			began := time.Now()
			if tried, err := c.waitCanaryBack(in.id, version); err != nil {
				results[i] = result{err, "back", tried}
				return
			}
			log.Printf("rollout: first node %s back on v%s after %s", in.name, version, time.Since(began).Round(time.Millisecond))
			c.setRolloutChecking(in, version)
			if err := c.checkCanary(in.id, in.hadModel, in.exec, time.Now()); err != nil {
				results[i] = result{err: err, failed: "check"}
			}
		}(i)
	}
	wg.Wait()
	var problems []string
	for i, r := range results {
		in, version := infos[i], versions[i]
		switch r.failed {
		case "back":
			problems = append(problems, fmt.Sprintf("%s (%s) did not come back on v%s: %v.", in.name, in.platform, version, r.err))
			if r.tried {
				// It restarted into the version and is gone: held like a failed check, or every automatic check would
				// send the same version to a first node again. A refusal before the restart says nothing about the build.
				c.mu.Lock()
				c.holdAfterRollbackLocked(version)
				c.mu.Unlock()
			}
		case "check":
			rolled := c.rollBackCanary(in.id, version)
			problems = append(problems, fmt.Sprintf("%s (%s) failed its check on v%s: %v. %s", in.name, in.platform, version, r.err, rolled))
		}
	}
	if len(problems) > 0 {
		msg := strings.Join(problems, " ") + fmt.Sprintf(" Not updated: the other %s.", countOf(len(rest), "node"))
		c.endRollout("failed", msg)
		go c.deliverNotification("update_failed", "Update stopped", msg, "")
		return
	}
	names := make([]string, len(infos))
	for i, in := range infos {
		names[i] = in.name
	}
	who := strings.Join(names, ", ")
	c.setRollout("rolling", fmt.Sprintf("%s passed; updating the other %d node(s)", who, len(rest)))
	tested := map[string]string{}
	for _, in := range infos {
		tested[in.platform] = in.sum
	}
	replaced := false
	var skipped []string
	for _, id := range rest {
		if err := c.startNodeUpdateTo(id, tested[c.nodePlatform(id)]); err != nil {
			replaced = replaced || errors.Is(err, errReplaced)
			skipped = append(skipped, c.nodeLabel(id)+" ("+err.Error()+")")
		}
	}
	msg := fmt.Sprintf("%s passed the check on v%s; started %d other update(s).", who, versions[0], len(rest)-len(skipped))
	if len(skipped) > 0 {
		msg += " Not started: " + strings.Join(skipped, "; ") + "."
	}
	if replaced { // not done: the callers would go on to the controller, and the page would say all is updated
		c.endRollout("failed", msg+" Start the update again to test the newer release on one node first.")
		return
	}
	c.endRollout("done", msg)
}

// setRolloutChecking marks the rollout as checking once a first node is back. It keeps the first one's id
// in Canary so the page's "updated, checking" chip works for it.
func (c *Controller) setRolloutChecking(in canaryInfo, version string) {
	c.setRollout("checking", fmt.Sprintf("%s is on v%s; checking it", in.name, version))
}

// waitCanaryBack waits for the node to reconnect on version.
// tried says whether the node got as far as restarting into the new version: only then does its not coming back say
// something about the build. A refusal before that (a job that came in, a download that broke off, no room) does not.
func (c *Controller) waitCanaryBack(id, version string) (tried bool, err error) {
	deadline := time.Now().Add(rolloutBackWait)
	for time.Now().Before(deadline) {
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
	if modelErr != nil {
		return modelErr
	}
	return execErr
}

// since is when the node came back on the new version: only a status report received after it counts.
// The controller keeps a node's last report across its restart, and that stale one still says the model
// is ready while the node is in fact reloading it, so a call sent on it fails with inference_unavailable.
func (c *Controller) checkCanaryModel(id string, since time.Time) error {
	start := time.Now()
	deadline := start.Add(rolloutModelWait)
	for {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		c.mu.Unlock()
		if hb != nil && hb.recv.After(since) && hb.InferenceRdy && hb.LoadedModel != "" {
			break
		}
		if time.Now().After(deadline) {
			return errors.New("its model did not load again after the update: load it from the Nodes page, or roll the node back")
		}
		time.Sleep(rolloutPoll)
	}
	loaded := time.Since(start)
	ctx, cancel := context.WithTimeout(context.Background(), rolloutCallWait)
	spec := InferenceSpec{Messages: []ChatMessage{{Role: "user", Content: "Reply with the single word OK."}}, Params: InferenceParams{MaxTokens: 16}}
	_, err := c.runInferenceJob(ctx, id, spec, "Update check", rolloutCallWait)
	cancel()
	if err != nil {
		return fmt.Errorf("a model call failed: %w", err)
	}
	log.Printf("rollout: canary %s model reloaded in %s, test call %s", id, loaded.Round(time.Millisecond), (time.Since(start) - loaded).Round(time.Millisecond))
	return nil
}

func (c *Controller) checkCanaryExec(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), rolloutCallWait)
	out, status, err := c.runExecJob(ctx, id, c.execArgv(id, "echo outpost-check"), nil, "Update check", rolloutCallWait)
	cancel()
	if err != nil {
		return fmt.Errorf("running a command failed: %w", err)
	}
	if out == nil || out.ExitCode != 0 {
		return fmt.Errorf("running a command failed (%s)", status)
	}
	return nil
}

// rollBackCanary sends the node back to its previous version and holds the
// failed version so auto-install does not try it again.
func (c *Controller) rollBackCanary(id, version string) string {
	c.mu.Lock()
	n := c.nodes[id]
	nc := c.peekLiveLocked(id).conn
	to := ""
	if n != nil && n.Hello != nil {
		to = n.Hello.RollbackTo
	}
	c.holdAfterRollbackLocked(version)
	if to != "" && nc != nil {
		c.liveLocked(id).update = &UpdateStatus{Version: to, State: "sent", Updated: time.Now()}
	}
	c.mu.Unlock()
	if to == "" || nc == nil {
		return "It could not be rolled back automatically; use Roll back on the Updates page."
	}
	if err := nc.send("node.rollback", NodeRollback{Version: to}); err != nil {
		return "Rolling it back failed (" + err.Error() + "); use Roll back on the Updates page."
	}
	return "It is being rolled back to v" + to + "."
}
