package main

import (
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Model "Last used" and the cluster-wide clean-up preview (survey 2026-12b idea 5).
//
// A model counts as used while a node reports it loaded in its heartbeat; a helper model (embedding, speech,
// reranker, decision) runs in its own server and counts as used when a job for it succeeds. The controller keeps the last
// such time per model and per node copy in model_use.json (saved every few minutes, so a crash loses at
// most that much). Tracking began when this version first ran (Since): a model with no record counts as
// used then (or when it was added, if later), so nothing looks unused the day after an update.
//
// The clean-up preview (GET /api/model-cleanup?days=N) lists copies not used for N days that can be
// fetched again: node copies of models in the library that the controller stores or Hugging Face serves,
// and the controller's copies of Hugging Face models. Pinned models, models loaded now or set to load after
// a restart, and only copies are never listed. Helper models (isAuxName) are never listed either: their
// servers start on demand, so "not loaded" says nothing about use. Nor is a node's copy while the model's
// network folder is offline, and in Local-only mode only node copies of models the controller stores are
// listed (Hugging Face cannot be reached, so every other copy may be the last one the cluster can get).
// The dialog deletes through the routes that already exist (a node's models/cleanup, a model's unstore);
// the node also refuses to delete what it is using (protectedModels).

type modelUseStore struct {
	mu     sync.Mutex
	Since  time.Time            `json:"since"`
	Models map[string]time.Time `json:"models"` // model name: last time any node had it loaded
	Nodes  map[string]time.Time `json:"nodes"`  // node id + "|" + model name: last time that node had it loaded
	Seen   map[string]time.Time `json:"seen"`   // node id + "|" + model name: when the controller first saw that node hold it
	path   string
	dirty  bool
}

// modelUseSaveEvery is how often changed use times are written out.
const modelUseSaveEvery = 5 * time.Minute

func loadModelUse(path string) *modelUseStore {
	u := &modelUseStore{path: path}
	if b, err := os.ReadFile(path); err == nil {
		if err := json.Unmarshal(b, u); err != nil {
			log.Printf("model use times: %v; starting again", explainErr(err))
		}
	}
	if u.Models == nil {
		u.Models = map[string]time.Time{}
	}
	if u.Nodes == nil {
		u.Nodes = map[string]time.Time{}
	}
	if u.Seen == nil {
		u.Seen = map[string]time.Time{}
	}
	if u.Since.IsZero() {
		u.Since, u.dirty = time.Now(), true
	}
	return u
}

// useStore returns the controller's use times, loading them on first use.
func (c *Controller) useStore() *modelUseStore {
	c.modelUseOnce.Do(func() {
		c.modelUse = loadModelUse(filepath.Join(c.dataDir, "model_use.json"))
	})
	return c.modelUse
}

// noteModelUseLocked records a heartbeat's loaded model, and the draft model loaded beside it. c.mu held.
func (c *Controller) noteModelUseLocked(node string, hb *Heartbeat) {
	n := c.nodes[node]
	if c.models[hb.LoadedModel] == nil && (n == nil || n.Hello == nil || !slices.ContainsFunc(n.Hello.Models, func(m ModelInfo) bool { return m.Name == hb.LoadedModel })) {
		return // not a model of this cluster (an attached model server's, or a wrong report)
	}
	u := c.useStore()
	u.note(node, hb.LoadedModel, hb.recv)
	if n != nil && n.LoadPrefs != nil && hb.LoadedModel != "" && n.LoadPrefs.Name == hb.LoadedModel {
		u.note(node, n.LoadPrefs.Draft, hb.recv)
	}
}

// note records that node has model loaded now. Called for every heartbeat; it writes to disk at most every
// modelUseSaveEvery, from modelUseLoop.
func (u *modelUseStore) note(node, model string, now time.Time) {
	if model == "" {
		return
	}
	u.mu.Lock()
	u.Models[model] = now
	u.Nodes[node+"|"+model] = now
	u.dirty = true
	u.mu.Unlock()
}

func (u *modelUseStore) save() {
	u.mu.Lock()
	if !u.dirty {
		u.mu.Unlock()
		return
	}
	b, _ := json.Marshal(u)
	u.dirty = false
	u.mu.Unlock()
	if err := writeFileAtomic(u.path, b, 0o600); err != nil {
		log.Printf("model use times not saved: %v", explainErr(err))
		u.mu.Lock()
		u.dirty = true
		u.mu.Unlock()
	}
}

// forget drops a model's times (it left the library) and those of node copies that are gone.
func (u *modelUseStore) forget(keep func(model string) bool) {
	u.mu.Lock()
	defer u.mu.Unlock()
	for k := range u.Models {
		if !keep(k) {
			delete(u.Models, k)
			u.dirty = true
		}
	}
	for _, m := range []map[string]time.Time{u.Nodes, u.Seen} {
		for k := range m {
			if !keep(k[strings.Index(k, "|")+1:]) { // node ids have no "|"
				delete(m, k)
				u.dirty = true
			}
		}
	}
}

// holds drops the times of node's copies that are not in models, the list the node just sent: a copy that
// comes back later is new, and must not inherit the age of the one that was deleted.
func (u *modelUseStore) holds(node string, models []ModelInfo) {
	have := map[string]bool{}
	for _, m := range models {
		have[m.Name] = true
	}
	pre := node + "|"
	u.mu.Lock()
	defer u.mu.Unlock()
	for _, m := range []map[string]time.Time{u.Nodes, u.Seen} {
		for k := range m {
			if strings.HasPrefix(k, pre) && !have[k[len(pre):]] {
				delete(m, k)
				u.dirty = true
			}
		}
	}
}

// lastModel is when the model was last loaded anywhere; zero when never since tracking began.
func (u *modelUseStore) lastModel(model string) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.Models[model]
}

