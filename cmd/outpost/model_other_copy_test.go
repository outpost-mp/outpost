package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	shaOld = "1111111111111111111111111111111111111111111111111111111111111111"
	shaNew = "2222222222222222222222222222222222222222222222222222222222222222"
)

// removesModels makes the played node answer model.remove as a real one does: "done" first, then what it still has.
func removesModels(g *loadNode) {
	g.answer["model.remove"] = func(b json.RawMessage) {
		var mr ModelRemove
		json.Unmarshal(b, &mr)
		g.report("model.remove", mr.Name, "done", "")
		g.hello(func(h *Hello) {
			h.Models = slices.DeleteFunc(slices.Clone(h.Models), func(m ModelInfo) bool { return m.Name == mr.Name })
		})
	}
}

// handLoad is runLoad for a load that a person started.
func handLoad(t *testing.T, c *Controller, ml ModelLoad) error {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.WithValue(context.Background(), byHandKey{}, true), testPatience)
	defer cancel()
	return c.loadPipeline(ctx, "a", ml)
}

// otherCopy gives a node a copy of another file under the library's name for a model.
func otherCopy(c *Controller, node, name string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	m := c.models[name]
	if m.CheckCopies = true; len(m.Files) == 0 {
		m.Files = []ModelFile{{Path: name + ".gguf", Bytes: max(m.BytesTotal, 10)}}
	}
	n := c.nodes[node]
	if n.Hello == nil {
		n.Hello = &Hello{}
	}
	n.Hello.Models = []ModelInfo{{Name: name, Bytes: 7, Files: []ModelFile{{Path: "was.gguf", Bytes: 7}}}}
}

// A model removed and added again under its name with another file: the node's old copy gives way to the new file.
func TestLoadReplacesACopyOfAnotherFile(t *testing.T) {
	for _, x := range []struct {
		what   string
		node   []ModelFile
		added  bool
		change bool
	}{
		{"another size", []ModelFile{{Path: "m.gguf", Bytes: 700, SHA256: shaOld}}, true, true},
		{"another checksum", []ModelFile{{Path: "m.gguf", Bytes: 1000, SHA256: shaOld}}, true, true},
		{"another file name", []ModelFile{{Path: "M.gguf", Bytes: 1000, SHA256: shaNew}}, true, true},
		{"the same file", []ModelFile{{Path: "m.gguf", Bytes: 1000, SHA256: shaNew}}, true, false},
		{"no checksum on the node", []ModelFile{{Path: "m.gguf", Bytes: 1000}}, true, false},
		{"an older node that lists no files", nil, true, false},
		{"a record from before, or one whose publisher changed the file", []ModelFile{{Path: "m.gguf", Bytes: 700, SHA256: shaOld}}, false, false},
	} {
		t.Run(x.what, func(t *testing.T) {
			c, g := loadFixture(t)
			removesModels(g)
			c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m", Bytes: 700, Files: x.node}}
			c.models["m"].Files = []ModelFile{{Path: "m.gguf", Bytes: 1000, SHA256: shaNew}}
			c.models["m"].CheckCopies = x.added
			if err := handLoad(t, c, ModelLoad{Name: "m"}); err != nil {
				t.Fatal(err)
			}
			want := []string{"model.load m"}
			if x.change {
				want = []string{"model.remove m", "model.push m", "model.load m"}
			}
			wantTold(t, x.what, g, want...)
		})
	}
}

// The node keeps a copy that is in use: the load says what to do, and nothing is sent after it.
func TestLoadSaysWhenTheOldCopyIsInUse(t *testing.T) {
	c, g := loadFixture(t)
	g.answer["model.remove"] = func(json.RawMessage) { g.report("model.remove", "m", "failed", "in use: loaded; unload it first") }
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "m", Bytes: 700, Files: []ModelFile{{Path: "m.gguf", Bytes: 700}}}}
	c.models["m"].CheckCopies = true
	err := handLoad(t, c, ModelLoad{Name: "m"})
	if err == nil || !strings.Contains(err.Error(), "older file called m") || !strings.Contains(err.Error(), "unload it first") {
		t.Errorf("error %v", err)
	}
	wantTold(t, "in use", g, "model.remove m")
}

