package main

// Models that already sit on a disk but are not in the library ("Found, not in the library"): GGUF files
// copied by hand into the controller's models folder or a node's. They are listed with where they are, and
// "Add to library" takes them in: the controller checks the files (SHA-256) and records them; a node writes
// its manifest (model.adopt) and the controller records what the node then reports. Also here: pinning.

import (
	"context"
	"encoding/json"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

type foundModel struct {
	Where    string      `json:"where"` // "controller" or "node"
	Node     string      `json:"node,omitempty"`
	NodeName string      `json:"node_name,omitempty"`
	Name     string      `json:"name"`
	Bytes    int64       `json:"bytes"`
	Files    []ModelFile `json:"files"`
	Loose    bool        `json:"loose,omitempty"`
	// Where "share": a model in a network folder (model_share.go).
	Share     string `json:"share,omitempty"`
	ShareName string `json:"share_name,omitempty"`
	Dir       string `json:"dir,omitempty"`

	moving bool // shareFind.moving
}

// controllerStrays lists .gguf folders and loose files in the controller's models folder that are not
// library models.
func (c *Controller) controllerStrays() []foundModel {
	root := c.modelsStoreDir()
	entries, err := os.ReadDir(root)
	if err != nil {
		return nil
	}
	c.mu.Lock()
	known := map[string]bool{}
	for n := range c.models {
		known[n] = true
	}
	c.mu.Unlock()
	var out []foundModel
	var loose []ModelFile
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			if !validName(name) || known[name] || isPictureName(name) {
				continue
			}
			if _, err := os.Stat(filepath.Join(root, name, "model.json")); err == nil {
				continue
			}
			files := ggufFilesIn(filepath.Join(root, name))
			if len(files) == 0 {
				continue
			}
			fm := foundModel{Where: "controller", Name: name, Files: files}
			for _, f := range files {
				fm.Bytes += f.Bytes
			}
			out = append(out, fm)
		} else if strings.HasSuffix(strings.ToLower(name), ".gguf") && validName(name) {
			if st, err := e.Info(); err == nil && st.Size() > 0 {
				loose = append(loose, ModelFile{Path: name, Bytes: st.Size()})
			}
		}
	}
	for _, sm := range looseModels(loose) {
		if lib := modelNameFromFile(strings.ToLower(sm.Files[0].Path)); !known[lib] {
			out = append(out, foundModel{Where: "controller", Name: lib, Loose: true, Bytes: sm.Bytes, Files: sm.Files})
		}
	}
	return out
}

// foundModels is everything on disk that the library does not know, on the controller and on nodes.
func (c *Controller) foundModels() []foundModel {
	out := c.controllerStrays()
	c.mu.Lock()
	known := c.knownModelPlacesLocked()
	c.mu.Unlock()
	out = append(out, c.shareFoundModels(known)...)
	c.mu.Lock()
	for id, n := range c.nodes {
		if n.Hello == nil {
			continue
		}
		for _, s := range n.Hello.StrayModels {
			if c.models[s.Name] != nil || isPictureName(s.Name) {
				continue // a library model of that name: adopting would mix two different things
			}
			if s.Loose && len(looseModels(s.Files)) == 0 {
				continue // an older node lists each part of a split model by itself, and would take in only one; or a projector alone
			}
			out = append(out, foundModel{Where: "node", Node: id, NodeName: displayName(n), Name: s.Name, Bytes: s.Bytes, Files: s.Files, Loose: s.Loose})
		}
	}
	c.mu.Unlock()
	sort.Slice(out, func(i, j int) bool {
		if out[i].Name != out[j].Name {
			return out[i].Name < out[j].Name
		}
		if out[i].NodeName != out[j].NodeName {
			return out[i].NodeName < out[j].NodeName
		}
		if out[i].ShareName != out[j].ShareName {
			return out[i].ShareName < out[j].ShareName
		}
		return out[i].Dir < out[j].Dir
	})
	return out
}

const msgModelTaken = "a model with that name is already in the library"

