package main

// Cluster-wide "Pick best" (Nodes tab header button).
//
// The per-node Pick best button ranks what one node can run (rankBestFit). This
// does the same for every node at once: a preview that proposes one coding model
// per node, then one confirm that loads them. It reuses the per-node ranking, so
// each node's memory, disk, storage limit and target speed count as before.
//
// What it leaves alone, listing the reason in the preview: offline nodes, nodes
// on Manual model control, paused nodes, nodes outside working hours, memory
// pooling members and helpers, and any node that is running a job or already
// setting up a model. Nothing is ever interrupted; the apply step checks again.
//
// Complementing: nodes are handled strongest first. When another model in a
// node's top picks is nearly as good (same fit, at least 60% the size), the node
// takes it if no other node already got it, so the cluster holds different
// models (a second opinion for peer review) instead of copies of one. A node
// never takes a clearly worse model just for variety.

import (
	"context"
	"log"
	"net/http"
	"sort"
	"time"
)

// bestAllVariety is how close in size (as a fraction of the best pick) an
// alternative must be to be taken for variety.
const bestAllVariety = 0.6

// BestAllRow is one node in the preview.
type BestAllRow struct {
	Node     string  `json:"node"`
	Name     string  `json:"name"`
	State    string  `json:"state"`           // change | same | skip
	Why      string  `json:"why,omitempty"`   // reason for a skip
	Model    string  `json:"model,omitempty"` // proposed model
	Label    string  `json:"label,omitempty"`
	Bytes    int64   `json:"bytes,omitempty"`
	Download bool    `json:"download,omitempty"` // the node does not have it on disk yet
	InLib    bool    `json:"in_library,omitempty"`
	Fit      string  `json:"fit,omitempty"`
	Unified  bool    `json:"unified,omitempty"`
	EstTPS   float64 `json:"est_tok_s,omitempty"`
	Prev     string  `json:"prev,omitempty"` // loaded now; unloaded by the change
	Reason   string  `json:"reason,omitempty"`
}

// bestAllSkipLocked says why a node is left out of cluster-wide placement, or "". c.mu must be held.
func (c *Controller) bestAllSkipLocked(id string, n *NodeRec, helpers map[string]bool, now time.Time) string {
	hb := c.peekLiveLocked(id).hb
	switch {
	case c.peekLiveLocked(id).conn == nil || n.Hello == nil || hb == nil:
		return "offline"
	case n.modelControl() == "manual" || !n.chatSwitchOn():
		return "model control is Manual"
	case hb.Paused:
		return "paused"
	case hb.GPUYielding:
		return "a game or another program is using its GPU"
	case hb.Engine != "" && hb.EngineManaged:
		return "serves a vLLM model, which is loaded by hand"
	case hb.Engine != "":
		return "uses a model server its owner attached"
	case len(n.Pool) > 0 || helpers[id]:
		return "part of a memory pool"
	case !n.Hours.open(now):
		return "outside its working hours"
	case c.pipelines[id] != nil || c.claimedLocked(id) || c.stillLoadingLocked(id):
		return "already setting up a model"
	case c.peekLiveLocked(id).reserved > 0 || hb.InferenceBusy != 0:
		return "busy with a job"
	}
	return ""
}

// bestAllRanked is a node's top coding picks, best first. c.mu must be held.
func (c *Controller) bestAllRanked(id string) []LoadOption {
	opts, buildOK := c.loadOptionsFor(id, 3)
	if !buildOK {
		return nil
	}
	var top []LoadOption
	for _, o := range opts {
		if o.Rank > 0 && !o.other {
			top = append(top, o)
		}
	}
	sort.SliceStable(top, func(a, b int) bool { return top[a].Rank < top[b].Rank })
	return top
}

