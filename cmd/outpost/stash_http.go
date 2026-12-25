package main

// The Stash's HTTP API (the web UI's Stash page and the project Stash dialog use it).

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"
)

func (c *Controller) stashRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/stash", c.auth(c.handleStashList))
	mux.HandleFunc("POST /api/stash", c.authSession(c.handleStashCreate))
	mux.HandleFunc("GET /api/stash/{id}", c.auth(c.handleStashGet))
	mux.HandleFunc("POST /api/stash/{id}", c.authSession(c.handleStashUpdate))
	mux.HandleFunc("DELETE /api/stash/{id}", c.authSession(c.handleStashDelete))
	mux.HandleFunc("POST /api/stash/{id}/resources", c.authSession(c.handleStashUpload))
	mux.HandleFunc("DELETE /api/stash/{id}/resources/{rid}", c.authSession(c.handleStashRemoveResource))
	mux.HandleFunc("GET /api/stash/{id}/resources/{rid}/file", c.auth(c.handleStashFile))
	mux.HandleFunc("POST /api/stash/{id}/search", c.auth(c.handleStashSearch))
	mux.HandleFunc("GET /api/stash/{id}/passages/{n}", c.auth(c.handleStashPassage))
	mux.HandleFunc("POST /api/stash/{id}/reindex", c.authSession(c.handleStashReindex))
}

type stashView struct {
	ID          string    `json:"id"`
	Name        string    `json:"name"`
	Description string    `json:"description,omitempty"`
	ProjectID   string    `json:"project_id,omitempty"`
	Status      string    `json:"status"` // empty | indexing | needs_reindex | ready
	Resources   int       `json:"resources"`
	Passages    int       `json:"passages"`
	Bytes       int64     `json:"bytes"`
	Model       string    `json:"model,omitempty"`
	Progress    int       `json:"progress,omitempty"` // percent, while indexing
	Failed      int       `json:"failed,omitempty"`
	OldCut      int       `json:"old_cut,omitempty"` // files cut by an older version: Re-index finds more in them
	ChunkChars  int       `json:"chunk_chars"`
	Overlap     int       `json:"overlap"`
	Updated     time.Time `json:"updated"`
}

func (c *Controller) stashViewOf(s *Stash) stashView {
	s.mu.RLock()
	defer s.mu.RUnlock()
	size, overlap := s.cut()
	v := stashView{ID: s.ID, Name: s.Name, Description: s.Description, ProjectID: s.ProjectID, Status: c.stashStatusLocked(s), Resources: len(s.Resources),
		Passages: s.passageCount(), Model: s.Model, ChunkChars: size, Overlap: overlap, Updated: s.Updated}
	var done, total int
	for _, r := range s.Resources {
		v.Bytes += r.Bytes
		if r.Status == resFailed {
			v.Failed++
		}
		if r.Status == resReady && r.Cut < stashCutNow {
			v.OldCut++
		}
		if r.Status == resIndexing || r.Status == resQueued {
			done += r.Done
			total += max(r.Total, 1)
		}
	}
	if total > 0 {
		v.Progress = 100 * done / total
	}
	return v
}

func firstInt(a, b int) int {
	if a != 0 {
		return a
	}
	return b
}

func (c *Controller) handleStashList(w http.ResponseWriter, r *http.Request) {
	project := r.URL.Query().Get("project")
	var out []stashView
	me := c.me(r).ID
	for _, s := range c.stashList() {
		if !owns(me, s.Owner) {
			continue
		}
		if project != "" && s.ProjectID != project {
			continue
		}
		if project == "" && s.ProjectID != "" && r.URL.Query().Get("all") == "" {
			continue // a project's own stash is managed on its project page
		}
		out = append(out, c.stashViewOf(s))
	}
	if out == nil {
		out = []stashView{}
	}
	cur := ""
	if m, err := c.embedModel(""); err == nil {
		cur = m.Name
	}
	writeJSON(w, 200, map[string]any{"stashes": out, "embed_model": cur, "embed_ready": cur != ""})
}