// A new version of a model that is in the library already does not make nodes give up the version they have.
func TestNewVersionLeavesNodeCopiesAlone(t *testing.T) {
	was := []ModelFile{{Path: "m.gguf", Bytes: 1000}}
	m := &ModelRec{Name: "m", CheckCopies: true, Files: was}
	m.filesChange([]ModelFile{{Path: "m.gguf", Bytes: 1000, SHA256: shaNew}})
	if !m.CheckCopies {
		t.Error("a checksum that became known is not a new version")
	}
	m.filesChange([]ModelFile{{Path: "m.gguf", Bytes: 1200, SHA256: shaNew}})
	if m.CheckCopies {
		t.Error("nodes would download the model again because its publisher changed it")
	}
	m = &ModelRec{Name: "m", CheckCopies: true}
	if m.filesChange(was); !m.CheckCopies {
		t.Error("the first look-up is not a new version")
	}
}

func TestPeersWithAnotherFileAreNoSource(t *testing.T) {
	c, _ := loadFixture(t)
	c.models["m"].Files[0].SHA256 = shaNew
	recordPoolNode(t, c, "b")
	c.mu.Lock()
	c.nodes["b"].Hello.Models = []ModelInfo{{Name: "m", Files: []ModelFile{{Path: "m.gguf", Bytes: 1000, SHA256: shaOld}}}}
	c.mu.Unlock()
	if p := c.pickPeers("a", "m"); len(p) != 0 {
		t.Errorf("offered %+v, whose checksum fails", p)
	}
	c.mu.Lock()
	c.nodes["b"].Hello.Models[0].Files[0].SHA256 = ""
	c.mu.Unlock()
	if p := c.pickPeers("a", "m"); len(p) != 1 {
		t.Errorf("a copy that may be right is not offered: %+v", p)
	}
}

// A copy from another node may make room, like one from the controller.
func TestCopyFromNodeMayMakeRoom(t *testing.T) {
	c, g := loadFixture(t)
	c.models["m"].Files[0].SHA256 = shaNew
	c.models["old"] = &ModelRec{Name: "old", Status: "ready", Storage: "controller", Files: []ModelFile{{Path: "o", Bytes: 5}}}
	c.models["only"] = &ModelRec{Name: "only", Status: "ready", Storage: "direct", Source: "node", HFFiles: []string{"x"}, Files: []ModelFile{{Path: "x", Bytes: 5}}}
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "old", Bytes: 5}, {Name: "only", Bytes: 5}}
	c.nodes["b"].Hello.Models = []ModelInfo{{Name: "m", Bytes: 1000}}
	recordPoolNode(t, c, "b")
	if err := runLoad(t, c, ModelLoad{Name: "m"}); err != nil {
		t.Fatal(err)
	}
	var push ModelPush
	g.body(t, "model.push", &push)
	if len(push.Peers) == 0 || push.Reclaim == nil || !slices.Equal(push.Reclaim.Names, []string{"old"}) || len(push.Reclaim.Direct) != 0 {
		t.Errorf("peers %d, reclaim %+v", len(push.Peers), push.Reclaim)
	}
}

func postTo(h http.HandlerFunc, key, v, body string) (int, string) {
	r := httptest.NewRequest("POST", "/", strings.NewReader(body))
	r.SetPathValue(key, v)
	w := httptest.NewRecorder()
	h(w, r)
	return w.Code, w.Body.String()
}

// Store on controller, for a model that a node holds: it can be loaded there all along, and a download that fails for good
// leaves the model as it was.
func TestStoreOnControllerKeepsTheModelUsable(t *testing.T) {
	c, g := loadFixture(t)
	asked, answer := make(chan struct{}), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == "HEAD" {
			close(asked)
			<-answer
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()
	release := sync.OnceFunc(func() { close(answer) })
	defer release() // before srv.Close, which waits for the request
	setHFBase(srv.URL)
	defer setHFBase("")
	c.mu.Lock()
	c.nodes["a"].Hello.Models = []ModelInfo{{Name: "d", Bytes: 100}}
	c.mu.Unlock()
	dir := filepath.Join(c.modelsStoreDir(), "d")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "d 1.gguf.part"), []byte("some"), 0o644)

	if code, b := postTo(c.handleStoreModel, "name", "d", ""); code != 200 {
		t.Fatal(code, b)
	}
	<-asked
	c.mu.Lock()
	m := c.models["d"]
	run, st := m.running, m.Status
	opts, _ := c.loadOptionsFor("a", 1)
	onB := c.canLoadOnLocked(m, "b")
	c.mu.Unlock()
	if st != "downloading" || onB {
		t.Errorf("status %q; loadable on a node without it: %v", st, onB)
	}
	if n := len(slices.DeleteFunc(opts, func(o LoadOption) bool { return o.Name != "d" })); n != 1 {
		t.Errorf("listed %d times for the node that has it", n)
	}
	if code, b := postTo(c.handleLoadModel, "id", "a", `{"name":"d"}`); code != 200 {
		t.Errorf("load while it is stored: %d %s", code, b)
	}
	waitFor(t, func() bool { return slices.Contains(g.told(), "model.load d") })
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	release()
	<-run
	c.mu.Lock()
	defer c.mu.Unlock()
	if m.Status != "ready" || m.Storage != "direct" || m.Error != "" || m.WasDirect || len(m.Files) != 1 || m.BytesTotal != 100 {
		t.Errorf("after the failure: %+v", m)
	}
	if left, _ := filepath.Glob(filepath.Join(dir, "*.part")); len(left) != 0 {
		t.Errorf("left on the controller's disk: %v", left)
	}
}

