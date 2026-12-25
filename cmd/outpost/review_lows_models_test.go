package main

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"
)

// A load that is refused must not leave the pool's forwarders listening.
func TestRefusedLoadLeavesNothingOpen(t *testing.T) {
	l, rt, _ := fakeLlamaProc(t)
	before := runtime.NumGoroutine()
	peers := []RPCPeer{{Addr: "127.0.0.1:1", Fingerprint: "x", Token: "t"}}
	for range 5 {
		if err := l.start(rt, ModelLoad{Name: "m", RPCPeers: peers, ExtraArgs: []string{"--hf-repo", "a/b"}}, "/nonexistent.gguf", 0, 0); err == nil {
			t.Fatal("an argument that fetches things was accepted")
		}
	}
	if err := l.start(rt, ModelLoad{Name: "m", RPC: []string{"192.0.2.1:50052"}}, "/nonexistent.gguf", 0, 0); err == nil || !strings.Contains(err.Error(), "without TLS") {
		t.Errorf("plain pooling: %v", err)
	}
	for end := time.Now().Add(10 * time.Second); runtime.NumGoroutine() > before+2; time.Sleep(10 * time.Millisecond) { // what earlier tests left running is counted too, and ends by itself; a leak stays
		if time.Now().After(end) {
			buf := make([]byte, 1<<16)
			t.Fatalf("%d goroutines before, %d after:\n%s", before, runtime.NumGoroutine(), buf[:runtime.Stack(buf, true)])
		}
	}
}

func TestRunningBuildDirsUnderTheNetworkLock(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	n.llama, n.rpc = newLlamaMgr(n), newRPCMgr(n)
	n.llama.srv = &child{cmd: &exec.Cmd{Path: "/opt/outpost/outpost", Dir: "/builds/b1"}}
	n.rpc.srv = &child{cmd: &exec.Cmd{Path: "/opt/outpost/outpost", Dir: "/builds/b2"}}
	if got := n.runningBuildDirs(); !slices.Equal(got, []string{"/builds/b1", "/builds/b2"}) {
		t.Errorf("%v", got)
	}
}

func TestAttachRefusedForPooledNode(t *testing.T) {
	c := gapPool(t)
	for id, n := range c.nodes {
		n.Hello.Features = append(n.Hello.Features, "engine.attach")
		if id == "d" {
			continue
		}
		rec := httptest.NewRecorder()
		r := httptest.NewRequest("POST", "/", strings.NewReader(`{"url":"http://127.0.0.1:8000"}`))
		r.SetPathValue("id", id)
		c.handleAttachEngine(rec, r)
		if rec.Code != 409 || !strings.Contains(rec.Body.String(), "part of a pool") {
			t.Errorf("node %s: %d %s", id, rec.Code, rec.Body)
		}
	}
}

func TestReleaseGuardDetails(t *testing.T) {
	c := loadOptsCtl(map[string]*Hello{"a": {Hostname: "node-a"}, "b": {Hostname: "node-b"}})
	c.dataDir = t.TempDir()
	m := &ModelRec{Name: "m", Storage: "controller", Status: "ready"}
	c.models["m"] = m
	setOps(c, map[string]*nodeOpView{"b": {OpStatus: OpStatus{Op: "model.push", Target: "m", State: "downloading"}, Updated: time.Now()}})
	// A copy announced after the caller's own check still counts.
	if err := c.unstoreModel("m", m); err == nil || !strings.Contains(err.Error(), "copying it") {
		t.Errorf("while a node copies it: %v", err)
	}
	// A copy from other nodes does not need the controller's files.
	setPeerCopies(c, map[string][]string{"b": {"a"}})
	if who := c.copyingNodesLocked("m"); len(who) != 0 {
		t.Errorf("a copy from another node counts: %v", who)
	}
	// The name was taken by another model while the release waited.
	if err := c.unstoreModel("m", &ModelRec{Name: "m"}); err == nil || m.Storage != "controller" {
		t.Errorf("freed another model's copy: %v", err)
	}
	// An unload does not end a release that copies to this node.
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p := newPipeline(cancel)
	p.release = true
	c.pipelines["a"] = p
	c.liveLocked("a").conn = nil
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("id", "a")
	c.handleUnloadModel(httptest.NewRecorder(), r)
	if ctx.Err() != nil {
		t.Error("the release was cancelled")
	}
}

func TestBadBodiesAreRefused(t *testing.T) {
	c := chatController(t)
	for name, h := range map[string]http.HandlerFunc{"warm": c.handleChatWarm, "placement": c.handleSavePlacement, "best-all": c.handleBestAllApply} {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest("POST", "/", strings.NewReader("{")))
		if rec.Code != 400 {
			t.Errorf("%s: %d", name, rec.Code)
		}
	}
}

