package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestControllerFindsAndAdoptsStrays(t *testing.T) {
	c := chatController(t)
	root := c.modelsStoreDir()
	os.MkdirAll(filepath.Join(root, "handmade"), 0o755)
	os.WriteFile(filepath.Join(root, "handmade", "handmade-Q4.gguf"), ggufBytes(400, 'h'), 0o644)
	os.WriteFile(filepath.Join(root, "Loose_Model-Q8.gguf"), ggufBytes(300, 'l'), 0o644)
	os.MkdirAll(filepath.Join(root, "half"), 0o755)
	os.WriteFile(filepath.Join(root, "half", "half-Q4.gguf.part"), []byte("x"), 0o644) // an unfinished download is not a model
	os.MkdirAll(filepath.Join(root, "known"), 0o755)
	os.WriteFile(filepath.Join(root, "known", "known.gguf"), ggufBytes(100, 'k'), 0o644)
	c.models["known"] = &ModelRec{Name: "known", Status: "ready"}

	found := c.foundModels()
	names := map[string]foundModel{}
	for _, f := range found {
		names[f.Name] = f
	}
	if len(found) != 2 || names["handmade"].Bytes != 400 || !names["loose_model-q8"].Loose {
		t.Fatalf("found: %+v", found)
	}
	for _, f := range found {
		f := f
		if msg := c.adoptOnController(&f); msg != "" {
			t.Fatal(msg)
		}
	}
	for _, n := range []string{"handmade", "loose_model-q8"} {
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[n].Status == "ready" })
		m := c.models[n]
		if !m.Pinned || m.Source != "disk" || m.Files[0].SHA256 == "" || m.Storage != "controller" {
			t.Fatalf("%s: %+v", n, m)
		}
	}
	if _, err := os.Stat(filepath.Join(root, "loose_model-q8", "Loose_Model-Q8.gguf")); err != nil {
		t.Fatal("a loose file was not moved into its folder")
	}
	if len(c.foundModels()) != 0 {
		t.Fatalf("adopted models still listed as found: %+v", c.foundModels())
	}
}

func TestNodeStraysAndAdopt(t *testing.T) {
	n := testNode(t)
	dir := filepath.Join(n.modelsDir(), "copied")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "copied-Q4.gguf"), ggufBytes(500, 'c'), 0o644)
	os.WriteFile(filepath.Join(n.modelsDir(), "solo.gguf"), ggufBytes(200, 's'), 0o644)
	half := filepath.Join(n.modelsDir(), "partial")
	os.MkdirAll(half, 0o755)
	os.WriteFile(filepath.Join(half, "a.gguf"), ggufBytes(50, 'a'), 0o644)
	os.WriteFile(filepath.Join(half, "b.gguf.part"), []byte("zz"), 0o644)
	got := n.listStrays()
	if len(got) != 2 || got[0].Name != "copied" || got[1].Name != "solo" || !got[1].Loose {
		t.Fatalf("strays: %+v", got)
	}
	n.adoptModel("copied")
	n.adoptModel("solo")
	mf, err := n.modelManifest("copied")
	if err != nil || mf.Files[0].SHA256 == "" || mf.Files[0].Bytes != 500 {
		t.Fatalf("manifest: %+v %v", mf, err)
	}
	if _, err := os.Stat(filepath.Join(n.modelsDir(), "solo", "solo.gguf")); err != nil {
		t.Fatal("loose file not moved")
	}
	var withFiles int
	for _, mi := range n.listModels() {
		if len(mi.Files) > 0 {
			withFiles++
		}
	}
	if withFiles != 2 || len(n.listStrays()) != 0 {
		t.Fatalf("after adopt: models %+v strays %+v", n.listModels(), n.listStrays())
	}
}

func TestPinnedModelsAreNotReclaimed(t *testing.T) {
	c := chatController(t)
	n := c.nodes["n"]
	n.Hello = &Hello{Models: []ModelInfo{{Name: "a", Bytes: 10}, {Name: "b", Bytes: 20}, {Name: "target", Bytes: 5}}}
	c.models["a"] = &ModelRec{Name: "a", Storage: "controller", Status: "ready", Files: []ModelFile{{Path: "a.gguf"}}, Pinned: true}
	c.models["b"] = &ModelRec{Name: "b", Storage: "controller", Status: "ready", Files: []ModelFile{{Path: "b.gguf"}}}
	names, _, total := c.reclaimableLocked(n, "target")
	if len(names) != 1 || names[0] != "b" || total != 20 {
		t.Fatalf("reclaimable: %v %d", names, total)
	}
	if code, _ := do(t, c.handlePinModel, "POST", "/", "b", "", `{"pinned":true}`); code != 200 || !c.models["b"].Pinned {
		t.Fatal("pin failed")
	}
	if names, _, _ := c.reclaimableLocked(n, "target"); len(names) != 0 {
		t.Fatalf("pinned model offered for removal: %v", names)
	}
}

// Only a person pins. Records an older version marked pinned by rule (every record from before pinning
// existed, and everything added by hand) carry no pinned_at and load as unpinned; a hand pin survives.
func TestOnlyHandPinnedRecordsLoadPinned(t *testing.T) {
	c := chatController(t)
	write := func(name, js string) {
		dir := filepath.Join(c.modelsStoreDir(), name)
		os.MkdirAll(dir, 0o755)
		os.WriteFile(filepath.Join(dir, "model.json"), []byte(js), 0o644)
	}
	write("old", `{"name":"old","storage":"direct","status":"ready"}`)
	write("ruled", `{"name":"ruled","storage":"direct","status":"ready","pinned":true}`)
	c.mu.Lock()
	c.models["hand"] = &ModelRec{Name: "hand", Storage: "direct", Status: "ready"}
	c.saveModelLocked(c.models["hand"])
	c.mu.Unlock()
	if code, _ := do(t, c.handlePinModel, "POST", "/", "hand", "", `{"pinned":true}`); code != 200 {
		t.Fatal("pin failed")
	}
	c.loadModels()
	if c.models["old"].Pinned || c.models["ruled"].Pinned {
		t.Fatal("a record nobody pinned by hand loaded as pinned")
	}
	if !c.models["hand"].Pinned {
		t.Fatal("a hand pin was lost")
	}
	if code, _ := do(t, c.handlePinModel, "POST", "/", "hand", "", `{"pinned":false}`); code != 200 || c.models["hand"].Pinned || c.models["hand"].PinnedAt != nil {
		t.Fatal("unpin failed")
	}
}

// A vision projector alone is no model: it is not offered as one, neither from the controller's folder nor from a node's.
func TestLooseProjectorIsNotAModel(t *testing.T) {
	c := chatController(t)
	os.MkdirAll(c.modelsStoreDir(), 0o755)
	for _, f := range []string{"gemma.gguf", "mmproj-gemma-F16.gguf"} {
		os.WriteFile(filepath.Join(c.modelsStoreDir(), f), ggufBytes(100, 'x'), 0o644)
	}
	c.nodes["n"] = &NodeRec{ID: "n", Hello: &Hello{StrayModels: []StrayModel{{Name: "mmproj-x", Loose: true, Files: []ModelFile{{Path: "mmproj-x.gguf", Bytes: 9}}}}}}
	if f := c.foundModels(); len(f) != 1 || f[0].Name != "gemma" {
		t.Errorf("found: %+v", f)
	}
}
