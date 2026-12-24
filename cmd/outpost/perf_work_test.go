//go:build perf

package main

import (
	"fmt"
	"math/rand"
	"strings"
	"testing"
	"time"
)

// TestPerfStash times an Artifacts folder at sizes up to its limit (maxStashPassages), with vectors as long as the usual
// embedding model makes them: saving, reading, the first search after a new file, a search, and removing a file.
func TestPerfStash(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	words := make([]string, 20_000)
	for i := range words {
		words[i] = fmt.Sprintf("w%x", r.Int31n(1<<24))
	}
	passage := func(res int) Passage {
		w := make([]string, 120)
		for i := range w {
			w[i] = words[int(r.ExpFloat64()*2000)%len(words)]
		}
		return Passage{Res: fmt.Sprintf("r%d", res), Text: strings.Join(w, " ")}
	}
	const dim = 768
	vec := func(ix *stashIndex) {
		for range dim {
			ix.vecs = append(ix.vecs, float32(r.NormFloat64())/28)
		}
	}
	timed := func(f func()) time.Duration {
		start := time.Now()
		f()
		return time.Since(start).Round(100 * time.Microsecond)
	}
	for _, n := range []int{20_000, maxStashPassages} {
		s := &Stash{ID: "s", Dim: dim, dir: t.TempDir(), idx: &stashIndex{dim: dim}}
		for i := range n {
			s.idx.ps = append(s.idx.ps, passage(i/400))
			vec(s.idx)
		}
		all := timed(s.idx.build)
		save := timed(func() {
			if err := s.saveIndexLocked(); err != nil {
				t.Fatal(err)
			}
		})
		load := timed(func() { (&Stash{Dim: dim, dir: s.dir}).loadIndex() })
		for range 40 { // one more file of 30 KB
			s.idx.ps = append(s.idx.ps, passage(n))
			vec(s.idx)
		}
		add := timed(s.idx.build)
		q, qs := s.idx.vecs[:dim], words[5]+" "+words[700]+" "+words[3000]
		search := timed(func() { s.idx.search(qs, q, 8) })
		drop := timed(func() { s.dropPassagesLocked("r3") })
		t.Logf("%d passages: words of all %v, save %v, load %v, words of one more file %v, search %v, remove a file %v", n, all, save, load, add, search, drop)
		if add > 200*time.Millisecond || search > 2*time.Second {
			t.Errorf("%d passages: a new file takes %v, a search %v", n, add, search)
		}
	}
}
