package main

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestCleanShare(t *testing.T) {
	data := t.TempDir()
	others := []ModelShare{{ID: "a", Name: "NAS", Path: "/mnt/nas/models"}}
	bad := []string{"", "relative/models", "/", "/mnt/nas", "/mnt/nas/models/sub", data, filepath.Join(data, "models"), filepath.Dir(data)}
	if runtime.GOOS == "windows" {
		t.Skip("unix paths")
	}
	for _, p := range bad {
		if _, err := cleanShare(p, "", data, others); err == nil {
			t.Errorf("%q accepted", p)
		}
	}
	sh, err := cleanShare(" /mnt/other/gguf/ ", "", data, others)
	if err != nil || sh.Path != "/mnt/other/gguf" || sh.Name != "gguf" || len(sh.ID) != 8 {
		t.Fatalf("%+v %v", sh, err)
	}
	sh, _ = cleanShare("/srv/m", "a\x01very long name that goes on and on for more than forty", data, nil)
	if strings.ContainsRune(sh.Name, 1) || len([]rune(sh.Name)) != 40 {
		t.Fatalf("name %q", sh.Name)
	}
	many := make([]ModelShare, maxModelShares)
	for i := range many {
		many[i] = ModelShare{Path: "/srv/s" + string(rune('a'+i))}
	}
	if _, err := cleanShare("/srv/zz", "", data, many); err == nil {
		t.Fatal("more than the maximum accepted")
	}
	for _, rel := range []string{"../x", "/abs", "a/../../b", `a\b`} {
		if shareRelOK(rel) {
			t.Errorf("rel %q accepted", rel)
		}
	}
	if !shareRelOK("") || !shareRelOK("a/b") {
		t.Fatal("good rel refused")
	}
}

func TestScanShareTree(t *testing.T) {
	root := t.TempDir()
	mk := func(rel string, n int) {
		p := filepath.Join(root, filepath.FromSlash(rel))
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, ggufBytes(n, 'x'), 0o644)
	}
	mk("Solo-Q4_K_M.gguf", 100)
	mk("gemma/gemma-3-27b-Q4_K_M.gguf", 200)
	mk("gemma/gemma-3-27b-Q8_0.gguf", 300)
	mk("gemma/mmproj-BF16.gguf", 10)
	mk("gemma/mmproj-F16.gguf", 11)
	mk("big/Big-Q3-00001-of-00002.gguf", 50)
	mk("big/Big-Q3-00002-of-00002.gguf", 60)
	mk("broken/Broken-00001-of-00003.gguf", 50) // a part is missing
	mk(".hidden/Hidden.gguf", 10)
	mk("copying/Copying.gguf", 10)
	os.WriteFile(filepath.Join(root, "copying", "other.gguf.part"), []byte("x"), 0o644)
	mk("a/b/c/d/Deep4.gguf", 10)
	mk("a/b/c/d/e/Deep5.gguf", 10) // below the depth limit
	os.WriteFile(filepath.Join(root, "notes.txt"), []byte("hi"), 0o644)
	if runtime.GOOS != "windows" {
		os.Symlink(filepath.Join(root, "Solo-Q4_K_M.gguf"), filepath.Join(root, "Link.gguf"))
	}
	finds, sizes, unread, cut, err := scanShareTree(root)
	if err != nil || cut || len(unread) != 0 {
		t.Fatal(err, cut, unread)
	}
	got := map[string]shareFind{}
	for _, f := range finds {
		got[f.Name] = f
	}
	want := []string{"solo-q4_k_m", "gemma-3-27b-q4_k_m", "gemma-3-27b-q8_0", "big-q3", "deep4"}
	if len(got) != len(want) {
		t.Fatalf("finds: %+v", finds)
	}
	for _, w := range want {
		if _, ok := got[w]; !ok {
			t.Fatalf("missing %s in %+v", w, finds)
		}
	}
	g := got["gemma-3-27b-q8_0"]
	if g.Dir != "gemma" || len(g.Files) != 2 || g.Files[1].Path != "mmproj-F16.gguf" || g.Bytes != int64(len(ggufBytes(300, 'x'))+len(ggufBytes(11, 'x'))) {
		t.Fatalf("gemma: %+v", g)
	}
	if b := got["big-q3"]; len(b.Files) != 2 || b.Dir != "big" {
		t.Fatalf("split: %+v", b)
	}
	if got["deep4"].Dir != "a/b/c/d" {
		t.Fatalf("deep: %+v", got["deep4"])
	}
	if sizes["gemma/gemma-3-27b-Q4_K_M.gguf"] == 0 {
		t.Fatalf("sizes: %v", sizes)
	}
	if _, _, _, _, err := scanShareTree(filepath.Join(root, "nope")); !os.IsNotExist(err) {
		t.Fatalf("missing root: %v", err)
	}
}

