package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"
)

func ggufBytes(n int, fill byte) []byte {
	b := bytes.Repeat([]byte{fill}, n)
	copy(b, "GGUF")
	return b
}

func do(t *testing.T, h http.HandlerFunc, method, target, name, idx, body string) (int, map[string]any) {
	t.Helper()
	r := httptest.NewRequest(method, target, strings.NewReader(body))
	r.SetPathValue("name", name)
	r.SetPathValue("index", idx)
	w := httptest.NewRecorder()
	h(w, r)
	var out map[string]any
	_ = json.Unmarshal(w.Body.Bytes(), &out)
	return w.Code, out
}

func TestCheckUploadFiles(t *testing.T) {
	ok := [][]uploadFile{
		{{"a.gguf", 100}},
		{{"m-00002-of-00002.gguf", 100}, {"m-00001-of-00002.gguf", 100}},
		{{"a.gguf", 100}, {"mmproj-a.gguf", 50}},
	}
	for _, f := range ok {
		if _, msg := checkUploadFiles(f); msg != "" {
			t.Errorf("%v refused: %s", f, msg)
		}
	}
	bad := [][]uploadFile{
		nil, {{"a.bin", 100}}, {{"../a.gguf", 100}}, {{"a.gguf", 0}}, {{"a.gguf", 100}, {"a.gguf", 100}},
		{{"m-00001-of-00003.gguf", 100}, {"m-00002-of-00003.gguf", 100}},
		{{"m-00001-of-00002.gguf", 100}, {"other.gguf", 100}},
		{{"mmproj-a.gguf", 100}}, {{"a.gguf", 100}, {"mmproj-a.gguf", 5}, {"mmproj-b.gguf", 5}},
	}
	for _, f := range bad {
		if _, msg := checkUploadFiles(f); msg == "" {
			t.Errorf("%v accepted", f)
		}
	}
}

func TestUploadResumeAndReady(t *testing.T) {
	c := chatController(t)
	data := ggufBytes(1000, 'x')
	start := func() (int, map[string]any) {
		return do(t, c.handleUploadStart, "POST", "/", "", "", `{"files":[{"name":"mine.gguf","size":1000}]}`)
	}
	if code, out := start(); code != 200 || out["name"] != "mine" {
		t.Fatalf("start: %d %v", code, out)
	}
	chunk := func(off int, b []byte) (int, map[string]any) {
		return do(t, c.handleUploadChunk, "PUT", "/?offset="+strconv.Itoa(off), "mine", "0", string(b))
	}
	if code, out := chunk(0, data[:400]); code != 200 || out["have"].(float64) != 400 || out["done"] == true {
		t.Fatalf("first chunk: %d %v", code, out)
	}
	// a page reload: the same files continue from what the controller has
	if code, out := start(); code != 200 || out["have"].([]any)[0].(float64) != 400 {
		t.Fatalf("restart: %d %v", code, out)
	}
	if code, out := chunk(100, data[100:300]); code != 409 || out["have"].(float64) != 400 {
		t.Fatalf("wrong offset: %d %v", code, out)
	}
	if code, out := chunk(400, append(append([]byte{}, data[400:]...), 'z')); code != 400 {
		t.Fatalf("too much data accepted: %d %v", code, out)
	}
	if st, _ := os.Stat(filepath.Join(c.modelsStoreDir(), "mine", "mine.gguf.part")); st == nil || st.Size() != 400 {
		t.Fatal("an overflowing chunk must leave the file as it was")
	}
	// the overflow above dropped the running checksum, so this file is checked in the background
	if code, out := chunk(400, data[400:]); code != 200 || out["done"] != true {
		t.Fatalf("last chunk: %d %v", code, out)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models["mine"].Status == "ready" })
	sum := sha256.Sum256(data)
	m := c.models["mine"]
	if m.Status != "ready" || m.Files[0].SHA256 != hex.EncodeToString(sum[:]) || m.Source != "upload" {
		t.Fatalf("record: %+v", m)
	}
	if code, _ := start(); code != 409 {
		t.Fatal("a finished upload's name must be taken")
	}
	if err := c.unstoreModel("mine", nil); err == nil {
		t.Fatal("an uploaded model's controller copy was released")
	}
}