func (c *Controller) handleStashCreate(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Name        string `json:"name"`
		Description string `json:"description"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	s, err := c.stashCreate(c.me(r).ID, req.Name, req.Description, "")
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, c.stashViewOf(s))
}

func (c *Controller) handleStashGet(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	v := c.stashViewOf(s)
	s.mu.RLock()
	res := make([]Resource, len(s.Resources))
	for i, x := range s.Resources {
		res[i] = *x
	}
	s.mu.RUnlock()
	cur := ""
	if m, err := c.embedModel(""); err == nil {
		cur = m.Name
	}
	writeJSON(w, 200, map[string]any{"stash": v, "resources": res, "embed_model": cur, "embed_ready": cur != ""})
}

func (c *Controller) handleStashUpdate(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	var req struct {
		Name        *string `json:"name"`
		Description *string `json:"description"`
		ChunkChars  *int    `json:"chunk_chars"`
		Overlap     *int    `json:"overlap"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if e := c.stashApplyUpdate(s, req.Name, req.Description, req.ChunkChars, req.Overlap); e != nil {
		writeJSON(w, e.code, map[string]string{"error": e.msg})
		return
	}
	writeJSON(w, 200, c.stashViewOf(s))
}

type httpErr struct {
	code int
	msg  string
}

func (c *Controller) stashApplyUpdate(s *Stash, name, desc *string, chunk, overlap *int) *httpErr {
	s.mu.Lock()
	defer s.mu.Unlock()
	// Everything is checked before anything is changed: a refused request (409
	// while indexing runs) must leave the stash as it was. A passage size set
	// here and refused would still cut the queued resources and would make the
	// repeated request look like no change, so nothing was ever cut again.
	newName, newDesc := s.Name, s.Description
	if name != nil {
		if newName = cleanStashText(*name, stashNameMax); newName == "" {
			return &httpErr{400, "give the folder a name"}
		}
	}
	if desc != nil {
		newDesc = cleanStashText(*desc, stashDescMax)
	}
	rebuild := false
	size, ov := s.ChunkChars, s.Overlap
	if chunk != nil || overlap != nil {
		oldSize, oldOv := s.cut()
		size, ov = oldSize, oldOv
		if chunk != nil {
			size = *chunk
			ov = min(ov, size/3) // the overlap in use may be too much for smaller passages
		}
		if overlap != nil {
			ov = *overlap
		}
		if size < stashChunkMin || size > stashChunkMax || ov < 0 || ov > size/3 {
			return &httpErr{400, fmt.Sprintf("passage size must be %d to %d characters and the overlap at most a third of it", stashChunkMin, stashChunkMax)}
		}
		rebuild = size != oldSize || ov != oldOv
		if ov == 0 {
			ov = -1 // none (0 is "never set": the default)
		}
	}
	if rebuild && len(s.Resources) > 0 && s.working {
		return &httpErr{409, "indexing is running; change the passage size when it is done"}
	}
	s.Name, s.Description, s.ChunkChars, s.Overlap = newName, newDesc, size, ov
	if rebuild && len(s.Resources) > 0 {
		// New passage sizes: every resource is cut and embedded again from its stored file.
		s.idx = &stashIndex{}
		s.Model, s.Dim = "", 0
		for _, x := range s.Resources {
			x.Status, x.Passages, x.Done, x.Error = resQueued, 0, 0, ""
		}
		_ = s.saveIndexLocked()
		c.stashKick(s)
	}
	s.Updated = time.Now()
	if err := s.saveLocked(); err != nil {
		return &httpErr{500, err.Error()}
	}
	return nil
}

func (c *Controller) handleStashDelete(w http.ResponseWriter, r *http.Request) {
	if !c.stashDelete(r.PathValue("id")) {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

// POST /api/stash/{id}/resources?name=file.pdf with the file's bytes as the body (pasted text: any .txt or .md name).
func (c *Controller) handleStashUpload(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	data, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxResourceBytes+1))
	if err != nil {
		writeJSON(w, 413, map[string]string{"error": fmt.Sprintf("the file is larger than %d MB", maxResourceBytes>>20)})
		return
	}
	res, err := c.stashAddResource(s, r.URL.Query().Get("name"), data)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	s.mu.RLock()
	cp := *res
	s.mu.RUnlock()
	writeJSON(w, 200, cp)
}

