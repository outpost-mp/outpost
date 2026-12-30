package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tests for the settings a node chooses by itself when it loads a model on a graphics card, that mutation testing
// (testing/mutate) showed were missing: each is tried once, kept only when it is faster, and never the reason that a
// model does not load. The card is a made-up /sys/class/drm (fakeDRM), so they run on Linux only.

// init makes the test binary a llama-server with timings, before TestMain can take it for the plain stand-in.
func init() {
	if filepath.Base(os.Args[0]) == "timed-llama-server" {
		runTimedLlamaServer(os.Args[1:])
	}
}

// runTimedLlamaServer answers the node's speed checks. $OUTPOST_FAKE_SPEEDS names a file with a line "tok/s word" for
// each option that decides the speed: the first whose word is on the command line counts, and "-" is always there.
func runTimedLlamaServer(args []string) {
	port := args[slices.Index(args, "--port")+1]
	speed := "0"
	b, _ := os.ReadFile(os.Getenv("OUTPOST_FAKE_SPEEDS"))
	for _, l := range strings.Split(string(b), "\n") {
		if tps, word, ok := strings.Cut(l, " "); ok && (word == "-" || slices.Contains(args, word)) {
			speed = tps
			break
		}
	}
	http.HandleFunc("/health", func(http.ResponseWriter, *http.Request) {})
	http.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer "+os.Getenv("LLAMA_API_KEY") {
			w.WriteHeader(401)
			return
		}
		body, _ := io.ReadAll(r.Body)
		if strings.Contains(string(body), personAsks) { // node_trials_linux_test.go: an answer that takes a while
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"hel\"}}]}\n\n")
			w.(http.Flusher).Flush()
			time.Sleep(time.Second)
			fmt.Fprint(w, "data: {\"choices\":[{\"delta\":{\"content\":\"lo\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
			return
		}
		// The file "hold" beside the speeds names an option: a server that has it says in "held" that it is being timed,
		// and does not answer while the file is there.
		dir := filepath.Dir(os.Getenv("OUTPOST_FAKE_SPEEDS"))
		for {
			b, err := os.ReadFile(filepath.Join(dir, "hold"))
			if err != nil || !slices.Contains(args, string(b)) || r.Context().Err() != nil {
				break
			}
			_ = os.WriteFile(filepath.Join(dir, "held"), nil, 0o644)
			time.Sleep(10 * time.Millisecond)
		}
		if speed == "0" {
			w.WriteHeader(500)
			return
		}
		fmt.Fprintf(w, `{"timings":{"predicted_n":64,"predicted_per_second":%s}}`, speed)
	})
	err := http.ListenAndServe("127.0.0.1:"+port, nil)
	// Another program took the port since the node chose it: said in llama-server's words, so that the node takes another.
	fmt.Fprintf(os.Stderr, "couldn't bind HTTP server socket, hostname: 127.0.0.1, port: %s (%v)\n", port, err)
	if f, err := os.OpenFile(filepath.Join(filepath.Dir(os.Getenv("OUTPOST_FAKE_SPEEDS")), "started"), os.O_APPEND|os.O_WRONLY, 0o644); err == nil {
		fmt.Fprintln(f, startTaken)
		f.Close()
	}
	os.Exit(1)
}

const (
	fakeCardBytes = 1536 << 20 // graphics memory of the made-up card
	expertN       = 2          // layers of the made-up model
)

// newCardNode is a startNode with graphics cards of fakeCardBytes bytes each, whose llama-server knows the options in help.
func newCardNode(t *testing.T, cards int, variant string, help ...string) *startNode {
	t.Helper()
	var list []map[string]string
	for range cards {
		list = append(list, map[string]string{"vendor": "0x1002", "mem_info_vram_total": strconv.Itoa(fakeCardBytes)})
	}
	fakeDRM(t, list)
	s := newStartNode(t)
	s.write("help", strings.Join(append([]string{"--help"}, help...), "\n")+"\n")
	s.write("speeds", "")
	s.write("devices", "")
	t.Setenv("OUTPOST_FAKE_SPEEDS", filepath.Join(s.dir, "speeds"))
	if err := os.Symlink(os.Args[0], filepath.Join(s.dir, "real", "timed-llama-server")); err != nil {
		t.Fatal(err)
	}
	s.script("llama-server", `
case "$*" in
*--help*) cat "$d/help"; exit 0;;
*--list-devices*) cat "$d/devices"; exit 0;;
*--version*) exit 0;;
esac
echo "$*" >> "$d/started"
while read -r word; do
  case " $* " in *" $word "*) echo "error: cannot use $word" >&2; exit 1;; esac
done < "$d/refuse"
exec "$d/real/timed-llama-server" "$@"`)
	s.rt.Variant = variant
	b, _ := json.Marshal(s.rt)
	if err := os.WriteFile(filepath.Join(s.llamaDir(), "current.json"), b, 0o644); err != nil {
		t.Fatal(err)
	}
	if n := len(detectHardware().GPUs); n != cards {
		t.Fatalf("the node sees %d cards, want %d", n, cards)
	}
	// What the check of the card itself said (node_gpucheck.go) is not the matter here.
	s.gpuCheck(GPUCheck{GPUTPS: 50, CPUTPS: 5})
	return s
}

