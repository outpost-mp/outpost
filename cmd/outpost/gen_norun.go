package main

// Nodes on which stable-diffusion.cpp does not start: its program can need a newer processor or a library that the
// machine does not have. A node says so when it tries the program right after the install, and each picture sent there
// failed the same way, also while another node could make it. So the controller remembers it, sends no picture there,
// and puts the one that found it out back in the queue for another node.

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"
)

// sdNoRun is one such finding. It counts for that build and that run of the node's program: a new version of either, or
// a restart of the machine (it may have been upgraded), gives the node another try, and so does downloading an image model to it.
type sdNoRun struct {
	build, run, agent string // the build tried, and the node's RunID and Outpost version then
	until             time.Time
	gen               string // the request whose picture made it crash (noteSDCrash)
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
	if m := err.Error(); strings.Contains(m, binaryTooSlow) || strings.Contains(m, "signal: killed") {
		wait = blockedFor
	}
	if c.gens.noRun == nil {
		c.gens.noRun = map[string]sdNoRun{}
	}
	c.gens.noRun[id+"|"+variant] = sdNoRun{build: build, run: h.RunID, agent: h.AgentVersion, until: time.Now().Add(wait)}
}

// sdNoRunLocked says whether the program is known not to start on a node, in a build new enough for d. c.mu and gens.mu must be held.
func (c *Controller) sdNoRunLocked(id, variant string, h *Hello, d *ImageModelDef) bool {
	k, ok := c.gens.noRun[id+"|"+variant]
	if !ok || h.SDRuntime != nil && h.SDRuntime.Variant == variant && !sdTooOld(h.SDRuntime.Build, d) {
		return false
	}
	rt := c.runtimes["sd-"+variant]
	return rt != nil && rt.Build == k.build && h.RunID == k.run && h.AgentVersion == k.agent && time.Now().Before(k.until)
}

// sdCrashCode is the node's code for a picture that ended because its sd-server crashed (sdCrash).
const sdCrashCode = "crashed"

func sdCrashKey(node, model string) string { return node + "|model:" + model }

// noteSDCrash is told that sd-server crashed on a node while it made a picture of rec, and says whether the node gets no
// more pictures of that model for now, as if the program did not start there. One crash is enough, unless the node
// has made pictures of that model: then it may be an accident or the fault of this request, so it takes a second one
// with another request and no good picture in between, and counts for blockedFor only.
func (c *Controller) noteSDCrash(id string, rec *GenRec) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[id]
	if n == nil || n.Hello == nil {
		return false
	}
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	key, h := sdCrashKey(id, rec.Model), n.Hello
	is := sdNoRun{build: sdBuild(h), run: h.RunID, agent: h.AgentVersion, gen: rec.ID}
	was, again := c.gens.noRun[key]
	again = again && was.build == is.build && was.run == is.run && was.agent == is.agent && was.gen != is.gen
	switch {
	case !c.gens.madeOnLocked(id, rec.Model):
		is.until = time.Now().Add(sdNoRunFor)
	case again:
		is.until = time.Now().Add(blockedFor)
	}
	if c.gens.noRun == nil {
		c.gens.noRun = map[string]sdNoRun{}
	}
	c.gens.noRun[key] = is
	return !is.until.IsZero()
}

// forgetNoRunLocked gives a node another try with every picture model: its graphics card is back, and a crash or a failed
// install from while it was missing says nothing about the program with it. c.mu must be held.
func (c *Controller) forgetNoRunLocked(id string) {
	if c.gens == nil {
		return
	}
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	maps.DeleteFunc(c.gens.noRun, func(k string, _ sdNoRun) bool { return strings.HasPrefix(k, id+"|") })
}

// madeOnLocked says whether one of the kept pictures of a model was made on that node. gens.mu must be held.
func (g *genStore) madeOnLocked(node, model string) bool {
	for _, rec := range g.recs {
		if rec.Model == model && slices.ContainsFunc(rec.Items, func(it *GenItem) bool { return it.Status == "done" && it.Node == node }) {
			return true
		}
	}
	return false
}