// handleAdoptModel adds a model found on a disk to the library (pinned).
func (c *Controller) handleAdoptModel(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Where string `json:"where"`
		Node  string `json:"node"`
		Name  string `json:"name"`
		Share string `json:"share"`
		Dir   string `json:"dir"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil || !validName(req.Name) {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.mu.Lock()
	taken, twin := c.models[req.Name] != nil, c.modelTwinLocked(req.Name)
	c.mu.Unlock()
	if twin != "" {
		writeJSON(w, 409, map[string]string{"error": twinError(twin)})
		return
	}
	if taken {
		writeJSON(w, 409, map[string]string{"error": msgModelTaken})
		return
	}
	var fm *foundModel
	for _, f := range c.foundModels() {
		if f.Where == req.Where && f.Name == req.Name && (req.Where == "controller" || req.Where == "node" && f.Node == req.Node || req.Where == "share" && f.Share == req.Share && f.Dir == req.Dir) {
			f := f
			fm = &f
		}
	}
	if fm == nil {
		writeJSON(w, 404, map[string]string{"error": "that model is no longer there"})
		return
	}
	if hasCaseCollisionFiles(fm.Files) {
		writeJSON(w, 400, map[string]string{"error": "Model rejected: file names differ only in capitalization (e.g. Model.gguf and model.gguf). This causes silent overwrites on case-insensitive filesystems like macOS."})
		return
	}
	if fm.Where == "share" {
		if msg := c.adoptFromShare(fm); msg != "" {
			writeJSON(w, 409, map[string]string{"error": msg})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	if fm.Where == "controller" {
		if msg := c.adoptOnController(fm); msg != "" {
			writeJSON(w, 409, map[string]string{"error": msg})
			return
		}
		writeJSON(w, 200, map[string]bool{"ok": true})
		return
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(fm.Node).conn
	if nc != nil {
		lv := c.liveLocked(fm.Node)
		if lv.adopts == nil {
			lv.adopts = map[string]bool{}
		}
		lv.adopts[fm.Name] = true
	}
	c.mu.Unlock()
	if nc == nil {
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	}
	c.setNodeOp(fm.Node, OpStatus{Op: "model.adopt", Target: fm.Name, State: "checking", BytesTotal: fm.Bytes})
	if err := nc.send("model.adopt", ModelAdopt{Name: fm.Name}); err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	go c.finishNodeAdopt(*fm)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// adoptOnController records files already in the models folder. They are checked in the background by the
// same code that finishes an upload; the model turns ready when every checksum is known.
func (c *Controller) adoptOnController(fm *foundModel) string {
	dir := filepath.Join(c.modelsStoreDir(), fm.Name)
	if fm.Loose {
		if _, err := os.Stat(dir); err == nil {
			return "a folder called " + fm.Name + " is already in the controller's models folder"
		}
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return err.Error()
		}
		if err := moveModelFiles(fm.Files, c.modelsStoreDir(), dir); err != nil {
			os.Remove(dir)
			return err.Error()
		}
	}
	m := &ModelRec{Name: fm.Name, Label: fm.Name + " (found on disk)", Ctx: 8192, Storage: "controller", Source: "disk", Status: "uploading",
		Added: time.Now(), BytesTotal: fm.Bytes, Pinned: true, PinnedAt: pinnedNow(), CheckCopies: true}
	for _, f := range fm.Files {
		m.HFFiles = append(m.HFFiles, f.Path)
		m.Files = append(m.Files, ModelFile{Path: f.Path, Bytes: f.Bytes})
	}
	c.mu.Lock()
	refused := "" // looked at again: reading the disk took a while
	if c.models[m.Name] != nil {
		refused = msgModelTaken
	} else if twin := c.modelTwinLocked(m.Name); twin != "" {
		refused = twinError(twin)
	} else {
		c.models[m.Name] = m
		c.saveModelLocked(m)
	}
	c.mu.Unlock()
	if refused != "" {
		if fm.Loose {
			if err := moveModelFiles(fm.Files, dir, c.modelsStoreDir()); err != nil {
				log.Printf("the files of %s stay in %s: %v", fm.Name, dir, explainErr(err))
			}
			os.Remove(dir) // only when empty: the model of that name may have its record there
		}
		return refused
	}
	c.modelSavedNow(m.Name)
	go c.finishUploadProgress(m, m.Name)
	return ""
}

// finishNodeAdopt waits for the node to write its manifest, and says so when that fails (recordNodeAdoptLocked does the rest).
func (c *Controller) finishNodeAdopt(fm foundModel) {
	ctx, cancel := context.WithTimeout(context.Background(), 6*time.Hour)
	defer cancel()
	if err := c.waitNodeOp(ctx, fm.Node, "model.adopt", fm.Name, 6*time.Hour); err != nil {
		c.setNodeOp(fm.Node, OpStatus{Op: "model.adopt", Target: fm.Name, State: "failed", Error: explainErr(err)})
	}
}

// recordNodeAdoptLocked adds the model a node took in to the library, from what the node now reports. It is called for the
// node's own "done" and not by finishNodeAdopt: that wait can be over long before, after a lost connection or a second
// request, and the model would then be in no list at all. c.mu held.
func (c *Controller) recordNodeAdoptLocked(fm foundModel) {
	n := c.nodes[fm.Node]
	if n == nil || n.Hello == nil || c.models[fm.Name] != nil {
		return
	}
	for _, mi := range n.Hello.Models {
		if mi.Name != fm.Name || len(mi.Files) == 0 || !modelFilesInside(mi.Files) {
			continue
		}
		m := &ModelRec{Name: fm.Name, Label: fm.Name + " (found on " + displayName(n) + ")", Ctx: 8192, Storage: "direct", Source: "node",
			Status: "ready", Added: time.Now(), BytesTotal: mi.Bytes, BytesDone: mi.Bytes, Pinned: true, PinnedAt: pinnedNow(), Files: mi.Files}
		for _, f := range mi.Files {
			m.HFFiles = append(m.HFFiles, f.Path)
		}
		c.models[m.Name] = m
		c.saveModelLocked(m)
		return
	}
}

// handlePinModel pins a model (kept: never removed from a node by the automatic space clean-up) or unpins it.
func (c *Controller) handlePinModel(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	var req struct {
		Pinned bool `json:"pinned"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	m.Pinned, m.PinnedAt = req.Pinned, nil
	if req.Pinned {
		m.PinnedAt = pinnedNow()
	}
	c.saveModelLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// pinnedNow is the PinnedAt of a model a person pins now.
func pinnedNow() *time.Time {
	t := time.Now()
	return &t
}