func (s *startNode) gpuCheck(c GPUCheck) {
	c.Key, c.At = gpuCheckKey(s.rt, detectHardware().checkGPUs()), time.Now()
	b, _ := json.Marshal(c)
	if err := os.WriteFile(s.gpuCheckFile(), b, 0o644); err != nil {
		panic(err)
	}
}

// expertModel stores a mixture-of-experts model of 2 GB (its header says so; the file holds nothing else).
func (s *startNode) expertModel(t *testing.T, name string) {
	t.Helper()
	tensors := map[string]uint64{"output.weight": 256 * 1000}
	for i := range expertN {
		tensors[fmt.Sprintf("blk.%d.ffn_up_exps.weight", i)] = (1 << 30) / 144 * 256
	}
	s.model(name, name+".gguf")
	if err := os.WriteFile(filepath.Join(s.modelsDir(), name, name+".gguf"), ggufPart(true, tensors), 0o644); err != nil {
		t.Fatal(err)
	}
	s.manifest(name, ModelFile{Path: name + ".gguf", Bytes: 2 << 30})
}

// loads runs a load and returns its command lines, without what every load has.
func (s *startNode) loads(t *testing.T, ml ModelLoad) []string {
	t.Helper()
	s.started()
	if !s.llama.load2(ml) {
		t.Error("the load says that it was replaced")
	}
	if name, ready, _, e := s.llama.status(); name != ml.Name || !ready || e != "" {
		t.Fatalf("not loaded: %q ready=%v %q", name, ready, e)
	}
	var out []string
	for _, l := range s.started() {
		_, l, _ = strings.Cut(l, " -a "+ml.Name)
		if n := vmThreads(); n > 0 {
			l = strings.Replace(l, " -t "+strconv.Itoa(n), "", 1)
		}
		out = append(out, strings.TrimSpace(strings.TrimSuffix(l, " --jinja")))
	}
	return out
}

// load2 is load with its answer.
func (l *llamaMgr) load2(ml ModelLoad) bool { return l.loadAt(ml, l.beginLoad(ml.Name)) }

func wantLines(t *testing.T, what string, got []string, want ...string) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Errorf("%s:\n got %q\nwant %q", what, got, want)
	}
}

// A model with experts that does not fit the card is tried in each way this llama.cpp knows, once, and then always
// loaded in the fastest one.
func TestExpertsGoWhereTheyAreFastest(t *testing.T) {
	const vulkan = "ubuntu-vulkan-x64-vulkan"
	s := newCardNode(t, 1, vulkan)
	s.expertModel(t, "m")
	ml := ModelLoad{Name: "m", Ctx: 512}
	s.write("speeds", "10 --cpu-moe\n10 --n-cpu-moe\n30 -\n")
	first := s.loads(t, ml)
	if len(first) != 4 {
		t.Fatalf("want the split, llama.cpp's own way, the split again and the winner, got %q", first)
	}
	split, own := first[0], first[1]
	if !strings.Contains(split, "cpu-moe") || strings.Contains(own, "cpu-moe") {
		t.Fatalf("starts: %q", first)
	}
	wantLines(t, "first load", first, split, own, split, own)
	if s.llama.opts.CPUMoe != "" {
		t.Errorf("runs with %+v", s.llama.opts)
	}
	wantLines(t, "next load", s.loads(t, ml), own)

	// A build that can size a cache for experts on the card: one more way to try, and nothing is lost while a
	// request waits for the model.
	s.write("help", "--help\n"+moeCacheFitFlag+"\n")
	s.moeMu.Lock()
	clear(s.moeHelp)
	s.moeMu.Unlock()
	s.llama.stop()
	s.started()
	if !s.llama.loadWith(ml, s.llama.beginLoad("m"), true) {
		t.Error("replaced")
	}
	if l := s.started(); len(l) != 1 || strings.Contains(l[0], "cpu-moe") {
		t.Errorf("while a request waits: %q", l)
	}
	s.write("speeds", "50 "+moeCacheFitFlag+"\n10 --cpu-moe\n10 --n-cpu-moe\n30 -\n")
	again := s.loads(t, ml)
	if last := again[len(again)-1]; !strings.Contains(last, "--cpu-moe "+moeCacheFitFlag) {
		t.Errorf("the fastest way is not the one that runs: %q", again)
	}
	if l := s.loads(t, ml); len(l) != 1 || !strings.Contains(l[0], moeCacheFitFlag) {
		t.Errorf("the load after that: %q", l)
	}

	// The same model with the experts where the person wants them is not timed at all.
	ml.CPUMoe = moeOff
	if l := s.loads(t, ml); len(l) != 1 || strings.Contains(l[0], "cpu-moe") {
		t.Errorf("the person's own choice: %q", l)
	}
}