// shareController is a test controller with one network folder that holds one model.
func shareController(t *testing.T) (*Controller, string, ModelShare) {
	c := chatController(t)
	root := t.TempDir()
	os.MkdirAll(filepath.Join(root, "qwen"), 0o755)
	os.WriteFile(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf"), ggufBytes(800, 'q'), 0o644)
	sh := ModelShare{ID: "s1", Name: "NAS", Path: root}
	c.settings.ModelShares = []ModelShare{sh}
	c.setShares(c.settings.ModelShares)
	c.scanAllShares()
	return c, root, sh
}

func TestAdoptFromShareKeepsFilesInPlace(t *testing.T) {
	c, root, _ := shareController(t)
	found := c.foundModels()
	if len(found) != 1 || found[0].Where != "share" || found[0].ShareName != "NAS" || found[0].Dir != "qwen" {
		t.Fatalf("found: %+v", found)
	}
	body, _ := json.Marshal(map[string]string{"where": "share", "share": "s1", "dir": "qwen", "name": found[0].Name})
	rr := httptest.NewRecorder()
	c.handleAdoptModel(rr, httptest.NewRequest("POST", "/api/models/adopt", bytes.NewReader(body)))
	if rr.Code != 200 {
		t.Fatalf("adopt: %d %s", rr.Code, rr.Body)
	}
	name := found[0].Name
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[name].Status == "ready" })
	c.mu.Lock()
	m := c.models[name]
	if m.Source != "share" || m.Storage != "controller" || m.Pinned || m.Files[0].SHA256 == "" || m.ShareDir != "qwen" {
		t.Fatalf("record: %+v", m)
	}
	c.mu.Unlock()
	// nothing was copied into the controller's store, and the share is unchanged
	if _, err := os.Stat(filepath.Join(c.modelsStoreDir(), name, "Qwen3-8B-Q4_K_M.gguf")); err == nil {
		t.Fatal("the file was copied to the controller")
	}
	if _, err := os.Stat(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf")); err != nil {
		t.Fatal("the file left the share")
	}
	if len(c.foundModels()) != 0 {
		t.Fatal("still listed as found")
	}
	// removing it from the library leaves the share alone
	req := httptest.NewRequest("DELETE", "/api/models/"+name, nil)
	req.SetPathValue("name", name)
	rr = httptest.NewRecorder()
	c.handleDeleteModel(rr, req)
	time.Sleep(100 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf")); err != nil {
		t.Fatal("remove deleted the file on the share")
	}
}

func adoptShareModel(t *testing.T, c *Controller) *ModelRec {
	t.Helper()
	f := c.foundModels()[0]
	if msg := c.adoptFromShare(&f); msg != "" {
		t.Fatal(msg)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[f.Name].Status == "ready" })
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.models[f.Name]
}

