package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// pictureHub is a stand-in Hugging Face with every file of the picture models, each a few bytes long. It counts the files
// that were read, and holds or refuses them when told to.
type pictureHub struct {
	mu    sync.Mutex
	gets  int
	fail  bool
	hold  chan struct{}
	paths map[string]string // repository/path -> what is in it
}

func newPictureHub(t *testing.T, c *Controller) *pictureHub {
	h := &pictureHub{paths: map[string]string{}}
	for i := range imageCatalog {
		for _, f := range imageCatalog[i].Files {
			h.paths[f.Repo+"/"+f.Match] = "GGUF " + f.Repo + " " + f.Match
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if repo, ok := strings.CutPrefix(r.URL.Path, "/api/models/"); ok {
			repo, _, _ = strings.Cut(repo, "/tree/")
			out := []map[string]any{}
			for p, b := range h.paths {
				if f, ok := strings.CutPrefix(p, repo+"/"); ok {
					sum := sha256.Sum256([]byte(b))
					out = append(out, map[string]any{"type": "file", "path": f, "size": len(b), "lfs": map[string]any{"oid": hex.EncodeToString(sum[:]), "size": len(b)}})
				}
			}
			json.NewEncoder(w).Encode(out)
			return
		}
		b, ok := h.paths[strings.TrimPrefix(strings.Replace(r.URL.Path, "/resolve/main/", "/", 1), "/")]
		h.mu.Lock()
		fail, hold := h.fail, h.hold
		if r.Method == "GET" {
			h.gets++
		}
		h.mu.Unlock()
		if !ok || fail {
			w.WriteHeader(404)
			return
		}
		if r.Method == "GET" && hold != nil {
			<-hold
		}
		http.ServeContent(w, r, "", time.Time{}, strings.NewReader(b))
	}))
	t.Cleanup(srv.Close)
	c.settings.ModelSource = srv.URL
	return h
}

func (h *pictureHub) read() int { h.mu.Lock(); defer h.mu.Unlock(); return h.gets }

func pictureStore(t *testing.T, share bool) (*Controller, *pictureHub, string, *ImageModelDef, func() []string) {
	old := pictureWaitTick
	pictureWaitTick = 10 * time.Millisecond
	t.Cleanup(func() { pictureWaitTick = old })
	c := sdPrepController(t)
	h := newPictureHub(t, c)
	root := ""
	if share {
		root = t.TempDir()
		c.settings.ModelShares = []ModelShare{{ID: "s1", Name: "NAS", Path: root}}
		c.setShares(c.settings.ModelShares)
		c.scanAllShares()
		req := httptest.NewRequest("POST", "/", strings.NewReader(`{"downloads":true}`))
		req.SetPathValue("id", "s1")
		rr := httptest.NewRecorder()
		if c.handleShareUpdate(rr, req); rr.Code != 200 {
			t.Fatalf("%d %s", rr.Code, rr.Body)
		}
	}
	d := imageModel("flux2-klein-4b-q8")
	hl := c.nodes["n"].Hello
	hl.Features = append(hl.Features, featGenTune, featGenInput)
	hl.SDRuntime = &RuntimeInfo{Build: "master-1352-a", Variant: "linux-x64-vulkan"}
	return c, h, root, d, sdNode(t, c, "n", func(string) string { return "" })
}

func (c *Controller) testModel(name string) ModelRec {
	c.mu.Lock()
	defer c.mu.Unlock()
	if m := c.models[name]; m != nil {
		return ModelRec{Name: m.Name, Status: m.Status, Error: m.Error, Files: m.Files, Share: m.Share, Storage: m.Storage, HFFiles: m.HFFiles, HFRepos: m.HFRepos, Picture: m.Picture}
	}
	return ModelRec{}
}

