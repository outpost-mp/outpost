package main

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"slices"
	"sort"
	"strings"
	"time"
)

// "Update everything": the nodes one-first (rollout.go), then the controller, in one click. The controller step
// comes last because it restarts this process; nothing is left to remember afterwards.
type everythingState struct {
	State   string     `json:"state"` // nodes | waiting_tasks | waiting_transfers | controller | done | failed
	Text    string     `json:"text"`
	Started time.Time  `json:"started"`
	Ended   *time.Time `json:"ended,omitempty"`
}

func (e *everythingState) running() bool { return e != nil && e.Ended == nil }

// Timings, shortened by tests.
var (
	everythingPoll     = 250 * time.Millisecond
	everythingTaskWait = 60 * time.Minute // for running tasks to finish before the controller restarts
)

func (c *Controller) setEverything(state, text string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.everything != nil {
		c.everything.State, c.everything.Text = state, text
	}
}

func (c *Controller) endEverything(state, text string) {
	now := time.Now()
	c.mu.Lock()
	if c.everything != nil {
		c.everything.State, c.everything.Text, c.everything.Ended = state, text, &now
	}
	c.mu.Unlock()
	log.Printf("update everything %s: %s", state, text)
	if state == "failed" {
		go c.deliverNotification("update_failed", "Update stopped", text, "")
	}
}

// controllerReleaseLocked is the uploaded release for this controller when it is newer than the running one.
func (c *Controller) controllerReleaseLocked() *Release {
	if inContainer() {
		return nil // container.go
	}
	return c.newerOwnReleaseLocked()
}

// newerOwnReleaseLocked is the stored release for the controller's system when it is newer than the running one, also
// where it cannot be installed because the controller runs in a container.
func (c *Controller) newerOwnReleaseLocked() *Release {
	rel := c.releases[thisPlatform()]
	if rel == nil || compareVersions(rel.Version, Version) <= 0 {
		return nil
	}
	return rel
}

// restartIntoRelease installs rel and restarts the controller into it. It only returns when that failed.
func (c *Controller) restartIntoRelease(rel *Release, tag string) error {
	if inContainer() { // before anything is saved, stopped or installed
		return errors.New("this controller " + msgImageDecides)
	}
	if c.restartHook != nil {
		return c.restartHook(rel)
	}
	if err := c.saveStateBeforeUpdate(rel.Version); err != nil {
		return fmt.Errorf("the controller update was not started: %w", err)
	}
	if _, err := installRelease(c.releasePath(rel.Platform), c.agentDir(), rel.Version, rel.SHA256); err != nil {
		return err
	}
	c.prepareSwitch("update installed")
	relaunch(c.agentDir(), os.Args[1:])
	c.restartFailed()
	log.Printf("%s: controller restart failed; still running %s", tag, Version)
	return errors.New("the controller did not restart; it is still running v" + Version)
}

// startEverything begins the chain. It reports how many nodes will update and whether the controller will.
func (c *Controller) startEverything() (nodes int, controller bool, canary string, err error) {
	c.mu.Lock()
	if c.everything.running() || c.restartHold.active() {
		c.mu.Unlock()
		return 0, false, "", errors.New("an update is already running: wait for it to finish")
	}
	var ids []string
	for id, n := range c.nodes {
		if c.peekLiveLocked(id).conn != nil && c.updateCandidateLocked(n) != nil {
			ids = append(ids, id)
		}
	}
	controller = c.controllerReleaseLocked() != nil
	if len(ids) == 0 && c.rollout.running() { // its last nodes may be back on the new version, with their check still to come
		c.mu.Unlock()
		return 0, false, "", errNodesUpdating
	}
	c.mu.Unlock()
	sort.Strings(ids)
	if len(ids) == 0 && !controller {
		return 0, false, "", errors.New("everything is up to date")
	}
	var ran *rolloutState
	if len(ids) > 0 {
		if ran, err = c.beginRollout(ids); err != nil {
			return 0, false, "", err
		}
		canary = ran.Canary
	}
	c.mu.Lock()
	c.everything = &everythingState{State: "nodes", Text: "Updating the nodes", Started: time.Now()}
	c.mu.Unlock()
	go c.runEverything(ran, ids, controller)
	return len(ids), controller, canary, nil
}

// ownBuildUntriedLocked says whether the build for the controller's own system is still untried although nodes of that
// system were to be updated: none of them could start, and none runs the version from an earlier update.
func (c *Controller) ownBuildUntriedLocked(ran *rolloutState, ids []string) bool {
	if !ran.skippedLocked(thisPlatform()) {
		return false
	}
	own, asked := c.releases[thisPlatform()], false
	for id, n := range c.nodes {
		if n.Local || n.Hello == nil || platformKey(n.Hello.OS, n.Hello.Arch) != thisPlatform() {
			continue
		}
		if own != nil && n.Hello.AgentVersion == own.Version && c.peekLiveLocked(id).conn != nil {
			return false
		}
		asked = asked || slices.Contains(ids, id)
	}
	return asked
}

