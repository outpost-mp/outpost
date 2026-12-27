package main

// Reranking on a node: a third on-demand llama-server beside the embedding and speech ones (node_embed.go,
// node_speech.go), started with --reranking for a small reranker model on the CPU, kept a few minutes and
// stopped. The controller sends jobs of kind "rerank" (rerank.go) with a question and up to a few dozen
// passages; the node returns one relevance score per passage. Text stays in memory, nothing is written to disk.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"time"
)

const (
	rerankCtx      = 4096 // tokens for a question plus one passage
	rerankCallMax  = 2 * time.Minute
	rerankMaxReply = 1 << 20
)

// RerankSpec is the spec of a job with kind "rerank".
type RerankSpec struct {
	Model string   `json:"model"`
	Query string   `json:"query"`
	Docs  []string `json:"docs"`
}

// RerankOutput is the result of a "rerank" job: Scores[i] is the relevance of Docs[i], higher is better.
type RerankOutput struct {
	Model  string    `json:"model"`
	Scores []float64 `json:"scores"`
}

func newRerankMgr(n *Node) *embedMgr { return &embedMgr{n: n, rerank: true} }

// rerankServerArgs is llama-server's command line for a reranker: CPU only, one slot.
func rerankServerArgs(model string, port int, name string) []string {
	return []string{"-m", model, "--host", "127.0.0.1", "--port", strconv.Itoa(port), "--no-webui", "--reranking",
		"-c", strconv.Itoa(rerankCtx), "-b", strconv.Itoa(rerankCtx), "-ub", strconv.Itoa(rerankCtx), "-np", "1", "-ngl", "0", "-a", name}
}

// parseRerank reads llama-server's /v1/rerank answer into one score per document, by document index.
func parseRerank(raw []byte, want int) ([]float64, error) {
	var r struct {
		Results []struct {
			Index int      `json:"index"`
			Score *float64 `json:"relevance_score"`
		} `json:"results"`
	}
	if err := json.Unmarshal(raw, &r); err != nil {
		return nil, errors.New("unreadable rerank answer")
	}
	if len(r.Results) != want {
		return nil, errors.New("the rerank server returned the wrong number of scores")
	}
	scores := make([]float64, want)
	seen := make([]bool, want)
	for _, x := range r.Results {
		if x.Index < 0 || x.Index >= want || x.Score == nil || seen[x.Index] {
			return nil, errors.New("the rerank server returned a bad score")
		}
		seen[x.Index] = true
		scores[x.Index] = *x.Score
	}
	return scores, nil
}

// rerankDocs scores the documents against the query with the named model.
func (e *embedMgr) rerankDocs(ctx context.Context, model, query string, docs []string) ([]float64, *ErrInfo) {
	e.callMu.Lock()
	defer e.callMu.Unlock()
	return askTwice(ctx, e.what(), func() ([]float64, *ErrInfo, bool) { return e.rerankOnce(ctx, model, query, docs) })
}

// rerankOnce is one try of rerankDocs. lost: the server went away without an answer. callMu is held.
func (e *embedMgr) rerankOnce(ctx context.Context, model, query string, docs []string) (scores []float64, ei *ErrInfo, lost bool) {
	port, ei := e.ensure(ctx, model)
	if ei != nil {
		return nil, ei, false
	}
	body, _ := json.Marshal(map[string]any{"model": model, "query": query, "documents": docs})
	cctx, cancel := context.WithTimeout(ctx, rerankCallMax)
	defer cancel()
	req, _ := http.NewRequestWithContext(cctx, "POST", "http://127.0.0.1:"+strconv.Itoa(port)+"/v1/rerank", bytes.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	e.mu.Lock()
	if e.key != "" {
		req.Header.Set("Authorization", "Bearer "+e.key)
	}
	e.mu.Unlock()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, errf("cancelled", true, "cancelled"), false
		}
		e.stop()                                                                                // restart on the next try
		return nil, errf("internal", true, "rerank request failed: %v", err), cctx.Err() == nil // else it was too slow
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, rerankMaxReply))
	if resp.StatusCode != 200 {
		ei, lost = e.refused("text", resp.StatusCode, raw)
		return nil, ei, lost
	}
	scores, err = parseRerank(raw, len(docs))
	if err != nil {
		return nil, errf("internal", true, "%v", err), false
	}
	e.mu.Lock()
	e.lastUsed = time.Now()
	e.mu.Unlock()
	return scores, nil, false
}

// runRerank handles a job with kind "rerank".
func (n *Node) runRerank(ctx context.Context, jd JobDispatch, res *JobResult) {
	var spec RerankSpec
	if err := json.Unmarshal(jd.Spec, &spec); err != nil || spec.Model == "" || spec.Query == "" || len(spec.Docs) == 0 {
		res.Status, res.Error = "failed", errf("bad_request", false, "rerank spec needs a model, a query and documents")
		return
	}
	scores, ei := n.rerank.rerankDocs(ctx, spec.Model, spec.Query, spec.Docs)
	switch {
	case errors.Is(ctx.Err(), context.DeadlineExceeded):
		res.Status = "timed_out"
	case errors.Is(ctx.Err(), context.Canceled):
		res.Status = "cancelled"
	case ei != nil:
		res.Status, res.Error = "failed", ei
	default:
		res.Status = "succeeded"
		res.Output, _ = json.Marshal(RerankOutput{Model: spec.Model, Scores: scores})
	}
}
