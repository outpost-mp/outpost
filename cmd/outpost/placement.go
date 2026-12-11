package main

// Hands-off model placement (roadmap row 25).
//
// Chat, tasks, the API and pictures ask for a role (coding, general, vision, ...)
// instead of a node. This file holds what they share: the placement mode, the
// role lineup, a log of every automatic model change (with Undo) and the
// "ready models" status the Models page shows.
//
// Modes (Settings.Placement):
//   - "" or "auto": chat and the API load, download and (when space is short)
//     remove models by themselves. Downloads under the auto limit (20 GB by
//     default) go ahead without a prompt; bigger ones still ask.
//   - "ask": the earlier behaviour, a countdown prompt before every download.
//   - "loaded": nothing is switched; whatever is loaded answers.
//
// A node can still opt out: Model control "Manual" (both NodeRec.ChatSwitch and
// NodeRec.TaskModels false) means Outpost never changes that node's model.
//
// lineupFill and the role status are pure over the controller's state so they
// can be tested without a cluster.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"sync"
	"time"
)

const (
	placeAuto   = "auto"
	placeAsk    = "ask"
	placeLoaded = "loaded"
)

// defaultPlaceAutoGB is the biggest download chat and the API start without asking.
const defaultPlaceAutoGB = 20

// placeLogMax is how many changes the log keeps.
const placeLogMax = 200

// placementMode is the saved mode with "" meaning auto.
func placementMode(s Settings) string {
	switch s.Placement {
	case placeAsk, placeLoaded:
		return s.Placement
	}
	return placeAuto
}

// placementAutoBytes is the largest download that goes ahead without a prompt.
func placementAutoBytes(s Settings) int64 {
	gb := s.PlacementAutoGB
	if gb <= 0 {
		gb = defaultPlaceAutoGB
	}
	return int64(gb) << 30
}

// Roles Outpost keeps ready.
const (
	roleCoding     = "coding"
	roleGeneral    = "general"
	roleVision     = "vision"
	roleEmbeddings = "embeddings"
	rolePictures   = "pictures"
)

var placeRoles = []string{roleCoding, roleGeneral, roleVision, roleEmbeddings, rolePictures}

// RoleCfg is one row of the lineup. Model "" is Auto (the best fit); Keep is
// "always" (filled on an idle empty node without being asked) or "demand".
type RoleCfg struct {
	Role  string `json:"role"`
	Model string `json:"model,omitempty"`
	Keep  string `json:"keep,omitempty"`
}

func defaultRoleKeep(role string) string {
	if role == roleCoding || role == roleGeneral {
		return "always"
	}
	return "demand"
}

// roleLineup returns the five roles in order, with saved settings applied.
func roleLineup(saved []RoleCfg) []RoleCfg {
	by := map[string]RoleCfg{}
	for _, r := range saved {
		by[r.Role] = r
	}
	out := make([]RoleCfg, 0, len(placeRoles))
	for _, role := range placeRoles {
		r := by[role]
		r.Role = role
		if r.Keep != "always" && r.Keep != "demand" {
			r.Keep = defaultRoleKeep(role)
		}
		out = append(out, r)
	}
	return out
}

func roleNeed(role string) string {
	switch role {
	case roleCoding:
		return needCoding
	case roleVision:
		return needVision
	case roleGeneral:
		return needGeneral
	}
	return ""
}

// ---- the log ----

// PlaceEvent is one automatic model change.
type PlaceEvent struct {
	ID       string    `json:"id"`
	At       time.Time `json:"at"`
	Node     string    `json:"node"`
	NodeName string    `json:"node_name,omitempty"`
	Action   string    `json:"action"` // load | download | unload | remove
	Model    string    `json:"model"`
	Label    string    `json:"label,omitempty"`
	Prev     string    `json:"prev,omitempty"` // the model replaced by a load, for Undo
	Why      string    `json:"why"`            // "for a chat message", `for task "x"`, "kept ready", "unused for 30 min" ...
	Undone   bool      `json:"undone,omitempty"`
}

type placementState struct {
	mu     sync.Mutex
	events []PlaceEvent
	loaded bool
}

func (c *Controller) placeLogPath() string { return filepath.Join(c.dataDir, "placement_log.json") }

// placeLoadLocked reads the log once. p.mu must be held.
func (c *Controller) placeLoadLocked() {
	if c.place.loaded {
		return
	}
	c.place.loaded = true
	if b, err := os.ReadFile(c.placeLogPath()); err == nil {
		_ = json.Unmarshal(b, &c.place.events)
	}
}

