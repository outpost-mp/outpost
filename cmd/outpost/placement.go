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
	"regexp"
	"slices"
	"sort"
	"strings"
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
// Fallbacks are library models tried in order when Model (or the Auto pick)
// cannot be placed on any node or fails to load (coding, general and vision only).
type RoleCfg struct {
	Role      string   `json:"role"`
	Model     string   `json:"model,omitempty"`
	Keep      string   `json:"keep,omitempty"`
	Fallbacks []string `json:"fallbacks,omitempty"`
}

// roleMaxFallbacks is the longest fallback list a role keeps.
const roleMaxFallbacks = 3

// roleTakesFallbacks: embeddings have none because vectors from two models
// cannot share an index, and pictures do not use the lineup's model at all.
func roleTakesFallbacks(role string) bool {
	return role == roleCoding || role == roleGeneral || role == roleVision
}

// cleanFallbacks drops blanks, repeats and the role's own model, and keeps at most roleMaxFallbacks.
func cleanFallbacks(role, model string, in []string) []string {
	if !roleTakesFallbacks(role) {
		return nil
	}
	var out []string
	seen := map[string]bool{model: true, "": true}
	for _, m := range in {
		if seen[m] || len(out) >= roleMaxFallbacks {
			continue
		}
		seen[m] = true
		out = append(out, m)
	}
	return out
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
		r.Fallbacks = cleanFallbacks(role, r.Model, r.Fallbacks)
		out = append(out, r)
	}
	return out
}

// needRole is roleNeed backwards: the lineup role chat's need maps to.
func needRole(need string) string {
	switch need {
	case needCoding:
		return roleCoding
	case needVision:
		return roleVision
	case needGeneral:
		return roleGeneral
	}
	return ""
}

// roleCfgLocked is the saved lineup row for a role. c.mu must be held.
func (c *Controller) roleCfgLocked(role string) RoleCfg {
	for _, r := range roleLineup(c.settings.Roles) {
		if r.Role == role {
			return r
		}
	}
	return RoleCfg{Role: role}
}

