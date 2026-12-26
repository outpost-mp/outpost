package main

// Embeddings: turn text into vectors on a node (node_embed.go). Used by
// POST /v1/embeddings and, later, knowledge bases. The embedding model is a
// library model flagged as embedding (controller_models.go); it runs on the
// CPU of any online node that has llama.cpp, in a server that starts on demand.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
)

const (
	embedBatchTexts = 32    // texts per job
	embedBatchChars = 60000 // characters per job
	embedMaxTexts   = 2048  // one call
	embedMaxChars   = 32000 // one text (about 8k tokens; a text over the model's window is refused by it)
	embedJobTimeout = 12 * time.Minute
)

// EmbedResult is what Embed returns.
type EmbedResult struct {
	Model   string
	Vectors [][]float32
	Tokens  int
}

// embedPrefix is the text a model family wants in front of a document or a query.
// role is "document", "query" or "" (none: the caller's text goes as is).
func embedPrefix(model, role string) string {
	l := strings.ToLower(model)
	switch {
	case strings.Contains(l, "nomic-embed"):
		switch role {
		case "document":
			return "search_document: "
		case "query":
			return "search_query: "
		}
	case strings.Contains(l, "qwen3-embedding"):
		if role == "query" {
			return "Instruct: Given a question, retrieve passages that answer it\nQuery: "
		}
	}
	return ""
}

