package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Tests for a model server from its start to its end that mutation testing (testing/mutate) showed were missing: a
// load that is refused or replaced at any step, what the node lets go of when the server ends, the words a person gets
// when it does not come back, and copies from the controller over a slow or broken link.

// A load that is refused still counts as this request's own result: called "replaced", the controller would keep quiet
// about it and the person would never hear the reason.
func TestRefusedLoadIsNotCalledReplaced(t *testing.T) {
	wasPatience := answerPatience
	t.Cleanup(func() { answerPatience = wasPatience })
	answerPatience = 0 // the model stays busy here, so waiting for it to finish only takes time
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.model("empty", "only-mmproj.gguf")
	s.model("bad", "bad.gguf")
	os.WriteFile(filepath.Join(s.modelsDir(), "bad", "bad.gguf"), []byte("cut"), 0o644)
	refused := func(what string, ml ModelLoad, want string) {
		t.Helper()
		if !s.llama.loadAt(ml, s.llama.beginLoad(ml.Name)) {
			t.Errorf("%s: called replaced", what)
		}
		if e := s.lastErr(); !strings.Contains(e, want) {
			t.Errorf("%s: %q, want %q", what, e, want)
		}
		s.llama.stop()
	}
	refused("model not here", ModelLoad{Name: "gone"}, "not on this node")
	refused("no model file", ModelLoad{Name: "empty"}, "no model file")
	refused("damaged file", ModelLoad{Name: "bad"}, "integrity check")
	refused("draft model not here", ModelLoad{Name: "m", Draft: "gone"}, "draft model gone")
	refused("argument that is not allowed", ModelLoad{Name: "m", ExtraArgs: []string{"--log-file", "/tmp/x"}}, "--log-file")
	s.llama.mu.Lock()
	s.llama.busy = 1
	s.llama.mu.Unlock()
	refused("answering", ModelLoad{Name: "m"}, "answering")
	s.llama.mu.Lock()
	s.llama.busy = 0
	s.llama.mu.Unlock()
	s.tune.mu.Lock()
	s.tune.cancel = func() {}
	s.tune.mu.Unlock()
	refused("tuning", ModelLoad{Name: "m"}, "being tuned")
	s.tune.mu.Lock()
	s.tune.cancel = nil
	s.tune.mu.Unlock()
	os.Remove(filepath.Join(s.llamaDir(), "current.json"))
	refused("no llama.cpp", ModelLoad{Name: "m"}, "not installed")
	if l := s.started(); l[0] != "" {
		t.Errorf("started anyway: %q", l)
	}
	s.llama.mu.Lock()
	defer s.llama.mu.Unlock()
	if s.llama.loading != 0 {
		t.Errorf("%d loads still count as under way", s.llama.loading)
	}
}

// A load counts as under way until it is over: other work that needs the model server to stay away waits for that.
func TestLoadCountsAsUnderWay(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	during := -1
	s.llama.pause = once("load:checked", func() {
		s.llama.mu.Lock()
		during = s.llama.loading
		s.llama.mu.Unlock()
	})
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	s.llama.mu.Lock()
	defer s.llama.mu.Unlock()
	if during != 1 || s.llama.loading != 0 {
		t.Errorf("%d during the load and %d after it", during, s.llama.loading)
	}
}