// The answer to Add is made before the download it starts can change the record (run with -race).
func TestAddModelAnswersWithTheRecord(t *testing.T) {
	c, _ := loadFixture(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	setHFBase(srv.URL)
	defer setHFBase("")
	code, b := postTo(c.handleAddModel, "", "", `{"repo":"org/x","files":["x.gguf"]}`)
	var m ModelRec
	if err := json.Unmarshal([]byte(b), &m); code != 200 || err != nil || m.Name != "x" || m.Status != "resolving" || !m.CheckCopies {
		t.Errorf("%d %s", code, b)
	}
	c.mu.Lock()
	run := c.models["x"].running
	c.mu.Unlock()
	<-run
}

func looseFiles(t *testing.T, root string, names ...string) {
	t.Helper()
	os.MkdirAll(root, 0o755)
	for _, n := range names {
		if err := os.WriteFile(filepath.Join(root, n), []byte("GGUF"+n), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

func TestLooseSplitModelIsFoundAndAddedWhole(t *testing.T) {
	c, _ := loadFixture(t)
	root := c.modelsStoreDir()
	parts := []string{"Big-00001-of-00003.gguf", "Big-00002-of-00003.gguf", "Big-00003-of-00003.gguf"}
	looseFiles(t, root, append(parts, "Holes-00001-of-00003.gguf", "Holes-00003-of-00003.gguf", "Late-00002-of-00002.gguf", "one.gguf")...)
	got := c.controllerStrays()
	if len(got) != 2 {
		t.Fatalf("found %+v", got)
	}
	for _, f := range got {
		if want := map[string]int{"big": 3, "one": 1}[f.Name]; len(f.Files) != want || f.Bytes != totalBytes(f.Files) {
			t.Errorf("%s: %+v", f.Name, f)
		}
	}
	r := httptest.NewRequest("POST", "/", strings.NewReader(`{"where":"controller","name":"big"}`))
	w := httptest.NewRecorder()
	if c.handleAdoptModel(w, r); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models["big"].Status != "uploading" })
	c.mu.Lock()
	n := len(c.models["big"].Files)
	c.mu.Unlock()
	for _, p := range parts {
		if _, err := os.Stat(filepath.Join(root, "big", p)); err != nil {
			t.Error(err)
		}
	}
	if n != 3 {
		t.Errorf("recorded %d files", n)
	}
}

// A move that fails half way is undone, so the model can be added once the cause is gone.
func TestLooseSplitModelMoveIsUndone(t *testing.T) {
	c, _ := loadFixture(t)
	root := c.modelsStoreDir()
	looseFiles(t, root, "Big-00001-of-00002.gguf", "Big-00002-of-00002.gguf")
	fm := c.controllerStrays()[0]
	os.Remove(filepath.Join(root, "Big-00002-of-00002.gguf"))
	if msg := c.adoptOnController(&fm); msg == "" {
		t.Error("no error")
	}
	if _, err := os.Stat(filepath.Join(root, "Big-00001-of-00002.gguf")); err != nil {
		t.Error(err)
	}
	if _, err := os.Stat(filepath.Join(root, "big")); err == nil {
		t.Error("the folder stayed")
	}
}

// An older node lists each loose part by itself and would take in one of them.
func TestPartsListedOneByOneByANodeAreNotOffered(t *testing.T) {
	c, _ := loadFixture(t)
	p := func(n string) ModelFile { return ModelFile{Path: n, Bytes: 1} }
	c.nodes["a"].Hello.StrayModels = []StrayModel{
		{Name: "big", Loose: true, Files: []ModelFile{p("Big-00001-of-00002.gguf")}},
		{Name: "big", Loose: true, Files: []ModelFile{p("Big-00002-of-00002.gguf")}},
		{Name: "whole", Loose: true, Files: []ModelFile{p("Whole-00001-of-00002.gguf"), p("Whole-00002-of-00002.gguf")}},
		{Name: "one", Loose: true, Files: []ModelFile{p("one.gguf")}},
	}
	var names []string
	for _, f := range c.foundModels() {
		names = append(names, f.Name)
	}
	if !slices.Equal(names, []string{"one", "whole"}) {
		t.Errorf("offered %q", names)
	}
}

// The other file may be the only copy there is: the Load button replaces it, a load that Outpost starts does not.
func TestOnlyALoadByHandReplacesAnotherFile(t *testing.T) {
	c, g := loadFixture(t)
	removesModels(g)
	otherCopy(c, "a", "m")
	c.nodes["a"].LoadPrefs = &ModelLoad{Name: "was"}
	for what, err := range map[string]error{
		"a setup started by itself":   runLoad(t, c, ModelLoad{Name: "m"}),
		"a chat, API or role":         c.loadForTask(t.Context(), "a", "m", ""),
		"a task":                      c.loadForTask(t.Context(), "a", "m", "t1"),
		"the draft of another's load": c.loadWithPrefs(t.Context(), "a", ModelLoad{Name: "d", Draft: "m"}, time.Second),
	} {
		if err == nil || !strings.Contains(err.Error(), "node-a has another file under the name m") || !strings.Contains(err.Error(), "by hand") {
			t.Errorf("%s: %v", what, err)
		}
	}
	wantTold(t, "automatic loads", g)
	c.mu.Lock()
	op, prefs := c.peekLiveLocked("a").op, c.nodes["a"].LoadPrefs.Name
	c.mu.Unlock()
	if op != nil || prefs != "was" { // a failed load shows on the node and is a notification
		t.Errorf("the node shows %+v, load settings of %s", op, prefs)
	}
	if code, b := postTo(c.handleLoadModel, "id", "a", `{"name":"m"}`); code != 200 {
		t.Fatal(code, b)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })
	wantTold(t, "the Load button", g, "model.remove m", "model.push m", "model.load m")
}

func TestOldCopyStaysWhenTheNewFileDoesNotFit(t *testing.T) {
	for _, x := range []struct {
		what string
		set  func(c *Controller, n *NodeRec)
		fits bool
	}{
		{"room with the old one gone", func(c *Controller, n *NodeRec) { n.Hello.ModelsFreeBytes = 993 }, true},
		{"one byte short", func(c *Controller, n *NodeRec) { n.Hello.ModelsFreeBytes = 992 }, false},
		{"another model may go", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 992
			n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: "d", Bytes: 100})
		}, true},
		{"the other model is loaded", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 992
			n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: "d", Bytes: 100})
			c.liveLocked("a").hb = &Heartbeat{LoadedModel: "d"}
		}, false},
		{"clean-up is off", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 992
			n.Hello.Models = append(n.Hello.Models, ModelInfo{Name: "d", Bytes: 100})
			c.settings.AutoFreeOff = true
		}, false},
		{"the room the node keeps", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 1000
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{DiskTotal: 5000}}
		}, false},
		{"chat caches may go", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 900
			c.settings.AutoFreeOff = true
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{ChatCaches: 93}}
		}, true},
		{"chat caches are not enough", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 900
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{ChatCaches: 92}}
		}, false},
		{"more is free than the node said at first", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 10
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{DiskFree: 993}}
		}, true},
		{"chat caches under the storage limit", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 1 << 40
			n.StorageLimitGB, n.StorageFull = 1, "refuse"
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{Total: 1 << 30, ChatCaches: 993}}
		}, true},
		{"far over the storage limit", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 1 << 40
			n.StorageLimitGB, n.StorageFull = 1, "refuse"
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{Total: 1<<30 + 500, ChatCaches: 993}}
		}, false},
		{"the storage limit", func(c *Controller, n *NodeRec) {
			n.Hello.ModelsFreeBytes = 1 << 40
			n.StorageLimitGB, n.StorageFull = 1, "refuse"
			c.liveLocked("a").hb = &Heartbeat{Storage: &StorageUse{Total: 1 << 30}}
		}, false},
	} {
		t.Run(x.what, func(t *testing.T) {
			c, g := loadFixture(t)
			removesModels(g)
			otherCopy(c, "a", "m")
			c.mu.Lock()
			x.set(c, c.nodes["a"])
			c.mu.Unlock()
			err := handLoad(t, c, ModelLoad{Name: "m"})
			if x.fits {
				if err != nil {
					t.Fatal(err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), "nothing was deleted") {
				t.Errorf("error %v", err)
			}
			wantTold(t, x.what, g)
		})
	}
}

