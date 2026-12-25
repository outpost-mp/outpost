package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Tests for a node's housekeeping (room on the disk, the pause, the tray's control server) and for what the controller
// remembers about a node (why it dropped out, its history), found missing by breaking the code on purpose (testing/mutate).

// Exactly enough room is enough; one byte more has to be made, and what was left alone is said.
func TestRoomAtTheLimit(t *testing.T) {
	n := storageNode(t)
	n.workRoot = t.TempDir()
	fakeDisk(t, n, 1<<40)
	writeStoredModel(t, n, "old", 1000, true)
	n.hello() // a refusal sends one, and the first notes the graphics cards in the data folder: not after measuring
	used := n.measureStorage().Total
	rp := &Reclaim{Names: []string{"old"}}
	n.applySettings(NodeSettings{StorageLimit: used + 100, StorageFull: "refuse"})
	if err := n.makeRoomUnderLimit(100, "x", rp); err != nil {
		t.Errorf("exactly up to the limit: %v", err)
	}
	if err := n.makeRoomUnderLimit(101, "x", rp); err == nil || !strings.Contains(err.Error(), "set to refuse") || n.disk.refused == "" {
		t.Errorf("a byte over it: %v, note %q", err, n.disk.refused)
	}
	// Removing the only model makes exactly the room that is missing.
	size := dirBytes(filepath.Join(n.modelsDir(), "old"))
	n.applySettings(NodeSettings{StorageLimit: used})
	if err := n.makeRoomUnderLimit(size+1, "x", rp); err == nil || !strings.Contains(err.Error(), "would not be enough") || !exist(n, "old") {
		t.Errorf("a byte more than can be freed: %v", err)
	}
	if err := n.makeRoomUnderLimit(size, "x", rp); err != nil || exist(n, "old") || !strings.Contains(n.disk.freed, "old to stay under the") {
		t.Errorf("exactly what can be freed: %v, note %q", err, n.disk.freed)
	}
	// A copy under way takes room before its bytes are there, but not twice for itself.
	dir := filepath.Join(n.modelsDir(), "coming")
	writeBytes(t, filepath.Join(dir, "a.part"), 30)
	n.disk.coming = map[string]pendingCopy{"coming": {dir, 100}, "nearly": {dir, 10}}
	if a, b := n.pendingBytes(""), n.pendingBytes("coming"); a != 70 || b != 0 {
		t.Errorf("still to come: %d, and %d besides itself", a, b)
	}
}

func TestDiskRoomKeepsSomeForJobs(t *testing.T) {
	n := testNode(t)
	smallHeadroom(t, 0)
	free := uint64(1 << 30)
	old := modelsDiskFree
	modelsDiskFree = func(string) uint64 { return free }
	defer func() { modelsDiskFree = old }()
	keep := int64(diskKeep(n.modelsDir()))
	if err := n.makeRoom(int64(free)-keep, "x", nil); err != nil {
		t.Errorf("exactly the free room: %v", err)
	}
	if err := n.makeRoom(int64(free)-keep+1, "x", nil); err == nil || !strings.Contains(err.Error(), "not enough disk space") {
		t.Errorf("a byte more: %v", err)
	}
	free = 0 // unknown
	if err := n.makeRoom(1<<50, "x", nil); err != nil {
		t.Errorf("the free room is unknown: %v", err)
	}
}

// Which models go first: least recently used, by name when that is the same, and never one that is not whole.
func TestWhichModelsMayGo(t *testing.T) {
	n := testNode(t)
	for _, m := range []string{"b", "a", "c", "target"} {
		writeStoredModel(t, n, m, 10, true)
	}
	writeStoredModel(t, n, "half", 10, false)
	writeBytes(t, filepath.Join(n.modelsDir(), "file"), 10)
	when := time.Now().Add(-time.Hour)
	for _, m := range []string{"a", "b", "c"} {
		n.touchModel(m)
		os.Chtimes(filepath.Join(n.modelsDir(), m, lastUsedFile), when, when)
	}
	older := when.Add(-time.Hour) // no stamp: its manifest's age counts
	os.Remove(filepath.Join(n.modelsDir(), "c", lastUsedFile))
	os.Chtimes(filepath.Join(n.modelsDir(), "c", "manifest.json"), older, older)
	got, total := n.reclaimCands("target", []string{"b", "a", "b", "half", "file", "missing", "target", "../a"}, []string{"c", "a"})
	names := ""
	var sum int64
	for _, c := range got {
		names += c.name + " "
		sum += c.size
	}
	if names != "a b c " || total != sum || !got[2].direct || got[0].direct || !got[2].used.Equal(older.Truncate(0)) && got[2].used.Unix() != older.Unix() {
		t.Errorf("%q, %d bytes of %d: %+v", names, total, sum, got)
	}
}

