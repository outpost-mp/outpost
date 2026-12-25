package main

// Nodes on which stable-diffusion.cpp does not start: its program can need a newer processor or a library that the
// machine does not have. A node says so when it tries the program right after the install, and each picture sent there
// failed the same way, also while another node could make it. So the controller remembers it, sends no picture there,
// and puts the one that found it out back in the queue for another node.

import (
	"errors"
	"slices"
	"strings"
	"time"
)

// sdNoRun is one such finding. It counts for that build and that run of the node's program: a new version of either, or
// a restart of the machine (it may have been upgraded), gives the node another try, and so does downloading an image model to it.
type sdNoRun struct {
	build, run, agent string // the build tried, and the node's RunID and Outpost version then
	until             time.Time
}

// sdNoRunFor is how long a finding counts at most: a library can be installed without a restart. A program that was
// killed, or ran out of time, is tried again after blockedFor.
const sdNoRunFor = 24 * time.Hour

// sdNotHere marks the error of an install whose program does not start on the node.
type sdNotHere struct{ error }

func (e sdNotHere) Unwrap() error { return e.error }

func isSDNotHere(err error) bool {
	var e sdNotHere
	return errors.As(err, &e)
}

// saysNotHere says whether a node's words for a failed install are its verdict on the program (checkBinaryRuns), and
// not trouble with the transfer or the disk.
func saysNotHere(err error) bool {
	m := err.Error()
	return !errors.Is(err, errNodeAway) && slices.ContainsFunc([]string{binaryNotHere, binaryNoLib, binaryNoStart, glibcTooOldMarker},
		func(s string) bool { return strings.Contains(m, s) })
}

// noteSDRuns keeps or clears what is known of build on a node, after an install that ended with err.
func (c *Controller) noteSDRuns(id, variant, build string, h *Hello, err error) {
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	if err == nil {
		delete(c.gens.noRun, id+"|"+variant)
		return
	}
	wait := sdNoRunFor
	if strings.Contains(err.Error(), "signal: killed") {
		wait = blockedFor
	}
	if c.gens.noRun == nil {
		c.gens.noRun = map[string]sdNoRun{}
	}
	c.gens.noRun[id+"|"+variant] = sdNoRun{build: build, run: h.RunID, agent: h.AgentVersion, until: time.Now().Add(wait)}
}

// sdNoRunLocked says whether the program is known not to start on a node. c.mu and gens.mu must be held.
func (c *Controller) sdNoRunLocked(id, variant string, h *Hello) bool {
	k, ok := c.gens.noRun[id+"|"+variant]
	if !ok || h.SDRuntime != nil && h.SDRuntime.Variant == variant {
		return false
	}
	rt := c.runtimes["sd-"+variant]
	return rt != nil && rt.Build == k.build && h.RunID == k.run && h.AgentVersion == k.agent && time.Now().Before(k.until)
}

// genBackSoon is how long a node that is gone still counts as one that may make a picture: a restart or an update.
const genBackSoon = 10 * time.Minute

// canDrawLocked says whether a node could make the picture, now or once it is free, resumed or back. not is a node to
// leave out. c.mu and gens.mu must be held.
func (c *Controller) canDrawLocked(rec *GenRec, def *ImageModelDef, not string) bool {
	return slices.ContainsFunc(c.genNodesFramesLocked(def, rec.Width, rec.Height, rec.Frames), func(n GenNode) bool {
		switch {
		case n.ID == not || n.noRun || n.Fit == fitNo:
			return false
		case !n.Online:
			return time.Since(c.peekLiveLocked(n.ID).lastSeen) < genBackSoon
		}
		return n.CanRun || n.Paused
	})
}

// drawsElsewhere says whether another node than this one could make the picture.
func (c *Controller) drawsElsewhere(rec *GenRec, def *ImageModelDef, not string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	return c.canDrawLocked(rec, def, not)
}

// failHopelessLocked ends the queued pictures that only nodes without a working program are left for, and returns their
// requests, to be saved. They would wait for nothing. c.mu and gens.mu must be held.
func (c *Controller) failHopelessLocked() (changed []*GenRec) {
	if len(c.gens.noRun) == 0 {
		return nil
	}
	for _, rec := range c.gens.recs {
		def := imageModel(rec.Model)
		if def == nil || !slices.ContainsFunc(rec.Items, func(it *GenItem) bool { return it.Status == "queued" }) || c.canDrawLocked(rec, def, "") {
			continue
		}
		nodes := c.genNodesFramesLocked(def, rec.Width, rec.Height, rec.Frames)
		i := slices.IndexFunc(nodes, func(n GenNode) bool { return n.Online && n.noRun && n.Fit != fitNo })
		if i < 0 {
			continue // for another reason: it waits, as always
		}
		for _, it := range rec.Items {
			if it.Status == "queued" {
				it.Status, it.Error = "failed", nodes[i].Name+": "+nodes[i].Why
			}
		}
		changed = append(changed, rec)
	}
	return changed
}

// retrySD forgets which nodes the program does not start on when no other node could make the picture: somebody pressed
// Retry, perhaps after installing what was missing.
func (c *Controller) retrySD(rec *GenRec) {
	if def := imageModel(rec.Model); def != nil && !c.drawsElsewhere(rec, def, "") {
		c.gens.mu.Lock()
		clear(c.gens.noRun)
		c.gens.mu.Unlock()
	}
}
