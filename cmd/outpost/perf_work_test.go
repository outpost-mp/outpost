//go:build perf

package main

import (
	"fmt"
	"math/rand"
	"os"
	"path/filepath"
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

// TestPerfBigProject times what tasks do again and again in a project of many files: listing it with an .outpostignore,
// and writing files. The limits are about five times what a 4-core cloud machine needs.
func TestPerfBigProject(t *testing.T) {
	timed := func(what string, limit time.Duration, f func()) {
		start := time.Now()
		f()
		d := time.Since(start).Round(100 * time.Microsecond)
		if t.Logf("%-40s %v (limit %v)", what, d, limit); d > limit {
			t.Errorf("%s took %v, limit %v", what, d, limit)
		}
	}
	tk := &Task{ID: "t", dir: t.TempDir(), Round: 1}
	timed("a task writes 2,000 new files", 12*time.Second, func() {
		for i := range 2000 {
			if err := tk.writeFile(fmt.Sprintf("pkg%d/file%d.go", i%50, i), "package p\n"); err != nil {
				t.Fatal(err)
			}
		}
	})
	timed("it writes one of them 200 times", 3*time.Second, func() {
		for range 200 {
			if err := tk.writeFile("pkg7/file7.go", "package p\n"); err != nil {
				t.Fatal(err)
			}
		}
	})
	repo := t.TempDir()
	for i := range 20_000 {
		p := filepath.Join(repo, fmt.Sprintf("pkg%d", i%50), fmt.Sprintf("sub%d", i%7), fmt.Sprintf("file%d.go", i))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package x\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	rules := "*.key\n*.pem\nsecrets/\n/private\nbuild/**\n**/tmp/*.log\npkg9/sub1/\n!pkg9/sub1/file1.go\n*.min.js\n.env*\ndocs/**/draft\n*.bak\n"
	if err := os.WriteFile(filepath.Join(repo, ignoreFileName), []byte(rules), 0o644); err != nil {
		t.Fatal(err)
	}
	timed("list 20,000 files with 12 ignore rules", 350*time.Millisecond, func() { listFilesText(repo, "") })
}
