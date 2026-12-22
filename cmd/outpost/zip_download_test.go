package main

import (
	"archive/zip"
	"bytes"
	"fmt"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
)

// zipTestRepo writes enough files that zipping takes a moment, and returns how many.
func zipTestRepo(t *testing.T, dir string) int {
	t.Helper()
	if err := os.MkdirAll(filepath.Join(dir, "src"), 0o700); err != nil {
		t.Fatal(err)
	}
	const n = 60
	for i := 0; i < n; i++ {
		b := bytes.Repeat([]byte(fmt.Sprintf("line %d of the file\n", i)), 4000)
		if err := os.WriteFile(filepath.Join(dir, "src", fmt.Sprintf("f%02d.txt", i)), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return n
}

// wholeZip fails unless b is a zip with n files that all read back.
func wholeZip(t *testing.T, what string, b []byte, n int) {
	t.Helper()
	zr, err := zip.NewReader(bytes.NewReader(b), int64(len(b)))
	if err != nil {
		t.Errorf("%s: not a zip (%d bytes): %v", what, len(b), err)
		return
	}
	if len(zr.File) != n {
		t.Errorf("%s: %d files, want %d", what, len(zr.File), n)
	}
	for _, f := range zr.File {
		rc, err := f.Open()
		if err == nil {
			_, err = io.Copy(io.Discard, rc)
			rc.Close()
		}
		if err != nil {
			t.Errorf("%s: %s: %v", what, f.Name, err)
			return
		}
	}
}

// Review PJ-6: every download of a project zipped into the same download.zip (through
// download.zip.tmp), so two at once wrote into each other's file and one removed what the other
// was about to send.
func TestTwoProjectDownloadsAtOnce(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), projects: map[string]*Project{}}
	p := &Project{ID: "proj_x", Name: "demo", dir: filepath.Join(c.dataDir, "projects", "proj_x")}
	n := zipTestRepo(t, p.repoDir())
	c.projects[p.ID] = p
	const k = 6
	recs := make([]*httptest.ResponseRecorder, k)
	var wg sync.WaitGroup
	for i := range recs {
		recs[i] = httptest.NewRecorder()
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			r := httptest.NewRequest("GET", "/api/projects/proj_x/download", nil)
			r.SetPathValue("id", "proj_x")
			c.handleDownloadProject(recs[i], r)
		}(i)
	}
	wg.Wait()
	for i, rec := range recs {
		if rec.Code != 200 {
			t.Errorf("download %d: %d %s", i, rec.Code, rec.Body)
			continue
		}
		wholeZip(t, fmt.Sprintf("download %d", i), rec.Body.Bytes(), n)
	}
	left, _ := filepath.Glob(filepath.Join(p.dir, "download*"))
	if len(left) != 0 {
		t.Errorf("files left behind: %v", left)
	}
}

// The same for a task's result.zip (the note in the auth review): two first downloads at once
// shared result.zip.tmp and could cache a broken zip.
func TestTwoTaskZipsAtOnce(t *testing.T) {
	tk := &Task{ID: "t1", Title: "Demo task", dir: t.TempDir()}
	n := zipTestRepo(t, tk.repoDir())
	const k = 6
	var wg sync.WaitGroup
	errs := make([]error, k)
	for i := 0; i < k; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			zp, _, err := taskResultZip(tk)
			if err == nil {
				var b []byte
				if b, err = os.ReadFile(zp); err == nil {
					wholeZip(t, fmt.Sprintf("zip %d", i), b, n)
				}
			}
			errs[i] = err
		}(i)
	}
	wg.Wait()
	for i, err := range errs {
		if err != nil {
			t.Errorf("zip %d: %v", i, err)
		}
	}
	b, err := os.ReadFile(filepath.Join(tk.dir, "result.zip"))
	if err != nil {
		t.Fatal(err)
	}
	wholeZip(t, "the kept result.zip", b, n)
	if left, _ := filepath.Glob(filepath.Join(tk.dir, "*.tmp")); len(left) != 0 {
		t.Errorf("files left behind: %v", left)
	}
}