// A model whose file went bad since it was last checked, and a damaged llama.cpp: the person is told that, instead of
// llama.cpp's own words, which say nothing about it.
func TestFailedStartNamesTheDamage(t *testing.T) {
	old := buildChecked.Load()
	t.Cleanup(func() { buildChecked.Store(old) })
	buildChecked.Store(time.Now().Unix()) // the build is not looked at first
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if e := s.lastErr(); e != "" {
		t.Fatal(e)
	}
	file := filepath.Join(s.modelsDir(), "m", "m.gguf")
	st, _ := os.Stat(file)
	os.WriteFile(file, []byte("DATA"), 0o644) // same size, and the same time: only its hash tells
	os.Chtimes(file, st.ModTime(), st.ModTime())
	stamps := s.readStamps()
	m := stamps["m"]
	m.At = time.Now().Add(-2 * time.Hour).Unix() // not checked a moment ago
	stamps["m"] = m
	b, _ := json.Marshal(stamps)
	if err := os.WriteFile(s.stampPath(), b, 0o644); err != nil {
		t.Fatal(err)
	}
	s.refuse("-m")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if e := s.lastErr(); !strings.Contains(e, "file on this node is damaged") {
		t.Errorf("a damaged model: %q", e)
	}

	s.model("fine", "fine.gguf")
	dir := filepath.Join(s.llamaDir(), s.rt.Build+"-"+s.rt.Variant)
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "lib.so"), []byte("good"), 0o644)
	noteBuildSums(dir)
	buildChecked.Store(0)
	s.llama.load(ModelLoad{Name: "fine", GPULayers: "0"})
	if e := s.lastErr(); !strings.Contains(e, "cannot use -m") {
		t.Errorf("nothing is damaged: %q", e)
	}
	os.WriteFile(filepath.Join(dir, "lib.so"), []byte("BAD!"), 0o644)
	buildChecked.Store(0)
	if !s.llama.loadAt(ModelLoad{Name: "fine", GPULayers: "0"}, s.llama.beginLoad("fine")) {
		t.Error("called replaced")
	}
	if e := s.lastErr(); !strings.Contains(e, "llama.cpp b200 on this node is damaged") {
		t.Errorf("a damaged llama.cpp: %q", e)
	}
	if s.currentRuntime() != nil {
		t.Error("the damaged build still counts as installed")
	}
}

// openRAMFiles counts this process's open files for chat caches.
func openRAMFiles(t *testing.T) (n int) {
	t.Helper()
	ents, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		t.Skip("no /proc here")
	}
	for _, e := range ents {
		if to, _ := os.Readlink("/proc/self/fd/" + e.Name()); strings.Contains(to, "outpost-kv") {
			n++
		}
	}
	return n
}

// The chats' caches are files in RAM. However a server ends, and also when it never ran, they must be let go of: they are
// people's text, and gigabytes of memory.
func TestChatCacheFilesDoNotOutliveTheServer(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("chat caches exist on Linux only")
	}
	s := newStartNode(t)
	s.write("help", "--help --slot-save-path\n")
	s.script("llama-server", `
case "$*" in *--help*) cat "$d/help"; exit 0;; *--version*) exit 0;; esac
echo "$*" >> "$d/started"
while read -r word; do
  case " $* " in *" $word "*) echo "error: cannot use $word" >&2; exit 1;; esac
done < "$d/refuse"
exec "$d/real/llama-server" "$@"`)
	s.model("m", "m.gguf")
	ml := ModelLoad{Name: "m", GPULayers: "0", Parallel: 2}
	load := func() {
		t.Helper()
		s.llama.load(ml)
		if e := s.lastErr(); e != "" {
			t.Fatal(e)
		}
	}
	want := func(what string, n int) {
		t.Helper()
		waitUntil(t, what+": "+strconv.Itoa(n)+" open files", func() bool { return openRAMFiles(t) == n })
	}
	want("before", 0)
	load()
	if l := s.started(); !strings.Contains(l[0], "--slot-save-path "+kvSlotDir+" ") {
		t.Fatalf("no slot folder: %q", l)
	}
	want("running", 2)
	s.llama.stop()
	want("stopped", 0)

	load()
	s.llama.mu.Lock()
	first := s.llama.srv
	s.llama.mu.Unlock()
	s.llama.pause = nil
	_ = first.cmd.Process.Kill()
	want("ended by itself", 0)
	want("started again", 2)
	load() // in place of the one that runs
	want("loaded again", 2)

	s.refuse("-m")
	s.llama.load(ml)
	want("a load that failed", 0)
	s.refuse()

	s.llama.pause = once("start:spawned", func() { s.llama.stop() })
	if s.llama.loadAt(ml, s.llama.beginLoad("m")) {
		t.Error("replaced as it started, and it does not say so")
	}
	want("replaced as it started", 0)

	epoch, _ := s.llama.stopIf(s.llama.begin())
	gone := *s.rt
	gone.ServerPath = filepath.Join(s.dir, "nowhere", "llama-server")
	s.moeMu.Lock()
	s.moeHelp[gone.ServerPath+"\x00--slot-save-path"] = true
	s.moeMu.Unlock()
	if err := s.llama.start(&gone, ml, "/m.gguf", 0, epoch); err == nil {
		t.Error("a program that is not there was started")
	}
	want("a program that is not there", 0)
}