func (u *modelUseStore) lastOn(node, model string) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.Nodes[node+"|"+model]
}

// seenOn is when the controller first saw node hold model; a copy seen for the first time is recorded now,
// so a copy that just arrived never counts as unused.
func (u *modelUseStore) seenOn(node, model string, now time.Time) time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	k := node + "|" + model
	t, ok := u.Seen[k]
	if !ok {
		t = now
		u.Seen[k], u.dirty = t, true
	}
	return t
}

func (u *modelUseStore) since() time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	return u.Since
}

// lastUsedMap is the "last_used" field of GET /api/models: model name to time, for the library's models.
func (u *modelUseStore) lastUsedMap(names []string) map[string]time.Time {
	u.mu.Lock()
	defer u.mu.Unlock()
	out := map[string]time.Time{}
	for _, n := range names {
		if t, ok := u.Models[n]; ok {
			out[n] = t
		}
	}
	return out
}

// modelUseLoop writes changed use times out and drops those of models no longer in the library.
func (c *Controller) modelUseLoop() {
	u := c.useStore()
	t := time.NewTicker(modelUseSaveEvery)
	defer t.Stop()
	for range t.C {
		c.mu.Lock()
		have := map[string]bool{}
		for name := range c.models {
			have[name] = true
		}
		now := time.Now()
		for id, n := range c.nodes {
			if n.Hello != nil {
				for _, m := range n.Hello.Models {
					have[m.Name] = true
					u.seenOn(id, m.Name, now)
				}
			}
		}
		c.mu.Unlock()
		u.forget(func(m string) bool { return have[m] })
		u.save()
	}
}

// cleanupItem is one copy the clean-up dialog offers to delete.
type cleanupItem struct {
	Name  string    `json:"name"`
	Label string    `json:"label,omitempty"`
	Bytes int64     `json:"bytes"`
	Last  time.Time `json:"last,omitzero"` // zero: not loaded since Since (or since it was added)
}

// cleanupPlace is the controller (ID "") or a node, with the copies it could free.
type cleanupPlace struct {
	ID     string        `json:"id,omitempty"`
	Name   string        `json:"name"`
	Online bool          `json:"online"`
	Items  []cleanupItem `json:"items"`
	Bytes  int64         `json:"bytes"`
}

