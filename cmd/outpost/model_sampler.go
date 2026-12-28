package main

// Per-model sampler settings. An admin can set temperature, top-p, top-k and min-p for a model in its
// details; a request that does not send a value gets the model's. What a request sends always wins,
// then what the model's own GGUF file stores (general.sampling.*, read with the header), and what is
// still empty falls to the node's built-in family defaults (node_sampling.go).

import (
	"encoding/json"
	"net/http"
)

// Sampler holds the settings an admin chose; nil means "not set".
type Sampler struct {
	Temperature *float64 `json:"temperature,omitempty"`
	TopP        *float64 `json:"top_p,omitempty"`
	TopK        *int     `json:"top_k,omitempty"`
	MinP        *float64 `json:"min_p,omitempty"`
}

func (s *Sampler) empty() bool {
	return s == nil || (s.Temperature == nil && s.TopP == nil && s.TopK == nil && s.MinP == nil)
}

func inRange(v *float64, lo, hi float64) bool { return v == nil || (*v >= lo && *v <= hi) }

// valid checks the ranges llama-server accepts.
func (s *Sampler) valid() string {
	switch {
	case !inRange(s.Temperature, 0, 2):
		return "temperature is between 0 and 2"
	case !inRange(s.TopP, 0, 1):
		return "top-p is between 0 and 1"
	case !inRange(s.MinP, 0, 1):
		return "min-p is between 0 and 1"
	case s.TopK != nil && (*s.TopK < 0 || *s.TopK > 500):
		return "top-k is between 0 and 500 (0 turns it off)"
	}
	return ""
}

// fill sets every parameter the request left nil.
func (s *Sampler) fill(p *InferenceParams) {
	if s.empty() {
		return
	}
	if p.Temperature == nil {
		p.Temperature = s.Temperature
	}
	if p.TopP == nil {
		p.TopP = s.TopP
	}
	if p.TopK == nil {
		p.TopK = s.TopK
	}
	if p.MinP == nil {
		p.MinP = s.MinP
	}
}

// applyModelSampling fills spec's sampler parameters from the library model the node has loaded.
func (c *Controller) applyModelSampling(nodeID string, spec *InferenceSpec) {
	name := spec.Model
	c.mu.Lock()
	if name == "" {
		if hb := c.peekLiveLocked(nodeID).hb; hb != nil {
			name = hb.LoadedModel
		}
	}
	var s, g *Sampler
	if m := c.models[name]; m != nil {
		if !m.Sampling.empty() {
			cp := *m.Sampling
			s = &cp
		}
		g = ggufSampler(m.Shape)
	}
	c.mu.Unlock()
	if s != nil {
		s.fill(&spec.Params)
	}
	// Then what the model's own file says, ahead of the built-in family defaults. A call that asks a
	// thinking model not to think keeps the family's non-thinking values: a file only stores one set.
	if g != nil && !spec.Params.NoThink {
		g.fill(&spec.Params)
	}
}

// ggufSampler is the sampler settings stored in the model's GGUF header, or nil.
func ggufSampler(sh *ModelShape) *Sampler {
	if sh == nil || sh.Sampler == nil {
		return nil
	}
	g := &Sampler{Temperature: sh.Sampler.Temp, TopP: sh.Sampler.TopP, TopK: sh.Sampler.TopK}
	if g.empty() || g.valid() != "" {
		return nil
	}
	return g
}

// handleSetModelSampling saves (or, with every field empty, clears) a model's sampler settings.
func (c *Controller) handleSetModelSampling(w http.ResponseWriter, r *http.Request) {
	defer c.modelSavedNow(r.PathValue("name")) // before the answer leaves, once c.mu is free (asyncwrite.go)
	var req Sampler
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if msg := req.valid(); msg != "" {
		writeJSON(w, 400, map[string]string{"error": msg})
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	m, ok := c.models[r.PathValue("name")]
	if !ok {
		writeJSON(w, 404, map[string]string{"error": gone("model")})
		return
	}
	if req.empty() {
		m.Sampling = nil
	} else {
		m.Sampling = &req
	}
	c.saveModelLocked(m)
	writeJSON(w, 200, map[string]bool{"ok": true})
}