// After a model server ended, the free graphics memory is read only once it has settled: that needs the moment of the end,
// whoever ended it.
func TestEndOfAServerIsNotedForTheCard(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	s.gpuStop.Store(nil)
	s.llama.stop()
	if s.gpuStop.Load() == nil {
		t.Error("a stop is not noted")
	}
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	s.gpuStop.Store(nil)
	s.killServer()
	waitUntil(t, "the end is noted", func() bool { return s.gpuStop.Load() != nil })
}

// What the node counts as a crash, in the words the person reads in the node's history.
func TestCrashIsNotedWithItsReason(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	crash := func() (int, string) {
		s.mu.Lock()
		defer s.mu.Unlock()
		return s.crashes, s.lastCrash
	}
	up := func() bool { _, ready, _, _ := s.llama.status(); return ready }
	s.killServer()
	waitUntil(t, "it counts", func() bool { n, _ := crash(); return n == 1 })
	if n, why := crash(); n != 1 || !strings.HasPrefix(why, "m: llama-server exited") {
		t.Errorf("ended by itself: %d, %q", n, why)
	}
	waitUntil(t, "the server is back", up)
	s.llama.killHung()
	waitUntil(t, "it counts", func() bool { n, _ := crash(); return n == 2 })
	if _, why := crash(); !strings.HasPrefix(why, "m: llama-server stopped answering") {
		t.Errorf("hung: %q", why)
	}
	waitUntil(t, "the server is back", up)
	s.llama.stop()
	s.refuse("-m")
	s.llama.load(ModelLoad{Name: "m", GPULayers: "0"})
	if n, why := crash(); n != 2 {
		t.Errorf("a load that failed counts as a crash: %q", why)
	}
}

// The Metal build for Intel Macs that keeps failing is not asked for again: the node says so, and the next load brings the
// build for the processor. Any other build is left as it is.
func TestMetalBuildThatFailsIsGivenUp(t *testing.T) {
	for variant, want := range map[string]bool{"macos-x64-compat-metal": true, "macos-x64": false} {
		s := newStartNode(t)
		s.refuse("-m")
		s.rt.Variant = variant
		sent := recordNodeSends(t, s.Node)
		epoch, _ := s.llama.stopIf(s.llama.begin())
		if err := s.llama.start(s.rt, ModelLoad{Name: "m"}, "/m.gguf", 3, epoch); err != nil {
			t.Fatal(err)
		}
		var said []string
		waitUntil(t, "the report", func() bool { said = statusesOf(sent(), "model.load"); return len(said) == 1 })
		s.mu.Lock()
		failed := s.metalFailed != ""
		s.mu.Unlock()
		if failed != want || strings.Contains(said[0], "Metal build") != want || strings.Contains(s.lastErr(), "Metal build") != want {
			t.Errorf("%s: given up %v, said %q and %q", variant, failed, said, s.lastErr())
		}
	}
}

// A server that could not be started again is reported by whoever is left to do it, once.
func TestWhoReportsAServerThatDidNotComeBack(t *testing.T) {
	s := newStartNode(t)
	sent := recordNodeSends(t, s.Node)
	l := s.llama
	for _, tc := range []struct {
		name    string
		before  func(l *llamaMgr)
		err     error
		reports bool
		keeps   bool // the error is the node's to show
	}{
		{"nobody else", func(*llamaMgr) {}, errors.New("no port"), true, true},
		{"its load is still under way", func(l *llamaMgr) { l.telling = l.epoch }, errors.New("no port"), false, true},
		{"a newer request came", func(l *llamaMgr) { l.seq++ }, errors.New("no port"), false, true},
		{"it was replaced", func(*llamaMgr) {}, errSuperseded, false, true},
		{"another server runs", func(l *llamaMgr) { l.gen++ }, errors.New("no port"), false, false},
	} {
		l.stop()
		l.mu.Lock()
		gen, epoch, seq := l.gen, l.epoch, l.seq
		l.telling, l.lastErr, l.againErr, l.again = 0, "", nil, true
		tc.before(l)
		l.mu.Unlock()
		had := len(statusesOf(sent(), "model.load"))
		l.notStarted("m", gen, epoch, seq, tc.err)
		s.opStatus("marker", tc.name, "sent", 0, 0, "") // what notStarted sent came before this
		waitUntil(t, "the marker", func() bool { return strings.Contains(lastTarget(sent(), "marker"), tc.name) })
		if n := len(statusesOf(sent(), "model.load")) - had; (n == 1) != tc.reports || n > 1 {
			t.Errorf("%s: %d reports", tc.name, n)
		}
		l.mu.Lock()
		if kept := l.lastErr == tc.err.Error() && l.againErr == tc.err && !l.again; kept != tc.keeps {
			t.Errorf("%s: %q, %v, again %v", tc.name, l.lastErr, l.againErr, l.again)
		}
		l.mu.Unlock()
	}
}

