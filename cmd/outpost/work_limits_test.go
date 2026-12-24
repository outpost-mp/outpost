package main

import (
	"context"
	"fmt"
	"maps"
	"math"
	"math/rand"
	"slices"
	"strings"
	"testing"
	"time"
)

// Tests for docs/roadmap/work-limits.md: what gave way first when everything was made very big.

func randomPassage(r *rand.Rand, res string) Passage {
	w := make([]string, 5+r.Intn(20))
	for i := range w {
		w[i] = fmt.Sprintf("word%d", r.Intn(60))
	}
	return Passage{Res: res, Text: strings.Join(w, " ")}
}

// Adding to and removing from the word index gives the same index as reading everything again.
func TestStashIndexGrowsAndShrinksInPlace(t *testing.T) {
	r := rand.New(rand.NewSource(1))
	const dim = 5
	ix := &stashIndex{dim: dim}
	fresh := func() *stashIndex {
		n := &stashIndex{dim: dim, ps: slices.Clone(ix.ps), vecs: slices.Clone(ix.vecs)}
		n.build()
		return n
	}
	for step := range 120 {
		if step%4 == 3 {
			res := fmt.Sprintf("r%d", r.Intn(step))
			ix.drop(func(p Passage) bool { return p.Res == res })
		} else {
			for range r.Intn(6) {
				ix.ps = append(ix.ps, randomPassage(r, fmt.Sprintf("r%d", step)))
				for range dim {
					ix.vecs = append(ix.vecs, r.Float32())
				}
			}
			ix.build()
		}
		want := fresh()
		if ix.sum != want.sum || !slices.Equal(ix.lens, want.lens) || math.Abs(ix.avg-want.avg) > 1e-9 || !maps.EqualFunc(ix.post, want.post, slices.Equal[[]posting]) {
			t.Fatalf("step %d: the index differs from a new one", step)
		}
		q := []float32{1, 0, 0.5, 0, 0.2}
		if a, b := ix.search("word3 word7", q, 5), want.search("word3 word7", q, 5); !slices.Equal(a, b) {
			t.Fatalf("step %d: found %v, want %v", step, a, b)
		}
	}
	ix.drop(func(Passage) bool { return true })
	if len(ix.ps)+len(ix.vecs)+len(ix.post)+len(ix.lens)+ix.sum != 0 || ix.search("word3", nil, 5) != nil {
		t.Errorf("emptied: %+v", ix)
	}
}

func TestBestAndCloseness(t *testing.T) {
	r := rand.New(rand.NewSource(2))
	const n, dim = 12_345, 7
	ix := &stashIndex{dim: dim, ps: make([]Passage, n), vecs: make([]float32, n*dim)}
	for i := range ix.vecs {
		ix.vecs[i] = float32(r.Intn(3)) // many ties
	}
	q := []float32{1, 2, 0, 1, 0, 3, 1}
	cos := ix.closeness(q)
	all := make([]int, n)
	for i := range all {
		all[i] = i
		var want float32
		for j := range q {
			want += q[j] * ix.vecs[i*dim+j]
		}
		if cos[i] != want {
			t.Fatalf("passage %d: %v, want %v", i, cos[i], want)
		}
	}
	slices.SortStableFunc(all, func(a, b int) int { return int(cos[b] - cos[a]) })
	if got := best(cos, 50); !slices.Equal(got, all[:50]) {
		t.Errorf("best 50: %v, want %v", got, all[:50])
	}
	if got := best(cos[:3], 50); len(got) != 3 {
		t.Errorf("best of three: %v", got)
	}
}

// Many files share a save of the index: all of them are in it at the end, and ready.
func TestStashSavesTogether(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	s.mu.Lock()
	s.working = true // hold the worker back until all are queued
	s.mu.Unlock()
	const files = 40
	for i := range files {
		r.upload(v.ID, fmt.Sprintf("f%d.txt", i), fmt.Sprintf("The pump number %d.", i))
	}
	r.c.stashWork(s)
	back := r.restarted().stashGet(v.ID)
	if len(back.idx.ps) != files || !back.vectorsOK() {
		t.Fatalf("%d passages on disk", len(back.idx.ps))
	}
	for _, x := range back.Resources {
		if x.Status != resReady {
			t.Errorf("%s: %s", x.Name, x.Status)
		}
	}
}

