package main

import (
	"net/http"
	"sort"
	"strconv"
)

// LoadOption is one choice in the Load model dialog for one node.
type LoadOption struct {
	Name      string `json:"name"` // library name, or catalog ID when not in the library yet
	Label     string `json:"label"`
	Bytes     int64  `json:"bytes"`
	Ctx       int    `json:"ctx"`
	InLibrary bool   `json:"in_library"`
	Direct    bool   `json:"direct"` // nodes download it from Hugging Face
	Coding    bool   `json:"coding"`
	Vision    bool   `json:"vision"`
	OnNode    bool   `json:"on_node"`
	Engine    string `json:"engine,omitempty"` // "vllm": a Hugging Face folder model that vLLM serves; empty = llama.cpp
	Fit       string `json:"fit"`
	Need      int64  `json:"need_bytes"`
	Group     string `json:"group"` // recommended | library | catalog
	Rank      int    `json:"rank"`  // 1 = best pick for this node; 0 = not recommended
	Reason    string `json:"reason,omitempty"`
	Unified   bool   `json:"unified,omitempty"` // Apple Silicon: runs on the GPU from unified memory
	Evicts    bool   `json:"evicts,omitempty"`  // copying it removes older models to stay under the node's storage limit
	// Expected generation speed (CPU, Apple Silicon and split picks) and where the figure comes from.
	EstTPS    float64 `json:"est_tok_s,omitempty"`
	SpeedSrc  string  `json:"speed_source,omitempty"` // estimate | calibrated | measured
	SpeedLow  bool    `json:"speed_low,omitempty"`    // below the usable speed: show a warning
	SpeedNote string  `json:"speed_note,omitempty"`   // e.g. "Expect ~7.9 tok/s (...)", with a plain warning when slow
	// ExpertsInRAM: a mixture-of-experts model that runs with its experts, or those that do not fit the GPU, in system RAM and the rest in VRAM (the node does that on its own when it loads it).
	ExpertsInRAM bool `json:"experts_in_ram,omitempty"`
	// BuildNote says what the node's llama.cpp is too old for: the whole model (Fit is then "no") or its pictures.
	BuildNote string `json:"build_note,omitempty"`
	shape     *ModelShape
	other     bool  // OnNode, but that copy is of another file under this name (model_other_copy.go)
	ramOnly   int64 // the part of Need that stays in system RAM on a node with a GPU
}

// need is Need as the fit check takes it.
func (o *LoadOption) need() memNeed { return memNeed{Total: o.Need, RAMOnly: o.ramOnly} }

// size is what the ranking takes for how good a model is: the weights it thinks with. A vision projector or
// a lookup table makes the download bigger, not the answers better.
func (o *LoadOption) size() int64 {
	if o.shape != nil && o.shape.WeightBytes > 0 {
		if size := min(o.shape.WeightBytes, o.Bytes) - o.shape.LookupBytes; size > 0 {
			return size
		}
	}
	return o.Bytes
}

// loadOptionsFor lists what a node can load: ready library models and catalog
// models that are not in the library yet, sized for this node. The best coding
// models that fit are marked as recommended, best first (rankBestFit in
// best_fit.go: the biggest model that stays fast). A model is never
// recommended when it does not fit, when the node has no llama.cpp build, or
// when the node lacks disk space for a download. Unknown (custom) models are
// listed but not recommended because they are not known to be coding models.
// c.mu must be held.
func (c *Controller) loadOptionsFor(id string, maxRecommended int) ([]LoadOption, bool) {
	return c.loadOptionsTarget(id, maxRecommended, 0)
}

