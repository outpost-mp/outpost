package main

import "testing"

// A 2 GB machine with no GPU must be offered something to load in each category
// (chat, coding, embeddings), and the tiny-model overhead must not shrink big models' estimates.
func TestTwoGBNodeFitsSmallModels(t *testing.T) {
	const gb = int64(1) << 30
	for i := range modelCatalog { // TestMain turns the 0.5B coder off for the other tests
		if modelCatalog[i].ID == "qwen2.5-coder-0.5b-q4km" && !modelCatalog[i].Coding {
			modelCatalog[i].Coding = true
			defer func() { modelCatalog[i].Coding = false }()
		}
	}
	for _, id := range []string{"qwen3.5-0.8b-q4km", "qwen2.5-coder-0.5b-q4km", "nomic-embed-text-v1.5-q8", "qwen3-embedding-0.6b-q8"} {
		ce := catalogEntry(id)
		if ce == nil {
			t.Fatalf("%s missing from the catalog", id)
		}
		need := estimateModelBytes(memBytes(id, ce.Bytes), ce.Ctx)
		if fitOnNode(memNeed{Total: need}, 0, 2*gb) == fitNo {
			t.Errorf("%s needs %d bytes and does not fit a 2 GB node", id, need)
		}
	}
	if overheadFor(10<<30) != fitOverheadBytes || overheadFor(2<<30) != fitOverheadBytes {
		t.Errorf("big models keep the full overhead")
	}
	if overheadFor(500<<20) >= fitOverheadBytes {
		t.Errorf("a 500 MB model should get a smaller overhead")
	}
	if ce := catalogEntry("qwen2.5-coder-0.5b-q4km"); ce == nil || !ce.Coding || ce.Hidden {
		t.Errorf("the 0.5B coder should be a suggested coding model")
	}
}
