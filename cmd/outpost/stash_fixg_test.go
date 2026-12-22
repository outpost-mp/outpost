package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

// KN-3: the 100-fact limit is each person's own, not the whole cluster's.
func TestMemoryLimitIsPerPerson(t *testing.T) {
	c := chatController(t)
	for i := 0; i < maxMemories; i++ {
		if _, _, err := c.addMemory("u1", fmt.Sprintf("Fact number %d.", i), "", "added by hand"); err != nil {
			t.Fatal(err)
		}
	}
	if _, code, err := c.addMemory("u1", "One too many.", "", "added by hand"); err == nil || code != 400 {
		t.Fatalf("u1 is over the limit: %d %v", code, err)
	}
	if _, _, err := c.addMemory("u2", "My first fact.", "", "added by hand"); err != nil {
		t.Fatalf("another person's full memory blocked u2: %v", err)
	}
	if _, _, err := c.addMemory(adminID, "The admin's fact.", "", "added by hand"); err != nil {
		t.Fatalf("the admin was blocked: %v", err)
	}
}

// KN-4: a passage-size change refused because indexing runs changes nothing.
func TestStashPassageSizeRefusedWhileIndexingChangesNothing(t *testing.T) {
	c := chatController(t)
	s := &Stash{ID: "st_1", Name: "Manuals", Description: "old", ChunkChars: 800, Overlap: 100, dir: t.TempDir(),
		Resources: []*Resource{{ID: "r1", Name: "a.txt", Status: resQueued}}, working: true}
	name, desc, size, ov := "Renamed", "new", 1200, 150
	e := c.stashApplyUpdate(s, &name, &desc, &size, &ov)
	if e == nil || e.code != 409 {
		t.Fatalf("expected 409 while indexing, got %+v", e)
	}
	if s.ChunkChars != 800 || s.Overlap != 100 || s.Name != "Manuals" || s.Description != "old" {
		t.Fatalf("a refused change was applied: %d/%d %q %q", s.ChunkChars, s.Overlap, s.Name, s.Description)
	}
	// A bad name is refused without changing the rest either.
	s.working = false
	empty := "  "
	if e := c.stashApplyUpdate(s, &empty, &desc, nil, nil); e == nil || e.code != 400 || s.Description != "old" {
		t.Fatalf("bad name: %+v, description %q", e, s.Description)
	}
	// A rename alone is fine while indexing runs.
	s.working = true
	if e := c.stashApplyUpdate(s, &name, nil, nil, nil); e != nil || s.Name != "Renamed" || s.ChunkChars != 800 {
		t.Fatalf("rename while indexing: %+v %q", e, s.Name)
	}
}

// KN-5: a resource whose index run fails keeps the passages it had, in memory
// as on disk; it used to lose them in memory only.
func TestStashFailedIndexKeepsPassages(t *testing.T) {
	c := chatController(t) // no embedding model: Embed fails
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "files"), 0o700)
	os.WriteFile(filepath.Join(dir, "files", "r1.txt"), []byte("The pump warranty lasts twelve months.\n\nClean the filter weekly."), 0o600)
	r := &Resource{ID: "r1", Name: "a.txt", Kind: "text", File: "r1.txt", Status: resQueued, Passages: 2}
	s := &Stash{ID: "st_1", Name: "Manuals", dir: dir, Resources: []*Resource{r}, working: true,
		idx: &stashIndex{ps: []Passage{{Res: "r1", N: 1, Text: "The pump warranty lasts twelve months."}, {Res: "r1", N: 2, Text: "Clean the filter weekly."}}}}
	if err := s.saveIndexLocked(); err != nil {
		t.Fatal(err)
	}
	c.stashWork(s) // returns when nothing is queued
	if r.Status != resFailed || r.Error == "" {
		t.Fatalf("the rig needs the index run to fail: status %q error %q", r.Status, r.Error)
	}
	if got := s.passageCount(); got != 2 {
		t.Fatalf("%d passages in memory after a failed run, want the 2 it had", got)
	}
	onDisk := &Stash{dir: dir}
	onDisk.loadIndex()
	if onDisk.passageCount() != s.passageCount() {
		t.Fatalf("memory has %d passages, disk %d", s.passageCount(), onDisk.passageCount())
	}
}