// Indexed but not saved yet: a restart must not find the file ready.
func TestStashUnsavedIsNotReady(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	s.mu.Lock()
	s.working = true
	s.mu.Unlock()
	r.upload(v.ID, "a.txt", "The pump.")
	x := s.Resources[0]
	s.mu.Lock()
	x.Status = resIndexing
	s.mu.Unlock()
	if err := r.c.stashIndexResource(context.Background(), s, x, func() {}); err != nil {
		t.Fatal(err)
	}
	if x.Status != resIndexing || len(s.idx.ps) != 1 {
		t.Fatalf("%s, %d passages", x.Status, len(s.idx.ps))
	}
	r.upload(v.ID, "b.txt", "The filter.") // writes stash.json meanwhile
	if back := r.restarted().stashGet(v.ID); back.Resources[0].Status != resFailed || len(back.idx.ps) != 0 {
		t.Errorf("after a restart: %s, %d passages", back.Resources[0].Status, len(back.idx.ps))
	}
	r.c.stashSaveNew(s, []*Resource{x})
	if back := r.restarted().stashGet(v.ID); back.Resources[0].Status != resReady || len(back.idx.ps) != 1 {
		t.Errorf("after the save: %s, %d passages", back.Resources[0].Status, len(back.idx.ps))
	}
}

// A wake is passed on to a waiting call only when it is near enough to gain from it, and it is never lost.
func TestAwaitTurn(t *testing.T) {
	c := &Controller{}
	a, b := c.line.join("u"), c.line.join("u")
	c.wantNodes(a, []string{"n1", "n2"})
	c.wantNodes(b, []string{"n1", "n2"})
	if c.line.behind(a) || !c.line.behind(b) {
		t.Fatal("a is first, b is behind it")
	}
	back := make(chan time.Duration, 1)
	wait := func(longest time.Duration) {
		start, woke := time.Now(), c.nodeWake.wait()
		go func() {
			c.awaitTurn(context.Background(), b, woke, longest)
			back <- time.Since(start)
		}()
	}
	wait(300 * time.Millisecond)
	c.nodeWake.fire() // no use to b
	if d := <-back; d < 300*time.Millisecond {
		t.Errorf("b looked again after %v, while a was ahead for both nodes", d)
	}
	wait(20 * time.Second)
	c.nodeWake.fire()
	c.wantNodes(a, []string{"n1"}) // a lets go of n2
	if d := <-back; d > 10*time.Second {
		t.Errorf("b missed its turn for n2, back after %v", d)
	}
	c.wantNodes(a, []string{"n1", "n2"})
	wait(20 * time.Second)
	c.leaveLine(a)
	if d := <-back; d > 10*time.Second {
		t.Errorf("b missed that a left, back after %v", d)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	c.awaitTurn(ctx, b, c.nodeWake.wait(), time.Hour)
}

func TestUploadTooBigIsSaidAtOnce(t *testing.T) {
	if maxArtifactUpload != 4<<30 { // web/files.js says it before sending anything
		t.Error("change the limit in web/files.js too")
	}
	if maxAttachBytes != 50<<20 {
		t.Error("change the limit in web/new-task.js too")
	}
}

// Deleting a task that is at work, or in line for a node, does not take the two seconds a cancel may need.
func TestDeletedTaskEndsAtOnce(t *testing.T) {
	c := chatController(t)
	tk := &Task{ID: "t1", dir: t.TempDir(), Status: "running", deleted: true, Plan: &Plan{}, Subtasks: []*SubtaskState{{ID: "a", Status: "pending"}}}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	c.runWithTaskModels(ctx, tk)
	if d := time.Since(start); d > time.Second {
		t.Errorf("it took %v", d)
	}
}

// Files that are done are saved, and so ready, while a long one after them is still being embedded.
func TestStashSavesDuringALongFile(t *testing.T) {
	r := newStashRig(t)
	v := r.create(`{"name":"M"}`)
	s := r.c.stashGet(v.ID)
	s.mu.Lock()
	s.working = true
	s.mu.Unlock()
	r.upload(v.ID, "long.txt", strings.Repeat("The pump needs a new seal every spring. ", 3000))
	calls := 0
	if err := r.c.stashIndexResource(context.Background(), s, s.Resources[0], func() {
		calls++
		if !s.mu.TryLock() {
			t.Error("called with the lock held")
			return
		}
		s.mu.Unlock()
	}); err != nil {
		t.Fatal(err)
	}
	if calls < 2 {
		t.Errorf("%d chances to save", calls)
	}
}