// Loads that Outpost plans pass over a node with another file under the model's name, and take one that is fine.
func TestAutomaticPlansPassOverAnotherFile(t *testing.T) {
	c, _, loads := byNameMux(t)
	otherCopy(c, "n", byNameModel)
	err := c.ensureModelReady(t.Context(), byNameModel, true)
	if err == nil || loadErrCode(err) != 404 || !strings.Contains(err.Error(), "another file under that model's name") || loads.Load() != 0 {
		t.Errorf("the API: %v, %d loads", err, loads.Load())
	}
	if slices.ContainsFunc(c.apiModels(), func(m apiModel) bool { return m.ID == byNameModel }) {
		t.Error("offered to API clients, which cannot get it loaded")
	}

	c = switchCtl(bigCPU(), "")
	libModel(c, coderModel, false)
	otherCopy(c, "n", coderModel)
	if p, why := c.planChatLoadFor(needCoding, coderModel, false, false); p != nil || why != holdsOther {
		t.Errorf("a chat: %+v %q", p, why)
	}
	if p, _ := c.planEmptyNode(needCoding, coderModel, false); p != nil {
		t.Errorf("a role: %+v", p)
	}
	c.mu.Lock()
	for _, o := range c.bestAllRanked("n") {
		if o.Name == coderModel {
			t.Error("Pick best for the whole cluster takes it")
		}
	}
	c.mu.Unlock()
	pk, _ := c.findLoadModel(coderModel)
	if p, why := c.planNamedLoad("n", pk); p == nil || !p.Download || !strings.Contains(loadNote(p, pk), "It is deleted first") {
		t.Errorf("a typed load does not ask about it: %+v %s", p, why)
	}
	c.mu.Lock()
	c.nodes["n2"] = &NodeRec{ID: "n2", Name: "two", ChatSwitch: bp(true), Hello: bigCPU()}
	c.nodes["n2"].Hello.Runtime = c.nodes["n"].Hello.Runtime
	c.liveLocked("n2").conn, c.liveLocked("n2").hb = &nodeConn{}, &Heartbeat{}
	c.mu.Unlock()
	if p, why := c.planChatLoadFor(needCoding, coderModel, false, false); p == nil || p.Node != "n2" {
		t.Errorf("the other node: %+v %s", p, why)
	}
}