func TestCleanupSaysWhatItDid(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	n := o.Node
	writeStoredModel(t, n, "one", 1024, true)
	writeStoredModel(t, n, "two", 10, true)
	writeStoredModel(t, n, "used", 10, true)
	size := dirBytes(filepath.Join(n.modelsDir(), "one")) + dirBytes(filepath.Join(n.modelsDir(), "two"))
	defer n.markModelBusy("used")()
	o.forget()
	n.cleanupModels(ModelCleanup{Names: []string{"one", "two", "used", "one", "missing"}})
	want := fmt.Sprintf("2 removed, %s freed; 1 in use, kept", humanBytes(size))
	o.answer("node.op_status", func(b json.RawMessage) bool {
		var s OpStatus
		return json.Unmarshal(b, &s) == nil && s.State == "done" && s.Detail == want && s.BytesDone == size
	})
	o.answer("node.hello_update", func(b json.RawMessage) bool {
		var h Hello
		return json.Unmarshal(b, &h) == nil && len(h.Models) == 1
	})
	// Marked busy twice (copied and loaded at once) is busy until both have ended.
	a, b := n.markModelBusy("one"), n.markModelBusy("one")
	a()
	if !n.protectedModels()["one"] {
		t.Error("free while it is still used")
	}
	b()
	if n.protectedModels()["one"] || len(n.protectedModels()) != 1 {
		t.Errorf("protected: %v", n.protectedModels())
	}
}

func TestPauseEnds(t *testing.T) {
	now := time.Now()
	for _, tc := range []struct {
		until time.Time
		over  bool
	}{{now, false}, {now.Add(-time.Second), true}, {now.Add(time.Second), false}, {now.Round(0).Add(-time.Second), true}} {
		if got := pauseOver(tc.until, now); got != tc.over {
			t.Errorf("until %v: over %v", tc.until.Sub(now), got)
		}
	}
	for text, want := range map[string]string{`{"by":"web","until":"2026-01-02T03:04:05Z"}`: "web", `{"by":""}`: "tray", `{"by":3}`: "tray", ``: "tray"} {
		n := &Node{dataDir: t.TempDir()}
		os.WriteFile(pausedPath(n.dataDir), []byte(text), 0o600)
		if n.loadPaused(); !n.pause.on || n.pause.by != want || n.pause.until.IsZero() == (want == "web") {
			t.Errorf("%q: paused %v by %q until %v", text, n.pause.on, n.pause.by, n.pause.until)
		}
	}
	n := &Node{dataDir: t.TempDir()}
	if n.loadPaused(); n.pause.on {
		t.Error("paused without a file")
	}
}

