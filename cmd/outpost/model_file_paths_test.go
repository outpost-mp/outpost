package main

import (
	"encoding/json"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestModelFileInside(t *testing.T) {
	for _, p := range []string{"a.gguf", "sub/a.gguf", "Qwen3-8B-Q4_K_M.gguf", "a..b.gguf", "tokenizer/vocab.json"} {
		if !modelFileInside(p) {
			t.Errorf("%q should be a model file name", p)
		}
	}
	for _, p := range []string{"", ".", "..", "../a", "a/../../b", "/etc/x", "a\\b", "..\\b", "a\x00b", "C:x", "c:/x", "a/./../../b", strings.Repeat("a", 5000)} {
		if modelFileInside(p) {
			t.Errorf("%q must not be a model file name", p)
		}
	}
}

// oddModelFiles is a file list no honest node reports.
func oddModelFiles() []ModelFile {
	return []ModelFile{{Path: "ok.gguf", Bytes: 5}, {Path: "../../canary.txt", Bytes: 6}}
}

func TestHelloKeepsOnlyModelsWithPlainFiles(t *testing.T) {
	h := Hello{
		Models:      []ModelInfo{{Name: "good", Files: []ModelFile{{Path: "a.gguf"}}}, {Name: "odd", Files: oddModelFiles()}, {Name: "bare"}},
		StrayModels: []StrayModel{{Name: "good", Files: []ModelFile{{Path: "a.gguf"}}}, {Name: "odd", Files: oddModelFiles()}},
	}
	h.clean()
	if len(h.Models) != 2 || h.Models[0].Name != "good" || h.Models[1].Name != "bare" {
		t.Fatalf("models after clean: %+v", h.Models)
	}
	if len(h.StrayModels) != 1 || h.StrayModels[0].Name != "good" {
		t.Fatalf("found models after clean: %+v", h.StrayModels)
	}
}

func TestNodeAdoptRecordsOnlyPlainFiles(t *testing.T) {
	c := chatController(t)
	c.nodes["n"].Hello = &Hello{Models: []ModelInfo{{Name: "odd", Bytes: 11, Files: oddModelFiles()}, {Name: "good", Bytes: 5, Files: []ModelFile{{Path: "a.gguf", Bytes: 5}}}}}
	c.recordNodeAdoptLocked(foundModel{Where: "node", Node: "n", Name: "odd"})
	c.recordNodeAdoptLocked(foundModel{Where: "node", Node: "n", Name: "good"})
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.models["odd"] != nil {
		t.Fatalf("recorded: %+v", c.models["odd"])
	}
	if m := c.models["good"]; m == nil || m.Storage != "direct" || len(m.Files) != 1 {
		t.Fatalf("the plain model was not recorded: %+v", m)
	}
}

func TestSavedModelWithOddFilesIsNotUsed(t *testing.T) {
	c := chatController(t)
	dir := filepath.Join(c.modelsStoreDir(), "odd")
	os.MkdirAll(dir, 0o700)
	b, _ := json.Marshal(ModelRec{Name: "odd", Storage: "direct", Source: "node", Status: "ready", Files: oddModelFiles(), HFFiles: []string{"ok.gguf", "../../canary.txt"}})
	if err := os.WriteFile(filepath.Join(dir, "model.json"), b, 0o600); err != nil {
		t.Fatal(err)
	}
	c.loadModels()
	m := c.models["odd"]
	if m == nil {
		t.Fatal("the record should stay listed so it can be removed")
	}
	if m.Status == "ready" || len(m.Files) != 0 || len(m.HFFiles) != 0 || m.Error == "" {
		t.Fatalf("still usable: %+v", m)
	}
}

func TestServedModelFileStaysInItsFolder(t *testing.T) {
	c := chatController(t)
	key := addTestNodeKey(t, c)
	os.MkdirAll(filepath.Join(c.modelsStoreDir(), "odd"), 0o700)
	os.WriteFile(filepath.Join(c.modelsStoreDir(), "odd", "ok.gguf"), []byte("model"), 0o600)
	os.WriteFile(filepath.Join(c.dataDir, "canary.txt"), []byte("canary"), 0o600)
	c.models["odd"] = &ModelRec{Name: "odd", Storage: "direct", Status: "ready", Files: oddModelFiles()}
	serve := func(idx string) *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/v1/models/odd/files/"+idx, nil)
		req.Header.Set("Authorization", "Bearer "+key)
		req.SetPathValue("name", "odd")
		req.SetPathValue("index", idx)
		rr := httptest.NewRecorder()
		c.handleServeModelFile(rr, req)
		return rr
	}
	if rr := serve("0"); rr.Code != 200 || rr.Body.String() != "model" {
		t.Fatalf("plain file: %d %q", rr.Code, rr.Body)
	}
	if rr := serve("1"); rr.Code != 404 || strings.Contains(rr.Body.String(), "canary") {
		t.Fatalf("odd file: %d %q", rr.Code, rr.Body)
	}
}