// The pool keeper says it once and does not try again; a task's node keeps the task's model.
func TestAnotherFileIsNoReasonToTryAgainAndAgain(t *testing.T) {
	c := gapPool(t)
	c.models["m"] = &ModelRec{Name: "m", Status: "ready", Storage: "controller"}
	otherCopy(c, "a", "m")
	last, warned := map[string]time.Time{}, map[string]bool{}
	c.poolKeeperPass(last, warned)
	c.mu.Lock()
	st := c.opResultLocked("a", "model.load", "m")
	c.liveLocked("a").op = nil
	c.liveLocked("a").opFinal = nil
	c.mu.Unlock()
	if st == nil || !strings.Contains(st.Error, "another file under the name m") {
		t.Errorf("said %+v", st)
	}
	c.poolKeeperPass(last, warned)
	c.mu.Lock()
	st = c.opResultLocked("a", "model.load", "m")
	c.nodes["a"].Hello.Models = nil
	c.mu.Unlock()
	if st != nil || !last["a"].IsZero() {
		t.Errorf("again: %+v, last try %v", st, last["a"])
	}
	c.poolKeeperPass(last, warned)
	if last["a"].IsZero() {
		t.Error("not started after the copy was deleted")
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.pipelines["a"] == nil })

	c, g := slowNode(t) // its model would be loaded again for its graphics card, hour after hour
	otherCopy(c, "a", "m")
	beat(t, c, Heartbeat{LoadedModel: "m", InferenceRdy: true})
	settled(t, c)
	wantTold(t, "a card to move to", g)

	r := newLoanRig(t, map[string]string{"n1": "own"})
	tk := r.task(t, "t1", "running", ModelSwap{Node: "n1", Model: "task-model", Prev: "own", State: "loaded"})
	r.borrow(t, "n1", "task-model", "t1")
	otherCopy(r.c, "n1", "own")
	setStatus(tk, "done")
	r.pass(t, time.Now())
	if r.loan("n1") != nil || swapStates(tk) != "kept" || r.prefs("n1") != "task-model 2048" || len(r.ran()) != 1 {
		t.Errorf("after the task: loan %+v, card %q, node %q, loads %v", r.loan("n1"), swapStates(tk), r.prefs("n1"), r.ran())
	}
}
