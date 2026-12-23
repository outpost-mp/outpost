package main

import "testing"

// The Qwen2.5-Coder models stay in the catalog (and keep working once downloaded) but are never suggested.
func TestHiddenModelsAreNotSuggested(t *testing.T) {
	old := make([]CatalogEntry, len(modelCatalog))
	copy(old, modelCatalog)
	defer copy(modelCatalog, old)
	for i := range modelCatalog {
		modelCatalog[i].Hidden = false
	}
	for _, id := range []string{"qwen2.5-coder-3b-q4km", "qwen2.5-coder-7b-q4km", "qwen2.5-coder-14b-q4km"} {
		found := false
		for i := range modelCatalog {
			if modelCatalog[i].ID == id {
				modelCatalog[i].Hidden = true
				found = true
			}
		}
		if !found {
			t.Fatalf("%s missing from the catalog", id)
		}
		if !catalogHidden[id] {
			t.Errorf("%s is no longer marked Hidden in the catalog", id)
		}
	}
	fits := map[string][]NodeFit{}
	for _, e := range modelCatalog {
		fits[e.ID] = []NodeFit{{Fit: fitVRAM}}
	}
	for _, s := range suggestCoding(modelCatalog, fits, 100) {
		if s.ID == "qwen2.5-coder-3b-q4km" || s.ID == "qwen2.5-coder-7b-q4km" || s.ID == "qwen2.5-coder-14b-q4km" {
			t.Errorf("hidden model suggested: %s", s.ID)
		}
	}
}