// The tray icon's buttons reach the node, and only with its key.
func TestTrayButtons(t *testing.T) {
	n := testNode(t)
	n.workRoot = t.TempDir()
	n.rpc, n.ext, n.vllm = newRPCMgr(n), newExtEngine(n), newVLLMMgr(n)
	n.cfg = NodeConfig{NodeID: "n1", Controller: "https://192.0.2.1:8443"}
	mux := n.controlMux("key")
	press := func(path, origin string) (int, controlStatus, string) {
		method := "POST"
		if path == "/status" {
			method = "GET"
		}
		r := httptest.NewRequest(method, path, strings.NewReader("{}"))
		r.Header.Set("X-Outpost-Token", "key")
		r.Header.Set("Origin", origin)
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		var s controlStatus
		json.Unmarshal(w.Body.Bytes(), &s)
		return w.Code, s, w.Body.String()
	}
	if code, _, _ := press("/pause", "https://example.local"); code != 403 || n.isPaused() {
		t.Fatalf("another site pressed Pause: %d", code)
	}
	t.Setenv("INVOCATION_ID", "")
	t.Setenv("OUTPOST_SERVICE", "")
	n.setOnline(true)
	n.down.problem = "no key"
	code, s, _ := press("/status", "http://127.0.0.1:1")
	if code != 200 || !s.Online || s.Paused || s.Service || s.Pooled || s.Lending != "" || s.NodeID != "n1" || s.Problem != "no key" || s.Version != Version {
		t.Fatalf("status: %d %+v", code, s)
	}
	t.Setenv("OUTPOST_SERVICE", "1")
	if _, s, _ = press("/pause", ""); !s.Paused || !s.Service {
		t.Fatalf("pause: %+v", s)
	}
	if _, s, _ = press("/resume", ""); s.Paused {
		t.Fatalf("resume: %+v", s)
	}
	stopped := false
	n.jobs["j"] = func() { stopped = true }
	if code, _, text := press("/unload", ""); code != 409 || !strings.Contains(text, "a job is running") {
		t.Fatalf("unload while busy: %d %s", code, text)
	}
	if _, s, _ = press("/pause-now", ""); !s.Paused || !stopped || s.RunningJobs != 1 {
		t.Fatalf("pause now: %+v, stopped %v", s, stopped)
	}
	delete(n.jobs, "j")
	if code, _, text := press("/unload", ""); code != 409 || !strings.Contains(text, "no model is loaded") {
		t.Fatalf("unload: %d %s", code, text)
	}
	if code, _, text := press("/join", ""); code != 400 || !strings.Contains(text, "paste a join code") {
		t.Fatalf("join without a code: %d %s", code, text)
	}
}

func TestJoinLinksEnd(t *testing.T) {
	var j joinLinks
	code := j.newCode()
	j.codes[code] = time.Now().Add(-time.Second)
	if _, ok := j.redeem(code); ok {
		t.Error("an old link still opens the page")
	}
	key, ok := j.redeem(j.newCode())
	if !ok || !j.pageOK(key) || j.pageOK("") {
		t.Error("the page's key")
	}
	j.pages[key] = time.Now().Add(-time.Second)
	if j.pageOK(key) {
		t.Error("an old page can still join")
	}
}

func TestRepinByHand(t *testing.T) {
	dir := t.TempDir()
	pin := strings.Repeat("Ab:", 31) + "AB"
	for _, tc := range []struct{ fp, dir, want string }{{"abcd", dir, "64-character"}, {pin, dir, "no node config"}} {
		if err := runRepin([]string{"--fingerprint", tc.fp, "--data", tc.dir}); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v", tc.fp, err)
		}
	}
	p := filepath.Join(dir, "node.json")
	if err := writeNodeConfig(p, NodeConfig{NodeID: "n1", NodeKey: "k", Controller: "https://192.0.2.1:8443", Fingerprint: strings.Repeat("0", 64)}); err != nil {
		t.Fatal(err)
	}
	if err := runRepin([]string{"--fingerprint", " " + pin + " ", "--data", dir}); err != nil {
		t.Fatal(err)
	}
	if cfg, _, err := readNodeConfig(p); err != nil || cfg.Fingerprint != strings.Repeat("ab", 32) || cfg.NodeKey != "k" {
		t.Fatalf("saved %+v %v", cfg, err)
	}
}

