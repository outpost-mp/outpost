package main

import "testing"

func TestFitOnNode(t *testing.T) {
	const gb = int64(1) << 30
	need := estimateModelBytes(9*gb, 16384) // ~14B Q4
	cases := []struct {
		name      string
		vram, ram int64
		want      string
	}{
		{"16GB card", 16 * gb, 32 * gb, fitVRAM},
		{"8GB card spills", 8 * gb, 32 * gb, fitSplit},
		{"cpu only, big ram", 0, 173 * gb, fitRAM},
		{"4GB vm", 0, 4 * gb, fitNo},
		{"small card, small ram", 4 * gb, 4 * gb, fitNo},
	}
	for _, c := range cases {
		if got := fitOnNode(memNeed{Total: need}, c.vram, c.ram); got != c.want {
			t.Errorf("%s: got %s want %s", c.name, got, c.want)
		}
	}
}

func TestEstimateGrowsWithContext(t *testing.T) {
	w := int64(8) << 30
	if estimateModelBytes(w, 32768) <= estimateModelBytes(w, 4096) {
		t.Fatal("larger context should need more memory")
	}
	if estimateModelBytes(w, 4096) <= w {
		t.Fatal("estimate must exceed the weights")
	}
}

func TestNodeMemoryAppleIsRAMOnly(t *testing.T) {
	h := &Hello{RAMBytes: 32 << 30, GPUs: []GPUInfo{{Vendor: "apple", VRAMBytes: 24 << 30}, {Vendor: "amd", VRAMBytes: 16 << 30}}}
	v, r := nodeMemory(h)
	if v != 16<<30 || r != 32<<30 {
		t.Fatalf("got vram %d ram %d", v, r)
	}
}

func TestSuggestCoding(t *testing.T) {
	cat := []CatalogEntry{
		{ID: "small", Coding: true, Bytes: 2},
		{ID: "big", Coding: true, Bytes: 9},
		{ID: "huge", Coding: true, Bytes: 99},
		{ID: "chat", Coding: false, Bytes: 5},
		{ID: "slow", Coding: true, Bytes: 50},
	}
	fits := map[string][]NodeFit{
		"small": {{Fit: fitVRAM}}, "big": {{Fit: fitNo}, {Fit: fitVRAM}}, "huge": {{Fit: fitNo}},
		"chat": {{Fit: fitVRAM}}, "slow": {{Fit: fitSplit}},
	}
	got := suggestCoding(cat, fits, 0)
	want := []string{"big", "small", "slow"}
	if len(got) != len(want) {
		t.Fatalf("got %+v", got)
	}
	for i, w := range want {
		if got[i].ID != w {
			t.Fatalf("pos %d: got %s want %s", i, got[i].ID, w)
		}
	}
	if len(suggestCoding(cat, fits, 2)) != 2 {
		t.Fatal("limit not applied")
	}
}

func TestResidentBytesShrinkTheFit(t *testing.T) {
	var e CatalogEntry
	for _, c := range modelCatalog {
		if c.ID == "deepseek-v4.1-flash-1017-ud-iq1s" {
			e = c
		}
	}
	if e.ID == "" || e.NeedsBuild == "" || e.Coding || e.ResidentBytes <= 0 || e.ResidentBytes >= e.Bytes {
		t.Fatalf("catalog entry %+v", e)
	}
	if got := memBytes(e.ID, e.Bytes); got != e.ResidentBytes {
		t.Errorf("memBytes = %d, want the resident size %d", got, e.ResidentBytes)
	}
	if got := memBytes("qwen3.6-27b-q4km", 5); got != 5 {
		t.Errorf("a model without a resident size keeps its file size, got %d", got)
	}
	const gib = 1 << 30
	need := estimateModelBytes(memBytes(e.ID, e.Bytes), e.Ctx)
	if fitOnNode(memNeed{Total: need}, 0, 256*gib) != fitRAM || fitOnNode(memNeed{Total: need}, 0, 96*gib) != fitNo {
		t.Error("the 1-bit build should fit a 256 GiB machine but not a 96 GiB one")
	}
	if fitOnNode(memNeed{Total: estimateModelBytes(e.Bytes, e.Ctx)}, 0, 256*gib) != fitNo {
		t.Error("by file size alone it would not fit, which is what resident bytes corrects")
	}
}

func TestNeedOfLookupTables(t *testing.T) {
	const gb = int64(1) << 30
	s := &ModelShape{Arch: "qwen4exp", LookupBytes: 11 * gb, EmbedBytes: gb / 2, WeightBytes: 26 * gb, FullBytesPerToken: 1024}
	need := needOf("", 27*gb, 8192, s)
	if need.Total >= 17*gb || need.OnDisk != 11*gb || need.RAMOnly != gb/2 {
		t.Errorf("the table is read from disk: %+v", need)
	}
	plain := &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true}
	laptop := &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, IntegratedGPUs: []GPUInfo{{Vendor: "intel"}}}
	if need.on(plain) != need || need.on(nil) != need {
		t.Error("a CPU machine maps the file")
	}
	if on := need.on(laptop); on.Total != need.Total+11*gb || on.on(laptop) != on {
		t.Errorf("a machine with only integrated graphics reads the table into RAM: %+v", on)
	}
	laptop.VulkanAvailable = false // the CPU build
	if need.on(laptop) != need {
		t.Error("without a driver it runs the CPU build, which maps the file")
	}
	// A damaged or made-up header must not make a model look free.
	lie := &ModelShape{Arch: "qwen4exp", LookupBytes: 1 << 50, WeightBytes: 1 << 50, ActiveFrac: 1e-11}
	if need := needOf("", gb, 8192, lie); need.Total < gb || need.RAMOnly > need.Total {
		t.Errorf("made-up header: %+v", need)
	}
	if o := (&LoadOption{Bytes: gb, shape: lie}); o.size() != gb {
		t.Errorf("size %d", o.size())
	}
}

// A node whose owner attached a model server refuses every load, so it is not offered for one.
func TestAttachedNodeCannotLoad(t *testing.T) {
	c := gapPool(t)
	c.liveLocked("d").hb = &Heartbeat{Engine: "vllm"}
	for _, f := range c.nodeFitsLocked(memNeed{}) {
		if want := f.NodeID == "a"; f.CanLoad != want { // b lends its memory
			t.Errorf("%s: can load = %v", f.NodeID, f.CanLoad)
		}
	}
}