func TestShareModelServedAndOffline(t *testing.T) {
	c, root, _ := shareController(t)
	m := adoptShareModel(t, c)
	key := addTestNodeKey(t, c)
	serve := func() *httptest.ResponseRecorder {
		req := httptest.NewRequest("GET", "/api/node/models/"+m.Name+"/0", nil)
		req.Header.Set("Authorization", "Bearer "+key)
		req.SetPathValue("name", m.Name)
		req.SetPathValue("index", "0")
		rr := httptest.NewRecorder()
		c.handleServeModelFile(rr, req)
		return rr
	}
	if rr := serve(); rr.Code != 200 || rr.Body.Len() != int(m.Files[0].Bytes) {
		t.Fatalf("serve: %d %d", rr.Code, rr.Body.Len())
	}
	// the share goes away (unmounted): its models are offline and are not served
	moved := root + "-gone"
	if err := os.Rename(root, moved); err != nil {
		t.Fatal(err)
	}
	c.scanAllShares()
	c.mu.Lock()
	off, st := m.Offline, m.Status
	c.mu.Unlock()
	if !off || st != "ready" {
		t.Fatalf("offline %v status %s", off, st)
	}
	if rr := serve(); rr.Code != 503 {
		t.Fatalf("served while offline: %d", rr.Code)
	}
	if s := c.shareStatuses(); s[0].State != "missing" || s[0].Offline != 1 {
		t.Fatalf("status: %+v", s)
	}
	os.Rename(moved, root)
	c.scanAllShares()
	c.mu.Lock()
	off = m.Offline
	c.mu.Unlock()
	if off {
		t.Fatal("still offline after the share came back")
	}
}

func TestShareModelChangedThenCheckAgain(t *testing.T) {
	c, root, _ := shareController(t)
	m := adoptShareModel(t, c)
	old := m.Files[0].SHA256
	os.WriteFile(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf"), ggufBytes(900, 'z'), 0o644)
	c.scanAllShares()
	c.mu.Lock()
	st, msg := m.Status, m.Error
	c.mu.Unlock()
	if st != "failed" || !strings.Contains(msg, "changed") {
		t.Fatalf("after change: %s %q", st, msg)
	}
	req := httptest.NewRequest("POST", "/api/models/"+m.Name+"/retry", nil)
	req.SetPathValue("name", m.Name)
	rr := httptest.NewRecorder()
	c.handleRetryModel(rr, req)
	if rr.Code != 200 {
		t.Fatalf("retry: %d %s", rr.Code, rr.Body)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return m.Status == "ready" })
	c.mu.Lock()
	defer c.mu.Unlock()
	if m.Files[0].SHA256 == "" || m.Files[0].SHA256 == old || m.Files[0].Bytes != int64(len(ggufBytes(900, 'z'))) {
		t.Fatalf("after check again: %+v", m.Files[0])
	}
}

func TestShareNotGGUFRefused(t *testing.T) {
	c, root, _ := shareController(t)
	os.WriteFile(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf"), []byte("not a model at all"), 0o644)
	c.scanAllShares()
	f := c.foundModels()[0]
	if msg := c.adoptFromShare(&f); msg != "" {
		t.Fatal(msg)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[f.Name].Status == "failed" })
}

func TestShareOfflineRefusesNodeCopy(t *testing.T) {
	c, _, _ := shareController(t)
	m := adoptShareModel(t, c)
	c.mu.Lock()
	m.Offline = true
	c.mu.Unlock()
	err := c.ensureModelOnNode(t.Context(), "nobody", m)
	if err == nil || !strings.Contains(err.Error(), "not responding") {
		t.Fatalf("err: %v", err)
	}
}

func TestSharesHandlerAddRemove(t *testing.T) {
	c := chatController(t)
	dir := t.TempDir()
	call := func(method, url, body string) *httptest.ResponseRecorder {
		rr := httptest.NewRecorder()
		c.handleShares(rr, httptest.NewRequest(method, url, strings.NewReader(body)))
		return rr
	}
	if rr := call("POST", "/api/model-shares", `{"path":"relative"}`); rr.Code != 400 {
		t.Fatalf("relative accepted: %d", rr.Code)
	}
	rr := call("POST", "/api/model-shares", `{"path":`+strconvQuote(dir)+`,"name":"NAS"}`)
	if rr.Code != 200 {
		t.Fatalf("add: %d %s", rr.Code, rr.Body)
	}
	c.mu.Lock()
	id := c.settings.ModelShares[0].ID
	c.mu.Unlock()
	var saved Settings
	b, _ := os.ReadFile(c.settingsPath())
	json.Unmarshal(b, &saved)
	if len(saved.ModelShares) != 1 || saved.ModelShares[0].Path != filepath.Clean(dir) {
		t.Fatalf("not saved: %s", b)
	}
	if rr := call("DELETE", "/api/model-shares?id="+id, ""); rr.Code != 200 {
		t.Fatalf("delete: %d", rr.Code)
	}
	if rr := call("DELETE", "/api/model-shares?id="+id, ""); rr.Code != 404 {
		t.Fatalf("second delete: %d", rr.Code)
	}
	if c.shareRoot(id) != "" {
		t.Fatal("root kept")
	}
}