func sdBuild(h *Hello) string {
	if h.SDRuntime == nil {
		return ""
	}
	return h.SDRuntime.Build
}

// sdCrashesLocked says whether sd-server is known to crash on a node with a model. The same things as in sdNoRunLocked
// end it. gens.mu must be held.
func (c *Controller) sdCrashesLocked(id, model string, h *Hello) bool {
	k, ok := c.gens.noRun[sdCrashKey(id, model)]
	return ok && sdBuild(h) == k.build && h.RunID == k.run && h.AgentVersion == k.agent && time.Now().Before(k.until)
}

// genBackSoon is how long a node that is gone still counts as one that may make a picture: a restart or an update.
const genBackSoon = 10 * time.Minute

// canDrawLocked says whether a node could make the picture, now or once it is free, resumed or back. not is a node to
// leave out. c.mu and gens.mu must be held.
func (c *Controller) canDrawLocked(rec *GenRec, def *ImageModelDef, not string) bool {
	return slices.ContainsFunc(c.genNodesFramesLocked(def, rec.Width, rec.Height, rec.Frames), func(n GenNode) bool {
		if n.ID == not || n.noRun || n.Fit == fitNo {
			return false
		}
		if h := c.nodes[n.ID].Hello; !hasFeature(h.Features, "node.gen") || rec.Frames > 0 && !hasFeature(h.Features, "node.video") || def.MinBuild > 0 && !hasFeature(h.Features, featGenTune) {
			return false // it has to be updated first
		}
		if !n.Online {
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

// retrySD forgets which nodes the program does not start on when no other node can make the picture now: somebody
// pressed Retry, perhaps after installing what was missing.
func (c *Controller) retrySD(rec *GenRec) {
	def := imageModel(rec.Model)
	if def == nil {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gens.mu.Lock()
	defer c.gens.mu.Unlock()
	if !slices.ContainsFunc(c.genNodesFramesLocked(def, rec.Width, rec.Height, rec.Frames), func(n GenNode) bool { return n.CanRun }) {
		clear(c.gens.noRun)
	}
}

// whyNoNode says for every node why it cannot make a picture, by reason: "Paused: a, b. Offline: c." The ones that only
// have to be resumed or to come back go first.
func whyNoNode(nodes []GenNode) string {
	if len(nodes) == 0 {
		return "There are no nodes yet."
	}
	names := map[string][]string{}
	var order []string
	for _, n := range nodes {
		why := n.Why
		switch {
		case n.Fit == fitNo && why == "offline": // coming back would not help
			why = "Not enough memory for it"
		case strings.HasPrefix(why, "the model does not fit"):
			why = "Not enough memory for it"
		case strings.HasPrefix(why, "stable-diffusion.cpp crashed"):
			why = "The picture program crashed there with this model"
		case strings.HasPrefix(why, "stable-diffusion.cpp does not run"):
			why = "The picture program does not run there"
		case strings.HasPrefix(why, "stable-diffusion.cpp has no") || why == "unsupported OS":
			why = "There is no picture program for this kind of machine"
		case strings.HasPrefix(why, "update this node"):
			why = "Outpost has to be updated there first"
		case why == "":
			why = "Not available"
		default:
			why = strings.ToUpper(why[:1]) + why[1:]
		}
		if names[why] == nil {
			order = append(order, why)
		}
		names[why] = append(names[why], n.Name)
	}
	rank := func(why string) int {
		switch {
		case strings.HasPrefix(why, "Paused"):
			return 0
		case why == "Offline":
			return 1
		}
		return 2
	}
	slices.SortStableFunc(order, func(a, b string) int { return rank(a) - rank(b) })
	var out []string
	for _, why := range order {
		l := names[why]
		s := strings.Join(l[:min(len(l), maxWhyNames)], ", ")
		if more := len(l) - maxWhyNames; more > 0 {
			s += fmt.Sprintf(" and %d more", more)
		}
		out = append(out, why+": "+s+".")
	}
	return strings.Join(out, " ")
}

// maxWhyNames is how many nodes whyNoNode names for one reason.
const maxWhyNames = 6
