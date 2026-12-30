package main

// Reranker for document, Artifacts and research search. Search finds candidate passages by words and by
// meaning (stash_search.go); when a reranker model is in the library and a node can run it, the best few
// dozen candidates are re-scored against the question and re-ordered before the chat model sees them. A
// small reranker model (catalog: Qwen3-Reranker) runs on a node's CPU in a server of its own (node_rerank.go).
// There is no setting: it is used when present, and any failure (no node, slow node, model still copying)
// leaves the order exactly as the search had it. The search never waits for a model download.

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"
	"sync/atomic"
	"time"
)

const (
	rerankMaxDocs    = 30               // candidates sent in one job
	rerankDocChars   = 1500             // characters of a passage the reranker reads
	rerankQueryChars = 500              // characters of the question
	rerankWait       = 25 * time.Second // a search never waits longer than this for scores
	rerankJobTimeout = 90 * time.Second // node-side limit of one job
)

// rerankModelLocked is the reranker to use: the first ready catalog one, else any ready model whose name says so.
// c.mu must be held.
func (c *Controller) rerankModelLocked() *ModelRec {
	for _, e := range catalogNow() {
		if m := c.models[e.ID]; e.Rerank && m != nil && m.Status == "ready" {
			return m
		}
	}
	var names []string
	for _, m := range c.models {
		if m.Status == "ready" && m.kind() == kindRerank {
			names = append(names, m.Name)
		}
	}
	if len(names) > 0 {
		sort.Strings(names)
		return c.models[names[0]]
	}
	return nil
}