func strconvQuote(s string) string { b, _ := json.Marshal(s); return string(b) }

// A folder that hangs (a dead NFS mount) must not block the controller: the scan gives up waiting and
// marks it not responding, and a second scan does not start another reader.
func TestShareSlowScanDoesNotBlock(t *testing.T) {
	c := chatController(t)
	c.setShares([]ModelShare{{ID: "h", Name: "Hung", Path: "/hung"}})
	s := &c.modelShares
	s.mu.Lock()
	s.status["h"].busy, s.status["h"].started = true, time.Now().Add(-time.Minute) // a reader is stuck inside the share
	s.mu.Unlock()
	start := time.Now()
	c.scanAllShares() // nothing new starts; returns at once
	if time.Since(start) > 2*time.Second {
		t.Fatal("scan waited on a busy folder")
	}
	if st := c.shareStatuses()[0]; st.State != "slow" {
		t.Fatalf("state: %+v", st)
	}
}

var _ = http.MethodGet

func addTestNodeKey(t *testing.T, c *Controller) string {
	t.Helper()
	c.mu.Lock()
	c.nodes["share-node"] = &NodeRec{ID: "share-node", KeyHash: hashSecret("node", "share-key")}
	c.mu.Unlock()
	return "share-key"
}

func TestShareAutoAdd(t *testing.T) {
	c, _, _ := shareController(t)
	c.mu.Lock()
	c.settings.ModelShares[0].AutoAdd = true
	list := append([]ModelShare{}, c.settings.ModelShares...)
	c.mu.Unlock()
	c.setShares(list)
	c.scanAllShares()
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		m := c.models["qwen3-8b-q4_k_m"]
		return m != nil && m.Status == "ready"
	})
	if len(c.foundModels()) != 0 {
		t.Fatal("auto-added model still listed as found")
	}
}

func TestShareDownloadFolder(t *testing.T) {
	c, root, _ := shareController(t)
	other := t.TempDir()
	c.mu.Lock()
	c.settings.ModelShares = append(c.settings.ModelShares, ModelShare{ID: "s2", Name: "Other", Path: other})
	list := append([]ModelShare{}, c.settings.ModelShares...)
	c.mu.Unlock()
	c.setShares(list)
	set := func(id string, on bool) *httptest.ResponseRecorder {
		req := httptest.NewRequest("POST", "/api/model-shares/"+id, strings.NewReader(`{"downloads":`+map[bool]string{true: "true", false: "false"}[on]+`}`))
		req.SetPathValue("id", id)
		rr := httptest.NewRecorder()
		c.handleShareUpdate(rr, req)
		return rr
	}
	if rr := set("s1", true); rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	if rr := set("s2", true); rr.Code != 200 {
		t.Fatalf("%d %s", rr.Code, rr.Body)
	}
	c.mu.Lock()
	if c.settings.ModelShares[0].Downloads || !c.settings.ModelShares[1].Downloads {
		t.Fatalf("two download folders: %+v", c.settings.ModelShares)
	}
	m := &ModelRec{Name: "fresh", Storage: "controller"}
	c.placeDownloadLocked(m)
	direct := &ModelRec{Name: "direct", Storage: "direct"}
	c.placeDownloadLocked(direct)
	c.mu.Unlock()
	if m.Share != "s2" || m.ShareDir != "fresh" || direct.Share != "" {
		t.Fatalf("placed: %+v %+v", m, direct)
	}
	if got := c.modelFileDir(m); got != filepath.Join(other, "fresh") {
		t.Fatalf("dir %s", got)
	}
	// Remove deletes what Outpost downloaded into the folder, and only that
	os.MkdirAll(filepath.Join(other, "fresh"), 0o755)
	os.WriteFile(filepath.Join(other, "fresh", "fresh.gguf"), ggufBytes(10, 'f'), 0o644)
	os.WriteFile(filepath.Join(other, "keep.gguf"), ggufBytes(10, 'k'), 0o644)
	m.Files = []ModelFile{{Path: "fresh.gguf"}}
	// without Outpost's mark the folder is someone else's: left alone
	c.removeShareDownload(m, nil)
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(other, "fresh", "fresh.gguf")); err != nil {
		t.Fatal("a folder without the mark was deleted")
	}
	// Outpost's own download folder is not offered as a find
	os.WriteFile(filepath.Join(other, "fresh", shareDownloadMark), nil, 0o644)
	c.scanAllShares()
	for _, f := range c.foundModels() {
		if f.Share == "s2" && f.Dir == "fresh" {
			t.Fatalf("own download offered as found: %+v", f)
		}
	}
	c.removeShareDownload(m, nil)
	waitFor(t, func() bool { _, err := os.Stat(filepath.Join(other, "fresh")); return os.IsNotExist(err) })
	if _, err := os.Stat(filepath.Join(other, "keep.gguf")); err != nil {
		t.Fatal("another file was removed")
	}
	// a model found in a folder is never deleted from it
	found := &ModelRec{Name: "qwen", Source: "share", Share: "s1", ShareDir: "qwen", Files: []ModelFile{{Path: "Qwen3-8B-Q4_K_M.gguf"}}}
	c.removeShareDownload(found, nil)
	time.Sleep(400 * time.Millisecond)
	if _, err := os.Stat(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf")); err != nil {
		t.Fatal("a found model's file was deleted")
	}
	// a folder that cannot be written is refused
	if os.Geteuid() != 0 && runtime.GOOS != "windows" {
		ro := t.TempDir()
		os.Chmod(ro, 0o555)
		c.mu.Lock()
		c.settings.ModelShares = append(c.settings.ModelShares, ModelShare{ID: "s3", Name: "RO", Path: ro})
		list = append([]ModelShare{}, c.settings.ModelShares...)
		c.mu.Unlock()
		c.setShares(list)
		if rr := set("s3", true); rr.Code != 409 {
			t.Fatalf("read-only folder accepted: %d", rr.Code)
		}
	}
}

