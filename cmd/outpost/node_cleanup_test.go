package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func writeStoredModel(t *testing.T, n *Node, name string, size int, manifest bool) {
	t.Helper()
	dir := filepath.Join(n.modelsDir(), name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	os.WriteFile(filepath.Join(dir, "a.gguf"), make([]byte, size), 0o644)
	if manifest {
		b, _ := json.Marshal(modelManifest{Name: name, Files: []ModelFile{{Path: "a.gguf", Bytes: int64(size)}}})
		os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	}
}

func exists(p string) bool { _, err := os.Lstat(p); return err == nil }

func TestCleanupKeepsProtectedAndStaysInsideModelsDir(t *testing.T) {
	n := testNode(t)
	writeStoredModel(t, n, "old", 1000, true)
	writeStoredModel(t, n, "loaded", 1000, true)
	writeStoredModel(t, n, "reload", 1000, true)
	writeStoredModel(t, n, "copying", 1000, true)
	writeStoredModel(t, n, "partial", 500, false)
	os.WriteFile(filepath.Join(n.modelsDir(), "partial", "b.gguf.part"), []byte("x"), 0o644)

	n.llama.cmd, n.llama.model = &exec.Cmd{}, "loaded" // as while llama-server runs
	n.saveAutoload(&ModelLoad{Name: "reload"})
	defer n.markModelBusy("copying")()

	// Outside targets: a sibling folder and a symlink inside the models folder.
	outside := filepath.Join(n.dataDir, "precious")
	os.MkdirAll(outside, 0o755)
	os.WriteFile(filepath.Join(outside, "keep.txt"), []byte("x"), 0o644)
	if err := os.Symlink(outside, filepath.Join(n.modelsDir(), "link")); err != nil {
		t.Skip("no symlinks:", err)
	}

	n.cleanupModels(ModelCleanup{
		Names:      []string{"old", "loaded", "reload", "copying", "../precious", "link", "a/b", ""},
		Incomplete: true,
	})

	for name, want := range map[string]bool{"old": false, "loaded": true, "reload": true, "copying": true, "partial": false} {
		if got := exists(filepath.Join(n.modelsDir(), name)); got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
	if !exists(filepath.Join(outside, "keep.txt")) {
		t.Fatal("cleanup reached outside the models folder")
	}
	if !exists(filepath.Join(n.modelsDir(), "link")) {
		t.Error("symlinked folder was removed or followed")
	}
}

func TestCleanupWithoutIncompleteKeepsPartialDownloads(t *testing.T) {
	n := testNode(t)
	writeStoredModel(t, n, "partial", 500, false)
	n.cleanupModels(ModelCleanup{Names: []string{"nothing"}})
	if !exists(filepath.Join(n.modelsDir(), "partial")) {
		t.Fatal("incomplete download deleted without being asked")
	}
}

func TestRemoveModelKeepsProtected(t *testing.T) {
	n := testNode(t)
	writeStoredModel(t, n, "old", 1000, true)
	writeStoredModel(t, n, "loaded", 1000, true)
	writeStoredModel(t, n, "reload", 1000, true)
	writeStoredModel(t, n, "copying", 1000, true)
	n.llama.cmd, n.llama.model = &exec.Cmd{}, "loaded"
	n.saveAutoload(&ModelLoad{Name: "reload"})
	defer n.markModelBusy("copying")()
	for _, name := range []string{"old", "loaded", "reload", "copying"} {
		n.removeModel(name)
	}
	for name, want := range map[string]bool{"old": false, "loaded": true, "reload": true, "copying": true} {
		if got := exists(filepath.Join(n.modelsDir(), name)); got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
}

// MD-2: a helper server (embedding, speech, reranker, decision) or the image server has its model's files
// open without the model being "loaded"; clean-up and Remove must leave them alone.
func TestCleanupKeepsHelperServerModels(t *testing.T) {
	n := testNode(t)
	n.embed, n.speech, n.rerank, n.decide, n.sd = newEmbedMgr(n), newSpeechMgr(n), newRerankMgr(n), newDecideMgr(n), newSDMgr(n)
	names := []string{"emb", "asr", "rr", "dec", "img-x", "idle", "starting"}
	for _, name := range names {
		writeStoredModel(t, n, name, 100, true)
	}
	n.embed.srv, n.embed.model = fakeChild(), "emb" // as while each server runs
	n.speech.srv, n.speech.model = fakeChild(), "asr"
	n.rerank.srv, n.rerank.model = fakeChild(), "rr"
	n.decide.srv, n.decide.model = fakeChild(), "dec"
	n.sd.srv, n.sd.loaded = fakeChild(), genKey(GenSpec{Dir: "img-x"})
	done := n.markModelBusy("starting") // as embedMgr.ensure does while its server starts

	n.cleanupModels(ModelCleanup{Names: names})
	for _, name := range names {
		if got, want := exists(filepath.Join(n.modelsDir(), name)), name != "idle"; got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
	n.removeModel("emb")
	if !exists(filepath.Join(n.modelsDir(), "emb")) {
		t.Error("Remove deleted the running embedding server's model")
	}

	// Stopped servers protect nothing.
	done()
	n.embed.srv, n.sd.srv = nil, nil
	if p := n.protectedModels(); p["emb"] || p["img-x"] || p["starting"] || !p["asr"] {
		t.Errorf("protected after stop: %v", p)
	}
}

// NC-3: a model someone copied in has no manifest either; it may be the only copy.
func TestCleanupKeepsHandCopiedModels(t *testing.T) {
	n := testNode(t)
	for path, want := range map[string]bool{
		"copied/x.gguf":                      true,
		"copied-split/m-00001-of-00002.gguf": true,
		"copied-split/m-00002-of-00002.gguf": true,
		"copied-folder/model.safetensors":    true,
		"copied-nested/Q4/x.gguf":            true,
		"part/x.gguf.part":                   false,
		"part-second/a.gguf":                 false,
		"part-second/b.gguf.part":            false,
		"peers/x.gguf.part.done":             false,
		"between/a.gguf":                     false, // stopped between two files
		"between/.downloading":               false,
		"split/m-00001-of-00003.gguf":        false, // the same, from before the mark existed
		"split/m-00002-of-00003.gguf":        false,
		"empty/.lastused":                    false,
	} {
		p := filepath.Join(n.modelsDir(), filepath.FromSlash(path))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("a.gguf\nb.gguf"), 0o644) // what the mark in "between" names
		defer func() {
			if exists(p) != want {
				t.Errorf("%s there: %v, want %v", path, !want, want)
			}
		}()
	}
	for _, s := range n.listStrays() {
		if s.Name != "copied" && s.Name != "copied-split" {
			t.Errorf("%s is offered as a finished model", s.Name)
		}
	}
	n.cleanupModels(ModelCleanup{Incomplete: true})
}

// A download marks its folder until it is complete. A model somebody copied into the folder, before or after,
// is never taken for the download's.
func TestMarkDownloading(t *testing.T) {
	write := func(dir, name string) { os.WriteFile(filepath.Join(dir, name), []byte("x"), 0o644) }
	names := []string{"a.gguf", "b.gguf"}

	dir := t.TempDir()
	done := markDownloading(dir, names)
	write(dir, "a.gguf")
	if !interruptedDownload(dir) || ggufFilesIn(dir) != nil {
		t.Error("stopped after its first file, the download looks finished")
	}
	markDownloading(dir, names) // the next try
	if !interruptedDownload(dir) {
		t.Error("the second try no longer counts its first file as its own")
	}
	write(dir, "b.gguf")
	if done(); interruptedDownload(dir) || len(ggufFilesIn(dir)) != 2 {
		t.Error("the mark stayed on a finished download")
	}

	dir = t.TempDir()
	markDownloading(dir, names)
	write(dir, "a.gguf.part")
	write(dir, "mine.gguf") // the owner gives up on the download and copies the model in
	if interruptedDownload(dir) || len(ggufFilesIn(dir)) != 1 {
		t.Error("a model copied in after a failed download was taken for the download")
	}

	for _, own := range []string{"a.gguf", "model.safetensors"} {
		dir = t.TempDir()
		write(dir, own)
		markDownloading(dir, names)
		write(dir, "b.gguf.part")
		if interruptedDownload(dir) {
			t.Errorf("%s was there before the download and was taken for part of it", own)
		}
	}
}
