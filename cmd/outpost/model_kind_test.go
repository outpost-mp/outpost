package main

import "testing"

// A chosen type wins over the name, in both directions, and a catalog model keeps the catalog's.
func TestChosenModelType(t *testing.T) {
	for _, tc := range []struct{ name, chosen, want string }{
		{"my-bge", "", kindChat},
		{"my-bge", kindEmbedding, kindEmbedding},
		{"qwen-embed-tuned", "", kindEmbedding},
		{"qwen-embed-tuned", kindChat, kindChat},
		{"parakeet", kindSpeech, kindSpeech},
		{"qwen3-reranker-0.6b-q8", kindChat, kindRerank},
	} {
		m := &ModelRec{Name: tc.name, Kind: tc.chosen, HFFiles: []string{"m.gguf", "mmproj-m.gguf"}}
		m.setKindFlags()
		if got := m.kind(); got != tc.want {
			t.Errorf("%s chosen %q: kind %q, want %q", tc.name, tc.chosen, got, tc.want)
		}
		if notChatModel(m) != (tc.want != kindChat) {
			t.Errorf("%s chosen %q: notChatModel %v", tc.name, tc.chosen, notChatModel(m))
		}
		if m.hasVision() != (tc.want != kindSpeech) {
			t.Errorf("%s chosen %q: hasVision %v", tc.name, tc.chosen, m.hasVision())
		}
	}
}

func TestCatalogEntriesNameALicense(t *testing.T) {
	for _, e := range modelCatalog {
		if e.License == "" {
			t.Errorf("%s has no license", e.ID)
		}
	}
}
