package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Removing a model deletes its folder in the background. A model added again under the same name right
// away must keep its files: the folder is moved aside first, never deleted later by its own name.
func TestDeleteModelDoesNotRemoveAReaddedOne(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), models: map[string]*ModelRec{}}
	dir := filepath.Join(c.modelsStoreDir(), "m1")
	put := func(text string) {
		t.Helper()
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "m1.gguf"), []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	put("old")
	c.models["m1"] = &ModelRec{Name: "m1", Storage: "controller", Status: "ready"}
	req := httptest.NewRequest("DELETE", "/api/models/m1", nil)
	req.SetPathValue("name", "m1")
	rec := httptest.NewRecorder()
	c.handleDeleteModel(rec, req)
	if rec.Code != 200 {
		t.Fatalf("delete: %d %s", rec.Code, rec.Body)
	}
	// Added again at once, as a quick Cancel then Add does.
	put("new")
	c.mu.Lock()
	c.models["m1"] = &ModelRec{Name: "m1", Storage: "controller", Status: "downloading"}
	c.mu.Unlock()
	time.Sleep(1500 * time.Millisecond) // longer than the old one-second delayed delete
	if b, err := os.ReadFile(filepath.Join(dir, "m1.gguf")); err != nil || string(b) != "new" {
		t.Fatalf("the model added again lost its file: %q %v", b, err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		left := 0
		entries, _ := os.ReadDir(c.modelsStoreDir())
		for _, e := range entries {
			if strings.Contains(e.Name(), modelTrashMark) {
				left++
			}
		}
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the removed model's folder was not deleted")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// A removed model's folder left over from before a restart is not loaded as a model and is cleaned up.
func TestLoadModelsSkipsRemovedFolders(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	trash := filepath.Join(c.modelsStoreDir(), "m1"+modelTrashMark+"abcd")
	if err := os.MkdirAll(trash, 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.WriteFile(filepath.Join(trash, "model.json"), []byte(`{"name":"m1","status":"ready","storage":"direct","pinned":true}`), 0o644)
	c.loadModels()
	if len(c.models) != 0 {
		t.Fatalf("a removed model's folder was loaded: %v", c.models)
	}
	if len(c.controllerStrays()) != 0 {
		t.Fatal("a removed model's folder is offered as a model found on disk")
	}
	for i := 0; i < 250; i++ {
		if _, err := os.Stat(trash); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the left-over folder was not deleted at start")
}