// The first node that needs a picture model has it downloaded into the network folder, once, and copies it from there.
func TestPictureModelIsKeptInTheNetworkFolder(t *testing.T) {
	c, h, root, d, seen := pictureStore(t, true)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	for range 2 {
		if err := c.ensureSDOnNode(ctx, "n", d); err != nil {
			t.Fatal(err)
		}
	}
	m := c.testModel(d.Dir())
	if m.Status != "ready" || m.Share != "s1" || !m.Picture || len(m.Files) != len(d.Files) || h.read() != len(d.Files) {
		t.Fatalf("%d files read, %+v", h.read(), m)
	}
	for i, f := range m.Files {
		b, err := os.ReadFile(filepath.Join(root, d.Dir(), f.Path))
		if err != nil || string(b) != h.paths[d.Files[i].Repo+"/"+m.HFFiles[i]] || m.HFRepos[i] != d.Files[i].Repo {
			t.Errorf("%s: %q %v", f.Path, b, err)
		}
	}
	if s := seen(); len(s) != 2 || !strings.HasPrefix(s[0], "model.push") || !strings.Contains(s[0], m.Files[0].SHA256) {
		t.Fatalf("sent to the node: %v", s)
	}

	// The folder is read again: files of any kind are still there, and none is offered as a chat model.
	c.scanAllShares()
	c.applyShareState()
	if m := c.testModel(d.Dir()); m.Status != "ready" {
		t.Errorf("after a scan: %s %s", m.Status, m.Error)
	}
	if f := c.foundModels(); len(f) != 0 {
		t.Errorf("offered: %+v", f)
	}
	os.Remove(filepath.Join(root, d.Dir(), m.Files[1].Path)) // a .safetensors
	time.Sleep(5 * time.Millisecond)
	c.scanAllShares()
	c.applyShareState()
	if m := c.testModel(d.Dir()); m.Status != "failed" {
		t.Errorf("with a file gone: %s", m.Status)
	}

	// It is read back after a restart as what it is.
	c.modelSavedNow(d.Dir())
	p := c.modelRecordPath(d.Dir())
	b, _ := os.ReadFile(p)
	var rec map[string]any
	json.Unmarshal(b, &rec)
	delete(rec, "hf_repos") // an older version does not know them, and saved the record
	b, _ = json.Marshal(rec)
	os.WriteFile(p, b, 0o644)
	c.mu.Lock()
	c.models = map[string]*ModelRec{}
	c.mu.Unlock()
	c.loadModels()
	if m := c.testModel(d.Dir()); !m.Picture || len(m.HFRepos) != len(d.Files) {
		t.Errorf("after a restart: %+v", m)
	}
}

// Without a folder for downloads each node fetches a picture model itself, as before, until a person stores it.
func TestPictureModelWithoutANetworkFolder(t *testing.T) {
	c, h, _, d, seen := pictureStore(t, false)
	ctx := context.Background()
	if err := c.ensureSDOnNode(ctx, "n", d); err != nil {
		t.Fatal(err)
	}
	if s := seen(); len(s) != 1 || !strings.HasPrefix(s[0], "model.fetch") || h.read() != 0 || strings.Contains(s[0], "repoPath") {
		t.Fatalf("sent %v", s)
	}
	req := httptest.NewRequest("POST", "/", nil)
	req.SetPathValue("id", d.ID)
	rr := httptest.NewRecorder()
	if c.handleImageStore(rr, req); rr.Code != 202 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if err := c.ensureSDOnNode(ctx, "n", d); err != nil { // waits for it
		t.Fatal(err)
	}
	if s := seen(); len(s) != 2 || !strings.HasPrefix(s[1], "model.push") {
		t.Errorf("sent %v", s)
	}
	if _, err := os.Stat(filepath.Join(c.modelsStoreDir(), d.Dir(), c.testModel(d.Dir()).Files[0].Path)); err != nil {
		t.Error(err)
	}
	c.freeControllerCopy("n", d.Dir())
	if m := c.testModel(d.Dir()); m.Storage != "controller" {
		t.Error("the copy was freed: there is no way back for it")
	}
}

