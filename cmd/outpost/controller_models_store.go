package main

// Model list, Hugging Face resolution, controller storage and release. Split out of controller_models.go.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"outpost/internal/netguard"
)

func (c *Controller) handleListModels(w http.ResponseWriter, r *http.Request) {
	admin := c.me(r).isAdmin()
	c.lookUpCompat()
	c.mu.Lock()
	models := make([]*ModelRec, 0, len(c.models))
	for _, m := range c.models {
		m.TierGuess = tierName(guessTier(m.Name, m.BytesTotal))
		m.KindGuess = nameKind(m.Name)
		m.ManualOnly = m.manualOnly()
		models = append(models, m)
	}
	rts := make([]*RuntimeRec, 0, len(c.runtimes))
	for _, rt := range c.runtimes {
		rts = append(rts, rt)
	}
	fits := map[string][]NodeFit{}
	catFits := map[string][]NodeFit{}
	for _, m := range models {
		if m.Status == "ready" && m.Format == modelFormatHF {
			fits[m.Name] = c.rateFitsLocked(c.vllmFitsLocked(m.Files), m.Name, m.BytesTotal, m.Ctx, nil) // vLLM cannot spill into RAM, and runs only where it is installed
		} else if m.Status == "ready" && m.kind() != kindPicture { // the New image page says where those fit
			sh := pickShape(m.Shape, c.catShapes[m.Name])
			fits[m.Name] = c.rateFitsLocked(c.nodeFitsLocked(needOf(m.Name, m.BytesTotal, m.Ctx, sh)), m.Name, m.BytesTotal, m.Ctx, sh)
		}
	}
	cat := catalogNow()
	for _, e := range cat {
		catFits[e.ID] = c.rateFitsLocked(c.nodeFitsLocked(needOf(e.ID, e.Bytes, e.Ctx, c.catShapes[e.ID])), e.ID, e.Bytes, e.Ctx, c.catShapes[e.ID])
	}
	recommended := map[string]LoadOption{}
	for id := range c.nodes {
		if c.peekLiveLocked(id).conn == nil {
			continue
		}
		if opts, _ := c.loadOptionsFor(id, 1); len(opts) > 0 && opts[0].Rank == 1 {
			recommended[id] = opts[0]
		}
	}
	advice := adviceFor(cat, c.catShapes, c.advisorNodesLocked(), 4)
	sort.Slice(models, func(i, j int) bool { return models[i].Added.Before(models[j].Added) })
	sort.Slice(rts, func(i, j int) bool { return rts[i].Variant < rts[j].Variant })
	// Encode the records while c.mu is held: downloads and node messages change
	// them under the lock, and reading them after it was a data race.
	modelsJSON, _ := json.Marshal(models)
	rtsJSON, _ := json.Marshal(rts)
	if !admin { // an address may carry a key, and where else models lie is not a user's concern
		views := make([]ModelRec, len(models))
		for i, m := range models {
			views[i] = *m
			views[i].SourceURLs = nil
		}
		modelsJSON, _ = json.Marshal(views)
	}
	names := make([]string, len(models))
	for i, m := range models {
		names[i] = m.Name
	}
	hfSaid := ""
	if admin { // it is about the account behind the saved token
		hfSaid = c.hfNote.shown()
	}
	dlShare := "" // the network folder that Store on controller downloads into (placeDownloadLocked), if one is marked
	for _, sh := range c.settings.ModelShares {
		if sh.Downloads {
			dlShare = sh.ID
			break
		}
	}
	speeds := map[string]int64{}
	for _, m := range c.models {
		if m.Status == "downloading" && m.meter != nil {
			if s, ok := m.meter.speed(); ok {
				speeds[m.Name] = s &^ (1<<16 - 1) // rounded, or every look is a new answer
			}
		}
	}
	transfers := c.heldCopiesLocked()
	found := []foundModel{}
	releasing := map[string]string{}
	for k, v := range c.releasing {
		releasing[k] = v
	}
	c.mu.Unlock()
	if admin {
		found = c.foundModels()
	}
	writeJSONIfNew(w, r, map[string]any{"transfers": transfers, "releasing": releasing, "catalog": cat, "models": json.RawMessage(modelsJSON), "runtimes": json.RawMessage(rtsJSON),
		"fits": fits, "catalog_fits": catFits, "suggested": suggestCoding(cat, catFits, 4), "advice": advice, "recommended": recommended,
		"disk_free": diskFree(c.modelsStoreDir()) &^ (16<<20 - 1) /* or every log line makes it a new answer */, "found": found, "share_names": c.shareNames(), "download_share": dlShare,
		"speeds": speeds, "stores": c.storeViews(), "hf_note": hfSaid,
		"last_used": c.useStore().lastUsedMap(names), "use_since": c.useStore().since()})
}

