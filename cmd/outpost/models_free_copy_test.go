package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestFreeControllerCopy(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "m1"}}}
	c.nodeOps = map[string]*nodeOpView{}
	c.models["m1"] = &ModelRec{Name: "m1", Repo: "org/repo", HFFiles: []string{"a.gguf"}, Storage: "controller", Status: "ready"}
	dir := filepath.Join(c.modelsStoreDir(), "m1")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("x"), 0o600)

	// Keeping copies, a node that lacks the model, and another node still being sent it all leave the copy alone.
	c.settings.KeepModelCopies = true
	c.freeControllerCopy("n", "m1")
	c.settings.KeepModelCopies = false
	c.freeControllerCopy("n", "nothere")
	c.nodeOps["other"] = &nodeOpView{OpStatus: OpStatus{Op: "model.push", Target: "m1", State: "downloading"}}
	c.freeControllerCopy("n", "m1")
	if c.models["m1"].Storage != "controller" {
		t.Fatalf("copy was freed too early: %s", c.models["m1"].Storage)
	}
	delete(c.nodeOps, "other")
	c.freeControllerCopy("n", "m1")
	if c.models["m1"].Storage != "direct" {
		t.Fatalf("copy was not freed: %s", c.models["m1"].Storage)
	}
	time.Sleep(1500 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(dir, "a.gguf")); err == nil {
		t.Fatal("the stored file should be gone")
	}
}