// Trouble with the library's copy does not stop a picture: the node fetches the model itself.
func TestPictureModelFallsBackToTheNode(t *testing.T) {
	c, h, _, d, seen := pictureStore(t, true)
	h.mu.Lock()
	h.fail = true
	h.mu.Unlock()
	if err := c.ensureSDOnNode(context.Background(), "n", d); err != nil {
		t.Fatal(err)
	}
	if s := seen(); len(s) != 1 || !strings.HasPrefix(s[0], "model.fetch") || c.testModel(d.Dir()).Status != "failed" {
		t.Fatalf("a failed download: %v, %+v", s, c.testModel(d.Dir()))
	}
	h.mu.Lock()
	h.fail = false
	h.mu.Unlock()
	if _, err := c.storePicture(context.Background(), d, true); err != nil { // Retry
		t.Fatal(err)
	}
	waitFor(t, func() bool { return c.testModel(d.Dir()).Status == "ready" })
	c.mu.Lock()
	c.models[d.Dir()].Offline = true
	c.mu.Unlock()
	if err := c.ensureSDOnNode(context.Background(), "n", d); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	m := c.models[d.Dir()]
	m.Offline, m.Files = false, []ModelFile{{Path: "other.gguf"}} // of another version of Outpost
	c.mu.Unlock()
	if err := c.ensureSDOnNode(context.Background(), "n", d); err != nil {
		t.Fatal(err)
	}
	if s := seen(); len(s) != 3 || !strings.HasPrefix(s[1], "model.fetch") || !strings.HasPrefix(s[2], "model.fetch") {
		t.Errorf("the folder away, then other files: %v", s)
	}
}

// A copy that cannot be sent (its files are damaged, or the folder went away just now) is no reason to make no picture.
func TestPictureModelThatCannotBeCopied(t *testing.T) {
	c, _, _, d, _ := pictureStore(t, true)
	seen := sdNode(t, c, "n", func(kind string) string {
		if kind == "model.push" {
			return "the copy is damaged"
		}
		return ""
	})
	if err := c.ensureSDOnNode(context.Background(), "n", d); err != nil {
		t.Fatal(err)
	}
	if s := seen(); len(s) != 2 || !strings.HasPrefix(s[0], "model.push") || !strings.HasPrefix(s[1], "model.fetch") {
		t.Errorf("sent %v", s)
	}
}

// Cancelling the picture ends the wait, not the download; pausing the download sends the node to fetch the model itself.
func TestPictureWaitsForTheDownloadToTheFolder(t *testing.T) {
	c, h, _, d, seen := pictureStore(t, true)
	h.hold = make(chan struct{})
	defer func() { // the held requests, or the server never closes
		h.mu.Lock()
		if h.hold != nil {
			close(h.hold)
		}
		h.mu.Unlock()
	}()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- c.ensureSDOnNode(ctx, "n", d) }()
	waitFor(t, func() bool { h.mu.Lock(); defer h.mu.Unlock(); return h.gets > 0 })
	cancel()
	if err := <-done; err == nil || c.testModel(d.Dir()).Status != "downloading" {
		t.Fatalf("cancelled: %v, %+v", err, c.testModel(d.Dir()))
	}
	go func() { done <- c.ensureSDOnNode(context.Background(), "n", d) }()
	time.Sleep(50 * time.Millisecond)
	req := httptest.NewRequest("POST", "/", nil)
	req.SetPathValue("name", d.Dir())
	rr := httptest.NewRecorder()
	if c.handlePauseModel(rr, req); rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if s := seen(); len(s) != 1 || !strings.HasPrefix(s[0], "model.fetch") {
		t.Errorf("paused: %v", s)
	}
}

// A picture model in the library is never taken for one that chats.
func TestPictureModelIsNoChatModel(t *testing.T) {
	c, _, _, d, _ := pictureStore(t, false)
	c.mu.Lock()
	m := &ModelRec{Name: d.Dir(), Label: d.Label, Storage: "controller", Source: sourcePicture, Status: "ready", Files: []ModelFile{{Path: "a.gguf", Bytes: 5}}, BytesTotal: 5}
	m.setKindFlags()
	c.models[m.Name] = m
	can, kind := c.canLoadOnLocked(m, "n"), m.kind()
	c.mu.Unlock()
	if can || kind != kindPicture || !isAuxName(m.Name) || !notChatModel(m) || validKind(kindPicture) {
		t.Errorf("can load %v, kind %s", can, kind)
	}
	if got, _ := c.findReadyModel(m.Name); got != nil {
		t.Error("the chat tools find it")
	}
	req := httptest.NewRequest("POST", "/", strings.NewReader(`{"name":"`+m.Name+`"}`))
	req.SetPathValue("id", "n")
	rr := httptest.NewRecorder()
	if c.handleLoadModel(rr, req); rr.Code != 409 || !strings.Contains(rr.Body.String(), "New image") {
		t.Errorf("%d %s", rr.Code, rr.Body)
	}
}