// bestAllPlanLocked builds the preview rows. c.mu must be held.
func (c *Controller) bestAllPlanLocked() []BestAllRow {
	now := time.Now()
	helpers := c.helperNodesLocked()
	var rows []BestAllRow
	type cand struct {
		id  string
		top []LoadOption
	}
	var cands []cand
	for id, n := range c.nodes {
		name := displayName(n)
		if why := c.bestAllSkipLocked(id, n, helpers, now); why != "" {
			rows = append(rows, BestAllRow{Node: id, Name: name, State: "skip", Why: why})
			continue
		}
		top := c.bestAllRanked(id)
		if len(top) == 0 {
			rows = append(rows, BestAllRow{Node: id, Name: name, State: "skip", Why: "no coding model fits it"})
			continue
		}
		cands = append(cands, cand{id, top})
	}
	// Strongest first: the node whose best pick is biggest chooses first.
	sort.SliceStable(cands, func(a, b int) bool {
		if cands[a].top[0].Bytes != cands[b].top[0].Bytes {
			return cands[a].top[0].Bytes > cands[b].top[0].Bytes
		}
		return cands[a].id < cands[b].id
	})
	taken := map[string]bool{}
	for _, cd := range cands {
		n := c.nodes[cd.id]
		pick := cd.top[0]
		if taken[pick.Name] {
			for _, o := range cd.top[1:] {
				if !taken[o.Name] && o.Fit == pick.Fit && !o.SpeedLow && float64(o.Bytes) >= bestAllVariety*float64(pick.Bytes) {
					pick = o
					break
				}
			}
		}
		taken[pick.Name] = true
		row := BestAllRow{Node: cd.id, Name: displayName(n), State: "change", Model: pick.Name, Label: firstNonEmpty(pick.Label, pick.Name),
			Bytes: pick.Bytes, Download: !pick.OnNode, InLib: pick.InLibrary, Fit: pick.Fit, Unified: pick.Unified, EstTPS: pick.EstTPS, Reason: pick.Reason}
		if hb := c.peekLiveLocked(cd.id).hb; hb != nil {
			row.Prev = hb.LoadedModel
			if hb.LoadedModel == pick.Name {
				row.State = "same"
			}
		}
		rows = append(rows, row)
	}
	order := map[string]int{"change": 0, "same": 1, "skip": 2}
	sort.SliceStable(rows, func(a, b int) bool {
		if order[rows[a].State] != order[rows[b].State] {
			return order[rows[a].State] < order[rows[b].State]
		}
		return rows[a].Name < rows[b].Name
	})
	return rows
}

// GET /api/placement/best-all: the proposal, nothing is changed.
func (c *Controller) handleBestAllPreview(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	rows := c.bestAllPlanLocked()
	c.mu.Unlock()
	if rows == nil {
		rows = []BestAllRow{}
	}
	writeJSON(w, 200, map[string]any{"rows": rows})
}

// POST /api/placement/best-all {"picks":[{"node":..,"model":..}]}: starts the loads the person confirmed.
// Each pick is checked again against a fresh plan, so a node that became busy or whose best fit changed is skipped.
func (c *Controller) handleBestAllApply(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Picks []struct {
			Node  string `json:"node"`
			Model string `json:"model"`
		} `json:"picks"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.mu.Lock()
	now := time.Now()
	helpers := c.helperNodesLocked()
	var plans []*chatLoadPlan
	skipped := []map[string]string{}
	for _, p := range req.Picks {
		n := c.nodes[p.Node]
		if n == nil {
			continue
		}
		if why := c.bestAllSkipLocked(p.Node, n, helpers, now); why != "" {
			skipped = append(skipped, map[string]string{"node": displayName(n), "why": why})
			continue
		}
		var o *LoadOption
		for _, x := range c.bestAllRanked(p.Node) {
			if x.Name == p.Model {
				x := x
				o = &x
			}
		}
		if o == nil {
			skipped = append(skipped, map[string]string{"node": displayName(n), "why": "that model is no longer a good fit"})
			continue
		}
		if hb := c.peekLiveLocked(p.Node).hb; hb != nil && hb.LoadedModel == o.Name {
			continue
		}
		plans = append(plans, &chatLoadPlan{Node: p.Node, NodeName: displayName(n), Model: o.Name, Label: firstNonEmpty(o.Label, o.Name), Bytes: o.Bytes,
			Download: !o.OnNode, Prev: c.peekLiveLocked(p.Node).hb.LoadedModel, Why: "Pick best for the whole cluster", byPerson: true})
	}
	for _, plan := range plans {
		c.liftUndoLocked(plan.Node, plan.Model) // a person asks for it there again
	}
	c.mu.Unlock()
	for _, plan := range plans {
		go func(plan *chatLoadPlan) {
			if err := c.runChatLoad(context.Background(), plan); err != nil {
				log.Printf("node %s: cluster Pick best: load %s failed: %v", plan.Node, plan.Model, explainErr(err))
				if noTurn(err) {
					return // something else began to load there in this moment: its progress is what the page shows
				}
				c.setNodeOp(plan.Node, OpStatus{Op: "model.load", Target: plan.Model, State: "failed", Error: explainErr(err)})
			}
		}(plan)
	}
	writeJSON(w, 200, map[string]any{"started": len(plans), "skipped": skipped})
}