// Weights read into RAM and bigger batches make long prompts faster, and a build or card that cannot do it still loads
// the model: first without the batches, then without either, last without anything the node chose.
func TestLoadModeIsGivenUpInSteps(t *testing.T) {
	if kvMemAvailable() < 8<<30 {
		t.Skip("needs 8 GB of free memory: the node counts it")
	}
	s := newCardNode(t, 1, "ubuntu-x64-vulkan", loadModeFlag)
	s.expertModel(t, "m")
	const none, batch = " -lm none", " -b 2048 -ub 2048"
	ml := ModelLoad{Name: "m", Ctx: 512}
	s.write("speeds", "10 -\n") // no timing says that anything is faster
	s.loads(t, ml)              // the check of the split
	good := s.loads(t, ml)
	if len(good) != 1 || !strings.HasSuffix(good[0], none+batch) || !strings.Contains(good[0], "cpu-moe") {
		t.Fatalf("with everything: %q", good)
	}
	split := strings.TrimSuffix(good[0], none+batch)
	s.refuse("-ub")
	wantLines(t, "no room for the batches", s.loads(t, ml), good[0], split+none)
	s.refuse("-lm")
	wantLines(t, "a build without the load mode", s.loads(t, ml), good[0], split+none, split)
	s.refuse("--cpu-moe", "--n-cpu-moe")
	wantLines(t, "a build without the split", s.loads(t, ml), good[0], split+none, split, "-c 512 -np 1")
	s.refuse()

	ml.ExtraArgs = []string{"-ub", "512"}
	wantLines(t, "the person's own batch", s.loads(t, ml), split+none+" --jinja -ub 512")
}

// Drafting (guessing the next words) is timed on the first load, kept when it is faster, and dropped by itself on a build
// where the model does not start with it.
func TestDraftingIsKeptOnlyWhenFaster(t *testing.T) {
	s := newCardNode(t, 0, "ubuntu-x64", "--spec-type none|"+specTypeNgram)
	s.model("m", "m.gguf")
	s.model("slow", "slow.gguf")
	ml := ModelLoad{Name: "m", Ctx: 512, GPULayers: "0"}
	const plain, draft = "-c 512 -np 1 -ngl 0", "-c 512 -np 1 --spec-type " + specTypeNgram + " -ngl 0"

	s.write("speeds", "0 -\n")
	wantLines(t, "a server that gives no timing", s.loads(t, ml), plain)
	s.write("speeds", "30 "+specTypeNgram+"\n10 -\n")
	wantLines(t, "first load", s.loads(t, ml), plain, draft)
	wantLines(t, "next load", s.loads(t, ml), draft)
	s.write("speeds", "10 -\n")
	wantLines(t, "a model that it does not help", s.loads(t, ModelLoad{Name: "slow", Ctx: 512, GPULayers: "0"}), plain, draft, plain)
	wantLines(t, "its next load", s.loads(t, ModelLoad{Name: "slow", Ctx: 512, GPULayers: "0"}), plain)

	s.refuse(specTypeNgram)
	wantLines(t, "it does not start any more", s.loads(t, ml), draft, plain)
	wantLines(t, "and is left out from then on", s.loads(t, ml), plain)
	for _, v := range s.loadSpecVerdicts() {
		if v.Model == "m" && (v.Keep || v.Note != specNoStart || v.Build != s.rt.Build || v.Type != specTypeNgram) {
			t.Errorf("written down: %+v", v)
		}
	}
}

