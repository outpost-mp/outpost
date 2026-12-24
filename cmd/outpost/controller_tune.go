package main

// "Tune this model" on the controller side: checks the node is free, asks it to run the grid
// (node_tune.go), keeps the progress and the result in memory for the UI, and saves the winning
// settings as the load profile "Tuned: <model>". The node does the work; nothing here is stored
// except that profile.

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

const tuneAskTimeout = 18 * time.Minute

type tuneRun struct {
	Model   string      `json:"model"`
	State   string      `json:"state"` // running | done | failed
	Result  *TuneResult `json:"result,omitempty"`
	Error   string      `json:"error,omitempty"`
	Saved   string      `json:"saved,omitempty"` // the profile name written
	Note    string      `json:"note,omitempty"`  // why nothing was saved, or that the profile list is full
	Started time.Time   `json:"started"`
	Ended   *time.Time  `json:"ended,omitempty"`
}

// tuneBlockedLocked says why a node cannot be tuned now ("" if it can).
func (c *Controller) tuneBlockedLocked(id, model string) string {
	n := c.nodes[id]
	hb := c.peekLiveLocked(id).hb
	switch {
	case n == nil:
		return gone("node")
	case c.peekLiveLocked(id).conn == nil || hb == nil:
		return "the node is offline"
	case hb.Paused:
		return "the node is paused"
	case hb.Engine != "" && hb.EngineManaged:
		return "the node is serving a vLLM model; tuning is for llama.cpp models"
	case hb.Engine != "":
		return "the node uses a model server its owner attached"
	case !c.nodeHasLocked(id, "model.tune"):
		return "the node runs an older Outpost that cannot tune; update it first"
	case n.Benching:
		return "a benchmark or tuning run is already going"
	case hb.InferenceBusy != 0 || c.peekLiveLocked(id).reserved > 0 || c.pipelines[id] != nil:
		return "the node is busy"
	case len(n.Pool) > 0:
		return "the node serves a pooled model"
	case c.lendingToLocked(id) != "":
		return "the node is lending its memory to a pool"
	}
	if n.Hello != nil {
		for _, m := range n.Hello.Models {
			if m.Name == model {
				return ""
			}
		}
	}
	return "the model is not stored on this node"
}

func (c *Controller) handleStartTune(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req TuneArgs
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || req.Model == "" {
		writeJSON(w, 400, map[string]string{"error": "name the model to tune"})
		return
	}
	if req.Ctx < 0 || req.Ctx > 4<<20 {
		writeJSON(w, 400, map[string]string{"error": "that context size is out of range: use 0 for automatic, or up to what the model supports"})
		return
	}
	c.mu.Lock()
	if why := c.tuneBlockedLocked(id, req.Model); why != "" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "Cannot tune now: " + why + "."})
		return
	}
	n := c.nodes[id]
	if req.Ctx == 0 && n.LoadPrefs != nil && n.LoadPrefs.Name == req.Model {
		req.Ctx = n.LoadPrefs.Ctx
	}
	c.liveLocked(id).reserved = exclusive
	n.Benching = true
	run := &tuneRun{Model: req.Model, State: "running", Started: time.Now()}
	c.liveLocked(id).tune = run
	c.mu.Unlock()
	go c.runTune(id, req, run)
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// runTune asks the node and records the outcome; it always frees the node.
func (c *Controller) runTune(id string, req TuneArgs, run *tuneRun) {
	defer c.benchDone(id)
	var res TuneResult
	err := c.ask(id, "model.tune", req, tuneAskTimeout, &res)
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	run.Ended = &now
	if err != nil {
		run.State, run.Error = "failed", explainErr(err)
		if errors.Is(err, errOldNode) {
			run.Error = "this node runs an older Outpost that cannot do this: update it first"
		}
		return
	}
	run.State, run.Result = "done", &res
	n := c.nodes[id]
	if n == nil {
		return
	}
	if !res.Improved && res.Slots <= 1 {
		run.Note = "The defaults were already the best here, so nothing was saved."
		return
	}
	res.Load.Name = req.Model
	name := "Tuned: " + req.Model
	if len(name) > 60 {
		name = strings.TrimSpace(name[:60])
	}
	if upsertProfile(n, LoadProfile{Name: name, Load: res.Load}) {
		run.Saved = name
		c.saveNodesLocked()
	} else {
		run.Note = "This node already has 20 saved settings; delete one to save the result."
	}
}

func (c *Controller) handleGetTune(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	run := c.peekLiveLocked(r.PathValue("id")).tune
	var cp *tuneRun
	if run != nil {
		v := *run
		cp = &v
	}
	c.mu.Unlock()
	writeJSON(w, 200, map[string]any{"run": cp})
}

func (c *Controller) handleCancelTune(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	run := c.peekLiveLocked(id).tune
	c.mu.Unlock()
	if nc == nil || run == nil || run.State != "running" {
		writeJSON(w, 409, map[string]string{"error": "No tuning run is going on this node."})
		return
	}
	if err := nc.send("tune.cancel", struct{}{}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 202, map[string]bool{"ok": true})
}