func lastTarget(sent []Envelope, op string) (target string) {
	for _, e := range sent {
		var st OpStatus
		if e.Type == "node.op_status" && json.Unmarshal(e.Body, &st) == nil && st.Op == op {
			target = st.Target
		}
	}
	return target
}

// Which request has the last word on the model server.
func TestTicketsOfTheModelServer(t *testing.T) {
	n := testNode(t)
	l := newLlamaMgr(n)
	first := l.beginLoad("a")
	if _, err := l.makeWay(first); err != nil {
		t.Fatal(err)
	}
	if !l.actedSince(first) || !l.actedSince(first-1) || l.actedSince(first+1) {
		t.Error("a request with this ticket, or a newer one, has acted")
	}
	if _, err := l.makeWay(first); !errors.Is(err, errLoadReplaced) {
		t.Errorf("the same request a second time: %v", err)
	}
	l.busy = 1
	if _, err := l.makeWay(l.begin()); !errors.Is(err, errAnswering) {
		t.Errorf("while an answer is written: %v", err)
	}
	l.busy = 0
	late := l.beginLoad("b")
	l.arrived(first, "a") // an older one that was held up
	if !l.newestLoadIs("b") || l.newestLoadIs("a") {
		t.Errorf("the newest request is %q", l.newest)
	}
	if _, err := l.makeWay(late); err != nil {
		t.Fatal(err)
	}
	l.srv, l.model = fakeChild(), "b"
	for _, tc := range []struct {
		name   string
		ticket int
		want   bool
	}{{"b", late, true}, {"a", late, false}, {"b", first, false}} {
		if l.tookEffect(tc.name, tc.ticket) != tc.want {
			t.Errorf("tookEffect(%q, %d) is not %v", tc.name, tc.ticket, tc.want)
		}
	}
	l.srv = nil
	if l.tookEffect("b", late) {
		t.Error("a server that is gone took effect")
	}
	end := l.beginCheck()
	if l.checking != 1 {
		t.Errorf("%d checks under way", l.checking)
	}
	if end(); l.checking != 0 {
		t.Errorf("%d checks under way after the last", l.checking)
	}
}

// The draft model is in use as long as the model it drafts for: loaded, or unloaded only because nobody asked.
func TestDraftModelInUse(t *testing.T) {
	for _, tc := range []struct {
		name string
		l    *llamaMgr
		want string
	}{
		{"nothing", &llamaMgr{opts: ModelLoad{Name: "old", Draft: "d"}}, ""},
		{"running", &llamaMgr{srv: fakeChild(), opts: ModelLoad{Name: "m", Draft: "d"}}, "d"},
		{"idle, one the node chose", &llamaMgr{cold: &ModelLoad{Name: "m"}, opts: ModelLoad{Name: "m", Draft: "d"}}, "d"},
		{"idle, after another model", &llamaMgr{cold: &ModelLoad{Name: "m", Draft: "own"}, opts: ModelLoad{Name: "other", Draft: "d"}}, "own"},
	} {
		if got := tc.l.draftModel(); got != tc.want {
			t.Errorf("%s: %q, want %q", tc.name, got, tc.want)
		}
	}
}