// A model that is checked says how far it is, and its damaged file by name.
func TestModelCheckReports(t *testing.T) {
	o := newOrderedNode(t, NodeSettings{})
	n := o.Node
	dir := filepath.Join(n.modelsDir(), "m")
	writeBytes(t, filepath.Join(dir, "a.gguf"), 10)
	writeBytes(t, filepath.Join(dir, "b.gguf"), 30)
	save := func(files ...ModelFile) {
		b, _ := json.Marshal(modelManifest{Name: "m", Files: files})
		os.WriteFile(filepath.Join(dir, "manifest.json"), b, 0o644)
	}
	a := ModelFile{Path: "a.gguf", Bytes: 10} // copied in by hand: nothing to compare with
	b := ModelFile{Path: "b.gguf", Bytes: 30, SHA256: strings.ToUpper(sumHex(make([]byte, 30)))}
	save(a, b)
	if err := n.verifyModel("m"); err != nil {
		t.Fatal(err)
	}
	for _, at := range []int64{0, 40} {
		o.answer("node.op_status", func(body json.RawMessage) bool {
			var s OpStatus
			return json.Unmarshal(body, &s) == nil && s.Op == "model.verify" && s.State == "verifying" && s.BytesDone == at && s.BytesTotal == 40
		})
	}
	o.ends("model.verify", "m", "done", "")
	n.markVerified("m", false)
	b.Bytes = 31
	save(a, b)
	if err := n.verifyModel("m"); err == nil || !strings.Contains(err.Error(), "b.gguf does not match") || exists(dir) {
		t.Fatalf("a file of another size: %v", err)
	}
	o.ends("model.verify", "m", "failed", "load it again to fetch a fresh copy")
}

// ---------- the controller's side ----------

func TestLastReportInWords(t *testing.T) {
	if vitals(nil, nil) != "" || ramPct(nil) != 0 || ramPct(&Heartbeat{RAMUsedBytes: 5}) != 0 {
		t.Error("no report")
	}
	if got := vitals(&Heartbeat{CPUPct: 7}, nil); got != "CPU 7%" {
		t.Errorf("nothing known: %q", got)
	}
	hb := &Heartbeat{CPUPct: 50, RAMUsedBytes: 1 << 30, RAMTotalBytes: 4 << 30, SwapUsedBytes: swapWorthNaming, VRAMUsedBytes: []uint64{1 << 30},
		GPUTempC: []int{84, 85}, Storage: &StorageUse{DiskTotal: 1, DiskFree: diskWorthNaming - 1<<30}, LoadedModel: "m", InferenceBusy: 1, RunningJobs: []string{"a", "b", "c"}}
	hello := &Hello{GPUs: []GPUInfo{{VRAMBytes: 4 << 30}}}
	want := "RAM 25% of 4.0 GB, 256.0 MB swapped out, CPU 50%, GPU memory 25%, GPU 1 at 85 °C, 4.0 GB of disk left, 1 answer running on m, 2 jobs running"
	if got := vitals(hb, hello); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	hb.SwapUsedBytes--
	hb.Storage.DiskFree, hb.GPUTempC, hb.InferenceBusy, hb.RunningJobs = diskWorthNaming, nil, 0, nil
	if got := vitals(hb, hello); got != "RAM 25% of 4.0 GB, CPU 50%, GPU memory 25%, m loaded" {
		t.Errorf("nothing to worry about: %q", got)
	}
	hb.Storage = &StorageUse{}
	if got := vitals(hb, hello); strings.Contains(got, "disk") {
		t.Errorf("a disk that was not measured: %q", got)
	}
}

func TestWhyANodeDroppedOut(t *testing.T) {
	now := time.Now()
	rig := func(hello *Hello) (*Controller, *nodeConn) {
		return &Controller{nodes: map[string]*NodeRec{"n": {ID: "n", Hello: hello}},
			lives: hbLives(map[string]*Heartbeat{"n": {RAMUsedBytes: 95, RAMTotalBytes: 100, recv: now.Add(-7 * time.Second)}})}, &nodeConn{since: now.Add(-time.Hour)}
	}
	for os, full := range map[string]bool{"linux": true, "darwin": false} {
		c, nc := rig(&Hello{OS: os})
		c.markDropLocked("n", nc, dropClosed, now)
		if strings.Contains(nc.drop.text, "out of memory") != full || !strings.HasPrefix(nc.drop.detail, "Last report, 7s before: RAM 95%") || !nc.drop.at.Equal(now) {
			t.Errorf("%s: %+v", os, nc.drop)
		}
	}
	c, nc := rig(nil)
	delete(c.nodes, "n")
	c.peekLiveLocked("n").hb.RAMUsedBytes = 94
	c.markDropLocked("n", nc, dropReplaced, now)
	if strings.Contains(nc.drop.text, "memory") || !nc.drop.at.Equal(now) {
		t.Errorf("not full, never seen: %+v", nc.drop)
	}
	// The helper of a pool: its main node must load again, also after the controller restarted.
	c = fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{"main": {ID: "main", Pool: []string{"n"}}, "n": {ID: "n"}}
	c.markDropLocked("n", &nodeConn{}, dropClosed, now)
	c.flushState()
	if !c.nodes["main"].PoolDue {
		t.Error("the pool is not set up again")
	}
	if s := savedNode(c, "main"); s == nil || !s.PoolDue {
		t.Error("the pool is not set up again when the controller restarts first")
	}
	if nodeInLog("", "n1") != "n1" || nodeInLog("n1", "n1") != "n1" || nodeInLog("box", "n1") != "box (n1)" {
		t.Error("a node's name in the log")
	}
}

