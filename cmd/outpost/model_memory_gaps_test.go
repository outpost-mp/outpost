package main

import (
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// Where a model goes, at the exact limits: a byte too many is a different answer.
func TestFitLimits(t *testing.T) {
	for _, tc := range []struct {
		name                        string
		need                        memNeed
		vram, usableVRAM, usableRAM int64
		want                        string
	}{
		{"just fits the card", memNeed{Total: 100}, 110, 100, 0, fitVRAM},
		{"one byte over", memNeed{Total: 101}, 110, 100, 1, fitSplit},
		{"one byte over, no RAM", memNeed{Total: 101}, 110, 100, 0, fitNo},
		{"card and RAM together", memNeed{Total: 150}, 110, 100, 50, fitSplit},
		{"one byte over both", memNeed{Total: 151}, 110, 100, 50, fitNo},
		{"the part for the RAM is not asked of the card", memNeed{Total: 120, RAMOnly: 20}, 110, 100, 20, fitVRAM},
		{"no RAM for that part", memNeed{Total: 120, RAMOnly: 20}, 110, 100, 19, fitNo},
		{"no card", memNeed{Total: 100}, 0, 0, 100, fitRAM},
		{"no card, one byte over", memNeed{Total: 101}, 0, 0, 100, fitNo},
		{"no card: that part counts as any other", memNeed{Total: 100, RAMOnly: 200}, 0, 0, 100, fitRAM},
	} {
		if got := fitWith(tc.need, tc.vram, tc.usableVRAM, tc.usableRAM); got != tc.want {
			t.Errorf("%s: %s, want %s", tc.name, got, tc.want)
		}
	}
}

// A card beside the integrated graphics maps the file; only a machine with nothing else reads the table into RAM.
func TestLookupTableOnMachinesWithACard(t *testing.T) {
	need := memNeed{Total: 10, RAMOnly: 2, OnDisk: 5}
	h := &Hello{OS: "linux", Arch: "amd64", VulkanAvailable: true, IntegratedGPUs: []GPUInfo{{Vendor: "intel"}}}
	if got := need.on(h); got != (memNeed{Total: 15, RAMOnly: 7}) {
		t.Errorf("integrated graphics alone: %+v", got)
	}
	h.GPUs = []GPUInfo{{Vendor: "amd", VRAMBytes: 8 << 30}}
	if got := need.on(h); got != need {
		t.Errorf("with a card: %+v", got)
	}
	small := memNeed{Total: 10, RAMOnly: 2}
	h.GPUs = nil
	if got := small.on(h); got != small {
		t.Errorf("a model without such a table: %+v", got)
	}
}

// Without a context the rule of thumb is used, also when the header is known; a header that says as much as the whole
// file is not believed.
func TestNeedWithoutAContext(t *testing.T) {
	const gb = int64(1) << 30
	s := &ModelShape{Arch: "llama", LookupBytes: 0, EmbedBytes: gb, WeightBytes: 8 * gb, FullBytesPerToken: 1024}
	if got, want := needOf("", 8*gb, 0, s), needOf("", 8*gb, 0, nil); got.Total != want.Total || got.RAMOnly != 0 {
		t.Errorf("no context: %+v, want %+v", got, want)
	}
	if got := needOf("", 8*gb, 4096, s); got.Total <= 8*gb || got.RAMOnly == 0 {
		t.Errorf("a known header: %+v", got)
	}
	whole := &ModelShape{Arch: "qwen4exp", LookupBytes: 3 * gb, WeightBytes: 3 * gb}
	if got := needOf("", 3*gb, 4096, whole); got.OnDisk != 0 || got.Total < 3*gb {
		t.Errorf("a file that is only a table: %+v", got)
	}
}

// Ranking goes by the weights that think: a vision part or a lookup table does not make a model better.
func TestWhatAModelIsRankedBy(t *testing.T) {
	for _, tc := range []struct {
		o    LoadOption
		want int64
	}{
		{LoadOption{Bytes: 100}, 100},
		{LoadOption{Bytes: 100, shape: &ModelShape{}}, 100},
		{LoadOption{Bytes: 100, shape: &ModelShape{WeightBytes: 80}}, 80},
		{LoadOption{Bytes: 100, shape: &ModelShape{WeightBytes: 80, LookupBytes: 30}}, 50},
		{LoadOption{Bytes: 100, shape: &ModelShape{WeightBytes: 300, LookupBytes: 30}}, 70},
		{LoadOption{Bytes: 100, shape: &ModelShape{WeightBytes: 80, LookupBytes: 80}}, 100},
	} {
		if got := tc.o.size(); got != tc.want {
			t.Errorf("%+v %+v: %d, want %d", tc.o.Bytes, tc.o.shape, got, tc.want)
		}
	}
}

// A load of a model with a draft model has time for both files, on the node and in the controller's wait.
func TestTimeForTheDraftModel(t *testing.T) {
	const gb = int64(1) << 30
	n := newTestPeerNode(t)
	for _, name := range []string{"big", "draft"} {
		p := filepath.Join(n.modelsDir(), name, "m.gguf")
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Truncate(60 * gb); err != nil { // no space is taken
			f.Close()
			t.Skip("no sparse files here: ", err)
		}
		f.Close()
	}
	one, both := n.loadLimitOf(ModelLoad{Name: "big"}), n.loadLimitOf(ModelLoad{Name: "big", Draft: "draft"})
	if one != loadLimit(60*gb, false) || both != loadLimit(120*gb, false) || both <= one {
		t.Errorf("%v for one, %v with a draft", one, both)
	}
	c := fuzzNodeController(t)
	c.models["a"] = &ModelRec{Name: "a", Files: []ModelFile{{Bytes: 60 * gb}, {Bytes: 30 * gb}}}
	c.models["b"] = &ModelRec{Name: "b", Files: []ModelFile{{Bytes: 60 * gb}}}
	ce := catalogNow()[0]
	c.models[ce.ID] = &ModelRec{Name: ce.ID} // still being downloaded: its files are not known yet
	if got := c.loadBytes("a", "b", ce.ID, "nobody"); got != 150*gb+ce.Bytes {
		t.Errorf("%d bytes", got)
	}
	if one, both := c.loadWait(ModelLoad{Name: "a"}), c.loadWait(ModelLoad{Name: "a", Draft: "b"}); both-one != 4*(loadLimit(150*gb, false)-loadLimit(90*gb, false)) {
		t.Errorf("the controller waits %v, and %v with a draft", one, both)
	}
	if got := c.chatLoadLimit("a"); got != chatLoadTimeout+loadLimit(90*gb, false)-readyLimit || got <= chatLoadTimeout {
		t.Errorf("a chat waits %v", got)
	}
}

// Whether a loading server works is read from what it computes and reads.
func TestLoadProgressCountsWork(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("reads /proc")
	}
	if v := loadProgress(1 << 30); v != 0 {
		t.Errorf("a process that is not there: %d", v)
	}
	sh := func(script string) int {
		cmd := exec.CommandContext(t.Context(), "sh", "-c", script)
		cmd.WaitDelay = time.Second
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { cmd.Process.Kill(); cmd.Wait() })
		return cmd.Process.Pid
	}
	// This process reads, not head or dd: newer ones move the data inside the kernel (splice), which counts for no process.
	zero, err := os.Open("/dev/zero")
	if err != nil {
		t.Fatal(err)
	}
	defer zero.Close()
	before := loadProgress(os.Getpid())
	if _, err := io.ReadFull(zero, make([]byte, 32<<20)); err != nil {
		t.Fatal(err)
	}
	if got := loadProgress(os.Getpid()) - before; got < loadStep {
		t.Errorf("reading 32 MB counts %d", got)
	}
	computes := sh("while :; do :; done") // moves next to nothing
	waitUntil(t, "computing to count", func() bool { return loadProgress(computes) >= 100 })
	still := sh("sleep 600")
	if v := loadProgress(still); v >= 100 {
		t.Errorf("a process that does nothing: %d", v)
	}
}