// embedModel finds the library model to embed with: the one asked for, or the
// first ready embedding model (catalog order, so the default comes first).
func (c *Controller) embedModel(want string) (*ModelRec, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if want != "" && want != "auto" {
		m := c.models[want]
		if m == nil || !isEmbeddingName(m.Name) {
			return nil, fmt.Errorf("%q is not an embedding model in the library: add one on the Models page", want)
		}
		if m.Status != "ready" {
			return nil, fmt.Errorf("embedding model %s is not ready (%s): wait for its download on the Models page", want, m.Status)
		}
		return m, nil
	}
	for _, e := range catalogNow() {
		if m := c.models[e.ID]; e.Embedding && m != nil && m.Status == "ready" {
			return m, nil
		}
	}
	var names []string
	for _, m := range c.models {
		if m.Status == "ready" && isEmbeddingName(m.Name) {
			names = append(names, m.Name)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return c.models[names[0]], nil
	}
	return nil, errors.New("no embedding model in the library: add Nomic Embed Text on the Models page first")
}

// embedNode picks the node to embed on: one that has the model already, then the one with the most cores.
func (c *Controller) embedNode(m *ModelRec) (string, error) { return c.auxNode(m, "") }

// errAllNodesAway: no node is connected at all, so what the online nodes lack is not the reason.
var errAllNodesAway = errors.New("no node is online: on the Nodes page, add a node, or check that the machines of the nodes there are on, awake and connected, then try again")

// auxNode picks the node for a small helper model (embeddings, speech): one that has the model already, then the
// one with the most cores. A feature, when given, must be in the node's Hello (older nodes do not know the job).
func (c *Controller) auxNode(m *ModelRec, feature string) (string, error) {
	type cand struct {
		id    string
		has   bool
		cores int
	}
	var cands []cand
	online := false               // some node is connected
	old := false                  // a node was left out because its Outpost is too old for this job
	resting := false              // a node was left out only because a job on it just failed
	var rested time.Duration      // and the first of those is back after this
	var off []string              // nodes left out only because they take no work now, and why
	full, fullHas := false, false // a node was left out only because its memory is taken now; it has the model
	now := time.Now()
	c.mu.Lock()
	for id, lv := range c.lives {
		if lv.conn == nil {
			continue
		}
		n := c.nodes[id]
		online = online || n != nil
		hb := c.peekLiveLocked(id).hb
		if n == nil || n.Hello == nil || n.Hello.Runtime == nil {
			continue
		}
		why := ""
		switch {
		case hb != nil && hb.Paused:
			why = "is paused"
		case !n.Hours.open(now):
			why = "is outside its working hours"
		case c.pipelines[id] != nil:
			why = "is busy with a pooled model"
		}
		if until := c.peekLiveLocked(id).cooldown; why == "" && !until.IsZero() && now.Before(until) {
			if left := until.Sub(now); !resting || left < rested {
				rested = left
			}
			resting = true
			continue
		}
		if feature != "" && !hasFeature(n.Hello.Features, feature) || feature == "" && nodeBefore(n.Hello, sinceEmbed) {
			old = true
			continue
		}
		if feature == "job.decide" && !decideNodeOK(n.Hello, m.Name) { // decide.go: llama.cpp build and RAM
			continue
		}
		if why != "" {
			off = append(off, c.nodeLabelLocked(id)+" "+why)
			continue
		}
		has := false
		for _, mi := range n.Hello.Models {
			if mi.Name == m.Name {
				has = true
			}
		}
		if feature == "job.decide" && !decideHasRoom(n.Hello, hb, m, n.keepFreeRAM(), now.Sub(c.peekLiveLocked(id).decideRan)) {
			full, fullHas = true, fullHas || has
			continue
		}
		cands = append(cands, cand{id, has, n.Hello.CPU.Threads})
	}
	c.mu.Unlock()
	if !online {
		return "", errAllNodesAway
	}
	if len(cands) == 0 && full {
		return "", errDecideNoRoom
	}
	if len(cands) == 0 && resting && feature == "" {
		return "", &askAgainErr{errors.New("the nodes that could do this are resting after a job that just failed: try again in a minute"), max(rested, time.Second)}
	}
	if len(cands) == 0 && len(off) > 0 {
		sort.Strings(off)
		return "", &askAgainErr{errors.New("no node takes this work right now: " + strings.Join(off, ", ")), retryMost}
	}
	if len(cands) == 0 {
		if feature != "" {
			what := "turn speech into text"
			switch feature {
			case "job.rerank":
				what = "rerank search results"
			case "job.decide":
				what = "run the decision model (it needs llama.cpp b13209 or newer and enough memory)"
			}
			return "", errors.New("no online node can " + what + ": it needs llama.cpp and this version of Outpost")
		}
		if old {
			return "", errors.New("the online nodes with llama.cpp run an older Outpost that cannot compute embeddings: update one of them on the Nodes page, or load any model once on a newer node, which installs llama.cpp there")
		}
		return "", errors.New("no online node has llama.cpp installed, so nothing can compute embeddings: load any model on a node once, which installs it")
	}
	sort.Slice(cands, func(i, j int) bool {
		if cands[i].has != cands[j].has {
			return cands[i].has
		}
		if cands[i].cores != cands[j].cores {
			return cands[i].cores > cands[j].cores
		}
		return cands[i].id < cands[j].id
	})
	if fullHas && !cands[0].has {
		return "", errDecideNoRoom // wait for that node rather than copy the model to another one
	}
	return cands[0].id, nil
}

// Embed returns one vector per text, L2-normalised, from the named embedding
// model ("" or "auto": the default one). role is "document", "query" or "".
func (c *Controller) Embed(ctx context.Context, want, role string, texts []string) (*EmbedResult, error) {
	if len(texts) == 0 {
		return nil, errors.New("nothing to embed")
	}
	if len(texts) > embedMaxTexts {
		return nil, fmt.Errorf("at most %d texts per call", embedMaxTexts)
	}
	m, err := c.embedModel(want)
	if err != nil {
		return nil, err
	}
	id, err := c.embedNode(m)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return nil, errNodeAway
	}
	pre := embedPrefix(m.Name, role)
	res := &EmbedResult{Model: m.Name}
	for i := 0; i < len(texts); {
		j, chars := i, 0
		var batch []string
		for j < len(texts) && len(batch) < embedBatchTexts && (len(batch) == 0 || chars+len(texts[j]) <= embedBatchChars) {
			t := texts[j]
			if len(t) > embedMaxChars {
				return nil, fmt.Errorf("text %d is too long (%d characters, at most %d)", j, len(t), embedMaxChars)
			}
			if role != "" { // Outpost's own search: part of a passage is found, a refused one is not
				t = clipForEmbed(t)
			}
			batch = append(batch, pre+t)
			chars += len(t)
			j++
		}
		// One batch at a time on a node, and somebody else's in between: indexing a long document must not hold up
		// everybody's searches until it is done. A question goes before documents.
		out, err := func() (*EmbedOutput, error) {
			unlock, err := c.embedTurns.lock(ctx, lineUser(ctx), id, role == "query")
			if err != nil {
				return nil, err
			}
			defer unlock() // also when the call panics: the handler is recovered, and the node's turns would stay taken for good
			if i == 0 {
				if err := c.ensureModelOnNode(ctx, id, m); err != nil {
					return nil, err
				}
			}
			return c.runEmbedJob(ctx, id, m.Name, batch)
		}()
		if err != nil {
			return nil, err
		}
		res.Vectors = append(res.Vectors, out.Vectors...)
		res.Tokens += out.Tokens
		i = j
	}
	for _, v := range res.Vectors {
		normalize(v)
	}
	c.recordTokenUse(ctx, tokenUse{Embeds: 1, EmbedIn: res.Tokens})
	c.useStore().note(id, m.Name, time.Now()) // "Last used" on the Models page (model_use.go)
	return res, nil
}