// Arguments the person gave win over Outpost's own, however they are written.
func TestOwnArgumentsAreSeen(t *testing.T) {
	for name, tc := range map[string]struct {
		has  func([]string) bool
		args []string
	}{
		"draft model":  {hasDraftArg, []string{"-md", "--model-draft", "--model-draft=x", "--spec-type"}},
		"experts":      {hasMoeArg, []string{"--cpu-moe", "-cmoe", "--n-cpu-moe", "-ncmoe", "--n-cpu-moe=3"}},
		"threads":      {hasThreadsArg, []string{"-t", "--threads", "--threads=3"}},
		"chat pattern": {hasJinjaArg, []string{"--jinja", "--no-jinja"}},
	} {
		for _, a := range tc.args {
			if !tc.has([]string{"-x", a}) {
				t.Errorf("%s: %s is not seen", name, a)
			}
		}
		if tc.has([]string{"-x", "--seed", "1"}) || tc.has(nil) {
			t.Errorf("%s: seen where there is none", name)
		}
	}
}

// The files of a stored model: the first part is given to llama.cpp, a picture reader never as the model.
func TestFilesOfAStoredModel(t *testing.T) {
	s := newStartNode(t)
	s.model("both", "b-00002-of-00002.gguf", "MMPROJ-x.gguf", "b-00001-of-00002.gguf")
	s.model("plain", "p.gguf")
	s.model("reader", "mmproj.gguf")
	for _, tc := range []struct{ name, main, proj, err string }{
		{"both", "b-00001-of-00002.gguf", "MMPROJ-x.gguf", ""},
		{"plain", "p.gguf", "", ""},
		{"reader", "", "mmproj.gguf", "no model file"},
		{"gone", "", "", "not on this node"},
	} {
		main, err := s.mainModelPath(tc.name)
		if (err == nil) != (tc.err == "") || err != nil && !strings.Contains(err.Error(), tc.err) {
			t.Errorf("%s: %v", tc.name, err)
		}
		if proj := s.mmprojPath(tc.name); filepath.Base("/"+main) != filepath.Base("/"+tc.main) || filepath.Base("/"+proj) != filepath.Base("/"+tc.proj) {
			t.Errorf("%s: model %q, picture reader %q", tc.name, main, proj)
		}
	}
}

// The record of the installed llama.cpp is damaged: its second copy counts, every time it is read.
func TestRuntimeRecordFromItsSecondCopy(t *testing.T) {
	s := newStartNode(t)
	cur := filepath.Join(s.llamaDir(), "current.json")
	good, _ := os.ReadFile(cur)
	os.WriteFile(cur+".bak", good, 0o644)
	os.WriteFile(cur, []byte("{"), 0o644)
	for range 2 {
		if rt := s.currentRuntime(); rt == nil || rt.Build != "b200" {
			t.Fatalf("read %+v", rt)
		}
	}
}

// How far a download is, as the controller shows it.
func TestProgressOfAnOperation(t *testing.T) {
	n := testNode(t)
	sent := recordNodeSends(t, n)
	n.opStatus("x", "m", "downloading", 25, 100, "")
	n.opStatus("x", "m", "downloading", 25, 0, "")
	var got []OpStatus
	waitUntil(t, "both reports", func() bool {
		got = nil
		for _, e := range sent() {
			var st OpStatus
			if json.Unmarshal(e.Body, &st) == nil && st.Op == "x" {
				got = append(got, st)
			}
		}
		return len(got) == 2
	})
	if got[0].Progress != 0.25 || got[1].Progress != 0 || got[1].BytesDone != 25 {
		t.Errorf("sent %+v", got)
	}
}

