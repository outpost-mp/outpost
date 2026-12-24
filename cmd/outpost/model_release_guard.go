package main

// Guards for releasing the controller's copy of a model (Release to a node, Free controller space): the copy stays
// while any node is copying that model, and only one release of a model runs at a time. The Models page shows why
// the buttons are held (handleListModels: "transfers" and "releasing").

import (
	"sort"
	"strings"
	"time"
)

// opStale: a node's copy that has reported nothing for this long no longer holds a release back (a node that
// went away mid-copy must not block it for ever).
const opStale = 10 * time.Minute

// releaseWaitMax is how long a release that has reached its node waits for other nodes' copies to finish before
// it gives up and keeps the controller's copy.
var releaseWaitMax = 6 * time.Hour

func (c *Controller) serveStart(name string) {
	c.mu.Lock()
	c.serveStartLocked(name)
	c.mu.Unlock()
}

func (c *Controller) serveStartLocked(name string) {
	if c.modelServes == nil {
		c.modelServes = map[string]int{}
	}
	c.modelServes[name]++
}

func (c *Controller) serveEnd(name string) {
	if p := recover(); p != nil { // running after a fault: the lock may still be held (crash.go)
		crashNow("serveEnd", p)
	}

	c.mu.Lock()
	if c.modelServes[name]--; c.modelServes[name] <= 0 {
		delete(c.modelServes, name)
	}
	c.mu.Unlock()
}

// copyingNodesLocked names the nodes copying a model right now: a push or load of it that is still fetching.
// c.mu must be held.
func (c *Controller) copyingNodesLocked(name string) []string {
	var out []string
	for id, lv := range c.lives {
		op := lv.op
		if op == nil {
			continue
		}
		if op == nil || op.Target != name || time.Since(op.Updated) > opStale {
			continue
		}
		if c.peekLiveLocked(id).peerCopies != nil && op.Op == "model.push" {
			continue // from other nodes; a file it does take from the controller counts in modelServes
		}
		switch op.Op {
		case "model.push", "model.fetch", "model.load":
		default:
			continue
		}
		switch op.State {
		case "preparing", "downloading", "verifying", "copying":
			out = append(out, c.nodeLabelLocked(id))
		}
	}
	sort.Strings(out)
	return out
}

// transferBusyLocked says why the controller's copy of a model must stay for now, or "". A running release of
// it counts unless ownRelease (the release itself asking). c.mu must be held.
func (c *Controller) transferBusyLocked(name string, ownRelease bool) string {
	if to, ok := c.releasing[name]; ok && !ownRelease {
		return "it is already being released to " + to
	}
	who := c.copyingNodesLocked(name)
	switch {
	case len(who) == 1:
		return who[0] + " is copying it from the controller; try again when it finishes"
	case len(who) > 1:
		return strings.Join(who, ", ") + " are copying it from the controller; try again when they finish"
	case c.modelServes[name] > 0:
		return "a node is copying it from the controller; try again when it finishes"
	}
	return ""
}

// heldCopiesLocked is the Models page's view: model -> why its controller copy is held. c.mu must be held.
func (c *Controller) heldCopiesLocked() map[string]string {
	out := map[string]string{}
	for name, m := range c.models {
		if m.Storage == "direct" || m.Share != "" || m.Source != "" {
			continue
		}
		if why := c.transferBusyLocked(name, false); why != "" {
			out[name] = why
		}
	}
	return out
}

// waitTransfers waits until no other node is copying the model, or gives up after releaseWaitMax.
func (c *Controller) waitTransfers(name string, stop <-chan struct{}) string {
	deadline := time.Now().Add(releaseWaitMax)
	for {
		c.mu.Lock()
		why := c.transferBusyLocked(name, true)
		c.mu.Unlock()
		if why == "" || time.Now().After(deadline) {
			return why
		}
		select {
		case <-stop:
			return "cancelled"
		case <-time.After(min(5*time.Second, time.Until(deadline)+time.Millisecond)):
		}
	}
}