// clipForEmbed cuts a text that would not fit the embedding server's window. Passages are measured in characters,
// about four to a token in English and about one in Chinese or Japanese; the numbers here are on the safe side.
func clipForEmbed(s string) string {
	left := float64(embedCtx) * 0.93 // room for the prefix
	for i, r := range s {
		switch {
		case r < 0x80:
			left -= 0.4
		case r < 0x900: // Latin with accents, Greek, Cyrillic, Hebrew, Arabic
			left -= 0.7
		default:
			left -= 1.1
		}
		if left < 0 {
			return s[:i]
		}
	}
	return s
}

func (c *Controller) runEmbedJob(ctx context.Context, nodeID, model string, texts []string) (*EmbedOutput, error) {
	spec, _ := json.Marshal(EmbedSpec{Model: model, Texts: texts})
	job := &JobDispatch{Kind: "embed", TimeoutS: int(embedJobTimeout.Seconds()), Spec: spec}
	ch, err := c.dispatchJob(nodeID, job, "embed "+model)
	if err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return nil, res.Error
			}
			return nil, errors.New("embedding " + res.Status)
		}
		var out EmbedOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			return nil, err
		}
		if err := checkEmbedShape(out.Vectors, len(texts)); err != nil {
			return nil, err
		}
		return &out, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, ctx.Err()
	}
}

// checkEmbedShape refuses a node's embedding result unless it holds one vector per text and all vectors have
// the same sensible length. The search index stores them as one block and slices it by that length, so a
// faulty node returning ragged or empty vectors would otherwise make a later search read past the end.
func checkEmbedShape(vecs [][]float32, want int) error {
	if len(vecs) != want {
		return fmt.Errorf("the node returned %d vectors for %d texts", len(vecs), want)
	}
	for _, v := range vecs {
		if len(v) == 0 || len(v) > 8192 || len(v) != len(vecs[0]) {
			return fmt.Errorf("the node returned embedding vectors of unusable or mixed lengths (%d and %d)", len(vecs[0]), len(v))
		}
	}
	return nil
}

// normalize scales v to length 1 (a zero vector is left alone).
func normalize(v []float32) {
	var s float64
	for _, x := range v {
		s += float64(x) * float64(x)
	}
	if s == 0 {
		return
	}
	k := float32(1 / math.Sqrt(s))
	for i := range v {
		v[i] *= k
	}
}
