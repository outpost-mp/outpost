package main

// Stash: searching a stash's passages by meaning (cosine over the embeddings)
// and by exact words (BM25), with the two scores added up. Plain Go, in memory;
// nothing to install. testing/kb_grade measures it.

import (
	"cmp"
	"math"
	"runtime"
	"slices"
	"sort"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	bm25K1       = 1.2
	bm25B        = 0.75
	rrfK         = 60.0 // for the search in past chats (recall.go)
	stashMinCos  = 0.45 // a passage this close in meaning is relevant for a chat
	stashAbout   = 0.4  // hits that hold this share of the question's words make it one about the stash
	stashMinTerm = 2    // or one that shares this many distinctive words with the question
	stashMinPart = 0.5  // and one that scores less than this part of the best one is not worth its reading time
)

type posting struct {
	doc int32
	tf  uint16
}

// stashIndex is the searchable form of a stash's passages.
type stashIndex struct {
	ps   []Passage
	vecs []float32 // len(ps)*dim; empty while a vector index is not available
	dim  int
	post map[string][]posting
	lens []int // words per passage, for those that are in post
	sum  int   // of lens
	avg  float64
}

var stopWords = map[string]bool{}

func init() {
	for _, w := range strings.Fields(`a an and are as at be but by for from has have how i if in into is it its of on or that the their then there these they this to was were what when where which who why will with you your do does did can could should would about after all also any been being both each more most not only other our out over than them so some such too very we he she his her him my me no yes up down off`) {
		stopWords[w] = true
	}
}

// tokenize splits s into the words it is searched by (splitWords).
func tokenize(s string) (out []string) {
	splitWords(s, func(w textWord) { out = append(out, stem(w)) })
	return out
}

// stem gives an English plural the form of its singular, so that "saddles" finds "saddle". Both sides of a search go through
// it, so it does no harm where it is wrong.
func stem(w textWord) string {
	t := w.text
	if n := len(t); !w.piece && n > 3 && t[n-1] == 's' && t[n-2] >= 'a' && t[n-2] <= 'z' && !strings.ContainsRune("sui", rune(t[n-2])) {
		return t[:n-1]
	}
	return t
}

// built says whether the word index has every passage.
func (ix *stashIndex) built() bool { return ix.post != nil && len(ix.lens) == len(ix.ps) }

// build prepares the word index for BM25. Passages that are in it already stay as they are: reading all of a big stash
// again takes seconds, and that happened at the first search after every new file.
func (ix *stashIndex) build() {
	if ix.post == nil {
		ix.post, ix.lens, ix.sum = map[string][]posting{}, make([]int, 0, len(ix.ps)), 0
	}
	for i := len(ix.lens); i < len(ix.ps); i++ {
		toks := tokenize(ix.ps[i].searched())
		ix.lens = append(ix.lens, len(toks))
		ix.sum += len(toks)
		tf := map[string]int{}
		for _, t := range toks {
			if len(t) >= 2 {
				tf[t]++
			}
		}
		for t, n := range tf {
			ix.post[t] = append(ix.post[t], posting{int32(i), uint16(min(n, 65535))})
		}
	}
	if len(ix.ps) > 0 {
		ix.avg = float64(ix.sum) / float64(len(ix.ps))
	}
}

// drop removes the passages that gone names, with their vectors and their words.
func (ix *stashIndex) drop(gone func(Passage) bool) {
	if !slices.ContainsFunc(ix.ps, gone) {
		return
	}
	hasVecs, words := ix.dim > 0 && len(ix.vecs) == ix.dim*len(ix.ps), ix.built()
	to := make([]int32, len(ix.ps)) // the new place of each passage, -1 for a removed one
	n := 0
	for i, p := range ix.ps {
		if gone(p) {
			to[i] = -1
			if words {
				ix.sum -= ix.lens[i]
			}
			continue
		}
		to[i], ix.ps[n] = int32(n), p
		if hasVecs {
			copy(ix.vecs[n*ix.dim:(n+1)*ix.dim], ix.vecs[i*ix.dim:(i+1)*ix.dim])
		}
		if words {
			ix.lens[n] = ix.lens[i]
		}
		n++
	}
	clear(ix.ps[n:]) // lets go of their texts
	ix.ps = ix.ps[:n]
	if ix.vecs = ix.vecs[:0]; hasVecs {
		ix.vecs = ix.vecs[:n*ix.dim]
	}
	if !words {
		ix.post, ix.lens = nil, nil
		return
	}
	ix.lens, ix.avg = ix.lens[:n], float64(ix.sum)/float64(max(n, 1))
	for w, pl := range ix.post {
		keep := pl[:0]
		for _, p := range pl {
			if to[p.doc] >= 0 {
				keep = append(keep, posting{to[p.doc], p.tf})
			}
		}
		if len(keep) == 0 {
			delete(ix.post, w)
		} else {
			ix.post[w] = keep
		}
	}
}