// runEverything is the rest of the run. ran is its own rollout of the nodes ids, or nil when no node needed one.
func (c *Controller) runEverything(ran *rolloutState, ids []string, controller bool) {
	if ran != nil {
		for {
			c.mu.Lock()
			ended, rs, rt := ran.Ended != nil, ran.State, ran.Text
			c.mu.Unlock()
			if ended {
				if rs != "done" {
					c.endEverything("failed", rt+" The controller was not updated.")
					return
				}
				break
			}
			c.setEverything("nodes", rt)
			time.Sleep(everythingPoll)
		}
		// The controller serves the node downloads: let them finish before it restarts.
		c.waitNodeUpdates(ids, nodeUpdateWait)
	}
	updated := "All nodes are updated"
	if ran != nil && len(ran.Left) > 0 { // written before the rollout ended, and not after
		updated = countOf(len(ran.Left), "node") + " could not be updated: " + strings.Join(ran.Left[:min(10, len(ran.Left))], "; ")
	}
	if !controller {
		c.endEverything("done", updated+".")
		return
	}
	deadline := time.Now().Add(everythingTaskWait)
	for c.tasksBusy() {
		if time.Now().After(deadline) {
			c.endEverything("failed", "Nodes are updated, but tasks are still running, so the controller was not restarted. Press Update everything again when they finish.")
			return
		}
		c.setEverything("waiting_tasks", "Nodes are updated. Waiting for running tasks to finish before restarting the controller.")
		time.Sleep(everythingPoll)
	}
	c.mu.Lock()
	rel := c.controllerReleaseLocked()
	untested := ran.untestedLocked(rel)
	untried := len(ids) > 0 && c.ownBuildUntriedLocked(ran, ids)
	c.mu.Unlock()
	if untested {
		c.endEverything("failed", "The nodes are updated, but "+errReplaced.Error()+", so the controller was not updated. Press Update everything again.")
		return
	}
	if rel != nil && untried {
		c.endEverything("failed", "The controller was not updated, because no node with its system ("+thisPlatform()+") could try v"+rel.Version+" first. Press Update everything again.")
		return
	}
	if rel == nil {
		c.endEverything("done", updated+"; the controller is already current.")
		return
	}
	// Model downloads, uploads and copies to nodes would be cut off: wait for them (restart_hold.go).
	// A task started meanwhile is waited for too.
	h, err := c.holdForTransfers("update everything", rel.Version, true, func(text string) {
		c.setEverything("waiting_transfers", "Nodes are updated. "+text)
	})
	if errors.Is(err, errHoldCancelled) {
		c.endEverything("done", "Nodes are updated; the controller restart was cancelled, so it still runs v"+Version+".")
		return
	}
	if err != nil {
		c.endEverything("failed", "Nodes are updated, but "+err.Error())
		return
	}
	c.mu.Lock()
	rel = c.controllerReleaseLocked() // the wait may have been long: a check may have replaced the release
	untested = ran.untestedLocked(rel)
	rolling := c.rollout.running() // this run's own has ended: somebody began another one meanwhile
	c.mu.Unlock()
	if untested {
		c.endHold(h, "failed", "The controller was not restarted: "+errReplaced.Error()+".")
		c.endEverything("failed", "The nodes are updated, but "+errReplaced.Error()+", so the controller was not updated. Press Update everything again.")
		return
	}
	if rel == nil {
		c.endHold(h, "done", "The controller already runs the newest release.")
		c.endEverything("done", updated+"; the controller is already current.")
		return
	}
	if rolling { // as updateControllerHeld: the restart would end that update, and the checks in it, without a word
		c.endHold(h, "failed", "The controller was not restarted: "+errNodesUpdating.Error()+".")
		c.endEverything("failed", "The controller was not updated: "+errNodesUpdating.Error()+".")
		return
	}
	c.setEverything("controller", fmt.Sprintf("Restarting the controller on v%s", rel.Version))
	if err := c.restartIntoRelease(rel, "update everything"); err != nil {
		c.endHold(h, "failed", "The controller update failed: "+err.Error())
		c.endEverything("failed", "Nodes are updated, but the controller update failed: "+err.Error())
		return
	}
	c.endHold(h, "done", "Restarted") // only reached when a test replaces the restart
	c.endEverything("done", "Everything is updated.")
}

func (c *Controller) handleUpdateEverything(w http.ResponseWriter, r *http.Request) {
	nodes, controller, canary, err := c.startEverything()
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"nodes": nodes, "controller": controller, "canary": c.nodeLabel(canary)})
}