// recordPlace appends an event and saves the log. Safe to call with or without c.mu.
func (c *Controller) recordPlace(ev PlaceEvent) {
	ev.ID, ev.At = randHex(6), time.Now()
	if ev.NodeName == "" {
		ev.NodeName = c.nodeLabel(ev.Node)
	}
	c.place.mu.Lock()
	defer c.place.mu.Unlock()
	c.placeLoadLocked()
	c.place.events = append(c.place.events, ev)
	if len(c.place.events) > placeLogMax {
		c.place.events = c.place.events[len(c.place.events)-placeLogMax:]
	}
	if c.dataDir != "" {
		b, _ := json.Marshal(c.place.events)
		_ = writeFileAtomic(c.placeLogPath(), b, 0o600)
	}
}

// placeEvents returns the log, newest first.
func (c *Controller) placeEvents() []PlaceEvent {
	c.place.mu.Lock()
	defer c.place.mu.Unlock()
	c.placeLoadLocked()
	out := make([]PlaceEvent, len(c.place.events)) // never nil: the page reads .length
	for i, e := range c.place.events {
		out[len(out)-1-i] = e
	}
	return out
}

// recordLoad logs a finished load or download.
func (c *Controller) recordLoad(plan *chatLoadPlan) {
	act := "load"
	if plan.Download {
		act = "download"
	}
	c.recordPlace(PlaceEvent{Node: plan.Node, Action: act, Model: plan.Model, Label: plan.Label, Prev: plan.Prev, Why: plan.Why})
}

// ---- manual nodes ----

// modelControl is "manual" when both switches are explicitly off, else "auto".
func (n *NodeRec) modelControl() string {
	if n.ChatSwitch != nil && !*n.ChatSwitch && n.TaskModels != nil && !*n.TaskModels {
		return "manual"
	}
	return "auto"
}

// setModelControl sets both switches from one choice.
func (n *NodeRec) setModelControl(mode string) {
	on := mode != "manual"
	n.ChatSwitch, n.TaskModels = &on, &on
}

// ---- role status ----

// RoleNode is a node holding a model for a role.
type RoleNode struct {
	Node  string  `json:"node"`
	Name  string  `json:"name"`
	Model string  `json:"model"`
	Tps   float64 `json:"tps,omitempty"`
}

// RoleStatus is one row of the Ready models card.
type RoleStatus struct {
	RoleCfg
	Nodes []RoleNode `json:"nodes"`
	State string     `json:"state"` // ready | demand | missing
}

// roleStatusLocked says where each role is served now. c.mu must be held.
func (c *Controller) roleStatusLocked() []RoleStatus {
	var out []RoleStatus
	ids := make([]string, 0, len(c.nodes))
	for id := range c.nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, cfg := range roleLineup(c.settings.Roles) {
		rs := RoleStatus{RoleCfg: cfg, Nodes: []RoleNode{}}
		for _, id := range ids {
			n := c.nodes[id]
			hb := c.lastHB[id]
			if c.conns[id] == nil || hb == nil || hb.LoadedModel == "" || !(hb.InferenceRdy || hb.IdleUnloaded || hb.GPUYielding) { // a model stopped for idleness or a game wakes on the next request
				continue
			}
			if need := roleNeed(cfg.Role); need != "" && c.modelSuitsLocked(need, hb.LoadedModel) {
				if cfg.Model != "" && cfg.Model != hb.LoadedModel {
					continue
				}
				rn := RoleNode{Node: id, Name: n.Name, Model: hb.LoadedModel}
				if n.Bench != nil {
					rn.Tps = n.Bench.TokPerSec
				}
				rs.Nodes = append(rs.Nodes, rn)
			}
		}
		if cfg.Role == roleEmbeddings {
			for _, m := range embeddingNamesLocked(c) {
				rs.Nodes = append(rs.Nodes, RoleNode{Model: m})
			}
		}
		switch {
		case len(rs.Nodes) > 0:
			rs.State = "ready"
		case cfg.Keep == "always":
			rs.State = "missing"
		default:
			rs.State = "demand"
		}
		out = append(out, rs)
	}
	return out
}

func embeddingNamesLocked(c *Controller) []string {
	var out []string
	for _, m := range c.models {
		if m.Status == "ready" && isEmbeddingName(m.Name) {
			out = append(out, m.Name)
		}
	}
	sort.Strings(out)
	return out
}

// manualNodesLocked names the nodes Outpost never changes. c.mu must be held.
func (c *Controller) manualNodesLocked() []string {
	var out []string
	for _, n := range c.nodes {
		if n.modelControl() == "manual" {
			out = append(out, n.Name)
		}
	}
	sort.Strings(out)
	return out
}