func TestShareModelsNotFreedOrReleased(t *testing.T) {
	c, _, _ := shareController(t)
	m := adoptShareModel(t, c)
	if err := c.unstoreModel(m.Name, nil); err == nil {
		t.Fatal("unstore allowed")
	}
}

// A folder added before its share was mounted is noticed by the quick check once it exists.
func TestShareMissingThenMounted(t *testing.T) {
	c := chatController(t)
	dir := filepath.Join(t.TempDir(), "later")
	c.setShares([]ModelShare{{ID: "m", Name: "Later", Path: dir}})
	c.scanAllShares()
	if st := c.modelShares.status["m"]; st == nil || st.State != "missing" {
		t.Fatalf("state before mount: %+v", st)
	}
	if c.missingShareAppeared() {
		t.Fatal("a folder that does not exist was reported as appeared")
	}
	os.MkdirAll(dir, 0o755)
	if !c.missingShareAppeared() {
		t.Fatal("the folder appeared but was not noticed")
	}
}

// A folder often holds many models: adding one must not hide the others from "Found", and a model put
// there later must still be found (it used to be hidden because the folder already had a library model).
func TestShareAddOneKeepsOthersInFolder(t *testing.T) {
	c, root, _ := shareController(t)
	os.WriteFile(filepath.Join(root, "qwen", "Other-7B-Q4_K_M.gguf"), ggufBytes(700, 'o'), 0o644)
	os.WriteFile(filepath.Join(root, "qwen", "mmproj-F16.gguf"), ggufBytes(20, 'p'), 0o644)
	c.scanAllShares()
	if n := len(c.foundModels()); n != 2 {
		t.Fatalf("found %d models, want 2", n)
	}
	added := adoptShareModel(t, c)
	found := c.foundModels()
	if len(found) != 1 || found[0].Name == added.Name || found[0].Dir != "qwen" {
		t.Fatalf("after adding %s: found %+v, want the other model of the folder", added.Name, found)
	}
	os.WriteFile(filepath.Join(root, "qwen", "Late-3B-Q8_0.gguf"), ggufBytes(300, 'l'), 0o644)
	c.scanAllShares()
	if n := len(c.foundModels()); n != 2 {
		t.Fatalf("a model put in the folder later: found %d, want 2", n)
	}
}

