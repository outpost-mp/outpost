package main

import (
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// Each write of a round adds to the manifest that the write before it saved. The manifest on disk must be the one that a
// reading from disk for every write gives, also when something else changed or removed it in between.
func TestManifestKeptBetweenWrites(t *testing.T) {
	_, _, a, b := sharedFiles(t)
	dir := a.roundDir(1)
	how := func(rel string) string { return readManifest(dir).Files[rel] }
	wrote(t, a, "app.py", "v1\n")
	wrote(t, a, "new.py", "n\n")
	wrote(t, b, "other.py", "o\n")
	if how("app.py") != "modified" || how("new.py") != "added" || how("other.py") != "" {
		t.Fatalf("%v", readManifest(dir).Files)
	}
	m := readManifest(dir)
	if len(m.Last) != 0 || m.Times["app.py"].IsZero() {
		t.Errorf("after the first write: times %v, last %v", m.Times, m.Last)
	}
	wrote(t, a, "app.py", "v2\n")
	if m = readManifest(dir); !m.Last["app.py"].After(m.Times["app.py"]) || len(m.Last) != 1 {
		t.Errorf("after the second write: times %v, last %v", m.Times, m.Last)
	}

	a.markDeleted("app.py") // saves the manifest by itself
	wrote(t, a, "more.py", "m\n")
	if how("app.py") != "deleted" || how("more.py") != "added" {
		t.Errorf("after a delete: %v", readManifest(dir).Files)
	}

	if err := os.WriteFile(filepath.Join(dir, "manifest.json"), []byte(`{"files":{"by-hand.py":"added"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	wrote(t, a, "app.py", "v3\n")
	if m = readManifest(dir); m.Files["by-hand.py"] != "added" || m.Files["app.py"] != "modified" || len(m.Files) != 2 {
		t.Errorf("a manifest that changed on disk was not read: %v", m.Files)
	}

	if err := os.RemoveAll(dir); err != nil {
		t.Fatal(err)
	}
	wrote(t, a, "app.py", "v4\n")
	if m = readManifest(dir); m.Files["app.py"] != "modified" || len(m.Files) != 1 {
		t.Errorf("a removed round came back: %v", m.Files)
	}
	if v := a.fileBefore("app.py", 1); v.content != "v3\n" {
		t.Errorf("kept %q", v.content)
	}
}

// A write that fails must leave nothing behind that the next one saves.
func TestManifestAfterAFailedWrite(t *testing.T) {
	_, _, a, _ := sharedFiles(t)
	wrote(t, a, "one.py", "1\n")
	folder := filepath.Join(a.repoDir(), "folder")
	if err := os.Mkdir(folder, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := a.snapshot("folder"); err == nil {
		t.Fatal("a folder was kept as a file")
	}
	wrote(t, a, "two.py", "2\n")
	if m := readManifest(a.roundDir(1)); len(m.Files) != 2 || m.Files["one.py"] != "added" || m.Files["two.py"] != "added" {
		t.Errorf("%v", m.Files)
	}
}

func TestManyTasksWritingAtOnceKeepFewManifests(t *testing.T) {
	root := t.TempDir()
	for i := range 20 {
		tk := &Task{ID: fmt.Sprint(i), dir: filepath.Join(root, fmt.Sprint(i)), Round: 1}
		for k := range 2 {
			wrote(t, tk, fmt.Sprintf("f%d.py", k), "x\n")
		}
		if n := len(readManifest(tk.roundDir(1)).Files); n != 2 {
			t.Errorf("task %d kept %d files", i, n)
		}
	}
	snapMu.Lock()
	defer snapMu.Unlock()
	if len(lastManifests) > 8 {
		t.Errorf("%d manifests stay in memory", len(lastManifests))
	}
}

// What an older version or an earlier try noted must not make a new first write look like a second one.
func TestFirstWriteForgetsAnOldLast(t *testing.T) {
	_, _, a, _ := sharedFiles(t)
	m := roundManifest{Files: map[string]string{}, Last: map[string]time.Time{"app.py": time.Now()}}
	if err := a.keepLocked(a.roundDir(1), &m, "app.py", time.Now()); err != nil || len(m.Last) != 0 {
		t.Errorf("%v, last %v", err, m.Last)
	}
}