// ---- keeping roles ready ----

// fillLineup loads a model for each "always ready" role that nothing serves,
// but only onto an idle node that has no model loaded: it never replaces a
// model that is serving something. Returns what it started, for tests.
func (c *Controller) fillLineup(ctx context.Context) []string {
	c.mu.Lock()
	if placementMode(c.settings) != placeAuto {
		c.mu.Unlock()
		return nil
	}
	status := c.roleStatusLocked()
	c.mu.Unlock()
	var started []string
	for _, rs := range status {
		need := roleNeed(rs.Role)
		if rs.Keep != "always" || rs.State != "missing" || need == "" {
			continue
		}
		plan := c.planEmptyNode(need, rs.Model)
		if plan == nil {
			continue
		}
		if plan.Download && plan.Bytes > placementAutoBytes(c.currentSettings()) {
			continue
		}
		started = append(started, plan.Node+":"+plan.Model)
		plan.Why = "kept ready (" + rs.Role + ")"
		_ = c.runChatLoad(ctx, plan)
	}
	return started
}

func (c *Controller) currentSettings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

// planEmptyNode is planChatLoad restricted to online, idle nodes with no model loaded.
func (c *Controller) planEmptyNode(need, only string) *chatLoadPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	helpers := c.helperNodesLocked()
	var best *chatLoadPlan
	for id, n := range c.nodes {
		hb := c.lastHB[id]
		if !n.chatSwitchOn() || c.conns[id] == nil || n.Hello == nil || hb == nil || hb.LoadedModel != "" {
			continue
		}
		if hb.Paused || c.pipelines[id] != nil || c.reserved[id] > 0 || len(n.Pool) > 0 || helpers[id] || !n.Hours.open(now) {
			continue
		}
		p, _ := c.planOnNodeFilter(id, n, hb, need, only, false)
		if p == nil || p.class == 2 {
			continue // an empty node never needs removals here
		}
		if best == nil || p.class < best.class || (p.class == best.class && p.Bytes < best.Bytes) {
			best = p
		}
	}
	return best
}

// placementLoop keeps the lineup filled. It looks every few minutes; a missing
// role is only ever put on a node that is idle and empty, so it is cheap and safe.
func (c *Controller) placementLoop(ctx context.Context) {
	t := time.NewTicker(3 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			c.fillLineup(ctx)
		}
	}
}

// ensureModelReady makes sure a library model named by an API client is loaded
// somewhere, loading it on an idle node in auto mode instead of answering 404.
// It returns nil when a node has it (or nothing can be done: the caller then
// gets the usual error).
func (c *Controller) ensureModelReady(ctx context.Context, model string) error {
	if model == "" {
		return nil
	}
	c.mu.Lock()
	if placementMode(c.settings) != placeAuto {
		c.mu.Unlock()
		return nil
	}
	for id := range c.nodes {
		if hb := c.lastHB[id]; hb != nil && hb.LoadedModel == model {
			c.mu.Unlock()
			return nil
		}
	}
	m := c.models[model]
	ready := m != nil && m.Status == "ready"
	c.mu.Unlock()
	if !ready {
		return nil
	}
	plan := c.planNamedModel(model)
	if plan == nil || (plan.Download && plan.Bytes > placementAutoBytes(c.currentSettings())) {
		return nil
	}
	plan.Why = "asked for through the API"
	return c.runChatLoad(ctx, plan)
}

// planNamedModel finds an idle, allowed node that can load a specific model.
func (c *Controller) planNamedModel(model string) *chatLoadPlan {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	helpers := c.helperNodesLocked()
	var best *chatLoadPlan
	for id, n := range c.nodes {
		hb := c.lastHB[id]
		if !n.chatSwitchOn() || c.conns[id] == nil || n.Hello == nil || hb == nil || hb.Engine != "" {
			continue
		}
		if hb.Paused || c.pipelines[id] != nil || c.reserved[id] > 0 || len(n.Pool) > 0 || helpers[id] || !n.Hours.open(now) {
			continue
		}
		if hb.LoadedModel != "" && now.Sub(c.chatSw.switchedAt(id)) < chatSwitchCool {
			continue
		}
		p, _ := c.planOnNodeFilter(id, n, hb, "", model, true)
		if p == nil {
			continue
		}
		if best == nil || p.class < best.class || (p.class == best.class && p.Bytes < best.Bytes) {
			best = p
		}
	}
	return best
}

// ---- HTTP ----