func TestUploadRejectsNonGGUF(t *testing.T) {
	c := chatController(t)
	do(t, c.handleUploadStart, "POST", "/", "", "", `{"files":[{"name":"x.gguf","size":50}]}`)
	code, _ := do(t, c.handleUploadChunk, "PUT", "/?offset=0", "x", "0", strings.Repeat("a", 50))
	if code != 400 {
		t.Fatal("a file without the GGUF magic was accepted")
	}
	if _, err := os.Stat(filepath.Join(c.modelsStoreDir(), "x", "x.gguf.part")); err == nil {
		t.Fatal("rejected file left behind")
	}
	if _, err := os.Stat(filepath.Join(c.modelsStoreDir(), "x")); c.models["x"] != nil || err == nil {
		t.Fatal("a refused upload must not stay in the library, asking for the same file again")
	}
	// a folder with a model somebody copied there by hand is left alone
	mine := filepath.Join(c.modelsStoreDir(), "x", "mine.gguf")
	os.MkdirAll(filepath.Dir(mine), 0o755)
	os.WriteFile(mine, ggufBytes(20, 'x'), 0o600)
	do(t, c.handleUploadStart, "POST", "/", "", "", `{"files":[{"name":"x.gguf","size":50}]}`)
	if code, _ := do(t, c.handleUploadChunk, "PUT", "/?offset=0", "x", "0", strings.Repeat("a", 50)); code != 400 || c.models["x"] != nil {
		t.Fatalf("refused upload into an existing folder: %d", code)
	}
	if _, err := os.Stat(mine); err != nil {
		t.Fatal("a refused upload deleted a file it did not bring")
	}
	// with more files the good ones stay, so the person can go on
	do(t, c.handleUploadStart, "POST", "/", "", "", `{"files":[{"name":"y-00001-of-00002.gguf","size":50},{"name":"y-00002-of-00002.gguf","size":50}]}`)
	if code, _ := do(t, c.handleUploadChunk, "PUT", "/?offset=0", "y", "1", strings.Repeat("a", 50)); code != 400 || c.models["y"] == nil {
		t.Fatalf("one bad part of two: %d, kept: %v", code, c.models["y"] != nil)
	}
}

// rangeServer serves files like a real host: Range requests, optional redirect from /go.
func rangeServer(t *testing.T, files map[string][]byte) *httptest.Server {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/go" {
			http.Redirect(w, r, "/files/a.gguf", http.StatusFound)
			return
		}
		b, ok := files[strings.TrimPrefix(r.URL.Path, "/files/")]
		if !ok {
			http.NotFound(w, r)
			return
		}
		http.ServeContent(w, r, "f", time.Unix(0, 0), bytes.NewReader(b))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func TestProbeURLGuards(t *testing.T) {
	data := ggufBytes(5000, 'q')
	srv := rangeServer(t, map[string][]byte{"a.gguf": data, "junk.gguf": []byte(strings.Repeat("no", 100)), "x.bin": data})
	ctx := context.Background()
	if _, err := probeURL(ctx, urlClient(false), srv.URL+"/files/a.gguf"); err == nil || !strings.Contains(err.Error(), "local network") {
		t.Fatalf("a loopback address was allowed without asking: %v", err)
	}
	p, err := probeURL(ctx, urlClient(true), srv.URL+"/go") // follows the redirect, names the file from the final path
	if err != nil || p.Bytes != 5000 || p.File != "a.gguf" {
		t.Fatalf("probe: %+v %v", p, err)
	}
	for _, path := range []string{"/files/junk.gguf", "/files/x.bin", "/files/missing.gguf"} {
		if _, err := probeURL(ctx, urlClient(true), srv.URL+path); err == nil {
			t.Errorf("%s accepted", path)
		}
	}
	for _, bad := range []string{"ftp://x/a.gguf", "file:///etc/passwd", "https://user:pw@example.com/a.gguf", "example.com/a.gguf"} {
		if _, err := probeURL(ctx, urlClient(true), bad); err == nil {
			t.Errorf("%q accepted", bad)
		}
	}
}