// Copies from the controller over a link that is slow, broken or lost.
func TestFetchOverABadLink(t *testing.T) {
	data := bytes.Repeat([]byte("0123456789abcdef"), 1000)
	var answer http.HandlerFunc
	asked := 0
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { asked++; answer(w, r) }))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	whole := func(w http.ResponseWriter, r *http.Request) {
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}
	fetch := func(ctx context.Context, giveUp time.Duration, progress func(int64)) (string, error) {
		asked = 0
		dst := filepath.Join(t.TempDir(), "f")
		return dst, n.fetchFileWatched(ctx, "/v1/f", dst, sumHex(data), int64(len(data)), progress, nil, giveUp)
	}
	ctx := context.Background()

	// The controller restarts behind a proxy: worth another try. A plain fault of its own is not.
	for status, again := range map[int]bool{500: false, 501: false, 502: true, 503: true, 504: true, 505: false, 404: false} {
		answer = func(w http.ResponseWriter, r *http.Request) {
			if asked == 1 {
				w.WriteHeader(status)
				return
			}
			whole(w, r)
		}
		if _, err := fetch(ctx, time.Minute, nil); (err == nil) != again || err != nil && !strings.Contains(err.Error(), strconv.Itoa(status)) {
			t.Errorf("status %d: %v", status, err)
		}
	}

	// A controller that stays away ends it, once nothing has come for the time given.
	answer = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503) }
	if _, err := fetch(ctx, 0, nil); err == nil || !strings.Contains(err.Error(), "503") || asked != 1 {
		t.Errorf("given up: %v after %d tries", err, asked)
	}

	// Somebody cancels during the wait for the next try.
	stop, cancel := context.WithCancel(ctx)
	answer = func(w http.ResponseWriter, r *http.Request) { w.WriteHeader(503); cancel() }
	if _, err := fetch(stop, time.Hour, nil); !errors.Is(err, context.Canceled) {
		t.Errorf("cancelled: %v", err)
	}
	cancel()

	// A link that brings a little at a time takes longer than the longest silence, and is not a silent one. The person
	// sees it move, and not for every piece.
	old := fetchSilent
	fetchSilent = 2 * time.Second
	defer func() { fetchSilent = old }()
	answer = func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		for part := range slices.Chunk(data, len(data)/10) {
			w.Write(part)
			w.(http.Flusher).Flush()
			time.Sleep(300 * time.Millisecond)
		}
	}
	var seen []int64
	dst, err := fetch(ctx, 0, func(d int64) { seen = append(seen, d) })
	if got, _ := os.ReadFile(dst); err != nil || !bytes.Equal(got, data) || asked != 1 {
		t.Errorf("a slow link: %v, %d bytes, %d requests", err, len(got), asked)
	}
	if len(seen) == 0 || len(seen) > 3 || seen[0] <= 0 || seen[0] > int64(len(data)) {
		t.Errorf("progress: %v", seen)
	}
}

// The folder for the copy is not there: that is this node's trouble, said at once and not tried for minutes.
func TestFetchIntoNowhere(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { io.WriteString(w, "data") }))
	defer srv.Close()
	n := testNode(t)
	n.cfg.Controller, n.cfg.Fingerprint = srv.URL, certFingerprint(srv.Certificate().Raw)
	err := n.fetchFileWatched(context.Background(), "/f", filepath.Join(t.TempDir(), "no", "f"), "", 4, nil, nil, time.Hour)
	if !errors.Is(err, os.ErrNotExist) {
		t.Errorf("got %v", err)
	}
	n.cfg.Controller = "https://192.0.2.1:bad"
	if err := n.fetchFileWatched(context.Background(), "/f", filepath.Join(t.TempDir(), "f"), "", 4, nil, nil, time.Hour); err == nil {
		t.Error("an address that is none")
	}
}

// A request for another model than the one that runs, and one that finds none, say so; both may go to another node.
func TestRequestTheNodeCannotAnswer(t *testing.T) {
	n := testNode(t)
	ask := func(l *llamaMgr, model string) *ErrInfo {
		l.n = n
		_, e := l.chatSlot(context.Background(), InferenceSpec{Model: model, Messages: []ChatMessage{{Role: "user", Content: "hi"}}}, func(bool, string) {}, nil, nil, nil, -1)
		if e == nil {
			t.Fatal("answered")
		}
		if !l.mu.TryLock() {
			t.Fatal("the lock is still held")
		}
		l.mu.Unlock()
		return e
	}
	if e := ask(&llamaMgr{}, "m"); e.Code != "inference_unavailable" || !e.Retryable || strings.Contains(e.Message, "memory") {
		t.Errorf("no model: %+v", e)
	}
	if e := ask(&llamaMgr{model: "m", noRoom: true}, "m"); e.Code != "inference_unavailable" || !strings.Contains(e.Message, noRAMText) {
		t.Errorf("no room: %+v", e)
	}
	if e := ask(&llamaMgr{srv: fakeChild(), ready: true, model: "a"}, "b"); e.Code != "model_missing" || !e.Retryable || !strings.Contains(e.Message, "has a loaded, not b") {
		t.Errorf("another model: %+v", e)
	}
}