// roleServesLocked says whether a loaded model serves a role row: as its own
// model (a suitable model when Auto, the pinned one when pinned) or as one of
// its fallbacks. A loaded fallback counts as serving the role, so nothing keeps
// trying the first choice and churning models while it cannot load. c.mu must be held.
func (c *Controller) roleServesLocked(cfg RoleCfg, need, loaded string) (serves, fallback bool) {
	if loaded == "" || c.manualOnlyLocked(loaded) {
		return false, false
	}
	if cfg.Model == "" && c.modelSuitsLocked(need, loaded) || cfg.Model == loaded && c.modelMayServeLocked(need, loaded) {
		return true, false
	}
	for _, f := range cfg.Fallbacks {
		if f == loaded {
			return true, true
		}
	}
	return false, false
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
	Why      string    `json:"why"`            // "for a chat message", "for {task}", "kept ready", "unused for 30 min" ...
	// Task is the task a change was made for. Its title is not kept in the log, which everyone reads: where Why
	// says {task}, the owner and admins are shown the title and others "a task" (placeEventsFor).
	Task   string `json:"task,omitempty"`
	Undone bool   `json:"undone,omitempty"`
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

// savedTaskTitle matches a title that a version before the Task field wrote into the log.
var savedTaskTitle = regexp.MustCompile(`task ".*"`)

// placeEventsFor is the log as u may read it.
func (c *Controller) placeEventsFor(u *User) []PlaceEvent {
	out := c.placeEvents() // a copy: the saved log keeps {task}
	for i := range out {
		e := &out[i]
		name := "a task"
		if e.Task != "" {
			if t := c.getTask(e.Task); t != nil {
				t.mu.Lock()
				title, owner := t.Title, t.Owner
				t.mu.Unlock()
				if u.Role == roleAdmin || owns(u.ID, owner) {
					name = fmt.Sprintf("task %q", title)
				}
			}
		} else if u.Role != roleAdmin {
			e.Why = savedTaskTitle.ReplaceAllString(e.Why, name)
		}
		if name == "a task" {
			e.Task = ""
		}
		e.Why = strings.ReplaceAll(e.Why, "{task}", name)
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
	Node     string  `json:"node"`
	Name     string  `json:"name"`
	Model    string  `json:"model"`
	Tps      float64 `json:"tps,omitempty"`
	Fallback bool    `json:"fallback,omitempty"` // a fallback model serves the role here
}

// RoleStatus is one row of the Ready models card.
type RoleStatus struct {
	RoleCfg
	Nodes []RoleNode `json:"nodes"`
	State string     `json:"state"` // ready | fallback (only fallbacks serve it) | demand | missing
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
			hb := c.peekLiveLocked(id).hb
			if c.peekLiveLocked(id).conn == nil || hb == nil || hb.LoadedModel == "" || !(hb.InferenceRdy || hb.IdleUnloaded || hb.GPUYielding) { // a model stopped for idleness or a game wakes on the next request
				continue
			}
			if need := roleNeed(cfg.Role); need != "" {
				ok, fb := c.roleServesLocked(cfg, need, hb.LoadedModel)
				if !ok || need == needVision && c.noPicturesLocked(id, hb.LoadedModel) {
					continue
				}
				rn := RoleNode{Node: id, Name: n.Name, Model: hb.LoadedModel, Fallback: fb}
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
		allFallback := len(rs.Nodes) > 0
		for _, rn := range rs.Nodes {
			allFallback = allFallback && rn.Fallback
		}
		switch {
		case allFallback:
			rs.State = "fallback"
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
		if m.Status == "ready" && m.kind() == kindEmbedding {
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

// lineupLoad is a load that fillLineup has just made.
type lineupLoad struct{ node, model string }

// roleToFill is the role's row and the download limit as they are now, and whether the role still needs a model: a load
// takes up to an hour, in which the settings and what the nodes run may change. loaded are this pass's own loads, which
// the nodes may not have reported yet.
func (c *Controller) roleToFill(role string, loaded []lineupLoad) (rs RoleStatus, limit int64, ok bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	need := roleNeed(role)
	if placementMode(c.settings) != placeAuto || need == "" {
		return rs, 0, false
	}
	for _, st := range c.roleStatusLocked() {
		if st.Role == role {
			rs = st
		}
	}
	if rs.Keep != "always" || rs.State != "missing" {
		return rs, 0, false
	}
	for _, l := range loaded {
		hb := c.peekLiveLocked(l.node).hb
		if c.peekLiveLocked(l.node).conn == nil || (hb != nil && hb.LoadedModel != "") {
			continue // gone, or it has reported and roleStatusLocked counted what it runs
		}
		if serves, _ := c.roleServesLocked(rs.RoleCfg, need, l.model); serves {
			return rs, 0, false
		}
	}
	return rs, placementAutoBytes(c.settings), true
}

// fillLineup loads a model for each "always ready" role that nothing serves,
// but only onto an idle node that has no model loaded: it never replaces a
// model that is serving something. Returns what it started, for tests.
func (c *Controller) fillLineup(ctx context.Context) []string {
	var started []string
	var loaded []lineupLoad
	for _, role := range placeRoles {
		rs, _, ok := c.roleToFill(role, loaded)
		if !ok {
			continue
		}
		// The role's own model first, then its fallbacks in order. A plan that
		// cannot be placed (no idle empty node fits it, or its download is over
		// the limit) or a load that fails moves on to the next one.
		first := firstNonEmpty(rs.Model, "the best fit")
		why := ""
		for i, only := range append([]string{rs.Model}, rs.Fallbacks...) {
			_, limit, ok := c.roleToFill(role, loaded)
			if !ok {
				break
			}
			plan, left := c.planEmptyNode(roleNeed(role), only, i > 0)
			if plan == nil || (plan.Download && plan.Bytes > limit) {
				switch {
				case i > 0:
				case plan != nil:
					why = fmt.Sprintf("%s is over the %s download limit", plan.Label, humanBytes(limit))
				case left != "":
					why = left + " is left alone for now, because it failed to load or its load was undone"
				case c.isManualOnly(rs.Model):
					why = first + " is only loaded manually"
				default:
					why = first + " fits no idle node"
				}
				continue
			}
			plan.Why = "kept ready (" + role + ")"
			if i > 0 {
				plan.Why += ", fallback: " + why
			}
			started = append(started, plan.Node+":"+plan.Model)
			err := c.runChatLoad(ctx, plan)
			if err == nil {
				loaded = append(loaded, lineupLoad{plan.Node, plan.Model})
				break
			}
			if ctx.Err() != nil {
				return started
			}
			c.noteLoadFailed(plan.Node, plan.Model, err)
			if i == 0 {
				why = fmt.Sprintf("%s failed to load on %s (%v)", plan.Label, plan.NodeName, err)
			}
		}
	}
	return started
}

func (c *Controller) currentSettings() Settings {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.settings
}

// planEmptyNode is planChatLoadWith restricted to online, idle nodes with no model loaded.
// With anyKind a named model (a role's fallback) need not suit need. A node whose pick was turned down there
// (placement_skip.go) is passed over; left names such a pick when there is no plan.
func (c *Controller) planEmptyNode(need, only string, anyKind bool) (best *chatLoadPlan, left string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	helpers := c.helperNodesLocked()
	for id, n := range c.nodes {
		// A role is only ever put on a node that runs nothing and is not about to (place_rules.go). A node on loan
		// that runs nothing (the borrowed model failed to start) is about to get its own model back: a role's model
		// there would end the loan, and the node's own model would be gone for good.
		if l := c.nodeLookLocked(id, helpers, now); l.never() != "" || l.wait() != "" || l.loaded != "" || l.lent {
			continue
		}
		hb := c.peekLiveLocked(id).hb
		p, _ := c.planOnNodeFilter(id, n, hb, need, only, anyKind && only != "", false)
		if p == nil || p.class == 2 {
			continue // an empty node never needs removals here
		}
		if c.turnedDownLocked(id, p.Model, now) {
			left = p.Label
			continue
		}
		if best == nil || p.class < best.class || (p.class == best.class && p.Bytes < best.Bytes) {
			best = p
		}
	}
	return best, left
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
	v.Events = c.placeEventsFor(c.me(r))
	if v.Manual == nil {
		v.Manual = []string{}
	}
	if len(v.Events) > 50 {
		v.Events = v.Events[:50]
	}
	writeJSON(w, 200, v)
}

// badRoleModelLocked says which model in a lineup a role could never use, or "". The page sends the whole lineup with every
// change, so a model that is saved for its role already is let through: an old choice must not keep the other roles from
// being saved. c.mu must be held.
func (c *Controller) badRoleModelLocked(roles []RoleCfg) string {
	for _, rc := range roles {
		saved := c.roleCfgLocked(rc.Role)
		need := roleNeed(rc.Role)
		if m := rc.Model; m != "" && m != saved.Model {
			switch {
			case c.manualOnlyLocked(m):
				return m + ` is set to "Only load manually", so it can't be used for ` + roleTitle(rc.Role) + ": change that in its menu in the library first"
			case need != "" && isAuxName(m):
				return m + " is not a chat model, so it can't be used for " + roleTitle(rc.Role)
			case need == needVision && !c.modelMayServeLocked(need, m):
				return m + " can't read images, so it can't be used for Vision"
			}
		}
		for _, f := range rc.Fallbacks {
			switch {
			case slices.Contains(saved.Fallbacks, f):
			case c.manualOnlyLocked(f):
				return f + ` is set to "Only load manually", so it can't be a fallback: change that in its menu in the library first`
			case isAuxName(f):
				return f + " is not a chat model, so it can't be a fallback"
			case rc.Role == roleVision && !c.modelMayServeLocked(needVision, f):
				return f + " can't read images, so it can't be a Vision fallback"
			}
		}
	}
	return ""
}

func (c *Controller) handleSavePlacement(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Mode   *string   `json:"mode"`
		AutoGB *int      `json:"auto_gb"`
		Roles  []RoleCfg `json:"roles"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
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
			writeJSON(w, 400, map[string]string{"error": "unknown role or keep value: reload the page, or check the API call against the docs"})
			return
		}
		if len(rc.Fallbacks) > roleMaxFallbacks {
			writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("a role takes at most %d fallback models", roleMaxFallbacks)})
			return
		}
	}
	c.mu.Lock()
	bad := c.badRoleModelLocked(req.Roles)
	c.mu.Unlock()
	if bad != "" {
		writeJSON(w, 400, map[string]string{"error": bad})
		return
	}
	for i := range req.Roles {
		req.Roles[i].Fallbacks = cleanFallbacks(req.Roles[i].Role, req.Roles[i].Model, req.Roles[i].Fallbacks)
	}
	if err := c.saveSettings(func(s *Settings) error {
		if req.Mode != nil {
			s.Placement = *req.Mode
			if *req.Mode == placeAuto {
				s.Placement = ""
			}
		}
		if req.AutoGB != nil {
			s.PlacementAutoGB = *req.AutoGB
		}
		if req.Roles != nil {
			s.Roles = req.Roles
		}
		return nil
	}, func() {
		if req.Roles != nil {
			c.forgetTurnedDownLocked()
		}
	}); err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	c.handleGetPlacement(w, r)
}

var errChangedSince = errors.New("the node has been given another model since, so this change can't be undone")

// undoRefusedLocked says why a logged change can no longer be undone, or nil: the node must still be as the change left
// it, or Undo would take away what somebody loaded there later. c.mu must be held.
func (c *Controller) undoRefusedLocked(ev *PlaceEvent) error {
	n := c.nodes[ev.Node]
	switch p := c.pipelines[ev.Node]; {
	case n == nil:
		return errors.New(gone("node"))
	case c.peekLiveLocked(ev.Node).conn == nil:
		return errors.New(msgNodeOffline)
	case p != nil && !p.release || c.stillLoadingLocked(ev.Node) || c.claimedLocked(ev.Node):
		return errNodeSettingUp
	case len(n.Pool) > 0 || c.lendingToLocked(ev.Node) != "":
		return errChangedSince
	}
	saved, runs := "", ""
	if n.LoadPrefs != nil {
		saved = n.LoadPrefs.Name
	}
	if hb := c.peekLiveLocked(ev.Node).hb; hb != nil {
		runs = hb.LoadedModel
	}
	// Its next report may be some seconds away: until then the last one still names the model before the newest load.
	if op := c.peekLiveLocked(ev.Node).op; op != nil && op.Op == "model.load" && (op.State == "ready" || op.State == "done") && op.Target != ev.Model && saved == op.Target {
		return errChangedSince
	}
	if ev.Action == "unload" { // nothing may run there but, in its last report, the model that was unloaded
		if saved != "" && saved != ev.Model || runs != "" && runs != ev.Model {
			return errChangedSince
		}
		return nil
	}
	if saved != ev.Model && runs != ev.Model {
		return errChangedSince
	}
	return nil
}

// handlePlacementUndo reverses one logged change: a load puts the previous
// model back (or unloads), an unload loads the model again.
func (c *Controller) handlePlacementUndo(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID string `json:"id"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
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
	ctx, cancel := context.WithTimeout(r.Context(), c.chatLoadLimit(firstNonEmpty(ev.Prev, ev.Model)))
	defer cancel()
	c.mu.Lock()
	err := c.undoRefusedLocked(ev)
	if err == nil {
		c.handLocked(ev.Node) // a person's choice for the node: loads planned before it give up
	}
	c.mu.Unlock()
	if ev.Action != "load" && ev.Action != "download" && ev.Action != "unload" {
		err = errors.New("removed models can't be undone here; load it again from the Models page")
	}
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	back := PlaceEvent{Node: ev.Node, Action: "load", Model: ev.Prev, Prev: ev.Model, Why: "undo of " + ev.Action} // what the undo does, so that it can be undone too
	switch ev.Action {
	case "load", "download":
		if ev.Prev != "" {
			err = c.loadForTask(ctx, ev.Node, ev.Prev, "")
		} else {
			back.Action, back.Model, back.Label, back.Prev = "unload", ev.Model, ev.Label, ""
			err = c.unloadUndone(ev)
		}
	case "unload":
		back.Model, back.Label, back.Prev = ev.Model, ev.Label, ""
		c.mu.Lock()
		c.liftUndoLocked(ev.Node, ev.Model)
		c.mu.Unlock()
		err = c.loadForTask(ctx, ev.Node, ev.Model, "")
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
	c.recordPlace(back)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) placementRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/placement", c.auth(c.handleGetPlacement))
	mux.HandleFunc("POST /api/placement", c.authSession(c.handleSavePlacement))
	mux.HandleFunc("POST /api/placement/undo", c.authSession(c.handlePlacementUndo))
	mux.HandleFunc("GET /api/placement/best-all", c.auth(c.handleBestAllPreview))
	mux.HandleFunc("POST /api/placement/best-all", c.authSession(c.handleBestAllApply))
}