func (c *Controller) handleStashRemoveResource(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil || !c.stashRemoveResource(s, r.PathValue("rid")) {
		writeJSON(w, 404, map[string]string{"error": gone("resource")})
		return
	}
	writeJSON(w, 200, map[string]bool{"ok": true})
}

func (c *Controller) handleStashFile(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	s.mu.RLock()
	var res *Resource
	for _, x := range s.Resources {
		if x.ID == r.PathValue("rid") {
			cp := *x
			res = &cp
		}
	}
	s.mu.RUnlock()
	if res == nil {
		writeJSON(w, 404, map[string]string{"error": gone("resource")})
		return
	}
	f, err := os.Open(filepath.Join(s.dir, "files", res.File))
	if err != nil {
		writeJSON(w, 404, map[string]string{"error": "the file is gone from the controller's disk: add it again"})
		return
	}
	defer f.Close()
	w.Header().Set("Content-Type", "application/octet-stream")
	setDownload(w, res.Name)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	_, _ = io.Copy(w, f)
}

func (c *Controller) handleStashReindex(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	if err := c.stashReindex(s); err != nil {
		writeJSON(w, 409, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, c.stashViewOf(s))
}

// hitView is a search hit for the UI: the passage with its resource and stash names.
type hitView struct {
	StashHit
	ResName string `json:"resource"`
}

func (c *Controller) handleStashSearch(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Q string `json:"q"`
		K int    `json:"k"`
	}
	if err := json.NewDecoder(io.LimitReader(r.Body, 1<<16)).Decode(&req); err != nil || strings.TrimSpace(req.Q) == "" {
		writeJSON(w, 400, map[string]string{"error": "type something to search for"})
		return
	}
	if c.stashGet(id) == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Minute)
	defer cancel()
	hits, note, err := c.stashSearch(ctx, []string{id}, req.Q, min(max(req.K, 1), 20))
	if err != nil {
		writeJSON(w, 502, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, map[string]any{"hits": hits, "note": note})
}

func (c *Controller) handleStashPassage(w http.ResponseWriter, r *http.Request) {
	s := c.stashGet(r.PathValue("id"))
	n, _ := strconv.Atoi(r.PathValue("n"))
	if s == nil {
		writeJSON(w, 404, map[string]string{"error": gone("Artifacts folder")})
		return
	}
	s.mu.RLock()
	defer s.mu.RUnlock()
	if n >= minPassageRef { // from an answer (passageRef, snippetRef)
		if n = s.findPassageLocked(n); n < 0 {
			writeJSON(w, 404, map[string]string{"error": "this passage is no longer in the folder: its file was removed, or changed or indexed again since the answer. For an answer of an older version it can also be that several passages begin alike"})
			return
		}
	}
	if s.idx == nil || n < 0 || n >= len(s.idx.ps) {
		writeJSON(w, 404, map[string]string{"error": gone("passage")})
		return
	}
	p := s.idx.ps[n]
	out := map[string]any{"passage": p, "index": n, "resource": s.resourceNameLocked(p.Res), "stash": s.Name}
	if !owns(c.me(r).ID, s.Owner) { // a member of the project: the passage the answer was given, and no more of the file
		writeJSON(w, 200, out)
		return
	}
	if n > 0 && s.idx.ps[n-1].Res == p.Res {
		out["before"] = s.idx.ps[n-1].Text
	}
	if n+1 < len(s.idx.ps) && s.idx.ps[n+1].Res == p.Res {
		out["after"] = s.idx.ps[n+1].Text
	}
	writeJSON(w, 200, out)
}