// What a request asks for reaches the server, and what it does not ask for is not made up.
func TestRequestBodyForTheModelServer(t *testing.T) {
	var body map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != "POST" {
			return
		}
		body = nil
		json.NewDecoder(r.Body).Decode(&body)
		io.WriteString(w, "data: {\"choices\":[{\"delta\":{\"content\":\"ok\"},\"finish_reason\":\"stop\"}]}\n\ndata: [DONE]\n\n")
	}))
	defer srv.Close()
	u, _ := url.Parse(srv.URL)
	port, _ := strconv.Atoi(u.Port())
	l := newLlamaMgr(testNode(t))
	l.srv, l.ready, l.model, l.port, l.kv = fakeChild(), true, "m", port, &kvState{}
	ask := func(p InferenceParams, tools []ToolDef, st *kvState, slot int) {
		t.Helper()
		spec := InferenceSpec{Model: "m", Messages: []ChatMessage{{Role: "user", Content: "hi"}}, Params: p, Tools: tools}
		if out, e := l.chatSlot(context.Background(), spec, func(bool, string) {}, nil, nil, st, slot); e != nil || out == nil || out.Text != "ok" {
			t.Fatalf("%+v %+v", out, e)
		}
	}
	tools := []ToolDef{{}}
	ask(InferenceParams{ToolChoice: json.RawMessage(`"none"`)}, tools, l.kv, 1)
	if body["tool_choice"] != "none" || body["id_slot"] != 1.0 || body["return_progress"] != nil {
		t.Errorf("sent %v", body)
	}
	ask(InferenceParams{}, tools, &kvState{}, 1) // chosen on a server that is gone
	if _, ok := body["tool_choice"]; ok || body["tools"] == nil || body["id_slot"] != nil {
		t.Errorf("sent %v", body)
	}
	ask(InferenceParams{ToolChoice: json.RawMessage(`"none"`), ResponseFormat: json.RawMessage(`{"type":"json_object"}`)}, nil, nil, -1)
	if f, _ := body["response_format"].(map[string]any); f["type"] != "json_object" || body["tool_choice"] != nil {
		t.Errorf("sent %v", body)
	}
	ask(InferenceParams{ResponseFormat: json.RawMessage(`{"type":"json_object"}`), JSONSchema: json.RawMessage(`{"type":"object"}`)}, nil, nil, -1)
	if f, _ := body["response_format"].(map[string]any); f["type"] != "json_schema" {
		t.Errorf("sent %v", body)
	}
}

// The writing speed is only told when enough was written, and long enough.
func TestSpeedNeedsEnoughText(t *testing.T) {
	secs := minGenSecs.Seconds()
	if genSpeed(minGenForSpeed-1, 10) != 0 || genSpeed(minGenForSpeed, secs/2) != 0 {
		t.Error("a speed from next to nothing")
	}
	if got, want := genSpeed(minGenForSpeed, 1), float64(minGenForSpeed-1); got != want {
		t.Errorf("%v tokens a second, want %v", got, want)
	}
	if genSpeed(1001, secs) == 0 {
		t.Error("no speed for the shortest time that counts")
	}
}

// A program that is stuck in the kernel does not hold its manager for ever.
func TestStopGivesUpOnAStuckProgram(t *testing.T) {
	stuck := fakeChild()
	p, err := os.StartProcess(os.Args[0], []string{os.Args[0], "-test.run=^$"}, &os.ProcAttr{Files: []*os.File{nil, nil, nil}}) // Windows wants all three
	if err != nil {
		t.Fatal(err)
	}
	if _, err := p.Wait(); err != nil { // it has ended, but nobody ever hears that
		t.Fatal(err)
	}
	stuck.cmd.Process = p
	stuck.how = childStop{giveUp: 50 * time.Millisecond}
	if stuck.stop() {
		t.Error("a program that did not end counts as ended")
	}
	n := testNode(t)
	gone := exec.Command(filepath.Join(t.TempDir(), "nothing"))
	if c, err := n.startChild(gone, llamaStop); err == nil || c != nil {
		t.Errorf("a program that is not there: %v, %v", c, err)
	}
}
