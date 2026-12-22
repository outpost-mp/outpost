package main

import (
	"bytes"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

// countWriter is a response that counts the body instead of keeping it.
type countWriter struct {
	h    http.Header
	code int
	n    int
}

func (w *countWriter) Header() http.Header         { return w.h }
func (w *countWriter) WriteHeader(code int)        { w.code = code }
func (w *countWriter) Write(b []byte) (int, error) { w.n += len(b); return len(b), nil }

// TK-7: Download in the file viewer saved every file over 1 MiB cut off at 1 MiB, and read the whole file into
// memory to do it. A download is now the whole file, sent from disk; the text the page shows still ends at 1 MiB.
func TestRepoFileDownloadIsWhole(t *testing.T) {
	dir := t.TempDir()
	big := bytes.Repeat([]byte("0123456789abcde\n"), 3<<20/16) // 3 MiB
	big[len(big)-2] = '!'
	for p, body := range map[string][]byte{"task/repo/data.bin": big, "task/repo/small.txt": []byte("hello\n"), "proj/repo/data.bin": big, "proj/repo/small.txt": []byte("hello\n"), "secret.txt": []byte("no")} {
		os.MkdirAll(filepath.Dir(filepath.Join(dir, p)), 0o755)
		if err := os.WriteFile(filepath.Join(dir, p), body, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	os.MkdirAll(filepath.Join(dir, "task/repo/sub"), 0o755)
	c := &Controller{tasks: map[string]*Task{"t1": {ID: "t1", dir: filepath.Join(dir, "task")}},
		projects: map[string]*Project{"p1": {ID: "p1", dir: filepath.Join(dir, "proj")}}}
	for _, h := range []struct {
		name, base, id string
		fn             http.HandlerFunc
	}{{"task", "/api/tasks/t1/file", "t1", c.handleTaskFile}, {"project", "/api/projects/p1/file", "p1", c.handleProjectFile}} {
		get := func(query string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", h.base+"?"+query, nil)
			r.SetPathValue("id", h.id)
			w := httptest.NewRecorder()
			h.fn(w, r)
			return w
		}
		// The download: every byte, as an attachment that the browser saves and never shows.
		w := get("path=data.bin&download=1")
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), big) {
			t.Errorf("%s download: %d, %d bytes of %d", h.name, w.Code, w.Body.Len(), len(big))
		}
		if cd, ct := w.Header().Get("Content-Disposition"), w.Header().Get("Content-Type"); cd != `attachment; filename="data.bin"` || ct != "text/plain; charset=utf-8" ||
			w.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s download headers: %q %q", h.name, cd, ct)
		}
		// It is sent from the file, not read into memory first.
		r := httptest.NewRequest("GET", h.base+"?path=data.bin&download=1", nil)
		r.SetPathValue("id", h.id)
		cw := &countWriter{h: http.Header{}}
		if mb := allocMB(func() { h.fn(cw, r) }); mb >= 1 || cw.n != len(big) {
			t.Errorf("%s download: %d MB allocated for a %d MiB file, %d bytes sent", h.name, mb, len(big)>>20, cw.n)
		}
		// The page's own read is the first 1 MiB, as before, and is not an attachment.
		w = get("path=data.bin")
		if w.Code != 200 || !bytes.Equal(w.Body.Bytes(), big[:maxRepoFileSize]) || w.Header().Get("Content-Disposition") != "" ||
			w.Header().Get("Content-Type") != "text/plain; charset=utf-8" {
			t.Errorf("%s page read: %d, %d bytes, %q", h.name, w.Code, w.Body.Len(), w.Header().Get("Content-Disposition"))
		}
		// Small files are the same either way; a folder, a missing file and a path outside the folder are refused.
		if w := get("path=small.txt"); w.Code != 200 || w.Body.String() != "hello\n" {
			t.Errorf("%s small file: %d %q", h.name, w.Code, w.Body.String())
		}
		if w := get("path=small.txt&download=1"); w.Code != 200 || w.Body.String() != "hello\n" {
			t.Errorf("%s small download: %d %q", h.name, w.Code, w.Body.String())
		}
		for _, q := range []string{"path=nope.txt&download=1", "path=nope.txt", "path=../../secret.txt&download=1"} {
			if w := get(q); w.Code == 200 {
				t.Errorf("%s %s: answered 200", h.name, q)
			}
		}
	}
	for _, q := range []string{"path=sub&download=1", "path=sub"} {
		r := httptest.NewRequest("GET", "/api/tasks/t1/file?"+q, nil)
		r.SetPathValue("id", "t1")
		w := httptest.NewRecorder()
		c.handleTaskFile(w, r)
		if w.Code != 404 {
			t.Errorf("folder %s: %d", q, w.Code)
		}
	}
}