func TestAwayAtTheEdges(t *testing.T) {
	now := time.Now()
	away := func(run string, h Hello) (string, *nodeWhy) {
		c := &Controller{lives: map[string]*nodeLive{"n": {lastSeen: now.Add(-time.Minute)}}}
		w := c.whyLocked("n")
		w.runID, w.seen, w.crashes = run, true, 3
		return c.awayLocked("n", &h, false, now), w
	}
	text, w := away("old", Hello{RunID: "new", UptimeS: 30, MachineUptimeS: 60}) // up for just as long as it was gone
	if strings.Contains(text, "machine restarted") || !w.seen || w.crashes != 0 || !w.started.Equal(now.Add(-30*time.Second)) || !w.booted.Equal(now.Add(-time.Minute)) {
		t.Errorf("%q %+v", text, w)
	}
	if text, w = away("old", Hello{RunID: "new", UptimeS: 30, MachineUptimeS: 59}); !strings.Contains(text, "the machine restarted") || w.seen {
		t.Errorf("%q %+v", text, w)
	}
	if text, w = away("old", Hello{RunID: "old"}); !strings.Contains(text, "kept running") || w.crashes != 3 || !w.started.IsZero() || !w.booted.IsZero() {
		t.Errorf("the same run: %q %+v", text, w)
	}
	// From a version that did not name its runs: only the time tells.
	if text, w = away("", Hello{RunID: "new", UptimeS: 30}); !strings.Contains(text, "Outpost restarted there") || w.seen {
		t.Errorf("up for less than it was gone: %q", text)
	}
	if text, _ = away("", Hello{RunID: "new", UptimeS: 60}); !strings.Contains(text, "kept running") {
		t.Errorf("up all the time: %q", text)
	}
}

func TestChartEdges(t *testing.T) {
	hb := &Heartbeat{LoadedModel: "m", GPUUtilPct: []int{0}, VRAMUsedBytes: []uint64{3 << 30, 5 << 30}}
	p := histSample(&Hello{GPUs: []GPUInfo{{VRAMBytes: 2 << 30}}}, hb, &NodeBench{Model: "m"})
	if p.GPU != 0 || p.VRAM != 100 || p.TPS != -1 || p.RAM != 0 {
		t.Errorf("%+v", p)
	}
	if _, ok := callSample(nil); ok {
		t.Error("a call without an answer was measured")
	}
	at := time.Unix(1_800_000_000, 0).Truncate(histDayStep)
	var h nodeHist
	none := histPoint{CPU: -1, RAM: -1, GPU: -1, VRAM: -1, Temp: -1, TPS: -1, FT: -1, PP: -1}
	for _, ft := range []float32{0, 2, 4} { // the first one counts too, though it is 0
		s := none
		s.FT = ft
		h.add(at, s)
	}
	if h.pts[0].FT != 2 || h.pts[0].n[5] != 3 || h.pts[0].CPU != -1 || h.pts[0].n[0] != 0 {
		t.Errorf("averaged %+v", h.pts[0])
	}
	// With a clock that may be wrong nothing goes for its age, but the list does not grow without end.
	h = nodeHist{hold: true}
	for i := range 2*histPoints + 5 {
		h.add(at.Add(time.Duration(i)*histStep), none)
	}
	if len(h.pts) != 2*histPoints || h.pts[0].T != at.Add(5*histStep).Unix() {
		t.Errorf("held %d points", len(h.pts))
	}
	c := &Controller{nodes: map[string]*NodeRec{"n": {}}}
	c.recordCallSpeed("n", &InferenceOutput{FirstTokenMS: 1500}, time.Time{})
	c.recordCallSpeed("n", &InferenceOutput{PromptTPS: 9}, time.Now())
	c.recordCallSpeed("n", &InferenceOutput{}, time.Now())
	c.recordCallSpeed("gone", &InferenceOutput{FirstTokenMS: 1500}, time.Now())
	c.recordCallSpeed("", &InferenceOutput{FirstTokenMS: 1500}, time.Now())
	if w := c.whyLocked("n"); w.calls != 1 || w.firstToken != 1.5 || histCount(c) != 1 || time.Since(time.Unix(c.peekLiveLocked("n").hist.pts[0].T, 0)) > time.Minute {
		t.Errorf("calls %d, %v s, %d charts", w.calls, w.firstToken, histCount(c))
	}
}