// loadOptionsTarget is loadOptionsFor with a target speed in tok/s; 0 uses the
// node's saved target (default 8).
func (c *Controller) loadOptionsTarget(id string, maxRecommended int, target float64) ([]LoadOption, bool) {
	n := c.nodes[id]
	if n == nil {
		return nil, false
	}
	if target <= 0 {
		target = n.TargetTPS
	}
	vram, ram, buildOK := n.loadableMemory()
	onNode := map[string]bool{}
	var free int64
	if n.Hello != nil {
		for _, m := range n.Hello.Models {
			onNode[m.Name] = true
		}
		free = int64(n.Hello.ModelsFreeBytes)
	}
	catalog := map[string]*CatalogEntry{}
	cat := catalogNow()
	for i := range cat {
		catalog[cat[i].ID] = &cat[i]
	}
	var opts []LoadOption
	top := c.llamaCeilingLocked(n)
	add := func(o LoadOption) {
		o.OnNode = onNode[o.Name]
		o.other = o.OnNode && c.otherCopyLocked(id, c.models[o.Name])
		need := needOf(o.Name, o.Bytes, o.Ctx, o.shape).on(n.Hello)
		o.Need, o.ramOnly = need.Total, need.RAMOnly
		o.Fit = fitNo
		if buildOK {
			o.Fit = n.fitFor(need, vram, ram)
		}
		needs := c.llamaNeedLocked(o.Name)
		if o.BuildNote = cannotLoadText(needs, top); o.BuildNote != "" {
			o.Fit = fitNo
		} else if o.Fit != fitNo {
			if o.BuildNote = noPicturesText(needs, top); o.BuildNote != "" {
				o.Vision = false
			}
		}
		opts = append(opts, o)
	}
	for _, m := range c.models {
		if !c.canLoadOnLocked(m, id) || m.Embedding || m.Speech || m.Rerank || isAuxName(m.Name) {
			continue // embedding models are not chat models (embed.go)
		}
		if m.Format != "" {
			continue // vLLM folder models are loaded by hand: never ranked, placed or switched to (vllmOptionsLocked lists them for the dialog)
		}
		ce := catalog[m.Name]
		add(LoadOption{Name: m.Name, Label: m.Label, Bytes: m.BytesTotal, Ctx: m.Ctx, InLibrary: true,
			Direct: m.Storage == "direct", Coding: ce != nil && ce.Coding && !ce.Hidden, Vision: m.Vision, shape: pickShape(m.Shape, c.catShapes[m.Name])})
		if m.Label == "" {
			opts[len(opts)-1].Label = m.Name
		}
	}
	for _, e := range cat {
		if e.Embedding || e.Speech || e.Rerank || e.Decision {
			continue
		}
		if m := c.models[e.ID]; m != nil && (m.Status != "failed" || c.canLoadOnLocked(m, id)) {
			continue // in the library (or on its way there)
		}
		add(LoadOption{Name: e.ID, Label: e.Label, Bytes: e.Bytes, Ctx: e.Ctx, Direct: true, Coding: e.Coding && !e.Hidden, Vision: e.MMProj != "", shape: c.catShapes[e.ID]})
	}
	// Rank the candidates that may be recommended (best_fit.go).
	c.rankBestFit(id, n, opts, vram, ram, free, maxRecommended, target)
	for i := range opts {
		if opts[i].Group == "" {
			if opts[i].InLibrary {
				opts[i].Group = "library"
			} else {
				opts[i].Group = "catalog"
			}
		}
	}
	sort.SliceStable(opts, func(a, b int) bool {
		oa, ob := opts[a], opts[b]
		ga, gb := loadGroupOrder(oa.Group), loadGroupOrder(ob.Group)
		if ga != gb {
			return ga < gb
		}
		if oa.Group == "recommended" {
			return oa.Rank < ob.Rank
		}
		if ra, rb := fitRank(oa.Fit), fitRank(ob.Fit); ra != rb {
			return ra < rb
		}
		return oa.Label < ob.Label
	})
	return opts, buildOK
}

func loadGroupOrder(g string) int {
	switch g {
	case "recommended":
		return 0
	case "library":
		return 1
	}
	return 2
}

// handleLoadOptions answers GET /api/nodes/{id}/load-options for the Load model dialog.
func (c *Controller) handleLoadOptions(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	c.lookUpCompat()
	var target float64
	if v := r.URL.Query().Get("target_tps"); v != "" {
		t, err := strconv.ParseFloat(v, 64)
		if err != nil || t < targetMin || t > targetMax {
			writeJSON(w, 400, map[string]string{"error": "target_tps must be between 1 and 100"})
			return
		}
		target = t
	}
	c.mu.Lock()
	opts, buildOK := c.loadOptionsTarget(id, 3, target)
	var saved float64
	if n := c.nodes[id]; n != nil {
		saved = effectiveTarget(n.TargetTPS)
	}
	c.mu.Unlock()
	if opts == nil && !buildOK {
		c.mu.Lock()
		_, known := c.nodes[id]
		c.mu.Unlock()
		if !known {
			writeJSON(w, 404, map[string]string{"error": gone("node")})
			return
		}
	}
	if opts == nil {
		opts = []LoadOption{}
	}
	c.mu.Lock()
	opts = append(opts, c.vllmOptionsLocked(id)...)
	c.mu.Unlock()
	writeJSON(w, 200, map[string]any{"options": opts, "build_ok": buildOK, "target_tps": saved})
}

func pickShape(a, b *ModelShape) *ModelShape {
	if a != nil && a.ActiveFrac > 0 {
		return a
	}
	if b != nil {
		return b
	}
	return a
}