// A request that waits for its model is not held up by a check: the next ordinary load does it.
func TestNoSpeedCheckWhileSomeoneWaits(t *testing.T) {
	s := newCardNode(t, 0, "ubuntu-x64", "--spec-type none|"+specTypeNgram)
	s.model("m", "m.gguf")
	s.write("speeds", "30 "+specTypeNgram+"\n10 -\n")
	ml := ModelLoad{Name: "m", GPULayers: "0"}
	if !s.llama.loadWith(ml, s.llama.beginLoad("m"), true) {
		t.Fatal("replaced")
	}
	if l := s.started(); len(l) != 1 || strings.Contains(l[0], specTypeNgram) {
		t.Errorf("starts: %q", l)
	}
	if l := s.loads(t, ml); len(l) != 2 {
		t.Errorf("the next load did not check: %q", l)
	}
}

// What the check of the card said decides whether a model runs there, but never against a number of layers that the
// person chose.
func TestSlowCardIsNotUsed(t *testing.T) {
	s := newCardNode(t, 1, "ubuntu-x64-vulkan")
	s.model("m", "m.gguf")
	for _, tc := range []struct {
		name   string
		check  GPUCheck
		layers string
		want   string
	}{
		{"fast card", GPUCheck{GPUTPS: 50, CPUTPS: 5}, "", "-np 1"},
		{"slow card", GPUCheck{GPUTPS: 2, CPUTPS: 5, Slower: true}, "", "-np 1 -ngl 0"},
		{"slow card, automatic", GPUCheck{GPUTPS: 2, CPUTPS: 5, Slower: true}, "auto", "-np 1 -ngl 0"},
		{"slow card, the person's own number", GPUCheck{GPUTPS: 2, CPUTPS: 5, Slower: true}, "7", "-np 1 -ngl 7"},
		{"a card that was not measured", GPUCheck{Skipped: gpuCheckNoModel}, "", "-np 1"},
	} {
		s.gpuCheck(tc.check)
		wantLines(t, tc.name, s.loads(t, ModelLoad{Name: "m", GPULayers: tc.layers}), tc.want)
	}
}

// Two cards that compute each layer together: only where there are two, and a server that cannot do it loads the model by
// layers, with the cache the person had asked for.
func TestTensorSplitIsNeverInTheWay(t *testing.T) {
	s := newCardNode(t, 2, "ubuntu-x64-vulkan")
	s.model("m", "m.gguf")
	ml := ModelLoad{Name: "m", SplitMode: "tensor"}
	wantLines(t, "two cards", s.loads(t, ml), "-np 1 -fa on -sm tensor")
	s.refuse("tensor")
	wantLines(t, "a build that cannot", s.loads(t, ml), "-np 1 -fa on -sm tensor", "-np 1")
	ml.FlashAttn = "auto"
	wantLines(t, "with the person's own attention setting", s.loads(t, ml), "-np 1 -fa on -sm tensor", "-np 1 -fa auto")
	s.refuse()
	ml.FlashAttn, ml.CacheType = "", "q8_0"
	wantLines(t, "a compressed cache", s.loads(t, ml), "-np 1 -ctk q8_0 -ctv q8_0")
	s.llama.stop()

	one := newCardNode(t, 1, "ubuntu-x64-vulkan")
	one.model("m", "m.gguf")
	wantLines(t, "one card", one.loads(t, ModelLoad{Name: "m", SplitMode: "tensor"}), "-np 1")
}

// The 8-bit float cache aborts llama-server on Vulkan: the model gets the other 8-bit cache, and the person hears it.
func TestFloatCacheIsReplacedAndSaid(t *testing.T) {
	s := newCardNode(t, 1, "ubuntu-x64-vulkan", cacheF8)
	s.model("m", "m.gguf")
	sent := recordNodeSends(t, s.Node)
	details := func() (out []string) {
		for _, e := range sent() {
			var st OpStatus
			if e.Type == "node.op_status" && json.Unmarshal(e.Body, &st) == nil && st.State == "ready" {
				out = append(out, st.Detail)
			}
		}
		return out
	}
	wantLines(t, "Vulkan", s.loads(t, ModelLoad{Name: "m", CacheType: cacheF8}), "-np 1 -ctk q8_0 -ctv q8_0")
	waitUntil(t, "the report", func() bool { return len(details()) == 1 })
	if d := details()[0]; !strings.Contains(d, "8-bit float cache") {
		t.Errorf("said: %q", d)
	}
	wantLines(t, "a cache it has", s.loads(t, ModelLoad{Name: "m", CacheType: "q8_0"}), "-np 1 -ctk q8_0 -ctv q8_0")
	waitUntil(t, "the report", func() bool { return len(details()) == 2 })
	if d := details()[1]; d != "" {
		t.Errorf("said: %q", d)
	}
}