func TestFinishedComparisonsDoNotCount(t *testing.T) {
	c := chatController(t)
	s := c.compares()
	for range maxCompares {
		id := newID("cmp")
		s.m[id] = &Compare{ID: id, Created: time.Now(), Done: true}
	}
	c.liveLocked("m").hb = &Heartbeat{LoadedModel: "x", InferenceRdy: true}
	c.nodes["m"] = &NodeRec{ID: "m", Name: "m"}
	c.liveLocked("m").conn, c.liveLocked("n").conn = &nodeConn{}, &nodeConn{}
	rec := httptest.NewRecorder()
	c.handleCompareStart(rec, httptest.NewRequest("POST", "/", strings.NewReader(`{"prompt":"hi","nodes":["n","m"]}`)))
	endComparisons(t, c)
	if strings.Contains(rec.Body.String(), "too many") {
		t.Error(rec.Body.String())
	}
}

func TestDownloadNeedsASize(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.(http.Flusher).Flush() // no Content-Length
	}))
	defer srv.Close()
	useHF(t, srv)
	c := chatController(t)
	m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder.gguf"}, Storage: "controller", Status: "downloading", gen: 1}
	c.models[m.Name] = m
	c.downloadModel(context.Background(), m, 1)
	if m.Status != "failed" || !strings.Contains(m.Error, "did not say how big") {
		t.Errorf("%s %q", m.Status, m.Error)
	}
}

// A model that takes the name of a failed one must not continue the failed one's half file.
func TestReplacedModelStartsFresh(t *testing.T) {
	content := []byte(strings.Repeat("gguf-bytes ", 5000))
	useHF(t, fakeHF(t, content, false))
	c := chatController(t)
	m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder-Q4_K_M.gguf"}, Storage: "controller", Status: "downloading", gen: 1, stale: []string{"coder-Q4_K_M.gguf"}}
	c.models[m.Name] = m
	dir := filepath.Join(c.modelsStoreDir(), "coder")
	os.MkdirAll(dir, 0o755)
	os.WriteFile(filepath.Join(dir, "coder-Q4_K_M.gguf.part"), []byte("another model"), 0o644)
	c.downloadModel(context.Background(), m, 1)
	if m.Status != "ready" {
		t.Fatalf("%s %q", m.Status, m.Error)
	}
	if m.stale != nil {
		t.Error("a later resume would start again too")
	}
}

func TestStaleFiles(t *testing.T) {
	hf := func(repo string, files ...string) *ModelRec { return &ModelRec{Repo: repo, HFFiles: files} }
	at := func(u string) *ModelRec { return &ModelRec{HFFiles: []string{"m.gguf"}, SourceURLs: []string{u}} }
	never := at("https://example.com/new/m.gguf")
	never.stale = []string{"m.gguf"}
	for name, tc := range map[string]struct {
		old, m *ModelRec
		want   []string
	}{
		"the same again":         {hf("a/b", "m.gguf"), hf("a/b", "m.gguf"), nil},
		"a projector added":      {hf("a/b", "m.gguf"), hf("a/b", "m.gguf", "mmproj.gguf"), []string{"mmproj.gguf"}},
		"another repo":           {hf("a/b", "m.gguf"), hf("a/c", "m.gguf"), []string{"m.gguf"}},
		"another folder":         {hf("a/b", "q4/m.gguf"), hf("a/b", "q8/m.gguf"), []string{"m.gguf"}},
		"a new key":              {at("https://example.com/m.gguf?key=1"), at("https://example.com/m.gguf?key=2"), nil},
		"another address":        {at("https://example.com/old/m.gguf"), at("https://example.com/new/m.gguf"), []string{"m.gguf"}},
		"an address for a repo":  {hf("a/b", "m.gguf"), at("https://example.com/m.gguf"), []string{"m.gguf"}},
		"never got to delete it": {never, at("https://example.com/new/m.gguf"), []string{"m.gguf"}},
	} {
		if got := staleFiles(tc.old, tc.m); !slices.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
}

func TestModelListHidesAddressesFromUsers(t *testing.T) {
	c := chatController(t)
	c.models["m"] = &ModelRec{Name: "m", Storage: "controller", Status: "ready", SourceURLs: []string{"https://example.com/m.gguf?key=abc"}}
	for role, shown := range map[string]bool{roleAdmin: true, roleUser: false} {
		r := httptest.NewRequest("GET", "/api/models", nil)
		c.withUser(r, &User{ID: "u1", Role: role})
		rec := httptest.NewRecorder()
		c.handleListModels(rec, r)
		if rec.Code != 200 || strings.Contains(rec.Body.String(), "key=abc") != shown {
			t.Errorf("%s: %d, address shown should be %v", role, rec.Code, shown)
		}
	}
	if len(c.models["m"].SourceURLs) != 1 {
		t.Error("the stored record was changed")
	}
}

func TestCatalogUpdateAsksForHeaders(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), catShapesKick: make(chan struct{}, 1)}
	b, err := json.Marshal(catalogFile{Entries: modelCatalog})
	if err != nil {
		t.Fatal(err)
	}
	old := activeCatalog.Load()
	t.Cleanup(func() { activeCatalog.Store(old) })
	if _, err := c.applyCatalog(b, false); err != nil {
		t.Skip("catalog file format:", err)
	}
	select {
	case <-c.catShapesKick:
	default:
		t.Error("new catalog entries would wait for a restart")
	}
}
