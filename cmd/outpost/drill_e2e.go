//go:build e2e

package main

import (
	"net/http"
	"sort"
)

// Test builds only: what the cluster drill (testing/cluster_drill.py) cannot see from outside. GET /api/debug/drill
// gives an admin the controller's own counts of work under way: slots held on each node, calls waiting in line,
// model setups, jobs that have not ended. The drill checks that none of them outlives the work it stood for.
func (c *Controller) drillRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/debug/drill", c.authSession(c.handleDrillState))
}

type drillNode struct {
	Online     bool      `json:"online"`
	Reserved   int       `json:"reserved"`
	Slots      int       `json:"slots"`
	Placing    string    `json:"placing,omitempty"`
	PeerCopies []string  `json:"peer_copies,omitempty"`
	LoanBack   []string  `json:"loan_back,omitempty"`
	Loan       *TaskLoan `json:"loan,omitempty"`
	Prefs      string    `json:"prefs,omitempty"`
	Loaded     string    `json:"loaded,omitempty"`
	Ready      bool      `json:"ready"`
	Busy       int       `json:"busy"`
	Jobs       []string  `json:"jobs,omitempty"`
	Op         string    `json:"op,omitempty"`
	OpTarget   string    `json:"op_target,omitempty"`
	OpState    string    `json:"op_state,omitempty"`
	Paused     bool      `json:"paused"`
}

type drillSpot struct {
	User  string   `json:"user"`
	Wants []string `json:"wants"`
}

func (c *Controller) handleDrillState(w http.ResponseWriter, r *http.Request) {
	out := struct {
		Nodes     map[string]*drillNode `json:"nodes"`
		Line      []drillSpot           `json:"line"`
		Pipelines []string              `json:"pipelines"`
		APILoads  []string              `json:"api_loads"`
		Copying   bool                  `json:"copying"`
		Waiters   []string              `json:"waiters"`
		Jobs      map[string]string     `json:"jobs"` // jobs that have not ended: id -> node, kind, status, item
		Releasing map[string]string     `json:"releasing"`
		Serving   int64                 `json:"serving"`
	}{Nodes: map[string]*drillNode{}, Jobs: map[string]string{}, Releasing: map[string]string{}}

	c.line.mu.Lock()
	for _, s := range c.line.in {
		d := drillSpot{User: s.uid, Wants: []string{}}
		for id := range s.wants {
			d.Wants = append(d.Wants, id)
		}
		sort.Strings(d.Wants)
		out.Line = append(out.Line, d)
	}
	c.line.mu.Unlock()

	c.mu.Lock()
	for id, n := range c.nodes {
		lv := c.lives[id]
		if lv == nil {
			lv = &nodeLive{}
		}
		d := &drillNode{Online: lv.conn != nil, Reserved: lv.reserved, Slots: c.slotsLocked(id), PeerCopies: lv.peerCopies,
			LoanBack: lv.loanBack}
		if lv.placing != nil {
			d.Placing = lv.placing.model
		}
		if n.LoadPrefs != nil {
			d.Prefs = n.LoadPrefs.Name
			if ln := n.LoadPrefs.Loan; ln != nil { // a copy: the note is changed in place under c.mu
				cp := *ln
				d.Loan = &cp
			}
		}
		if hb := lv.hb; hb != nil {
			d.Loaded, d.Ready, d.Busy, d.Jobs, d.Paused = hb.LoadedModel, hb.InferenceRdy, hb.InferenceBusy, hb.RunningJobs, hb.Paused
		}
		if lv.op != nil {
			d.Op, d.OpTarget, d.OpState = lv.op.Op, lv.op.Target, lv.op.State
		}
		out.Nodes[id] = d
	}
	for id := range c.pipelines {
		out.Pipelines = append(out.Pipelines, id)
	}
	for m := range c.apiLoads {
		out.APILoads = append(out.APILoads, m)
	}
	out.Copying = c.copies.loading
	for id := range c.waiters {
		out.Waiters = append(out.Waiters, id)
	}
	for id, j := range c.jobs {
		if j.Ended == nil {
			out.Jobs[id] = j.NodeID + " " + j.Kind + " " + j.Status + " " + j.item
		}
	}
	for m, id := range c.releasing {
		out.Releasing[m] = id
	}
	c.mu.Unlock()
	out.Serving = c.serving.Load()
	writeJSON(w, 200, out)
}