// Only the node decides what it has to try for itself: these fields of a message are not taken over.
func TestNodesOwnSettingsAreNotTakenFromTheMessage(t *testing.T) {
	s := newCardNode(t, 1, "ubuntu-x64-vulkan")
	s.model("m", "m.gguf")
	ml := ModelLoad{Name: "m", CPUMoe: "all", MoECacheMiB: 512, SpecType: specTypeNgram, LoadNone: true, BigBatch: true}
	wantLines(t, "a cache size", s.loads(t, ml), "-np 1 --cpu-moe")
	ml.MoECacheMiB, ml.MoECacheFit = 0, true
	wantLines(t, "a cache that sizes itself", s.loads(t, ml), "-np 1 --cpu-moe")
	s.refuse("--cpu-moe")
	s.started()
	if !s.llama.load2(ml) {
		t.Error("replaced")
	}
	if l := s.started(); len(l) != 1 || !strings.Contains(s.lastErr(), "cannot use --cpu-moe") {
		t.Errorf("the person's own placement must fail as it is: %q, %q", l, s.lastErr())
	}
}

// A newer request can come at any moment of a load that tries several things. The load stops there and then: it reports
// nothing as its own, leaves no server behind and starts nothing more.
func TestNewerRequestEndsALoadAtAnyTry(t *testing.T) {
	const draft = "--spec-type none|" + specTypeNgram
	experts := ModelLoad{Name: "experts", Ctx: 512}
	for _, tc := range []struct {
		name   string
		cards  int
		help   string
		ml     ModelLoad
		speeds string
		refuse []string
		at     string // the point of the load where the other request comes
		starts int    // how many servers this load starts when nobody comes
	}{
		{"where the experts go", 1, loadModeFlag, experts, "10 --cpu-moe\n10 --n-cpu-moe\n30 -\n", nil, "start:spawned", 4},
		{"where the experts go, ready", 1, loadModeFlag, experts, "10 --cpu-moe\n10 --n-cpu-moe\n30 -\n", nil, "ready:answered", 4},
		{"drafting", 1, draft, ModelLoad{Name: "m"}, "10 -\n", nil, "start:spawned", 3},
		{"drafting, ready", 1, draft, ModelLoad{Name: "m"}, "10 -\n", nil, "ready:answered", 3},
		{"giving up settings", 2, "", ModelLoad{Name: "m", SplitMode: "tensor"}, "", []string{"tensor"}, "start:spawned", 2},
	} {
		s := newCardNode(t, tc.cards, "ubuntu-x64-vulkan", tc.help)
		s.expertModel(t, "experts")
		s.model("m", "m.gguf")
		sent := recordNodeSends(t, s.Node)
		s.write("speeds", tc.speeds)
		s.refuse(tc.refuse...)
		for k := 1; k <= tc.starts; k++ {
			s.clearMoeVerdicts()
			s.clearSpecVerdicts()
			seen := 0
			s.llama.pause = func(p string) {
				if p == tc.at {
					if seen++; seen == k {
						s.llama.stopIf(s.llama.begin())
					}
				}
			}
			before := len(statusesOf(sent(), "model.load"))
			if s.llama.load2(tc.ml) {
				t.Errorf("%s, try %d: the load says that it was not replaced", tc.name, k)
			}
			s.llama.pause = nil
			if seen != k {
				t.Errorf("%s, try %d: it went on to try %d", tc.name, k, seen)
			}
			if name, _, _, e := s.llama.status(); name != "" || e != "" {
				t.Errorf("%s, try %d: left %q and the error %q", tc.name, k, name, e)
			}
			s.opStatus("marker", fmt.Sprint(tc.name, k), "sent", 0, 0, "")
			waitUntil(t, "the marker", func() bool { return lastTarget(sent(), "marker") == fmt.Sprint(tc.name, k) })
			for _, st := range statusesOf(sent(), "model.load")[before:] {
				if st == "ready" || strings.HasPrefix(st, "failed") {
					t.Errorf("%s, try %d: reported %q", tc.name, k, st)
				}
			}
		}
	}
}