// The free memory of the card is read until it stands still, and not for ever.
func TestFreeMemoryAfterAModelEnded(t *testing.T) {
	const mb = uint64(1) << 20
	for name, tc := range map[string]struct {
		ended    time.Duration // before the first reading
		readings []uint64      // in MB; the last one stays; 0: cannot be read
		first    uint64
		free     uint64
		reads    int
		ok       bool
	}{
		"ended long ago":      {freeSettleRecent, []uint64{100, 9000}, 100, 100, 1, true},
		"cannot be read":      {0, []uint64{0}, 0, 0, 1, false},
		"free at once":        {0, []uint64{9000, 9500}, 9000, 9000, 1, true},
		"comes back in steps": {0, []uint64{100, 2000, 5000, 9100}, 100, 9100, 4, true},
		"another program's":   {0, []uint64{100, 100, 4000, 4000}, 100, 4000, 4, true}, // a pause at the start is not the end of it
		"stands still":        {0, []uint64{3000}, 3000, 3000, 4, true},                // the least time: three pauses
		"only noise":          {0, []uint64{3000, 3010, 3020, 3030, 9000}, 3000, 3030, 4, true},
		"grows without end":   {0, []uint64{100, 200, 300, 400, 500, 600, 700, 800, 900, 1000, 1100, 1200, 1300, 1400, 1500}, 100, 1300, 13, true},
		"unreadable later":    {0, []uint64{100, 2000, 0}, 100, 2000, 3, true},
	} {
		start := time.Now()
		now, reads := start.Add(tc.ended), 0
		read := func() (uint64, bool) {
			v := tc.readings[min(reads, len(tc.readings)-1)]
			reads++
			return v * mb, v > 0
		}
		first, free, ok := settleFree(read, 10000*mb, start, func() time.Time { return now }, func(d time.Duration) { now = now.Add(d) })
		if first != tc.first*mb || free != tc.free*mb || ok != tc.ok || reads != tc.reads {
			t.Errorf("%s: %d then %d MB, %v, after %d readings; want %d, %d, %v, %d", name, first/mb, free/mb, ok, reads, tc.first, tc.free, tc.ok, tc.reads)
		}
	}
}