// A scan that began before a model's files were finished (a download into the folder ending while the
// scan reads it) has not seen them, and must not fail the model; the next scan checks it as usual.
func TestShareScanFromBeforeReadyNotHeldAgainstModel(t *testing.T) {
	c, _, _ := shareController(t)
	m := adoptShareModel(t, c)
	s := &c.modelShares
	setScan := func(at time.Time) {
		s.mu.Lock()
		s.status["s1"].sizes, s.status["s1"].scanned = map[string]int64{}, at
		s.mu.Unlock()
		c.applyShareState()
	}
	c.mu.Lock()
	ready := m.readyAt
	c.mu.Unlock()
	if ready.IsZero() {
		t.Fatal("readyAt not set when the model turned ready")
	}
	setScan(ready.Add(-time.Second))
	c.mu.Lock()
	st := m.Status
	c.mu.Unlock()
	if st != "ready" {
		t.Fatalf("a scan from before the model was ready changed it to %s", st)
	}
	setScan(ready.Add(time.Second))
	c.mu.Lock()
	st = m.Status
	c.mu.Unlock()
	if st != "failed" {
		t.Fatalf("a later scan without the file left it %s", st)
	}
}

// A download into the "Download here" folder starts only while the folder holds Outpost's mark: a share that is
// not mounted is an empty folder on the controller's own disk, and the download must not land there.
func TestShareDownloadRefusedWhenNotMounted(t *testing.T) {
	c, root, _ := shareController(t)
	req := httptest.NewRequest("POST", "/api/model-shares/s1", strings.NewReader(`{"downloads":true}`))
	req.SetPathValue("id", "s1")
	rr := httptest.NewRecorder()
	c.handleShareUpdate(rr, req)
	if rr.Code != 200 || !shareRootMarked(root) {
		t.Fatalf("Download here did not write the mark: %d %s", rr.Code, rr.Body)
	}
	// The mark is not offered as a model and does not hide the folder's models.
	c.scanAllShares()
	if n := len(c.foundModels()); n != 1 {
		t.Fatalf("found %d models with the mark in place, want 1", n)
	}
	// "Not mounted": the same path without the share's contents.
	os.Remove(filepath.Join(root, shareRootMark))
	m := &ModelRec{Name: "fresh", Storage: "controller", Status: "downloading", Repo: "o/r", HFFiles: []string{"fresh.gguf"}}
	c.mu.Lock()
	c.placeDownloadLocked(m)
	c.models[m.Name] = m
	gen := m.gen
	c.mu.Unlock()
	c.downloadModel(context.Background(), m, gen)
	c.mu.Lock()
	st, msg := m.Status, m.Error
	c.mu.Unlock()
	if st != "failed" || !strings.Contains(msg, "does not look mounted") {
		t.Fatalf("download without the mark: %s %q", st, msg)
	}
	if _, err := os.Stat(filepath.Join(root, "fresh")); err == nil {
		t.Fatal("a folder was made for the download although the mark is missing")
	}
	// A "Download here" folder from before the mark existed gets it at the next scan, once it holds an
	// earlier download of Outpost's; one that holds none does not.
	c.scanAllShares()
	if shareRootMarked(root) {
		t.Fatal("a folder with no earlier download was marked by the scan")
	}
	os.MkdirAll(filepath.Join(root, "older"), 0o755)
	os.WriteFile(filepath.Join(root, "older", shareDownloadMark), nil, 0o644)
	c.scanAllShares()
	if !shareRootMarked(root) {
		t.Fatal("a download folder that already holds a download was not marked by the scan")
	}
}