func TestHealthIsSavedAndForgotten(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n": {}}}
	read := func() map[string][]healthEvent {
		m := map[string][]healthEvent{}
		b, _ := os.ReadFile(c.healthPath())
		json.Unmarshal(b, &m)
		return m
	}
	c.recordHealth("n", "disconnect")
	if len(read()["n"]) != 1 {
		t.Fatal("the first event is not on the disk")
	}
	c.recordHealth("n", "disconnect")
	if len(read()["n"]) != 1 {
		t.Fatal("written again within a minute")
	}
	future := []healthEvent{{time.Now().Add(-healthWindow - time.Hour), "disconnect"}, {time.Now().Add(clockFuture + time.Hour), "disconnect"}}
	if score, colour, note := scoreHealth(future, time.Now(), 1, 2); score != 0 || colour != "green" || note != "" {
		t.Errorf("events of another time count: %d %s %s", score, colour, note)
	}
	if code, _ := pressNode(c.handleResetHealth, "gone", ""); code != 404 {
		t.Errorf("reset of a removed node: %d", code)
	}
	if code, _ := pressNode(c.handleResetHealth, "n", ""); code != 200 || len(read()["n"]) != 0 {
		t.Errorf("reset: %d, left %v", code, read())
	}
	if score, _, _ := c.healthOf("n"); score != 0 {
		t.Errorf("score after the reset: %d", score)
	}
}

// What the owner reads in History when a node connects again, and when its jobs are lost.
func TestReconnectStory(t *testing.T) {
	g := newNodeLink(t)
	c := g.c
	h := helloNow()
	h.RunID, h.UptimeS, h.Features = "r1", 500, []string{linkFeature}
	g.connect("k1", h).CloseNow()
	g.eventually("the first connection's end", func(*Controller) bool { return g.ended.Load() == 1 })
	lose := func(id string, h Hello, want string) {
		t.Helper()
		c.mu.Lock()
		c.jobs[id] = &JobRec{ID: id, NodeID: "n1", Status: "running"}
		c.mu.Unlock()
		n := g.ended.Load()
		l := g.connect("k1", h)
		c.mu.Lock()
		j := c.jobs[id]
		if j.Status != "lost" || j.Result == nil || !strings.Contains(j.Result.Error.Message, want) || !j.Result.Error.Retryable {
			t.Errorf("%s: %s %+v, want %q", id, j.Status, j.Result, want)
		}
		mail := c.peekLiveLocked("n1").mail != nil
		c.mu.Unlock()
		if mail != (h.RunID != "") {
			t.Errorf("%s: numbered reports kept: %v", id, mail)
		}
		l.CloseNow()
		g.eventually("the connection's end", func(*Controller) bool { return g.ended.Load() == n+1 })
	}
	h.LinkStory = "no answer\nfor 45 s"
	lose("same run", h, "the connection to one was lost")
	_, evs := getEvents(t, c, "n1")
	story := false
	for _, e := range evs {
		story = story || e.Kind == "connected" && strings.Contains(e.Text, "back after") && strings.HasPrefix(e.Detail, "The node's side: no answer") && !strings.Contains(e.Detail, "\n")
	}
	if !story {
		t.Errorf("the node's side is not told: %+v", evs)
	}
	h.RunID = "r2"
	lose("new run", h, "one restarted and no longer had this job")
	h.RunID = ""
	lose("old node", h, "one lost its connection or restarted")
}

