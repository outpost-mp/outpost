package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestFreeControllerCopy(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "m1"}}}
	clearOps(c)
	c.models["m1"] = &ModelRec{Name: "m1", Repo: "org/repo", HFFiles: []string{"a.gguf"}, Storage: "controller", Status: "ready"}
	dir := filepath.Join(c.modelsStoreDir(), "m1")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("x"), 0o600)

	// Keeping copies, Local-only mode, a node that lacks the model, and another node still being sent it all leave the copy alone.
	c.settings.KeepModelCopies = true
	c.freeControllerCopy("n", "m1")
	c.settings.KeepModelCopies = false
	c.settings.LocalOnly = true // Local-only mode keeps the copy too: it could not be downloaded again
	c.freeControllerCopy("n", "m1")
	c.settings.LocalOnly = false
	c.freeControllerCopy("n", "nothere")
	c.liveLocked("other").op = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "m1", State: "downloading"}}
	c.freeControllerCopy("n", "m1")
	if c.models["m1"].Storage != "controller" {
		t.Fatalf("copy was freed too early: %s", c.models["m1"].Storage)
	}
	c.peekLiveLocked("other").op = nil
	c.freeControllerCopy("n", "m1")
	if c.models["m1"].Storage != "direct" {
		t.Fatalf("copy was not freed: %s", c.models["m1"].Storage)
	}
	c.mu.Lock()
	stop, run := c.models["m1"].cancel, c.models["m1"].running
	c.mu.Unlock()
	stop() // the look-up of the model that follows would go to Hugging Face
	waitRun(run)
	if _, err := os.Stat(filepath.Join(dir, "a.gguf")); err == nil {
		t.Error("the stored file is still there")
	}
}

func TestFreeControllerCopyWaitsForQueuedSends(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "m1"}}}
	c.models["m1"] = &ModelRec{Name: "m1", Repo: "org/repo", HFFiles: []string{"a.gguf"}, Storage: "controller", Status: "ready"}
	os.MkdirAll(filepath.Join(c.modelsStoreDir(), "m1"), 0o755)
	setOps(c, map[string]*nodeOpView{"other": {OpStatus: OpStatus{Op: "model.load", Target: "m1", State: "preparing"}}})
	c.freeControllerCopy("n", "m1")
	if c.models["m1"].Storage != "controller" {
		t.Fatal("a queued load on another node must keep the controller's copy")
	}
}

func TestMigrateModelCopiesKeepsExistingStoredModels(t *testing.T) {
	c := chatController(t)
	c.models["m1"] = &ModelRec{Name: "m1", Storage: "controller", Status: "ready"}
	c.settings.KeepModelCopies = false
	c.migrateModelCopies()
	if !c.settings.KeepModelCopies || !c.settings.ModelCopiesAsked {
		t.Fatalf("an install with stored models must keep copies: %+v", c.settings)
	}
	// The person can turn it off afterwards and it stays off.
	c.settings.KeepModelCopies = false
	c.migrateModelCopies()
	if c.settings.KeepModelCopies {
		t.Fatal("the check must run only once")
	}
	// A fresh install, or one with only direct models, gets the new default.
	d := chatController(t)
	d.models["m2"] = &ModelRec{Name: "m2", Storage: "direct", Status: "ready"}
	d.migrateModelCopies()
	if d.settings.KeepModelCopies || !d.settings.ModelCopiesAsked {
		t.Fatalf("fresh install must keep the default: %+v", d.settings)
	}
}
