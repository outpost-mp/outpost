package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A model whose controller copy was freed is on a node and known in full: it stays usable while its files are
// looked up again, and also when Hugging Face cannot be reached (an offline cluster).
func TestFreedModelStaysReady(t *testing.T) {
	const old, now = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	answers, asked := make(chan int), make(chan struct{}, 10)
	hf := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.Contains(r.URL.Path, "/tree/") {
			http.NotFound(w, r)
			return
		}
		asked <- struct{}{}
		if code := <-answers; code != 200 {
			w.WriteHeader(code)
			return
		}
		fmt.Fprintf(w, `[{"type":"file","path":"nomic-embed-text.gguf","size":1,"lfs":{"oid":%q,"size":7}}]`, now)
	}))
	defer hf.Close()
	for _, tc := range []struct {
		code int
		sum  string
	}{{502, old}, {200, now}} {
		c := chatController(t)
		c.settings.ModelSource = hf.URL
		m := &ModelRec{Name: "nomic-embed-text", Repo: "a/b", HFFiles: []string{"nomic-embed-text.gguf"}, Storage: "controller", Status: "ready", BytesDone: 5, BytesTotal: 5,
			Files: []ModelFile{{Path: "nomic-embed-text.gguf", SHA256: old, Bytes: 5}}}
		c.models[m.Name] = m
		if err := c.unstoreModel(m.Name, nil); err != nil {
			t.Fatal(err)
		}
		<-asked
		usable := func(when string) {
			t.Helper()
			for _, want := range []string{"", m.Name} {
				if got, err := c.embedModel(want); err != nil || got != m {
					t.Errorf("%d, %s, asked for %q: %v", tc.code, when, want, err)
				}
			}
			b, _ := os.ReadFile(filepath.Join(c.modelsStoreDir(), m.Name, "model.json")) // a restart must find it usable too
			if !strings.Contains(string(b), `"ready"`) || !strings.Contains(string(b), `"direct"`) {
				t.Errorf("%d, %s, saved: %s", tc.code, when, b)
			}
		}
		usable("during the look-up")
		c.mu.Lock()
		run := m.running
		c.mu.Unlock()
		answers <- tc.code
		select {
		case <-run:
		case <-time.After(10 * time.Second):
			t.Fatal("the look-up did not end")
		}
		usable("afterwards")
		c.mu.Lock()
		if m.Files[0].SHA256 != tc.sum || m.Storage != "direct" || m.BytesDone != 0 || m.Error != "" {
			t.Errorf("%d: %+v", tc.code, m)
		}
		c.mu.Unlock()
	}
}

// One that was never whole has nothing to go by: a failed look-up is still a failure.
func TestFreedModelThatWasNotReadyFails(t *testing.T) {
	hf := httptest.NewServer(http.NotFoundHandler())
	defer hf.Close()
	c := chatController(t)
	c.settings.ModelSource = hf.URL
	m := &ModelRec{Name: "m", Repo: "a/b", HFFiles: []string{"m.gguf"}, Storage: "controller", Status: "paused"}
	c.models[m.Name] = m
	if err := c.unstoreModel(m.Name, nil); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { c.mu.Lock(); defer c.mu.Unlock(); return m.Status == "failed" && m.Error != "" })
}
