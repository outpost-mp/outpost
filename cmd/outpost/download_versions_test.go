package main

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// A download that goes on after the file at its address was replaced must not join the two versions.
func TestResumedDownloadDoesNotMixVersions(t *testing.T) {
	old := bytes.Repeat([]byte("a"), 3<<20)
	now := bytes.Repeat([]byte("b"), len(old))
	for name, tc := range map[string]struct {
		etags    bool // the server names versions by ETag, else by Last-Modified
		ifRange  bool // and it honours If-Range
		replaced bool
	}{
		"ETag":                        {true, true, true},
		"Last-Modified":               {false, true, true},
		"a server without If-Range":   {true, false, true},
		"If-Range ignored, date only": {false, false, true},
		"the same file":               {true, true, false},
	} {
		t.Run(name, func(t *testing.T) {
			var calls, ranged atomic.Int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				first := calls.Add(1) == 1
				data, tag, when := old, `"v1"`, time.Unix(1_700_000_000, 0)
				if !first && tc.replaced {
					data, tag, when = now, `"v2"`, when.Add(time.Hour)
				}
				if tc.etags {
					w.Header().Set("ETag", tag)
				}
				if first { // the connection breaks half way
					w.Header().Set("Last-Modified", when.UTC().Format(http.TimeFormat))
					w.Header().Set("Content-Length", "3145728")
					w.Write(data[:len(data)/2])
					return
				}
				if !tc.ifRange {
					r.Header.Del("If-Range")
				}
				if r.Header.Get("Range") != "" {
					ranged.Add(1)
				}
				if tc.etags {
					when = time.Time{}
				}
				http.ServeContent(w, r, "f", when, bytes.NewReader(data))
			}))
			defer srv.Close()
			dst := filepath.Join(t.TempDir(), "f")
			sum, err := downloadResumable(context.Background(), srv.Client(), srv.URL, "", dst, int64(len(old)), func(int64) {})
			if err != nil {
				t.Fatal(err)
			}
			want := old
			if tc.replaced {
				want = now
			}
			if b, _ := os.ReadFile(dst); !bytes.Equal(b, want) || sum != sumHex(want) {
				t.Fatalf("got %d a and %d b", bytes.Count(b, []byte("a")), bytes.Count(b, []byte("b")))
			}
			if !tc.replaced && (ranged.Load() != 1 || calls.Load() != 2) {
				t.Errorf("an unchanged file was not gone on with: %d requests, %d for a range", calls.Load(), ranged.Load())
			}
			if left, _ := filepath.Glob(dst + ".part*"); len(left) != 0 {
				t.Errorf("left behind: %v", left)
			}
		})
	}
}

// The files a new record must not go on from are known after a restart too.
func TestStaleFilesSurviveARestart(t *testing.T) {
	c := chatController(t)
	m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder.gguf"}, Storage: "controller", Status: "failed", Stale: []string{"coder.gguf"}}
	c.mu.Lock()
	c.models[m.Name] = m
	c.saveModelLocked(m)
	c.mu.Unlock()
	c.modelSavedNow(m.Name)
	again := chatController(t)
	again.dataDir = c.dataDir
	again.loadModels()
	if got := again.models["coder"]; got == nil || !slices.Equal(got.Stale, []string{"coder.gguf"}) {
		t.Fatalf("after a restart: %+v", got)
	}
}

// Once deleted, the old files are no longer named in the saved record: a later resume must not start again.
func TestStaleFilesAreForgottenOnceDeleted(t *testing.T) {
	content := []byte(strings.Repeat("gguf-bytes ", 5000))
	useHF(t, fakeHF(t, content, false))
	c := chatController(t)
	m := &ModelRec{Name: "coder", Repo: "acme/coder-GGUF", HFFiles: []string{"coder-Q4_K_M.gguf"}, Storage: "controller", Status: "downloading", gen: 1, Stale: []string{"coder-Q4_K_M.gguf"}}
	c.models[m.Name] = m
	c.downloadModel(context.Background(), m, 1)
	c.modelSavedNow(m.Name)
	again := chatController(t)
	again.dataDir = c.dataDir
	again.loadModels()
	if got := again.models["coder"]; got == nil || got.Stale != nil {
		t.Fatalf("after a restart: %+v", got)
	}
}

// Two names that differ only in capitals would share one folder on Windows and macOS.
func TestModelNamesThatDifferInCapitalsOnly(t *testing.T) {
	c, _ := loadFixture(t)
	srv := httptest.NewServer(http.NotFoundHandler())
	defer srv.Close()
	setHFBase(srv.URL)
	defer setHFBase("")
	add := func(name string) (int, string) {
		code, b := postTo(c.handleAddModel, "", "", `{"repo":"org/x","files":["x.gguf"],"name":"`+name+`"}`)
		c.mu.Lock()
		m := c.models[name]
		var run chan struct{}
		if m != nil {
			run = m.running
		}
		c.mu.Unlock()
		<-runDone(run)
		return code, b
	}
	c.mu.Lock()
	c.models["Qwen"] = &ModelRec{Name: "Qwen", Status: "ready"}
	c.models["Both"] = &ModelRec{Name: "Both", Status: "failed", Repo: "org/x", HFFiles: []string{"x.gguf"}}
	c.models["both"] = &ModelRec{Name: "both", Status: "ready"}
	c.mu.Unlock()
	if code, b := add("qwen"); code != 409 || !strings.Contains(b, "Qwen") {
		t.Errorf("a second name in other capitals: %d %s", code, b)
	}
	if code, b := add("Both"); code != 200 { // both were there before: each still works
		t.Errorf("a model that is there already: %d %s", code, b)
	}
}