type placementView struct {
	Mode    string       `json:"mode"`
	AutoGB  int          `json:"auto_gb"`
	Roles   []RoleStatus `json:"roles"`
	Manual  []string     `json:"manual_nodes"`
	Events  []PlaceEvent `json:"events"`
	Version int          `json:"v"`
}

func (c *Controller) handleGetPlacement(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	v := placementView{Mode: placementMode(c.settings), AutoGB: int(placementAutoBytes(c.settings) >> 30),
		Roles: c.roleStatusLocked(), Manual: c.manualNodesLocked(), Version: 1}
	c.mu.Unlock()
	v.Events = c.placeEvents()
	if v.Manual == nil {
		v.Manual = []string{}
	}
	if len(v.Events) > 50 {
		v.Events = v.Events[:50]
	}
	writeJSON(w, 200, v)
}

func (c *Controller) handleSavePlacement(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode   *string   `json:"mode"`
		AutoGB *int      `json:"auto_gb"`
		Roles  []RoleCfg `json:"roles"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return
	}
	if req.Mode != nil && *req.Mode != placeAuto && *req.Mode != placeAsk && *req.Mode != placeLoaded {
		writeJSON(w, 400, map[string]string{"error": "mode must be auto, ask or loaded"})
		return
	}
	if req.AutoGB != nil && (*req.AutoGB < 1 || *req.AutoGB > 1000) {
		writeJSON(w, 400, map[string]string{"error": "the download limit must be 1 to 1000 GB"})
		return
	}
	for _, rc := range req.Roles {
		ok := false
		for _, role := range placeRoles {
			ok = ok || rc.Role == role
		}
		if !ok || (rc.Keep != "" && rc.Keep != "always" && rc.Keep != "demand") {
			writeJSON(w, 400, map[string]string{"error": "unknown role or keep value"})
			return
		}
	}
	c.mu.Lock()
	if req.Mode != nil {
		c.settings.Placement = *req.Mode
		if *req.Mode == placeAuto {
			c.settings.Placement = ""
		}
	}
	if req.AutoGB != nil {
		c.settings.PlacementAutoGB = *req.AutoGB
	}
	if req.Roles != nil {
		c.settings.Roles = req.Roles
	}
	err := c.saveSettingsLocked()
	c.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.handleGetPlacement(w, r)
}

// handlePlacementUndo reverses one logged change: a load puts the previous
// model back (or unloads), an unload loads the model again.
func (c *Controller) handlePlacementUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return
	}
	var ev *PlaceEvent
	c.place.mu.Lock()
	c.placeLoadLocked()
	for i := range c.place.events {
		if c.place.events[i].ID == req.ID {
			e := c.place.events[i]
			ev = &e
		}
	}
	c.place.mu.Unlock()
	if ev == nil || ev.Undone {
		writeJSON(w, 404, map[string]string{"error": "that change is not in the log, or was already undone"})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), chatLoadTimeout)
	defer cancel()
	var err error
	switch ev.Action {
	case "load", "download":
		if ev.Prev != "" {
			err = c.loadForTask(ctx, ev.Node, ev.Prev)
		} else {
			err = c.unloadForTask(ev.Node)
		}
	case "unload":
		err = c.loadForTask(ctx, ev.Node, ev.Model)
	default:
		err = errors.New("removed models can't be undone here; load it again from the Models page")
	}
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	c.place.mu.Lock()
	for i := range c.place.events {
		if c.place.events[i].ID == req.ID {
			c.place.events[i].Undone = true
		}
	}
	if c.dataDir != "" {
		b, _ := json.Marshal(c.place.events)
		_ = writeFileAtomic(c.placeLogPath(), b, 0o600) // inside the lock, as recordPlace does, so an older list is never saved last
	}
	c.place.mu.Unlock()
	back := orNothing(ev.Prev) // what the node holds after the undo
	if ev.Action == "unload" {
		back = ev.Model
	}
	c.recordPlace(PlaceEvent{Node: ev.Node, Action: "load", Model: back, Why: fmt.Sprintf("undo of %s", ev.Action)})
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) placementRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/placement", c.auth(c.handleGetPlacement))
	mux.HandleFunc("POST /api/placement", c.authSession(c.handleSavePlacement))
	mux.HandleFunc("POST /api/placement/undo", c.authSession(c.handlePlacementUndo))
	mux.HandleFunc("GET /api/placement/best-all", c.auth(c.handleBestAllPreview))
	mux.HandleFunc("POST /api/placement/best-all", c.authSession(c.handleBestAllApply))
}
