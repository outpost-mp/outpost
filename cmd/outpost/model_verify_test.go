package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyStore(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	dir := filepath.Join(c.modelsStoreDir(), "m1")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("hello"), 0o644)
	sum, n, _ := fileSHA256(filepath.Join(dir, "a.gguf"))
	c.models["m1"] = &ModelRec{Name: "m1", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "a.gguf", SHA256: sum, Bytes: n}}}
	if p := c.verifyStore(); len(p) != 0 {
		t.Fatalf("clean store reported %v", p)
	}
	os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("hellp"), 0o644) // same size, flipped byte
	if p := c.verifyStore(); len(p) != 1 {
		t.Fatalf("flipped byte not found: %v", p)
	}
	os.Remove(filepath.Join(dir, "a.gguf"))
	if p := c.verifyStore(); len(p) != 1 {
		t.Fatalf("missing file not found: %v", p)
	}
}

// MD-4: the check takes hours; a model whose controller copy went away while it ran (freed after a node
// load, released, cleaned up, removed, downloaded again) is not damaged.
func TestVerifyStoreSkipsCopiesFreedMeanwhile(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	for _, name := range []string{"freed", "removed", "again", "damaged"} {
		dir := filepath.Join(c.modelsStoreDir(), name)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "a.gguf"), []byte("hello"), 0o644)
		sum, n, _ := fileSHA256(filepath.Join(dir, "a.gguf"))
		c.models[name] = &ModelRec{Name: name, Status: "ready", Storage: "controller", Repo: "a/" + name, Files: []ModelFile{{Path: "a.gguf", SHA256: sum, Bytes: n}}}
	}
	jobs := c.verifyJobs() // the list as taken when the check began
	if len(jobs) != 4 {
		t.Fatalf("jobs: %+v", jobs)
	}
	// Meanwhile: one copy is freed (the model stays, as a download), one model is removed, one is being
	// downloaded again, and one file really is gone.
	c.models["freed"].Storage = "direct"
	delete(c.models, "removed")
	c.models["again"].Status = "downloading"
	for name := range map[string]bool{"freed": true, "removed": true, "again": true, "damaged": true} {
		os.Remove(filepath.Join(c.modelsStoreDir(), name, "a.gguf"))
	}
	var problems []string
	for _, j := range jobs {
		if p := c.verifyFile(j); p != "" {
			problems = append(problems, p)
		}
	}
	if len(problems) != 1 || problems[0] != "damaged: file a.gguf is missing from the controller's store" {
		t.Fatalf("problems: %q", problems)
	}
	// A file replaced by a new download (another checksum on the record) is not held against the old one.
	c.models["damaged"].Files[0].SHA256 = "other"
	for _, j := range jobs {
		if p := c.verifyFile(j); p != "" {
			t.Fatalf("replaced file reported: %q", p)
		}
	}
}
