package main

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Freeing the controller's copy deletes its files and keeps the record. A copy that is stored again right
// away is whole afterwards: the files used to be deleted a second later by name, whatever they were by then.
func TestUnstoreThenStoreAgainKeepsTheNewFiles(t *testing.T) {
	data := ggufBytes(50000, 'u')
	sum := sha256.Sum256(data)
	hf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.Contains(r.URL.Path, "/tree/") {
			fmt.Fprintf(w, `[{"type":"file","path":"m.gguf","size":1,"lfs":{"oid":%q,"size":%d}}]`, hex.EncodeToString(sum[:]), len(data))
			return
		}
		http.ServeContent(w, r, "f", time.Unix(0, 0), bytes.NewReader(data))
	}))
	defer hf.Close()
	c := chatController(t)
	c.settings.ModelSource = hf.URL
	dir := filepath.Join(c.modelsStoreDir(), "m")
	file := filepath.Join(dir, "m.gguf")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	m := &ModelRec{Name: "m", Repo: "a/b", HFFiles: []string{"m.gguf"}, Storage: "controller", Status: "ready", BytesDone: int64(len(data)), BytesTotal: int64(len(data)),
		Files: []ModelFile{{Path: "m.gguf", SHA256: hex.EncodeToString(sum[:]), Bytes: int64(len(data))}}, Added: time.Now()}
	c.mu.Lock()
	c.models[m.Name] = m
	c.mu.Unlock()
	status := func() string {
		c.mu.Lock()
		defer c.mu.Unlock()
		return m.Storage + "/" + m.Status
	}

	// Freed: the file goes, the record stays.
	if err := os.WriteFile(file, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := c.unstoreModel("m", nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { _, err := os.Stat(file); return os.IsNotExist(err) })
	if _, err := os.Stat(filepath.Join(dir, "model.json")); err != nil {
		t.Fatalf("the record went with the files: %v", err)
	}
	waitFor(t, func() bool { left, _ := filepath.Glob(dir + modelTrashMark + "*"); return len(left) == 0 })

	// Stored, freed and stored again at once: the last download's file is still there well after.
	for round := 0; round < 4; round++ {
		if code, body := do(t, c.handleStoreModel, "POST", "/", "m", "", ""); code != 200 {
			t.Fatalf("store: %d %v", code, body)
		}
		waitFor(t, func() bool { return status() == "controller/ready" })
		if round < 3 {
			if err := c.unstoreModel("m", nil); err != nil {
				t.Fatal(err)
			}
		}
	}
	time.Sleep(1300 * time.Millisecond)
	if got, err := os.ReadFile(file); err != nil || !bytes.Equal(got, data) {
		t.Fatalf("the stored copy is gone or damaged after it was stored again: %v", err)
	}
	if status() != "controller/ready" {
		t.Fatalf("status %s", status())
	}
}

// Stored again in a network folder before the freed copy was deleted: the old files in the controller's own folder
// are of no use to that download and still go.
func TestUnstoreThenStoreInAShareDropsTheOldFiles(t *testing.T) {
	c := chatController(t)
	dir := filepath.Join(c.modelsStoreDir(), "m")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, n := range []string{"m.gguf", "model.json"} {
		if err := os.WriteFile(filepath.Join(dir, n), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	m := &ModelRec{Name: "m", Storage: "controller", Share: "share1"}
	c.models[m.Name] = m
	c.dropStoredFiles(m)
	if _, err := os.Stat(filepath.Join(dir, "m.gguf")); !os.IsNotExist(err) {
		t.Errorf("the old file stayed: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dir, "model.json")); err != nil {
		t.Errorf("the record went: %v", err)
	}
	// Stored again in the controller's own folder, or another model of that name: nothing is touched.
	for _, other := range []*ModelRec{{Name: "m", Storage: "controller"}, {Name: "m", Storage: "direct"}} {
		if err := os.WriteFile(filepath.Join(dir, "m.gguf"), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		c.models["m"] = &ModelRec{Name: "m", Storage: "controller"}
		if other.Storage == "direct" {
			c.dropStoredFiles(other) // not the record in the library
		} else {
			c.dropStoredFiles(c.models["m"])
		}
		if _, err := os.Stat(filepath.Join(dir, "m.gguf")); err != nil {
			t.Errorf("a file in use was deleted (%s): %v", other.Storage, err)
		}
	}
}