func TestShareConnectionTest(t *testing.T) {
	c, root, _ := shareController(t)
	call := func(id string) (int, map[string]any) {
		req := httptest.NewRequest("POST", "/api/model-shares/"+id+"/test", nil)
		req.SetPathValue("id", id)
		rr := httptest.NewRecorder()
		c.handleShareTest(rr, req)
		var out map[string]any
		_ = json.Unmarshal(rr.Body.Bytes(), &out)
		return rr.Code, out
	}
	if code, _ := call("nope"); code != 404 {
		t.Fatalf("unknown folder: %d", code)
	}
	before, _ := os.ReadDir(root)
	if code, out := call("s1"); code != 200 || out["read"] != true || out["write"] != true || out["error"] != nil {
		t.Fatalf("working folder: %d %v", code, out)
	}
	if after, _ := os.ReadDir(root); len(after) != len(before) {
		t.Fatalf("the test left a file behind: %v", after)
	}
	if runtime.GOOS != "windows" && os.Geteuid() != 0 { // root writes anywhere
		os.Chmod(root, 0o555)
		_, out := call("s1")
		os.Chmod(root, 0o755)
		if out["read"] != true || out["write"] != false || out["error"] == nil {
			t.Fatalf("read-only folder: %v", out)
		}
	}
	os.RemoveAll(root)
	if _, out := call("s1"); out["read"] != false || out["write"] != false || out["error"] == nil {
		t.Fatalf("missing folder: %v", out)
	}
}

// A folder that is removed from the list and added again has its models back, also a second time.
func TestShareAddedAgainHasItsModelsBack(t *testing.T) {
	c, root, sh := shareController(t)
	m := adoptShareModel(t, c)
	for range 2 {
		c.handleShares(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/api/model-shares?id="+sh.ID, nil))
		c.mu.Lock()
		if !m.Offline || len(c.settings.ModelSharesGone) != 1 {
			t.Errorf("removed: offline %v, kept %+v", m.Offline, c.settings.ModelSharesGone)
		}
		c.mu.Unlock()
		w := httptest.NewRecorder()
		body, _ := json.Marshal(map[string]string{"path": root, "name": "NAS again"})
		c.handleShares(w, httptest.NewRequest("POST", "/api/model-shares", bytes.NewReader(body)))
		if w.Code != 200 {
			t.Fatal(w.Body)
		}
		c.scanAllShares()
		c.mu.Lock()
		if m.Offline || m.Status != "ready" || len(c.settings.ModelSharesGone) != 0 || c.settings.ModelShares[0].Name != "NAS again" {
			t.Errorf("added again: offline %v, %s, %+v", m.Offline, m.Status, c.settings.ModelShares)
		}
		c.mu.Unlock()
	}
	// Nothing is kept of a folder that no model needs.
	c.mu.Lock()
	delete(c.models, m.Name)
	c.mu.Unlock()
	c.handleShares(httptest.NewRecorder(), httptest.NewRequest("DELETE", "/api/model-shares?id="+sh.ID, nil))
	if len(c.settings.ModelSharesGone) != 0 {
		t.Errorf("kept: %+v", c.settings.ModelSharesGone)
	}
}

// A listing that fails in the middle of a scan says nothing about the models in that folder.
func TestShareListingThatFailsKeepsModels(t *testing.T) {
	c, root, _ := shareController(t)
	m := adoptShareModel(t, c)
	defer func() { shareReadDir = os.ReadDir }()
	for _, dir := range []string{root, filepath.Join(root, "qwen")} {
		shareReadDir = func(p string) ([]os.DirEntry, error) {
			if p == dir {
				return nil, errors.New("input/output error")
			}
			return os.ReadDir(p)
		}
		c.scanAllShares()
		want := map[bool]string{true: "error", false: "ok"}[dir == root]
		if st := c.shareStatuses()[0]; st.State != want {
			t.Errorf("%s: folder is %s, want %s", dir, st.State, want)
		}
		shareReadDir = os.ReadDir
		c.scanAllShares()
		c.mu.Lock()
		if m.Status != "ready" || m.Offline {
			t.Errorf("%s: model is %s, offline %v: %s", dir, m.Status, m.Offline, m.Error)
		}
		m.Status, m.Error = "ready", ""
		c.mu.Unlock()
	}
	// A folder that is really gone still counts.
	os.RemoveAll(filepath.Join(root, "qwen"))
	c.scanAllShares()
	c.mu.Lock()
	defer c.mu.Unlock()
	if m.Status != "failed" {
		t.Errorf("a deleted model is %s", m.Status)
	}
}

func TestUnderAny(t *testing.T) {
	for _, tc := range []struct {
		dir  string
		dirs []string
		want bool
	}{{"a", nil, false}, {"a", []string{"a"}, true}, {"a/b", []string{"a"}, true}, {"ab", []string{"a"}, false}, {"", []string{"a"}, false},
		{"", []string{""}, true}, {"a", []string{""}, true}, {".", []string{"."}, true}} {
		if got := underAny(tc.dir, tc.dirs); got != tc.want {
			t.Errorf("%q in %q: %v", tc.dir, tc.dirs, got)
		}
	}
}

// A model that a person removed is not added by itself again, until they want it back or its file is a new one.
func TestShareAutoAddLeavesRemovedModelsOut(t *testing.T) {
	c, root, sh := shareController(t)
	const name = "qwen3-8b-q4_k_m"
	autoAdd := func(on bool) {
		r := httptest.NewRequest("POST", "/", strings.NewReader(fmt.Sprintf(`{"auto_add":%v}`, on)))
		r.SetPathValue("id", sh.ID)
		c.handleShareUpdate(httptest.NewRecorder(), r)
	}
	have := func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[name] != nil }
	comes := func(what string) {
		t.Helper()
		c.scanAllShares()
		c.scanAllShares() // a file that is new is added once a second scan finds it unchanged
		if !have() {
			t.Fatalf("%s: the model was not added", what)
		}
		waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.models[name].Status == "ready" })
	}
	remove := func() {
		t.Helper()
		r := httptest.NewRequest("DELETE", "/", nil)
		r.SetPathValue("name", name)
		c.handleDeleteModel(httptest.NewRecorder(), r)
		c.scanAllShares() // adds what it adds before it returns
		if have() {
			t.Fatal("the removed model is back after the next scan")
		}
	}
	second := filepath.Join(root, "copy", "Qwen3-8B-Q4_K_M.gguf")
	os.MkdirAll(filepath.Dir(second), 0o755)
	os.WriteFile(second, ggufBytes(800, 'q'), 0o644)
	autoAdd(true)
	comes("two copies of it")
	remove() // the other copy does not take its place
	os.Remove(second)
	c.scanAllShares()
	autoAdd(false)
	autoAdd(true)
	comes("new")
	remove()
	if f := c.foundModels(); len(f) != 1 {
		t.Fatalf("not offered under Found: %+v", f)
	}
	adoptShareModel(t, c)
	c.mu.Lock()
	if s := c.settings.ModelShares[0].Skip; len(s) != 0 {
		t.Errorf("added by hand, but still left out: %v", s)
	}
	c.mu.Unlock()
	remove()
	autoAdd(false)
	autoAdd(true)
	comes("switched on anew")
	remove()
	file := filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf")
	os.Rename(file, file+".away")
	c.scanAllShares()
	os.Rename(file+".away", file)
	comes("its file came back")
}