func TestURLSplitParts(t *testing.T) {
	files := map[string][]byte{"m-00001-of-00002.gguf": ggufBytes(300, 'a'), "m-00002-of-00002.gguf": ggufBytes(200, 'b')}
	srv := rangeServer(t, files)
	parts, err := probeModelURL(context.Background(), urlClient(true), srv.URL+"/files/m-00001-of-00002.gguf")
	if err != nil || len(parts) != 2 || parts[1].Bytes != 200 {
		t.Fatalf("%+v %v", parts, err)
	}
	if _, err := probeModelURL(context.Background(), urlClient(true), srv.URL+"/files/m-00002-of-00002.gguf"); err == nil {
		t.Fatal("part 2 alone was accepted")
	}
}

func TestDownloadFromURLEndToEnd(t *testing.T) {
	data := ggufBytes(20000, 'k')
	sum := sha256.Sum256(data)
	srv := rangeServer(t, map[string][]byte{"a.gguf": data})
	for _, wrong := range []bool{false, true} {
		c := chatController(t)
		m := &ModelRec{Added: time.Now(), Ctx: 8192, Storage: "direct"}
		want := hex.EncodeToString(sum[:])
		if wrong {
			want = strings.Repeat("0", 64)
		}
		if err := c.prepareURLModel(context.Background(), m, srv.URL+"/files/a.gguf", want, "", true); err != nil {
			t.Fatal(err)
		}
		if m.Name != "a" || m.Source != "url" || m.Storage != "controller" || len(m.SourceURLs) != 1 {
			t.Fatalf("record: %+v", m)
		}
		c.mu.Lock()
		c.models[m.Name] = m
		m.gen = 1
		c.mu.Unlock()
		c.downloadModel(context.Background(), m, 1)
		c.mu.Lock()
		status, errMsg := m.Status, m.Error
		c.mu.Unlock()
		if wrong && (status != "failed" || !strings.Contains(errMsg, "you gave")) {
			t.Fatalf("wrong checksum: %s %q", status, errMsg)
		}
		if !wrong && (status != "ready" || m.Files[0].SHA256 != hex.EncodeToString(sum[:])) {
			t.Fatalf("download: %s %q", status, errMsg)
		}
	}
	if err := (&Controller{}).prepareURLModel(context.Background(), &ModelRec{}, srv.URL+"/files/a.gguf", "nothex", "", true); err == nil {
		t.Fatal("a bad SHA-256 was accepted")
	}
}