// Join codes: when the node cannot be saved, the code still works and the node is not half there.
func TestJoinThatCannotBeSaved(t *testing.T) {
	c := fuzzNodeController(t)
	c.nodes = map[string]*NodeRec{}
	c.joinCodes["code"] = joinCode{Expires: time.Now().Add(time.Minute)}
	os.MkdirAll(filepath.Join(c.nodesPath(), "in the way"), 0o755)
	join := func() (int, string) {
		w := httptest.NewRecorder()
		c.handleJoin(w, httptest.NewRequest("POST", "/node/join", strings.NewReader(`{"secret":"code","hostname":"box"}`)))
		return w.Code, w.Body.String()
	}
	if code, text := join(); code != 500 || !strings.Contains(text, "join again with the same code") {
		t.Fatalf("join: %d %s", code, text)
	}
	if len(c.nodes) != 0 || !c.joinCodes["code"].good(time.Now()) {
		t.Fatalf("left %d nodes, code %+v", len(c.nodes), c.joinCodes["code"])
	}
	os.RemoveAll(c.nodesPath())
	if code, text := join(); code != 200 || len(c.nodes) != 1 {
		t.Fatalf("the second try: %d %s", code, text)
	}
	if b, _ := os.ReadFile(c.nodesPath()); bytes.Count(b, []byte("key_hash")) != 1 {
		t.Errorf("on the disk: %s", b)
	}
}

func TestUpdateNotesAreFew(t *testing.T) {
	c := &Controller{}
	now := time.Now()
	for _, tc := range []struct {
		id    string
		after time.Duration
		due   bool
	}{{"a", 0, true}, {"a", updateNoteEvery - 1, false}, {"b", 0, true}, {"a", updateNoteEvery, true}} {
		if got := c.updateNoteDueLocked(tc.id, now.Add(tc.after)); got != tc.due {
			t.Errorf("%s after %v: %v", tc.id, tc.after, got)
		}
	}
}

// What a heartbeat says about a node, beyond the numbers of the machine.
func TestHeartbeatTellsTheNodesState(t *testing.T) {
	n := testNode(t)
	n.workRoot = t.TempDir()
	n.rpc, n.ext, n.vllm = newRPCMgr(n), newExtEngine(n), newVLLMMgr(n)
	release := n.holdWorkspace("ws_1")
	n.holdWorkspace("ws_1")()
	if len(n.idleWorkspaces(time.Now().Add(2*workspaceTTL))) != 0 {
		t.Error("a workspace with a command in it counts as idle")
	}
	release()
	if idle := n.idleWorkspaces(time.Now().Add(2 * workspaceTTL)); len(idle) != 1 || len(n.wsInUse) != 0 {
		t.Errorf("idle %v, in use %v", idle, n.wsInUse)
	}
	n.noteCrash("signal: killed")
	n.noteCrash("exit status 1")
	n.setStoreBytes(77)
	n.refreshStorage()
	hb := n.buildHeartbeat()
	if hb.Workspaces != 1 || hb.ServerCrashes != 2 || hb.LastCrash != "exit status 1" || hb.PackageStoreBytes != 77 || hb.Storage == nil || hb.Storage.DiskTotal == 0 || hb.RPCEndpoint != "" {
		t.Errorf("%+v", hb)
	}
	n.hbSeconds = 9
	if n.applySettings(NodeSettings{}); n.hbSeconds != 9 {
		t.Errorf("a heartbeat interval of 0 was taken: %d", n.hbSeconds)
	}
	n.llama.srv, n.llama.model = fakeChild(), "m"
	if hb = n.buildHeartbeat(); hb.LoadedModel != "m" {
		t.Errorf("model %q", hb.LoadedModel)
	}
}