// Clean up never offers a model that a node goes back to when a task ends, nor its draft model, neither on the
// controller nor on the node.
func TestCleanUpKeepsWhatATaskPutAside(t *testing.T) {
	var recs []*ModelRec
	names := []string{"plain", "before", "beforedraft", "borrowed"}
	for _, n := range names {
		recs = append(recs, &ModelRec{Name: n, Storage: "controller", Repo: "a/" + n})
	}
	c, u := oldCleanupRig(t, recs, names...)
	c.liveLocked("n").hb = nil // the node has only just come back
	c.nodes["n"].LoadPrefs = &ModelLoad{Name: "borrowed", Loan: &TaskLoan{Task: "t", Model: "borrowed", Prev: &ModelLoad{Name: "before", Draft: "beforedraft"}}}
	offered := func() string {
		places, _ := c.modelCleanupPreview(time.Now().Add(-30*24*time.Hour), u)
		var out []string
		for _, p := range places {
			for _, it := range p.Items {
				out = append(out, p.Name+":"+it.Name)
			}
		}
		slices.Sort(out)
		return strings.Join(out, " ")
	}
	name := displayName(c.nodes["n"])
	if got := offered(); got != "Controller:plain "+name+":plain" {
		t.Errorf("offered %s", got)
	}
	// Loaded somewhere by somebody else, and not what the node is set to load.
	c.liveLocked("n").hb = &Heartbeat{LoadedModel: "plain"}
	if got := offered(); got != "" {
		t.Errorf("a loaded model is offered: %s", got)
	}
	// A node that is away keeps its files, but its loan still holds the controller's copy.
	c.liveLocked("n").conn, c.liveLocked("n").hb = nil, nil
	if got := offered(); got != "Controller:plain" {
		t.Errorf("with the node away: %s", got)
	}
}