// Check again on a file that was replaced reads the new file's header.
func TestReplacedFileHasItsOwnShape(t *testing.T) {
	c, root, _ := shareController(t)
	m := adoptShareModel(t, c)
	c.mu.Lock()
	m.Shape = &ModelShape{Arch: "old", ActiveFrac: 1, SamplerRead: true, Rules: 99}
	c.mu.Unlock()
	var b bytes.Buffer
	le := func(v any) { binary.Write(&b, binary.LittleEndian, v) }
	str := func(s string) { le(uint64(len(s))); b.WriteString(s) }
	b.WriteString("GGUF")
	le(uint32(3))
	le(uint64(0))
	le(uint64(4))
	str("general.architecture")
	le(uint32(8))
	str("llama")
	for _, k := range []string{"block_count", "embedding_length", "attention.head_count"} {
		str("llama." + k)
		le(uint32(4))
		le(uint32(4))
	}
	b.Write(make([]byte, 2000))
	os.WriteFile(filepath.Join(root, "qwen", "Qwen3-8B-Q4_K_M.gguf"), b.Bytes(), 0o644)
	c.scanAllShares()
	r := httptest.NewRequest("POST", "/", nil)
	r.SetPathValue("name", m.Name)
	c.handleRetryModel(httptest.NewRecorder(), r)
	waitFor(t, func() bool {
		c.mu.Lock()
		defer c.mu.Unlock()
		return m.Status == "ready" && m.Shape != nil && m.Shape.Arch == "llama"
	})
}
