package main

// Models that are only loaded by hand ("Only load manually" on the Models page).
//
// Nothing automatic loads such a model, and while a person has it loaded nothing automatic chooses it: it answers when
// somebody picks it, or the node it runs on, by name. It is on by default for models whose name says that their
// refusals were removed (manualWords), and off for the rest; an admin changes it per model.
//
// This file is the one place that says which models those are. The planners ask manualOnlyLocked: rankBestFit (Pick
// best, a task's models), planOnNodeFilter (chats, ready roles, requests), planNamedModelLocked and planCopyLocked;
// runChatLoad and loadForTask ask once more before anything is loaded. What chooses a node for Auto asks autoWant or
// autoNodes in place of workerNodes. Putting back what a person loaded (a restart, a loan that ends, a pool that forms
// again) is not a choice, and does not ask.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
)

// manualWords are the names that models with their refusals removed go by.
var manualWords = []string{"abliterat", "obliterat", "uncensor", "heretic"}

const manualOnlyWhy = `it is set to "Only load manually"`

// errManualOnly ends a load that no person asked for.
var errManualOnly = errors.New(manualOnlyWhy + " on the Models page")

func manualByName(names ...string) bool {
	return slices.ContainsFunc(names, func(s string) bool {
		s = strings.ToLower(s)
		return slices.ContainsFunc(manualWords, func(w string) bool { return strings.Contains(s, w) })
	})
}

// manualOnly: what a person chose for the model, else what its names say.
func (m *ModelRec) manualOnly() bool {
	if m.LoadManually != nil {
		return *m.LoadManually
	}
	if manualByName(m.Name, m.Label, m.Repo, m.ShareDir) || manualByName(m.HFFiles...) || manualByName(m.SourceURLs...) {
		return true
	}
	return slices.ContainsFunc(m.Files, func(f ModelFile) bool { return manualByName(f.Path) })
}

// manualOnlyLocked says whether the model is only loaded by hand. c.mu must be held.
func (c *Controller) manualOnlyLocked(name string) bool {
	if name == "" {
		return false
	}
	if m := c.models[name]; m != nil {
		return m.manualOnly()
	}
	if ce := catalogEntry(name); ce != nil {
		return manualByName(ce.ID, ce.Label, ce.Repo)
	}
	return manualByName(name)
}

func (c *Controller) isManualOnly(name string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.manualOnlyLocked(name)
}

// nodeByHandLocked: the node runs, or comes back with, a model that only answers when it is picked by name. c.mu must be held.
func (c *Controller) nodeByHandLocked(id string) bool {
	name := c.chatNodeModelLocked(id)
	if n := c.nodes[id]; name == "" && c.peekLiveLocked(id).conn == nil && n != nil && n.LoadPrefs != nil {
		name = n.LoadPrefs.Name // away, for example asleep since before the controller started: what it comes back with
	}
	return c.manualOnlyLocked(name)
}

func (c *Controller) nodeByHand(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.nodeByHandLocked(id)
}

func prefAuto(pref string) bool { return pref == "" || pref == "auto" }

// autoWant adds to want, for Auto, that the node's model may be chosen without being named. For a picked node or model
// it is want itself.
func (c *Controller) autoWant(pref string, want func(string) bool) func(string) bool {
	if !prefAuto(pref) {
		return want
	}
	return func(id string) bool { return !c.nodeByHand(id) && (want == nil || want(id)) }
}

// autoNodes is workerNodes without the nodes whose model has to be picked by name.
func (c *Controller) autoNodes() []string {
	ids := c.workerNodes()
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.DeleteFunc(ids, c.nodeByHandLocked)
}

// onlyByHand is the reason Auto has nothing to answer with although a model is ready: every ready node that passes want
// (nil: any) runs one that has to be picked by name. nil when that is not it.
func (c *Controller) onlyByHand(want func(string) bool) error {
	for _, id := range c.workerNodes() {
		if (want == nil || want(id)) && c.nodeByHand(id) {
			return fmt.Errorf(`%s is loaded but set to "Only load manually", so Auto does not use it: pick it by name, or load another model on the Nodes page`, c.loadedModelOf(id))
		}
	}
	return nil
}

// namedWorkers are the ready nodes that a person chose for this task although their model has to be picked by name: the
// planner, unless Auto chose it, may do any of its work (all); a node that one subtask was sent to only that (one).
func (c *Controller) namedWorkers(t *Task) (all, one []string) {
	t.mu.Lock()
	planner, label := "", t.NodeLabel
	if !t.AutoPlanner {
		planner, _ = strings.CutPrefix(t.Planner, "node:")
	}
	prefer := map[string]bool{}
	for _, s := range t.Subtasks {
		if s.Status == "pending" && s.Prefer != "" {
			prefer[s.Prefer] = true
		}
	}
	t.mu.Unlock()
	for _, id := range c.workersWithLabel(c.workerNodes(), label) {
		switch {
		case id != planner && !prefer[id] || !c.nodeByHand(id):
		case id == planner:
			all = append(all, id)
		default:
			one = append(one, id)
		}
	}
	return all, one
}

// names says whether a person chose the node for the task: as its planner, or for one of its subtasks.
func (t *Task) names(id string) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	return !t.AutoPlanner && t.Planner == "node:"+id ||
		slices.ContainsFunc(t.Subtasks, func(s *SubtaskState) bool { return s.Prefer == id })
}

// takenByHand ends a task's call on a node where somebody loaded a model meanwhile that has to be picked by name. The
// code makes it a problem of the node, so the subtask goes to another one (isNodeProblem).
func (c *Controller) takenByHand(t *Task, id string) error {
	if !c.nodeByHand(id) || t.names(id) {
		return nil
	}
	return errf("model_missing", true, "%s now runs a model that is only used when it is picked by name", c.nodeLabel(id))
}

// POST /api/models/{name}/manual {"manual": true}: an admin's choice for the model, in place of what its name says.
func (c *Controller) handleModelManual(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	var req struct {
		Manual *bool `json:"manual"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || req.Manual == nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	name, note := r.PathValue("name"), ""
	c.mu.Lock()
	m, ok := c.models[name]
	if ok {
		m.LoadManually = req.Manual
		c.saveModelLocked(m)
		for _, rc := range roleLineup(c.settings.Roles) {
			if *req.Manual && note == "" && (rc.Model == name || slices.Contains(rc.Fallbacks, name)) {
				note = "The " + roleTitle(rc.Role) + " role names this model, and no longer loads it. Pick another one for it under Ready models."
			}
		}
	}
	c.mu.Unlock()
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	out := map[string]any{"ok": true}
	if note != "" {
		out["note"] = note
	}
	writeJSON(w, 200, out)
}

func roleTitle(role string) string {
	if role == "" {
		return role
	}
	return strings.ToUpper(role[:1]) + role[1:]
}

// autoReadyLocked says whether a model that Auto may use is loaded. c.mu must be held.
func (c *Controller) autoReadyLocked(loaded map[string]bool) bool {
	for name := range loaded {
		if !c.manualOnlyLocked(name) {
			return true
		}
	}
	return false
}