// dot is the product of two vectors of the same length.
func dot(a, b []float32) float32 {
	b = b[:len(a)]
	var s0, s1, s2, s3 float32
	i := 0
	for ; i+4 <= len(a); i += 4 {
		x, y := a[i:i+4:i+4], b[i:i+4:i+4]
		s0 += x[0] * y[0]
		s1 += x[1] * y[1]
		s2 += x[2] * y[2]
		s3 += x[3] * y[3]
	}
	for ; i < len(a); i++ {
		s0 += a[i] * b[i]
	}
	return s0 + s1 + s2 + s3
}

// closeness is the cosine of every passage's vector with qvec. A big stash is shared out among a few CPU cores.
func (ix *stashIndex) closeness(qvec []float32) []float32 {
	cos := make([]float32, len(ix.ps))
	part := max((len(cos)+3)/min(4, runtime.GOMAXPROCS(0)), 5000)
	var wg sync.WaitGroup
	for from := 0; from < len(cos); from += part {
		wg.Go(func() {
			for i := from; i < min(from+part, len(cos)); i++ {
				cos[i] = dot(qvec, ix.vecs[i*ix.dim:(i+1)*ix.dim])
			}
		})
	}
	wg.Wait()
	return cos
}

// best is the places of the n highest scores, highest first; the earlier passage wins a tie.
func best(scores []float32, n int) []int {
	before := func(a, b int) int {
		switch {
		case scores[a] > scores[b]:
			return -1
		case scores[a] < scores[b]:
			return 1
		}
		return a - b
	}
	top := make([]int, 0, n+1)
	for i := range scores {
		if len(top) == n && before(top[n-1], i) < 0 {
			continue
		}
		at, _ := slices.BinarySearchFunc(top, i, before)
		if top = slices.Insert(top, at, i); len(top) > n {
			top = top[:n]
		}
	}
	return top
}

// bm25 scores the passages that contain any of the query's words; terms counts how many different words matched, and share
// says how much of the question they are, 0 to 1: a word that few passages hold weighs more.
func (ix *stashIndex) bm25(query string) (scores map[int]float64, terms map[int]int, share map[int]float64) {
	scores, terms, share = map[int]float64{}, map[int]int{}, map[int]float64{}
	whole := 0.0
	n := float64(len(ix.ps))
	seen := map[string]bool{}
	short := 0
	pieces := map[int]int{} // pieces of words (textWord) matched
	splitWords(query, func(w textWord) {
		t := stem(w)
		if len(t) < 2 || stopWords[w.text] || seen[t] {
			return
		}
		seen[t] = true
		pl := ix.post[t]
		if first, n := utf8.DecodeRuneInString(t); len(pl) == 0 && w.piece && short < 8 && (n == len(t) || gramLen(first) > utf8.RuneCountInString(t)) {
			short++ // each looks through all the words there are
			pl = ix.holding(t)
		}
		idf := math.Log(1 + (n-float64(len(pl))+0.5)/(float64(len(pl))+0.5))
		whole += idf
		for _, p := range pl {
			tf := float64(p.tf)
			dl := float64(ix.lens[p.doc])
			share[int(p.doc)] += idf
			scores[int(p.doc)] += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*dl/math.Max(ix.avg, 1)))
			switch {
			case !w.piece:
				terms[int(p.doc)]++
			case !tellsNothing(t):
				pieces[int(p.doc)]++
			}
		}
	})
	for doc, n := range pieces { // a word of three or four characters makes two or three pieces
		terms[doc] += n / 2
	}
	for doc := range share {
		share[doc] /= whole
	}
	return
}

// holding finds the passages of the words that hold t, a word shorter than the pieces the index is made of, such as the
// one character for "cat" in Chinese.
func (ix *stashIndex) holding(t string) []posting {
	if utf8.RuneCountInString(t) > 2 {
		return nil
	}
	tf := map[int32]int{}
	for w, pl := range ix.post {
		if len(w) > len(t) && strings.HasPrefix(w, t) { // every place but the last of a run begins a piece
			for _, p := range pl {
				tf[p.doc] += int(p.tf)
			}
		}
	}
	for w, pl := range ix.post {
		if len(w) > len(t) && strings.HasSuffix(w, t) {
			for _, p := range pl {
				if tf[p.doc] == 0 {
					tf[p.doc] = int(p.tf)
				}
			}
		}
	}
	out := make([]posting, 0, len(tf))
	for doc, n := range tf {
		out = append(out, posting{doc, uint16(min(n, 65535))})
	}
	return out
}

