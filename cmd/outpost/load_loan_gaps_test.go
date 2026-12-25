package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A node keeps what it is sent, so the note that a task borrowed it (with the task's id, and the model it ran before)
// must not reach it.
func TestALoadCarriesNoTaskNote(t *testing.T) {
	c, g := loadFixture(t)
	loan := &TaskLoan{Task: "task_secret", Model: "m", Prev: &ModelLoad{Name: "before"}, At: time.Now()}
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "m", Loan: loan}
	if err := runLoad(t, c, *c.nodes["a"].LoadPrefs); err != nil {
		t.Fatal(err)
	}
	var sent json.RawMessage
	g.body(t, "model.load", &sent)
	if strings.Contains(string(sent), "loan") || strings.Contains(string(sent), "task_secret") {
		t.Errorf("the node was sent %s", sent)
	}
	if c.nodes["a"].LoadPrefs.Loan != loan {
		t.Error("the controller lost its own note, so the node never goes back")
	}
}

// Deleting a stored model empties its folder but for the record, which goes on its own; a model that was stored
// again meanwhile keeps every file.
func TestStoredFilesOfADeletedModel(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(m *ModelRec, c *Controller)
		gone   bool
	}{
		"released to a node":       {func(m *ModelRec, _ *Controller) { m.Storage = "direct" }, true},
		"moved to a shared folder": {func(m *ModelRec, _ *Controller) { m.Share = "nas" }, true},
		"stored here again":        {func(m *ModelRec, _ *Controller) {}, false},
		"added anew":               {func(m *ModelRec, c *Controller) { m.Storage = "direct"; c.models["m"] = &ModelRec{Name: "m"} }, false},
	} {
		c := fuzzNodeController(t)
		m := &ModelRec{Name: "m", Status: "ready", Storage: "controller"}
		c.models["m"] = m
		dir := filepath.Join(c.modelsStoreDir(), "m")
		for _, f := range []string{"model.json", "model.json.bak", "a.gguf", "sub/b.gguf"} {
			os.MkdirAll(filepath.Dir(filepath.Join(dir, f)), 0o700)
			if err := os.WriteFile(filepath.Join(dir, f), []byte("x"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		tc.change(m, c)
		c.dropStoredFiles(m)
		for f, stays := range map[string]bool{"model.json": true, "model.json.bak": true, "a.gguf": !tc.gone, "sub/b.gguf": !tc.gone} {
			if _, err := os.Stat(filepath.Join(dir, f)); (err == nil) != stays {
				t.Errorf("%s: %s there: %v, want %v", name, f, err == nil, stays)
			}
		}
		if ents, _ := os.ReadDir(c.modelsStoreDir()); len(ents) != 1 {
			t.Errorf("%s: a folder with the old files was left: %v", name, ents)
		}
	}
}
