package main

import "testing"

func TestAdviceFor(t *testing.T) {
	cat := []CatalogEntry{
		{ID: "small", Label: "Small", Bytes: 2 << 30, Ctx: 4096},
		{ID: "mid", Label: "Mid", Bytes: 14 << 30, Ctx: 4096},
		{ID: "huge", Label: "Huge", Bytes: 90 << 30, Ctx: 4096},
		{ID: "old", Label: "Old", Bytes: 200 << 30, Ctx: 4096, Hidden: true},
		{ID: "emb", Label: "Emb", Bytes: 300 << 30, Embedding: true},
	}
	nodes := []advisorNode{
		{Name: "gpu", VRAM: 8 << 30, RAM: 32 << 30, CanGPU: true, HasCard: true},
		{Name: "cpu", RAM: 16 << 30, CanGPU: true},
	}
	got := adviceFor(cat, nil, nodes, 5)
	if len(got) != 2 {
		t.Fatalf("want mid and huge, got %+v", got)
	}
	if got[0].ID != "mid" || got[0].Fit == fitNo || got[0].AddVRAM == 0 || got[0].AddRAM != 0 {
		t.Errorf("mid should run slowly with a GPU hint: %+v", got[0])
	}
	if got[1].ID != "huge" || got[1].Fit != fitNo || got[1].AddRAM == 0 || got[1].AddVRAM == 0 {
		t.Errorf("huge should need RAM and VRAM: %+v", got[1])
	}
	// a node that already runs the biggest model on a GPU leaves nothing to advise
	if a := adviceFor(cat, nil, []advisorNode{{Name: "big", VRAM: 200 << 30, RAM: 64 << 30, CanGPU: true, HasCard: true}}, 5); len(a) != 0 {
		t.Errorf("nothing to advise, got %+v", a)
	}
	if a := adviceFor(cat, nil, nil, 5); a == nil || len(a) != 0 {
		t.Errorf("no nodes should give an empty list, got %+v", a)
	}
	// Apple Silicon: no GPU hint, memory is shared
	a := adviceFor(cat, nil, []advisorNode{{Name: "mac", RAM: 16 << 30}}, 5)
	for _, x := range a {
		if x.AddVRAM != 0 {
			t.Errorf("Apple node must not get a GPU hint: %+v", x)
		}
	}
}

func TestAdviceForCPUOnlyClusterSkipsWhatRuns(t *testing.T) {
	cat := []CatalogEntry{
		{ID: "a", Label: "A", Bytes: 2 << 30, Ctx: 4096},
		{ID: "b", Label: "B", Bytes: 60 << 30, Ctx: 4096},
	}
	got := adviceFor(cat, nil, []advisorNode{{Name: "cpu", RAM: 16 << 30, CanGPU: true}}, 5)
	if len(got) != 1 || got[0].ID != "b" || got[0].AddRAM == 0 {
		t.Fatalf("only the model that fits nowhere should be advised: %+v", got)
	}
}
