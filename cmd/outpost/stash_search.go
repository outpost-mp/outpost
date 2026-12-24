package main

// Stash: searching a stash's passages by meaning (cosine over the embeddings)
// and by exact words (BM25), with the two rankings merged by reciprocal rank
// fusion. Plain Go, in memory; nothing to install.

import (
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
	rrfK         = 60.0
	stashMinCos  = 0.45 // a passage this close in meaning is relevant for a chat
	stashMinTerm = 2    // or one that shares this many distinctive words with the question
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
	splitWords(s, func(w textWord) { out = append(out, w.text) })
	return out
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
		toks := tokenize(ix.ps[i].Text)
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

// bm25 scores the passages that contain any of the query's words; terms counts how many different words matched.
func (ix *stashIndex) bm25(query string) (scores map[int]float64, terms map[int]int) {
	scores, terms = map[int]float64{}, map[int]int{}
	n := float64(len(ix.ps))
	seen := map[string]bool{}
	short := 0
	pieces := map[int]int{} // pieces of words (textWord) matched
	splitWords(query, func(w textWord) {
		t := w.text
		if len(t) < 2 || stopWords[t] || seen[t] {
			return
		}
		seen[t] = true
		pl := ix.post[t]
		if first, n := utf8.DecodeRuneInString(t); len(pl) == 0 && w.piece && short < 8 && (n == len(t) || gramLen(first) > utf8.RuneCountInString(t)) {
			short++ // each looks through all the words there are
			pl = ix.holding(t)
		}
		if len(pl) == 0 {
			return
		}
		idf := math.Log(1 + (n-float64(len(pl))+0.5)/(float64(len(pl))+0.5))
		for _, p := range pl {
			tf := float64(p.tf)
			dl := float64(ix.lens[p.doc])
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
	Fused float64 `json:"-"` // the rank-fusion value the list is ordered by
}

// search returns the top k passages for query. qvec is the question's embedding (nil: words only).
func (ix *stashIndex) search(query string, qvec []float32, k int) []StashHit {
	if len(ix.ps) == 0 || k <= 0 {
		return nil
	}
	if !ix.built() {
		ix.build()
	}
	rank := map[int]float64{}
	var cos []float32 // of every passage, when there are vectors
	if len(qvec) == ix.dim && ix.dim > 0 && len(ix.vecs) == len(ix.ps)*ix.dim {
		cos = ix.closeness(qvec)
		for r, i := range best(cos, 50) {
			rank[i] += 1 / (rrfK + float64(r+1))
		}
	}
	bs, terms := ix.bm25(query)
	type sc struct {
		i int
		s float64
	}
	var bl []sc
	for i, s := range bs {
		bl = append(bl, sc{i, s})
	}
	sort.Slice(bl, func(a, b int) bool {
		if bl[a].s != bl[b].s {
			return bl[a].s > bl[b].s
		}
		return bl[a].i < bl[b].i
	})
	maxB := 0.0
	if len(bl) > 0 {
		maxB = bl[0].s
	}
	for r, a := range bl[:min(len(bl), 50)] {
		rank[a.i] += 1 / (rrfK + float64(r+1))
	}
	var ids []int
	for i := range rank {
		ids = append(ids, i)
	}
	sort.Slice(ids, func(a, b int) bool {
		if rank[ids[a]] != rank[ids[b]] {
			return rank[ids[a]] > rank[ids[b]]
		}
		return ids[a] < ids[b]
	})
	var out []StashHit
	for _, i := range ids[:min(len(ids), k)] {
		h := StashHit{Passage: ix.ps[i], Index: i, BM25: bs[i], Terms: terms[i], Fused: rank[i]}
		if cos != nil {
			h.Cos = math.Max(float64(cos[i]), 0)
		}
		switch {
		case cos != nil:
			h.Score = math.Min(h.Cos, 1)
		case maxB > 0:
			h.Score = bs[i] / maxB
		}
		out = append(out, h)
	}
	return out
}

// relevant says whether a hit is close enough to put in front of a chat answer.
func (h StashHit) relevant() bool { return h.Cos >= stashMinCos || h.Terms >= stashMinTerm }
