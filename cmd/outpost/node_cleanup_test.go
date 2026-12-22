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
	os.WriteFile(filepath.Join(n.modelsDir(), "partial", "b.gguf.part"), make([]byte, 10), 0o644) // an interrupted download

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
	n.embed.cmd, n.embed.model = &exec.Cmd{}, "emb" // as while each server runs
	n.speech.cmd, n.speech.model = &exec.Cmd{}, "asr"
	n.rerank.cmd, n.rerank.model = &exec.Cmd{}, "rr"
	n.decide.cmd, n.decide.model = &exec.Cmd{}, "dec"
	n.sd.cmd, n.sd.loaded = &exec.Cmd{}, genKey(GenSpec{Dir: "img-x"})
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
	n.embed.cmd, n.sd.cmd = nil, nil
	if p := n.protectedModels(); p["emb"] || p["img-x"] || p["starting"] || !p["asr"] {
		t.Errorf("protected after stop: %v", p)
	}
}

// NC-3: "Also delete interrupted downloads" must not delete a finished model that was copied in by hand
// (no manifest, no .part file), which the node offers to adopt.
func TestCleanupIncompleteKeepsStrayModels(t *testing.T) {
	n := testNode(t)
	writeStoredModel(t, n, "byhand", 500, false)
	writeStoredModel(t, n, "partial", 500, false)
	os.WriteFile(filepath.Join(n.modelsDir(), "partial", "b.gguf.part"), make([]byte, 10), 0o644)
	os.MkdirAll(filepath.Join(n.modelsDir(), "empty"), 0o755)
	if s := n.listStrays(); len(s) != 1 || s[0].Name != "byhand" {
		t.Fatalf("strays = %+v, want only byhand", s)
	}
	n.cleanupModels(ModelCleanup{Incomplete: true})
	for name, want := range map[string]bool{"byhand": true, "partial": false, "empty": false} {
		if got := exists(filepath.Join(n.modelsDir(), name)); got != want {
			t.Errorf("%s exists = %v, want %v", name, got, want)
		}
	}
}