// startModelWorkLocked resolves a direct model's files on Hugging Face, or
// downloads a controller-stored model. c.mu must be held.
func (c *Controller) startModelWorkLocked(m *ModelRec) { c.startModelWorkAfterLocked(m, nil) }

// startModelWorkAfterLocked is startModelWorkLocked for a model that was just made direct: first runs as part of the new
// run, once the run before it has exited and before any later one starts.
func (c *Controller) startModelWorkAfterLocked(m *ModelRec, first func()) {
	if m.Storage == "" {
		m.Storage = "controller"
	}
	ctx, cancel := context.WithCancel(context.Background())
	m.cancel = cancel
	m.Error, m.WaitNet = "", false
	m.gen++
	gen, prev, run := m.gen, m.running, make(chan struct{})
	m.running = run
	// A new run starts only after the one before it has exited, so two never write the same .part file,
	// and every status change is checked against gen (modelCurrent) so a cancelled run cannot undo a newer one.
	if m.Storage == "direct" {
		known := m.Status == "ready" && len(m.Files) > 0
		if known {
			// The controller's copy was freed (unstoreModel): a node has the files, and their sizes and checksums are
			// known, so the model stays usable while they are looked up again, even if that fails (no internet).
			m.BytesDone = 0
		} else {
			m.Status = "resolving"
		}
		c.saveModelLocked(m)
		go func() {
			defer close(run)
			waitRun(prev)
			if first != nil {
				c.modelSavedNow(m.Name) // first deletes files that the record before this one names
				first()
			}
			c.resolveModel(ctx, m, known)
		}()
		return
	}
	m.Status = "downloading"
	c.saveModelLocked(m)
	go func() {
		defer close(run)
		waitRun(prev)
		c.downloadModel(ctx, m, gen)
	}()
}

func waitRun(prev chan struct{}) {
	if prev != nil {
		<-prev
	}
}

// modelCurrent reports whether m is still in the library and gen is its latest run. c.mu must be held.
func (c *Controller) modelCurrent(m *ModelRec, gen int) bool {
	return c.models[m.Name] == m && m.gen == gen
}