// findPassageLocked finds the place of the passage that a passageRef or a snippetRef stands for, or -1. s.mu is held for
// reading. Of passages that only begin alike it takes the one on the right page, and none when that leaves several.
func (s *Stash) findPassageLocked(ref int) int {
	if s.idx == nil {
		return -1
	}
	names := map[string]string{}
	for _, r := range s.Resources {
		names[r.ID] = r.Name
	}
	same, alike, onPage := -1, []int(nil), []int(nil)
	left := ref & 255 // passages with the same text still to be passed over
	for i, p := range s.idx.ps {
		name, ok := names[p.Res]
		if !ok {
			continue
		}
		if passageRef(name, p.Text, 0) == ref&^255 {
			if same = i; left == 0 {
				return i
			}
			left--
		}
		if at := snippetRef(name, snippetOf(p.Text), p.Page); at>>8 == ref>>8 {
			alike = append(alike, i)
			if at == ref {
				onPage = append(onPage, i)
			}
		}
	}
	switch {
	case same >= 0: // one of its repeats is gone: the text is the same
		return same
	case len(alike) == 1:
		return alike[0]
	case len(onPage) == 1:
		return onPage[0]
	}
	return -1
}

func (s *Stash) resourceNameLocked(id string) string {
	for _, r := range s.Resources {
		if r.ID == id {
			return r.Name
		}
	}
	return "(removed)"
}

// stashSearch searches the named stashes for q and returns up to k hits, best first. note says
// when words only could be used (no embedding model, or a stash that needs re-indexing).
func (c *Controller) stashSearch(ctx context.Context, ids []string, q string, k int) ([]hitView, string, error) {
	var stashes []*Stash
	for _, id := range ids {
		if s := c.stashGet(id); s != nil {
			stashes = append(stashes, s)
		}
	}
	if len(stashes) == 0 {
		return nil, "", errors.New(gone("Artifacts folder"))
	}
	var qvec []float32
	cur := ""
	var embedErr error
	if m, err := c.embedModel(""); err == nil {
		cur = m.Name
		need := false
		for _, s := range stashes {
			s.mu.RLock()
			need = need || (s.Model == cur && s.passageCount() > 0)
			s.mu.RUnlock()
		}
		if need {
			res, err := c.Embed(ctx, "", "query", []string{q})
			if err != nil {
				embedErr = err
			} else {
				qvec = res.Vectors[0]
			}
		}
	}
	kk := k // candidates asked of each stash: more when a reranker will pick the best k among them (rerank.go)
	rr := c.rerankAvailable()
	if rr {
		kk = min(max(k*3, 12), rerankMaxDocs)
	}
	var all []hitView
	words := 0
	for _, s := range stashes {
		s.mu.RLock()
		for s.idx != nil && !s.idx.built() {
			s.mu.RUnlock()
			s.mu.Lock()
			if s.idx != nil {
				s.idx.build()
			}
			s.mu.Unlock()
			s.mu.RLock()
		}
		ix := s.idx
		var hits []StashHit
		if ix != nil {
			use := qvec
			if s.Model != cur {
				use = nil
			}
			if use == nil && len(ix.ps) > 0 {
				words++
			}
			hits = ix.search(q, use, kk)
		}
		for _, h := range hits {
			h.Stash, h.near = s.ID, nearFor(s.Model)
			for i := h.Index - 1; i >= 0 && ix.ps[i].Res == h.Res; i-- {
				if ix.ps[i].Text == h.Text {
					h.before++
				}
			}
			all = append(all, hitView{StashHit: h, ResName: s.resourceNameLocked(h.Res)})
		}
		s.mu.RUnlock()
	}
	fuseAll(all)
	if rr {
		all, _ = c.rerankHits(ctx, q, all, k) // on any failure the search's own order stands
	}
	if len(all) > k {
		all = all[:k]
	}
	note := ""
	switch {
	case embedErr != nil:
		note = "Searched by words only: the embedding model could not be reached (" + embedErr.Error() + ")."
	case words > 0 && cur == "":
		note = "Searched by words only: there is no embedding model in the library yet."
	case words > 0:
		note = "Searched by words only: Artifacts need re-indexing for the current embedding model."
	}
	return all, note, nil
}