// cleanupDays are the ages the dialog offers; anything else is refused.
var cleanupDays = map[int]bool{7: true, 14: true, 30: true, 90: true}

func (c *Controller) handleModelCleanupPreview(w http.ResponseWriter, r *http.Request) {
	days, err := strconv.Atoi(r.URL.Query().Get("days"))
	if err != nil || !cleanupDays[days] {
		writeJSON(w, 400, map[string]string{"error": "days must be 7, 14, 30 or 90"})
		return
	}
	u := c.useStore()
	places, other := c.modelCleanupPreview(time.Now().Add(-time.Duration(days)*24*time.Hour), u)
	writeJSON(w, 200, map[string]any{"places": places, "others": other, "since": u.since()})
}

// handleModelCleanupRun deletes the copies picked in the Clean up dialog. The list a browser holds can be
// minutes old (Local-only switched on since, a network folder gone offline, a model loaded or pinned), so
// the preview is worked out again here and a pick that is no longer in it is skipped, not deleted.
func (c *Controller) handleModelCleanupRun(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Days  int `json:"days"`
		Picks []struct {
			Place string `json:"place"` // node id; empty for the controller's own copy
			Name  string `json:"name"`
		} `json:"picks"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&req); err != nil || len(req.Picks) == 0 {
		writeJSON(w, 400, map[string]string{"error": "nothing is selected: select at least one item"})
		return
	}
	if !cleanupDays[req.Days] {
		writeJSON(w, 400, map[string]string{"error": "days must be 7, 14, 30 or 90"})
		return
	}
	if c.refuseByAge(w) {
		return
	}
	places, _ := c.modelCleanupPreview(time.Now().Add(-time.Duration(req.Days)*24*time.Hour), c.useStore())
	offered, placeName := map[[2]string]bool{}, map[string]string{}
	for _, p := range places {
		placeName[p.ID] = p.Name
		for _, it := range p.Items {
			offered[[2]string{p.ID, it.Name}] = true
		}
	}
	byNode, order := map[string][]string{}, []string{}
	skipped, deleted := []string{}, 0
	for _, pk := range req.Picks {
		if !offered[[2]string{pk.Place, pk.Name}] {
			skipped = append(skipped, pk.Name+": no longer on the list (in use, pinned, or the only copy that can be reached)")
			continue
		}
		if pk.Place != "" {
			if byNode[pk.Place] == nil {
				order = append(order, pk.Place)
			}
			byNode[pk.Place] = append(byNode[pk.Place], pk.Name)
			continue
		}
		c.mu.Lock()
		why := c.transferBusyLocked(pk.Name, false)
		c.mu.Unlock()
		if why != "" {
			skipped = append(skipped, pk.Name+": the controller's copy stays for now: "+why)
			continue
		}
		if err := c.unstoreModel(pk.Name, nil); err != nil {
			skipped = append(skipped, pk.Name+": "+err.Error())
			continue
		}
		deleted++
	}
	for _, id := range order {
		c.mu.Lock()
		nc := c.peekLiveLocked(id).conn
		c.mu.Unlock()
		err := errors.New(msgNodeOffline)
		if nc != nil {
			err = nc.send("model.cleanup", ModelCleanup{Names: byNode[id]})
		}
		if err != nil {
			skipped = append(skipped, placeName[id]+": "+err.Error())
			continue
		}
		deleted += len(byNode[id])
	}
	writeJSON(w, 200, map[string]any{"deleted": deleted, "skipped": skipped})
}

// keptModels are the models of this node's load settings: the one it loads after a restart and, when a task or a
// request borrowed the node, the one that goes back on it (task_loans.go), each with the draft model that is loaded
// beside it. A clean-up and a model switch leave them alone.
func (n *NodeRec) keptModels() map[string]bool {
	keep := map[string]bool{}
	if n.LoadPrefs != nil {
		keep[n.LoadPrefs.Name], keep[n.LoadPrefs.Draft] = true, true
		if ln := n.LoadPrefs.Loan; ln != nil && ln.Prev != nil {
			keep[ln.Prev.Name], keep[ln.Prev.Draft] = true, true
		}
	}
	return keep
}

// modelCleanupPreview lists, per place, the copies not used since cutoff that may be deleted. others counts
// the online nodes with nothing to offer.
func (c *Controller) modelCleanupPreview(cutoff time.Time, u *modelUseStore) ([]cleanupPlace, int) {
	since := u.since()
	c.mu.Lock()
	defer c.mu.Unlock()
	localOnly := c.settings.LocalOnly // nothing can be downloaded again: only the controller's own copies count as a source
	loaded := map[string]bool{}       // loaded or set to load somewhere: the controller's copy is kept too
	for id, n := range c.nodes {
		if hb := c.peekLiveLocked(id).hb; hb != nil && hb.LoadedModel != "" {
			loaded[hb.LoadedModel] = true
		}
		for name := range n.keptModels() {
			loaded[name] = true
		}
	}
	now := time.Now()
	old := func(last time.Time, starts ...time.Time) (time.Time, bool) {
		base := last
		if base.IsZero() {
			base = since
			for _, s := range starts {
				if s.After(base) {
					base = s
				}
			}
		}
		return last, base.Before(cutoff)
	}
	var places []cleanupPlace
	ctl := cleanupPlace{Name: "Controller", Online: true}
	for _, m := range c.models {
		// Only a Hugging Face model's controller copy can be freed: the library keeps it and nodes download it.
		if m.Storage != "controller" || m.Source != "" || m.Share != "" || m.Repo == "" || m.Status != "ready" || m.Pinned || loaded[m.Name] {
			continue
		}
		if localOnly || isAuxName(m.Name) {
			continue // Local-only: Hugging Face cannot serve it again (as freeControllerCopy). Helper models: see the top of the file.
		}
		if last, ok := old(u.lastModel(m.Name), m.Added); ok {
			ctl.Items = append(ctl.Items, cleanupItem{Name: m.Name, Label: m.Label, Bytes: m.BytesTotal, Last: last})
			ctl.Bytes += m.BytesTotal
		}
	}
	if len(ctl.Items) > 0 {
		places = append(places, ctl)
	}
	others := 0
	ids := make([]string, 0, len(c.nodes))
	for id := range c.nodes {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return displayName(c.nodes[ids[i]]) < displayName(c.nodes[ids[j]]) })
	for _, id := range ids {
		n := c.nodes[id]
		if c.peekLiveLocked(id).conn == nil || n.Hello == nil {
			continue // its list may be stale, and it could not delete anything now
		}
		keep := n.keptModels()
		if hb := c.peekLiveLocked(id).hb; hb != nil {
			keep[hb.LoadedModel] = true
		}
		p := cleanupPlace{ID: id, Name: displayName(n), Online: true}
		for _, sm := range n.Hello.Models {
			m := c.models[sm.Name]
			// Only models the node can get again: in the library, stored on the controller or served by
			// Hugging Face. A model found on a node's disk may be the only copy.
			if m == nil || m.Pinned || keep[sm.Name] || m.Status != "ready" || (m.Storage != "controller" && m.Repo == "") {
				continue
			}
			// A helper model is in use without being "loaded"; a network folder that is offline cannot serve
			// the model again; and in Local-only mode Hugging Face cannot either.
			if isAuxName(sm.Name) || m.kind() == kindPicture || m.Offline || (localOnly && m.Storage != "controller") {
				continue
			}
			if m.CheckCopies && filesDiffer(m.Files, sm.Files) {
				continue // another file under that name, from a model removed from the library: maybe the only copy
			}
			if last, ok := old(u.lastOn(id, sm.Name), m.Added, u.seenOn(id, sm.Name, now)); ok {
				p.Items = append(p.Items, cleanupItem{Name: sm.Name, Label: m.Label, Bytes: sm.Bytes, Last: last})
				p.Bytes += sm.Bytes
			}
		}
		if len(p.Items) == 0 {
			others++
			continue
		}
		places = append(places, p)
	}
	for i := range places {
		sort.Slice(places[i].Items, func(a, b int) bool { return places[i].Items[a].Bytes > places[i].Items[b].Bytes })
	}
	return places, others
}