// handlePauseModel stops a controller download and keeps the partial files; Resume continues from them.
func (c *Controller) handlePauseModel(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok || m.Status != "downloading" {
		writeJSON(w, 409, map[string]string{"error": "only a download that is running can be paused"})
		return
	}
	m.Status, m.Error = "paused", ""
	if m.cancel != nil {
		m.cancel()
	}
	c.saveModelLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleResumeModel(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name"))
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok || m.Status != "paused" {
		writeJSON(w, 409, map[string]string{"error": "only a paused download can be resumed"})
		return
	}
	c.startModelWorkLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// hfTreeEntry is one file from the Hugging Face tree API; large (LFS) files
// carry their SHA-256 in lfs.oid.
type hfTreeEntry struct {
	Type string `json:"type"`
	Path string `json:"path"`
	Size int64  `json:"size"`
	LFS  *struct {
		OID  string `json:"oid"`
		Size int64  `json:"size"`
	} `json:"lfs"`
}

func hfTree(ctx context.Context, base, repo, token string) ([]hfTreeEntry, error) {
	req, _ := http.NewRequestWithContext(ctx, "GET", base+"/api/models/"+repo+"/tree/main?recursive=true", nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", srcName(base), err)
	}
	defer resp.Body.Close()
	if resp.StatusCode == 401 || resp.StatusCode == 403 {
		return nil, fmt.Errorf("%s refused %s (%s); the model may be gated: accept its license on huggingface.co and add a token in Settings", srcName(base), repo, resp.Status)
	}
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("%s: %s for %s", srcName(base), httpSays(resp.StatusCode), repo)
	}
	var tree []hfTreeEntry
	if err := json.NewDecoder(resp.Body).Decode(&tree); err != nil {
		if netguard.Unreachable(err) { // the answer began and then nothing more came
			return nil, fmt.Errorf("%s: %w", srcName(base), err)
		}
		return nil, errors.New(srcName(base) + " gave an answer Outpost cannot read: try again later")
	}
	return tree, nil
}

// resolveModel looks up sizes and checksums so nodes can download and verify
// the files themselves. Nothing is stored on the controller. known says that m has them already and is in use:
// a look-up that fails then changes nothing.
func (c *Controller) resolveModel(ctx context.Context, m *ModelRec, known bool) {
	base := c.modelBase()
	tree, err := hfTree(ctx, base, m.Repo, c.hfTokenFor(base))
	var files []ModelFile
	var total int64
	c.mu.Lock()
	folder, hfFiles := m.Format == modelFormatHF, append([]string(nil), m.HFFiles...)
	c.mu.Unlock()
	folderCtx, folderMax := 0, 0
	if err == nil && folder { // a vLLM folder model: the files are chosen here, from the repo's top level
		if hfFiles, err = hfFolderFiles(tree, m.Repo); err == nil {
			folderCtx, folderMax, err = c.hfFolderConfig(ctx, base, m.Repo)
		}
	}
	if err == nil {
		byPath := map[string]hfTreeEntry{}
		for _, e := range tree {
			byPath[e.Path] = e
		}
		for _, f := range hfFiles {
			e, ok := byPath[f]
			if !ok {
				err = fmt.Errorf("%s is not in %s", f, m.Repo)
				break
			}
			mf := ModelFile{Path: path.Base(f), Bytes: e.Size}
			if e.LFS != nil {
				mf.SHA256, mf.Bytes = e.LFS.OID, e.LFS.Size
			}
			files = append(files, mf)
			total += mf.Bytes
		}
		if msg := caseCollision(modelFileNames(files)); err == nil && msg != "" {
			err = errors.New(msg)
		}
	}
	wait := ctx.Err() == nil && c.worthWaiting(err, false)
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models[m.Name] != m || m.Storage != "direct" {
		return // deleted or switched while resolving
	}
	if err != nil && known {
		log.Printf("model %s: its files could not be looked up again, so the known sizes and checksums stay: %v", m.Name, explainErr(err))
		return
	}
	if err != nil {
		m.Status, m.Error = "failed", explainErr(err)
		if wait {
			m.waitNet()
		}
	} else {
		m.netTries = 0
		m.filesChange(files)
		m.Files, m.BytesTotal, m.BytesDone, m.Status = files, total, 0, "ready"
		if folder {
			m.HFFiles = hfFiles
			if folderCtx > 0 {
				m.Ctx, m.MaxCtx = folderCtx, folderMax
			}
		}
		go c.fillModelShape(m) // skips the header of a folder model, then checks its files
	}
	c.saveModelLocked(m)
}

// handleStoreModel downloads a direct model to the controller too.
func (c *Controller) handleStoreModel(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name"))
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok || m.Storage != "direct" {
		writeJSON(w, 409, map[string]string{"error": "that model is already stored on the controller"})
		return
	}
	if m.Format != "" {
		writeJSON(w, 409, map[string]string{"error": "vLLM models are downloaded by the node that runs them; they are not stored on the controller"})
		return
	}
	if m.Source != "" {
		writeJSON(w, 409, map[string]string{"error": "that model is already stored on the controller"})
		return
	}
	if m.cancel != nil {
		m.cancel()
	}
	m.Storage, m.WasDirect = "controller", m.Status == "ready" && len(m.Files) > 0
	c.placeDownloadLocked(m) // into a network folder marked for downloads, if there is one
	c.startModelWorkLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// storeFailedLocked makes a model whose download to the controller came to nothing what it was before: ready, and
// downloaded by the nodes themselves. m.Files are still those from before. c.mu must be held.
func (c *Controller) storeFailedLocked(m *ModelRec) {
	m.WasDirect = false
	m.Storage, m.Share, m.ShareDir = "direct", "", ""
	m.Status, m.Error, m.WaitNet, m.netTries = "ready", "", false, 0
	m.BytesDone, m.BytesTotal = 0, totalBytes(m.Files)
	c.saveModelLocked(m)
}

// canLoadOnLocked says whether a model can be loaded on a node: it is ready, or the node has its files and the
// controller is only fetching a copy of its own (Store on controller, or a retry of that). c.mu must be held.
func (c *Controller) canLoadOnLocked(m *ModelRec, id string) bool {
	if m == nil || m.kind() == kindPicture { // llama.cpp does not run it
		return false
	}
	return m.Status == "ready" || m.filesKnown() && c.nodeHoldsLocked(id, m)
}

// filesKnown is true for a GGUF model from Hugging Face that was ready before and is being stored on the controller.
func (m *ModelRec) filesKnown() bool {
	return m.Storage == "controller" && m.Repo != "" && m.Source == "" && m.Format == "" && len(m.Files) > 0
}

// handleUnstoreModel deletes a model's files from the controller but keeps it
// in the library; nodes that need it then download it from Hugging Face.
func (c *Controller) handleUnstoreModel(w http.ResponseWriter, r *http.Request) {
	c.mu.Lock()
	why := c.transferBusyLocked(r.PathValue("name"), false)
	c.mu.Unlock()
	if why != "" {
		writeJSON(w, 409, map[string]string{"error": "The controller's copy stays for now: " + why + "."})
		return
	}
	if err := c.unstoreModel(r.PathValue("name"), nil); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	c.modelSavedNow(r.PathValue("name"))
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// unstoreModel frees the controller's copy of a model. rel is the record that a release of it just copied to a node:
// the call then does nothing when another model has taken the name since, and is nil for everyone else.
func (c *Controller) unstoreModel(name string, rel *ModelRec) error {
	c.mu.Lock()
	m, ok := c.models[name]
	if !ok || m.Storage == "direct" {
		c.mu.Unlock()
		return errors.New("that model is not stored on the controller, so there is nothing to remove here")
	}
	if m.Share != "" {
		c.mu.Unlock()
		return errors.New("this model is kept in a network folder; remove the model to take it out of the library")
	}
	if m.Source != "" {
		c.mu.Unlock()
		return errors.New("this model did not come from Hugging Face, so the controller's copy is the only source; remove the model to delete it")
	}
	if rel != nil && rel != m {
		c.mu.Unlock()
		return errors.New("this model was removed and added again meanwhile, so the controller keeps the new copy")
	}
	if why := c.transferBusyLocked(name, rel != nil); why != "" { // checked again under the lock that flips Storage (model_release_guard.go)
		c.mu.Unlock()
		return errors.New(why)
	}
	if m.cancel != nil {
		m.cancel()
	}
	m.Storage = "direct"
	if m.WasDirect { // the download to the controller had not finished
		c.storeFailedLocked(m)
	}
	// Re-resolve: refreshes sizes and checksums. The controller's files go first, as part of that run: the download
	// that was cancelled has closed its file by then, and a download that "Store on controller" starts again waits
	// for this run, so it never finds its own new files deleted under it.
	c.startModelWorkAfterLocked(m, func() { c.dropStoredFiles(m) })
	c.mu.Unlock()
	return nil
}

// dropStoredFiles deletes the controller's copy of a model that unstoreModel made direct, and keeps its record. The
// files are moved aside under the lock that also tells whether the model is still direct and still this one (as
// handleDeleteModel does), and deleted after it: by their own names they could be the files of a model that was
// stored again, or removed and added again, since.
func (c *Controller) dropStoredFiles(m *ModelRec) {
	dir := filepath.Join(c.modelsStoreDir(), m.Name)
	trash := dir + modelTrashMark + randHex(4) // loadModels deletes one that a restart left
	made := false
	c.mu.Lock()
	// Stored again meanwhile, in this folder: the download goes on from these files. Stored again in a network folder
	// (m.Share): nothing uses them any more.
	if c.models[m.Name] == m && (m.Storage == "direct" || m.Share != "") {
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if strings.HasPrefix(strings.TrimPrefix(e.Name(), "."), "model.json") { // and its second copy, and one being written now
				continue
			}
			if !made && os.Mkdir(trash, 0o700) == nil {
				made = true
			}
			if !made || os.Rename(filepath.Join(dir, e.Name()), filepath.Join(trash, e.Name())) != nil {
				os.RemoveAll(filepath.Join(dir, e.Name()))
			}
		}
	}
	c.mu.Unlock()
	if made {
		os.RemoveAll(trash)
	}
}

// pickReleaseNode chooses where a released model should live: an online node
// that already holds it, else the idle online node with the most free model
// disk that has room for it. pushNeeded is false in the first case.
func (c *Controller) pickReleaseNode(m *ModelRec, want string) (id string, pushNeeded bool, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	need := uint64(m.BytesTotal)
	var best string
	var bestFree uint64
	for nid, n := range c.nodes {
		if c.peekLiveLocked(nid).conn == nil || n.Hello == nil || (want != "" && nid != want) {
			continue
		}
		if c.nodeHoldsLocked(nid, m) {
			return nid, false, nil
		}
		if nodeHasModel(n, m.Name) {
			continue // another file under this name: the node would take a copy for done
		}
		if c.pipelines[nid] != nil || n.Hello.ModelsFreeBytes < need+need/20 {
			continue
		}
		if best == "" || n.Hello.ModelsFreeBytes > bestFree {
			best, bestFree = nid, n.Hello.ModelsFreeBytes
		}
	}
	if best == "" {
		return "", false, errors.New("no online, idle node has room for this model; free space on a node or bring one online")
	}
	return best, true, nil
}

// handleReleaseModel moves a controller-stored model onto one node, then frees
// the controller's copy. The node stays a seed: other nodes copy from it over
// the LAN and only fall back to Hugging Face if it is gone.
func (c *Controller) handleReleaseModel(w http.ResponseWriter, r *http.Request) {
	name := r.PathValue("name")
	var req struct {
		Node string `json:"node"`
	}
	_ = json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req)
	c.mu.Lock()
	m := c.models[name]
	var is ModelRec // as it is now: downloads and other releases change the record
	if m != nil {
		is = ModelRec{Name: m.Name, Storage: m.Storage, Status: m.Status, Share: m.Share, Source: m.Source}
	}
	c.mu.Unlock()
	if m == nil || is.Storage == "direct" || is.Status != "ready" {
		writeJSON(w, 409, map[string]string{"error": "that model is not stored (and ready) on the controller"})
		return
	}
	if is.Share != "" {
		writeJSON(w, 409, map[string]string{"error": "this model is kept in a network folder; there is no controller copy to release"})
		return
	}
	if is.Source != "" {
		writeJSON(w, 409, map[string]string{"error": "this model did not come from Hugging Face, so the controller's copy is the only source and cannot be released"})
		return
	}
	id, push, err := c.pickReleaseNode(m, req.Node)
	if err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	if push {
		if err := c.buildRefusal(r.Context(), id, name); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	nodeName := id
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		nodeName = n.Hello.Hostname
	}
	if push && (nc == nil || c.pipelines[id] != nil) {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "that node is busy or offline: try again when it is idle, or pick another"})
		return
	}
	// Checked and marked under one lock, so two clicks cannot start two releases.
	if why := c.transferBusyLocked(name, false); why != "" {
		c.mu.Unlock()
		writeJSON(w, 409, map[string]string{"error": "The controller's copy stays for now: " + why + "."})
		return
	}
	if c.releasing == nil {
		c.releasing = map[string]string{}
	}
	if push {
		c.releasing[name] = nodeName
	}
	ctx, cancel := context.WithCancel(context.Background())
	p := newPipeline(cancel)
	p.release = true
	if push {
		c.pipelines[id] = p
	}
	files := append([]ModelFile(nil), m.Files...)
	c.mu.Unlock()
	if !push {
		cancel()
		if err := c.unstoreModel(name, nil); err != nil {
			writeJSON(w, 409, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, 200, map[string]any{"ok": true, "node": nodeName, "pushed": false})
		return
	}
	go func() {
		defer func() {
			if p := recover(); p != nil { // running after a fault (crash.go)
				defer crashAfterCleanup("handleReleaseModel", p)()
			}

			c.mu.Lock()
			delete(c.releasing, name)
			c.mu.Unlock()
		}()
		ended := false
		end := func() {
			if !ended {
				ended = true
				c.endPipeline(id, p)
			}
		}
		defer end()
		c.setNodeOp(id, OpStatus{Op: "model.push", Target: name, State: "downloading", BytesTotal: totalBytes(files)})
		fail := func(err error) {
			log.Printf("release %s to node %s failed: %v (the controller keeps its copy)", name, id, explainErr(err))
			c.setNodeOp(id, OpStatus{Op: "model.push", Target: name, State: "failed", Error: explainErr(err)})
		}
		if err := nc.send("model.push", ModelPush{Name: name, Files: files}); err != nil {
			fail(err)
			return
		}
		if err := c.waitNodeOp(ctx, id, "model.push", name, 24*time.Hour); err != nil {
			fail(err)
			return
		}
		if !c.nodeHolds(id, m) {
			fail(errors.New("the node did not report the model after copying: check its free disk space and logs, then try again"))
			return
		}
		// The node has it: it is free for other work while nodes that started copying it from the controller
		// meanwhile finish (the releasing mark stays until then).
		end()
		if why := c.waitTransfers(name, nil); why != "" {
			log.Printf("release %s: kept the controller's copy: %s", name, why)
			return
		}
		if err := c.unstoreModel(name, m); err != nil {
			fail(err)
		}
	}()
	writeJSON(w, 200, map[string]any{"ok": true, "node": nodeName, "pushed": true})
}