// StashHit is one passage found by a search.
type StashHit struct {
	Passage
	Index int     `json:"index"` // place in the stash's passage list
	Cos   float64 `json:"cos"`   // closeness in meaning, 0 to 1 (0 when no vector search was possible)
	BM25  float64 `json:"bm25"`
	Terms int     `json:"terms"` // different question words in the passage
	Score float64 `json:"score"` // relevance for display, 0 to 1
	Stash string  `json:"stash,omitempty"`
	Fused float64 `json:"-"` // what the list is ordered by, 0 to 1

	before int // passages of its file before it with the same text (passageRef)

	near  float64 // closeness from which a question is about the stash (nearFor), or 0 for not known
	mean  float64 // closeness of the question to the passages of its stash on average, or -1 without vectors
	share float64 // how much of the question its words are, 0 to 1
}

// fuse sets the hit's place in a list whose best closeness is topCos and best word score topBM25: half for the meaning, half
// for the words. The scores count and not the ranks, because one passage that holds a rare word, such as an order number,
// has to win over many that are all a little close. Closeness is taken from the average, since for most embedding models
// even passages that have nothing to do with the question are at 0.5.
func (h *StashHit) fuse(topCos, topBM25 float64) {
	words := 0.0
	if topBM25 > 0 {
		words = h.BM25 / topBM25
	}
	if h.mean < 0 {
		h.Fused = words
		return
	}
	// In a folder of a few passages the average is close to the best one: small differences must not count for much there.
	h.Fused = (math.Max(0, 1-(topCos-h.Cos)/math.Max(topCos-h.mean, 0.15)) + words) / 2
}

// fuseAll orders the hits of several stashes together.
func fuseAll(hits []hitView) {
	topCos, topBM25 := 0.0, 0.0
	for _, h := range hits {
		topCos, topBM25 = max(topCos, h.Cos), max(topBM25, h.BM25)
	}
	for i := range hits {
		hits[i].fuse(topCos, topBM25)
	}
	sort.SliceStable(hits, func(i, j int) bool { return hits[i].Fused > hits[j].Fused })
}

// search returns the top k passages for query. qvec is the question's embedding (nil: words only).
func (ix *stashIndex) search(query string, qvec []float32, k int) []StashHit {
	if len(ix.ps) == 0 || k <= 0 {
		return nil
	}
	if !ix.built() {
		ix.build()
	}
	bs, terms, share := ix.bm25(query)
	var cos []float32 // of every passage, when there are vectors
	var ids []int     // passages that can be among the best
	topCos, topBM25, mean := 0.0, 0.0, -1.0
	for i, x := range bs {
		topBM25 = max(topBM25, x)
		ids = append(ids, i)
	}
	if len(qvec) == ix.dim && ix.dim > 0 && len(ix.vecs) == len(ix.ps)*ix.dim {
		cos = ix.closeness(qvec)
		sum := 0.0
		for _, x := range cos {
			sum += float64(x)
		}
		mean = max(sum/float64(len(cos)), 0)
		for _, i := range best(cos, max(k, 50)) {
			topCos = max(topCos, float64(cos[i]))
			if _, ok := bs[i]; !ok {
				ids = append(ids, i)
			}
		}
	}
	hit := func(i int) StashHit {
		h := StashHit{Index: i, BM25: bs[i], Terms: terms[i], mean: mean, share: share[i]}
		if cos != nil {
			h.Cos = math.Max(float64(cos[i]), 0)
			h.Score = math.Min(h.Cos, 1)
		} else if topBM25 > 0 {
			h.Score = h.BM25 / topBM25
		}
		h.fuse(topCos, topBM25)
		return h
	}
	order := make([]struct {
		i     int
		fused float64
	}, len(ids))
	for n, i := range ids {
		order[n].i, order[n].fused = i, hit(i).Fused
	}
	sort.Slice(order, func(a, b int) bool {
		return cmp.Or(cmp.Compare(order[b].fused, order[a].fused), order[a].i-order[b].i) < 0
	})
	var out []StashHit
	for _, o := range order[:min(len(order), k)] {
		h := hit(o.i)
		h.Passage = ix.ps[o.i]
		out = append(out, h)
	}
	return out
}

// relevant says whether a hit is close enough to put in front of a chat answer.
func (h StashHit) relevant() bool { return h.Cos >= stashMinCos || h.Terms >= stashMinTerm }

// nearFor is the closeness that questions about a stash reach with an embedding model and others hardly ever do, measured with
// testing/kb_grade: each model has its own scale. 0 for a model that was not measured.
func nearFor(model string) float64 {
	switch l := strings.ToLower(model); {
	case strings.Contains(l, "nomic-embed"):
		return 0.59
	case strings.Contains(l, "qwen3-embedding"):
		return 0.45
	}
	return 0
}

// aboutStash says whether a question has anything to do with the stashes searched. People leave a stash selected and ask for a
// recipe: with passages in front of it, a small model answers that the documents do not say.
func aboutStash(hits []hitView) bool {
	return slices.ContainsFunc(hits, func(h hitView) bool { return h.mean < 0 || h.Cos >= h.near || h.share >= stashAbout })
}
