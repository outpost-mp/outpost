package main

// Which nodes write the spare copies of best-of-N (roadmap item best-of-n-better-copies).
//
// A spare copy costs waiting, so it is only worth it from a node whose copy can
// win. A node is left out when its model is two size classes below the main
// writer's, and it sits out when its copies have rarely been picked. The record
// is per node and model, so a new model starts clean, and a node that sits out
// still gets a try now and then: one picked copy brings it back.

import (
	"slices"
	"strings"
)

const (
	copyKeep     = 12 // results remembered per node
	copyJudged   = 8  // results needed before a node can sit out
	copyRarely   = 8  // sits out when picked at most once in this many
	copyTryAfter = 10 // a node that sits out is tried again after this many chances it missed
)

// copyRecord is how a node's copies fared with one model.
type copyRecord struct {
	Model   string `json:"model"`
	Results string `json:"results"`           // the newest last: 1 picked, 0 not
	SatOut  int    `json:"sat_out,omitempty"` // chances missed since it last wrote a spare copy
}

func (r copyRecord) picked() int { return strings.Count(r.Results, "1") }

func (r copyRecord) rarelyWins() bool {
	return len(r.Results) >= copyJudged && r.picked()*copyRarely <= len(r.Results)
}

// recordCopy notes whether a node's copy, written with model, was picked.
func (c *Controller) recordCopy(node, model string, won bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[node]
	if n == nil || model == "" {
		return
	}
	if n.Copies.Model != model {
		n.Copies = copyRecord{Model: model}
	}
	mark := "0"
	if won {
		mark = "1"
		if n.Copies.rarelyWins() { // one picked copy brings it back with a clean record
			n.Copies.Results = ""
		}
	}
	n.Copies.SatOut = 0
	n.Copies.Results += mark
	if over := len(n.Copies.Results) - copyKeep; over > 0 {
		n.Copies.Results = n.Copies.Results[over:]
	}
	c.saveNodesSoonLocked()
}

// copyRecordOf is the node's record with the model it has now, empty for another model.
func (c *Controller) copyRecordOf(node, model string) copyRecord {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[node]; n != nil && n.Copies.Model == model {
		return n.Copies
	}
	return copyRecord{Model: model}
}

// pickCopies chooses the nodes for the spare copies of a subtask that writer
// writes: from fit (the free nodes its files fit on), leaving out models much
// weaker than the writer's and nodes that sit out, except one that is due a try.
// rested lists the nodes that sit out; tell noteRested what was started.
func (c *Controller) pickCopies(writer nodeScore, free, fit []nodeScore) (picked []string, rested []nodeScore) {
	if len(free) < 2 {
		return nil, nil
	}
	var able []nodeScore
	due := ""
	sorted := slices.Clone(fit)
	slices.SortFunc(sorted, func(a, b nodeScore) int {
		if betterNode(a, b) {
			return -1
		}
		return 1
	})
	for _, n := range sorted {
		if !mayReview(writer, n) || n.Tiny && !writer.Tiny {
			continue
		}
		r := c.copyRecordOf(n.ID, n.Model)
		if !r.rarelyWins() {
			able = append(able, n)
			continue
		}
		rested = append(rested, n)
		if due == "" && r.SatOut >= copyTryAfter {
			due = n.ID
		}
	}
	picked = pickExtraNodes(free, able)
	if due != "" {
		if len(picked) >= bonExtras {
			picked = picked[:bonExtras-1]
		}
		picked = append(picked, due)
	}
	return picked, rested
}

// copyRan starts a node's wait over once its spare copy has ended by itself. A copy given up for other work does not
// count as a try.
func (c *Controller) copyRan(node string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if n := c.nodes[node]; n != nil && n.Copies.SatOut != 0 {
		n.Copies.SatOut = 0
		c.saveNodesSoonLocked()
	}
}

// noteRested counts a missed chance for each node that sits out and was not started.
func (c *Controller) noteRested(rested []nodeScore, started []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, s := range rested {
		n := c.nodes[s.ID]
		if n == nil || n.Copies.Model != s.Model || slices.Contains(started, s.ID) {
			continue
		}
		n.Copies.SatOut++
		c.saveNodesSoonLocked()
	}
}