// rerankAvailable says whether a search should ask for more candidates and rerank them: a reranker is in the
// library and the last attempt did not fail a few minutes ago.
func (c *Controller) rerankAvailable() bool {
	if rerankCooling() {
		return false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.rerankModelLocked() != nil
}

// After a failed warm-up, job or wait, searches skip the reranker for a while, so a wrong model name or a slow
// node costs one slow search, not every search. After a slow search the pause is short: the node goes on loading the
// model, and the next search must come before the node stops it again (embedIdle). If that one is slow too, the pause is long.
const (
	rerankCooldown  = 10 * time.Minute
	rerankSlowPause = 2 * time.Minute
)

var (
	rerankCoolUntil, rerankSlowAt atomic.Int64 // by monoNow; rerankSlowAt is 0 after a search that got its scores
	rerankFailMu                  sync.Mutex   // one rerankFailed at a time
)

func rerankCooling() bool { return monoNow() < rerankCoolUntil.Load() }
func rerankCoolDown()     { rerankCoolUntil.Store(monoNow() + int64(rerankCooldown)) }

// rerankFailed sets the pause after a search that got no scores.
func rerankFailed(err error) {
	if !errors.Is(err, context.DeadlineExceeded) {
		rerankCoolDown()
		return
	}
	rerankFailMu.Lock()
	defer rerankFailMu.Unlock()
	if rerankCooling() { // it ran beside the search that set the pause
		return
	}
	now := monoNow()
	if last := rerankSlowAt.Swap(now); last != 0 && now-last < int64(embedIdle) {
		rerankCoolDown()
		return
	}
	rerankCoolUntil.Store(now + int64(rerankSlowPause))
}

// rerankNodeLocks makes one job run on a node at a time.
var rerankNodeLocks sync.Map // node id -> chan struct{} (size 1, so a waiting search can give up with its context)

// rerankWarming keeps one background copy of the model per node going.
var rerankWarming sync.Map // node id -> struct{}

var errRerankNotReady = errors.New("the reranker is not on a node yet: it is copied there first, so try again in a few minutes")

// Rerank scores the passages against the question on a node that already has the reranker. When no node has it
// yet, the model is copied to one in the background (so the next search can use it) and errRerankNotReady returns
// at once. Scores line up with docs, higher is better.
func (c *Controller) Rerank(ctx context.Context, query string, docs []string) ([]float64, error) {
	if len(docs) == 0 || len(docs) > rerankMaxDocs {
		return nil, errors.New("rerank takes between 1 and 30 passages")
	}
	c.mu.Lock()
	m := c.rerankModelLocked()
	c.mu.Unlock()
	if m == nil {
		return nil, errors.New("no reranker model in the library: add one on the Models page first")
	}
	id, err := c.auxNode(m, "job.rerank")
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return nil, errNodeAway
	}
	if !c.nodeHasModel(id, m.Name) {
		// Copy in the background only when the node is not busy with a model operation of the owner's (the
		// per-node progress card is shared), and never twice at once.
		if !c.nodeOpBusy(id) {
			if _, busy := rerankWarming.LoadOrStore(id, struct{}{}); !busy {
				go func() {
					defer rerankWarming.Delete(id)
					wctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
					defer cancel()
					if err := c.ensureModelOnNode(wctx, id, m); err != nil {
						rerankCoolDown()
					}
				}()
			}
		}
		return nil, errRerankNotReady
	}
	lk, _ := rerankNodeLocks.LoadOrStore(id, make(chan struct{}, 1))
	slot := lk.(chan struct{})
	select {
	case slot <- struct{}{}:
		defer func() { <-slot }()
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	clipped := make([]string, len(docs))
	for i, d := range docs {
		clipped[i] = clipRunes(d, rerankDocChars)
	}
	spec, _ := json.Marshal(RerankSpec{Model: m.Name, Query: clipRunes(query, rerankQueryChars), Docs: clipped})
	job := &JobDispatch{Kind: "rerank", TimeoutS: int(rerankJobTimeout.Seconds()), Spec: spec}
	ch, err := c.dispatchJob(id, job, "rerank "+m.Name)
	if err != nil {
		return nil, err
	}
	select {
	case res := <-ch:
		if res.Status != "succeeded" {
			if res.Error != nil {
				return nil, res.Error
			}
			return nil, errors.New("reranking " + res.Status)
		}
		var out RerankOutput
		if err := json.Unmarshal(res.Output, &out); err != nil {
			return nil, err
		}
		if len(out.Scores) != len(docs) {
			return nil, errors.New("the reranker returned the wrong number of scores")
		}
		c.useStore().note(id, m.Name, time.Now())
		return out.Scores, nil
	case <-ctx.Done():
		c.cancelJob(job.JobID)
		return nil, ctx.Err()
	}
}

// rerankHits re-orders hits (best first, as the search had them) by reranker score and keeps k. ok is false
// when scoring failed; the hits are then returned in their old order cut to k.
func (c *Controller) rerankHits(ctx context.Context, q string, hits []hitView, k int) (out []hitView, ok bool) {
	if len(hits) <= 1 {
		return hits[:min(len(hits), k)], false
	}
	// Only hits close enough to reach a chat answer are re-scored; the rest follow in their old order, so the
	// reranker can never push a usable passage out for one that would be dropped later.
	var cand, rest []hitView
	for _, h := range hits {
		if h.relevant() && len(cand) < rerankMaxDocs {
			cand = append(cand, h)
		} else {
			rest = append(rest, h)
		}
	}
	if len(cand) <= 1 {
		return hits[:min(len(hits), k)], false
	}
	docs := make([]string, len(cand))
	for i, h := range cand {
		docs[i] = h.Text
	}
	rctx, cancel := context.WithTimeout(ctx, rerankWait)
	defer cancel()
	scores, err := c.Rerank(rctx, q, docs)
	if err != nil {
		if !errors.Is(err, errRerankNotReady) && ctx.Err() == nil {
			rerankFailed(err)
		}
		return hits[:min(len(hits), k)], false
	}
	rerankSlowAt.Store(0)
	idx := make([]int, len(cand))
	for i := range idx {
		idx[i] = i
	}
	sort.SliceStable(idx, func(a, b int) bool { return scores[idx[a]] > scores[idx[b]] })
	for _, i := range idx {
		out = append(out, cand[i])
	}
	out = append(out, rest...)
	return out[:min(len(out), k)], true
}

// nodeOpBusy says whether the node is in the middle of a model operation (download, push, load).
func (c *Controller) nodeOpBusy(id string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	st := c.peekLiveLocked(id).op
	if st == nil || time.Since(st.Updated) > 10*time.Minute {
		return false
	}
	switch st.State {
	case "ready", "done", "failed", "":
		return false
	}
	return true
}