// A paused download keeps its partial file; Resume finishes it, and a stale run cannot touch the record.
func TestPauseAndResumeDownload(t *testing.T) {
	data := ggufBytes(200000, 'p')
	var mu sync.Mutex
	hold, held := true, make(chan struct{}, 4)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		stall := hold
		mu.Unlock()
		if r.Method == "GET" && r.Header.Get("Range") == "bytes=0-3" || !stall {
			http.ServeContent(w, r, "f", time.Unix(0, 0), bytes.NewReader(data))
			return
		}
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data[:50000])
		w.(http.Flusher).Flush()
		held <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	c := chatController(t)
	m := &ModelRec{Added: time.Now(), Ctx: 8192}
	if err := c.prepareURLModel(context.Background(), m, srv.URL+"/files/a.gguf", "", "slow", true); err != nil {
		t.Fatal(err)
	}
	c.mu.Lock()
	c.models[m.Name] = m
	c.startModelWorkLocked(m)
	c.mu.Unlock()
	waitChan(t, held, "the download to start")
	part := filepath.Join(c.modelsStoreDir(), "slow", "a.gguf.part")
	waitFor(t, func() bool { st, err := os.Stat(part); return err == nil && st.Size() > 0 })
	if code, _ := do(t, c.handlePauseModel, "POST", "/", "slow", "", ""); code != 200 {
		t.Fatal("pause refused")
	}
	time.Sleep(300 * time.Millisecond)
	c.mu.Lock()
	status, errMsg := m.Status, m.Error
	c.mu.Unlock()
	if status != "paused" || errMsg != "" {
		t.Fatalf("after pause: %s %q", status, errMsg)
	}
	if st, err := os.Stat(part); err != nil || st.Size() == 0 {
		t.Fatalf("the partial file was not kept: %v", err)
	}
	mu.Lock()
	hold = false
	mu.Unlock()
	if code, _ := do(t, c.handleResumeModel, "POST", "/", "slow", "", ""); code != 200 {
		t.Fatal("resume refused")
	}
	for i := 0; i < 100; i++ {
		c.mu.Lock()
		status = m.Status
		c.mu.Unlock()
		if status == "ready" {
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	if status != "ready" {
		t.Fatalf("not ready after resume: %s %s", status, m.Error)
	}
	got, _ := os.ReadFile(filepath.Join(c.modelsStoreDir(), "slow", "a.gguf"))
	if !bytes.Equal(got, data) {
		t.Fatal("resumed file differs")
	}
	if code, _ := do(t, c.handlePauseModel, "POST", "/", "slow", "", ""); code != 409 {
		t.Fatal("a finished model can be paused")
	}
}

func TestRestartTurnsDownloadsIntoPaused(t *testing.T) {
	c := chatController(t)
	m := &ModelRec{Name: "big", Storage: "controller", Status: "downloading", Repo: "a/b", HFFiles: []string{"big.gguf"}}
	c.saveModelLocked(m)
	c.loadModels()
	if got := c.models["big"]; got.Status != "paused" {
		t.Fatalf("status after restart: %s", got.Status)
	}
	d := &ModelRec{Name: "dir", Storage: "direct", Status: "resolving", Repo: "a/b"}
	c.saveModelLocked(d)
	c.loadModels()
	if c.models["dir"].Status != "failed" {
		t.Fatal("a direct model that was resolving must fail as before")
	}
	_ = fmt.Sprint
}

// The node stops a running download on model.fetch.stop and keeps the partial file.
func TestNodeStopFetchKeepsPartial(t *testing.T) {
	data := ggufBytes(100000, 's')
	started := make(chan struct{}, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		w.Write(data[:30000])
		w.(http.Flusher).Flush()
		started <- struct{}{}
		<-r.Context().Done()
	}))
	defer srv.Close()
	n := testNode(t)
	sum := sha256.Sum256(data)
	f := ModelFetchFile{ModelFile: ModelFile{Path: "s.gguf", Bytes: int64(len(data)), SHA256: hex.EncodeToString(sum[:])}, URL: srv.URL + "/m/resolve/main/s.gguf"}
	done := make(chan struct{})
	go func() {
		n.fetchModel(ModelFetch{Name: "s", Base: srv.URL, Files: []ModelFetchFile{f}})
		close(done)
	}()
	waitChan(t, started, "the download to start")
	waitFor(t, func() bool {
		st, err := os.Stat(filepath.Join(n.modelsDir(), "s", "s.gguf.part"))
		return err == nil && st.Size() > 0
	})
	n.stopFetch("s")
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("fetchModel did not stop")
	}
	if st, err := os.Stat(filepath.Join(n.modelsDir(), "s", "s.gguf.part")); err != nil || st.Size() == 0 {
		t.Fatalf("partial file not kept: %v", err)
	}
	if _, err := n.modelManifest("s"); err == nil {
		t.Fatal("a stopped download left a manifest")
	}
}

// A clean upload gets its checksum from the running hash: ready on the last chunk, no second read of the file.
func TestUploadReadyOnLastChunk(t *testing.T) {
	c := chatController(t)
	data := ggufBytes(900, 'y')
	do(t, c.handleUploadStart, "POST", "/", "", "", `{"files":[{"name":"clean.gguf","size":900}]}`)
	for _, off := range []int{0, 300, 600} {
		code, out := do(t, c.handleUploadChunk, "PUT", "/?offset="+strconv.Itoa(off), "clean", "0", string(data[off:off+300]))
		if code != 200 || (off == 600) != (out["ready"] == true) {
			t.Fatalf("offset %d: %d %v", off, code, out)
		}
	}
	sum := sha256.Sum256(data)
	if c.models["clean"].Files[0].SHA256 != hex.EncodeToString(sum[:]) {
		t.Fatal("checksum from the running hash is wrong")
	}
}

// A node's "paused" state ends a wait for its download at once, as a final state.
func TestWaitEndsOnPausedDownload(t *testing.T) {
	c := chatController(t)
	c.nodeOps = map[string]*nodeOpView{}
	c.conns["n"] = &nodeConn{}
	c.setNodeOp("n", OpStatus{Op: "model.fetch", Target: "m", State: "downloading"})
	go func() {
		time.Sleep(100 * time.Millisecond)
		c.setNodeOp("n", OpStatus{Op: "model.fetch", Target: "m", State: "paused"})
	}()
	if err := c.waitNodeOp(context.Background(), "n", "model.fetch", "m", 5*time.Second); err != errDownloadPaused {
		t.Fatalf("got %v", err)
	}
}
