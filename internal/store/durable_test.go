package store

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func putText(t *testing.T, p, text string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
}

func there(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestSweepTempsRemovesOnlyLeftovers(t *testing.T) {
	temps.swept = false // also on a second run of the tests in one process
	d := t.TempDir()
	gone := []string{".users.json.tmp-138593632", ".save-check.tmp-2717100457", "chats/.chat_1.json.tmp-3518587826", "tasks/task_1/repo/src/.core.py.tmp-1234567890",
		"projects/proj_1/artifacts/docs/.upload-99", "projects/proj_1/download-12.zip", "projects/proj_1/download-12.zip.34.tmp"}
	kept := []string{"tasks/task_1/repo/.report.tmp-2026", "projects/proj_1/artifacts/.cache.tmp-20260101", "archive/old/.a.tmp-2026", "users.json", "tasks/task_1/repo/.env.tmp-old", "tasks/task_1/repo/.upload-99", "tasks/task_1/repo/download-12.zip", "projects/proj_1/artifacts/download-12.zip",
		"projects/proj_1/repo/.git/.x.tmp-1234567", "local-node/.node.json.tmp-1234567", "models/m/m.gguf.part"}
	for _, p := range append(append([]string{}, gone...), kept...) {
		putText(t, filepath.Join(d, p), "12345")
	}
	// A save that is under way while the sweep runs is not a leftover.
	f, err := CreateTemp(d, ".busy.json.tmp-*")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	n, size := SweepTemps(d, "local-node")
	if n != len(gone) || size != int64(5*len(gone)) {
		t.Errorf("removed %d files, %d bytes", n, size)
	}
	for _, p := range gone {
		if there(filepath.Join(d, p)) {
			t.Errorf("%s is still there", p)
		}
	}
	for _, p := range append(kept, filepath.Base(f.Name())) {
		if !there(filepath.Join(d, p)) {
			t.Errorf("%s was removed", p)
		}
	}
}

func TestSwapDirCutOffAnywhere(t *testing.T) {
	read := func(d string) string { b, _ := os.ReadFile(filepath.Join(d, "f")); return string(b) }
	d := filepath.Join(t.TempDir(), "artifacts")
	putText(t, d+".new/f", "one")
	if err := SwapDir(d+".new", d); err != nil || read(d) != "one" { // nothing there yet
		t.Fatal(err, read(d))
	}
	putText(t, d+".new/f", "two")
	if err := SwapDir(d+".new", d); err != nil || read(d) != "two" || there(d+oldSuffix) || there(d+".new") {
		t.Fatal(err, read(d))
	}
	// cut off between the two renames: the old one comes back
	if err := os.Rename(d, d+oldSuffix); err != nil {
		t.Fatal(err)
	}
	FinishSwap(d)
	if read(d) != "two" || there(d+oldSuffix) {
		t.Fatal("the old folder did not come back")
	}
	// cut off before the old one was removed: the new one stays
	putText(t, d+oldSuffix+"/f", "old")
	FinishSwap(d)
	if read(d) != "two" || there(d+oldSuffix) {
		t.Fatal("the new folder was not kept, or the old one was left")
	}
	// the new folder cannot be put there: the old one stays
	if err := SwapDir(d+".missing", d); err == nil || read(d) != "two" {
		t.Fatal(err, read(d))
	}
}

func TestRenameSynced(t *testing.T) {
	d := t.TempDir()
	putText(t, d+"/a.part", "x")
	if err := RenameSynced(d+"/a.part", d+"/a"); err != nil || !there(d+"/a") || there(d+"/a.part") {
		t.Fatal(err)
	}
	if RenameSynced(d+"/a.part", d+"/a") == nil {
		t.Fatal("a missing file was put in place")
	}
}

func TestRemoveTree(t *testing.T) {
	data := t.TempDir()
	p := filepath.Join(data, "projects", "p1")
	putText(t, filepath.Join(p, "project.json"), "{}")
	putText(t, filepath.Join(p, "project.json.bak"), "{}")
	if err := RemoveTree(p); err != nil {
		t.Fatal(err)
	}
	if err := RemoveTree(p); err != nil {
		t.Fatalf("a folder that is not there: %v", err)
	}
	if es, _ := os.ReadDir(filepath.Dir(p)); len(es) != 0 {
		t.Fatalf("left: %v", es)
	}
	// Cut off after the rename: the sweep ends it, and leaves a person's own folder of that name alone.
	putText(t, filepath.Join(p+goneSuffix, "project.json.bak"), "{}")
	own := filepath.Join(data, "projects", "p2", "artifacts", "x"+goneSuffix, "a.txt")
	putText(t, own, "mine")
	temps.swept = false
	if n, size := SweepTemps(data); n != 1 || size != 2 {
		t.Fatalf("swept %d, %d bytes", n, size)
	}
	if _, err := os.Stat(p + goneSuffix); !os.IsNotExist(err) {
		t.Fatal("the half removed folder is still there")
	}
	if _, err := os.Stat(own); err != nil {
		t.Fatal(err)
	}
}

func TestPartGoesOnFromWhatIsOnDisk(t *testing.T) {
	part := filepath.Join(t.TempDir(), "m.gguf.part")
	size := func() int64 { st, _ := os.Stat(part); return st.Size() }
	putText(t, part, "0123456789")
	TrimPart(part)
	if size() != 10 {
		t.Fatal("a part without a note was cut")
	}
	MarkPart(part, 6)
	TrimPart(part)
	if size() != 6 {
		t.Fatalf("size %d after a note of 6", size())
	}
	MarkPart(part, 20)
	TrimPart(part)
	if size() != 6 {
		t.Fatalf("size %d after a note beyond the end", size())
	}
	DropPart(part)
	if es, _ := os.ReadDir(filepath.Dir(part)); len(es) != 0 {
		t.Fatalf("left: %v", es)
	}
}

func TestLongNamesAreSaved(t *testing.T) {
	for _, n := range []string{strings.Repeat("a", 255), strings.Repeat("\u6587", 85)} {
		if err := WriteFileAtomic(filepath.Join(t.TempDir(), n), []byte("x"), 0o600); err != nil {
			t.Error(err)
		}
	}
}

func TestSwapDirKeepsTheOnlyCopy(t *testing.T) {
	d := t.TempDir()
	repo, fresh := filepath.Join(d, "repo"), filepath.Join(d, "fresh")
	putText(t, filepath.Join(repo+oldSuffix, "a"), "old") // an earlier swap was cut off here
	if err := SwapDir(fresh, repo); err == nil {
		t.Fatal("swapped in a folder that is not there")
	}
	if b, _ := os.ReadFile(filepath.Join(repo, "a")); string(b) != "old" {
		t.Fatal("the only copy is gone")
	}
}

// A task's new build output and a project's clone that a crash cut off are removed;
// the ones a running controller is busy with, and anything of a person's with such a name, stay.
func TestSweepTempsReleasesAndScratchFolders(t *testing.T) {
	d := t.TempDir()
	gone := []string{"tasks/task_1/artifacts.new/bin/app", "projects/proj_1/.connect/repo/main.go"}
	kept := []string{"releases/outpost-linux-amd64", "releases/.upload-old", "releases/1.0.3/.upload-123", "models/.upload-123", ".github-123",
		"tasks/task_1/artifacts/bin/app", "tasks/task_1/repo/artifacts.new/app", "tasks/task_1/repo/.connect/x", "projects/proj_1/repo/.connect/x",
		"projects/proj_1/repo/artifacts.new/x", "projects/proj_1/artifacts/.connect/x", "chats/artifacts.new/x"}
	live := []string{"tasks/task_2/artifacts.new/bin/app", "projects/proj_2/.connect/repo/main.go"}
	for _, p := range append(append(append([]string{}, gone...), kept...), live...) {
		putText(t, filepath.Join(d, p), "12345")
	}
	// What an earlier run left was last written before this one began.
	before := started.Add(-time.Minute)
	for _, p := range gone {
		p = filepath.Join(d, p)
		if parts := strings.Split(filepath.ToSlash(p[len(d)+1:]), "/"); len(parts) > 3 {
			p = filepath.Join(d, parts[0], parts[1], parts[2]) // the scratch folder itself
		}
		if err := os.Chtimes(p, before, before); err != nil {
			t.Fatal(err)
		}
	}
	temps.swept = false
	n, size := SweepTemps(d)
	if n != len(gone) || size != int64(5*len(gone)) {
		t.Errorf("removed %d items, %d bytes", n, size)
	}
	for _, p := range gone {
		if there(filepath.Join(d, p)) {
			t.Errorf("%s is still there", p)
		}
	}
	if there(filepath.Join(d, "tasks/task_1/artifacts.new")) || there(filepath.Join(d, "projects/proj_1/.connect")) {
		t.Error("an empty scratch folder was left")
	}
	for _, p := range append(kept, live...) {
		if !there(filepath.Join(d, p)) {
			t.Errorf("%s was removed", p)
		}
	}
}

// The tests of the other packages leave the flush out (NoFlushInTests), so that it is there is checked here.
func TestSavesAreFlushed(t *testing.T) {
	f, err := os.Create(filepath.Join(t.TempDir(), "closed"))
	if err != nil {
		t.Fatal(err)
	}
	f.Close()
	if err := Flush(f); !errors.Is(err, os.ErrClosed) {
		t.Errorf("Flush asks nothing of the system: %v", err)
	}
	real := flush
	defer func() { flush = real }()
	var flushed []string
	flush = func(f *os.File) error {
		flushed = append(flushed, f.Name())
		return real(f)
	}
	path := filepath.Join(t.TempDir(), "state.json")
	if err := WriteFileAtomicBackup(path, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if len(flushed) == 0 || !strings.Contains(flushed[0], "state.json.tmp-") {
		t.Errorf("a saved file was not flushed before it got its name: %q", flushed)
	}
	flushed = nil
	if err := RenameSynced(path, path+".new"); err != nil {
		t.Fatal(err)
	}
	if len(flushed) == 0 || flushed[0] != path {
		t.Errorf("a finished file was not flushed before it got its name: %q", flushed)
	}
}
