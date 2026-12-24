//go:build !windows

package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// within fails the test when f does not return: the package store used to wait forever, or read without an end.
func within(t *testing.T, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(20 * time.Second):
		t.Fatalf("%s: still busy after 20 seconds", what)
	}
}

// A sandboxed command can leave anything under a public package's name. The node looks at it outside the sandbox.
func TestPackageStoreSkipsPipesAndLinks(t *testing.T) {
	t.Setenv("GOSUMDB", "")
	t.Setenv("GONOSUMDB", "")
	t.Setenv("GOPRIVATE", "")
	npmSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		name := strings.Split(r.URL.Path, "/")[1]
		writeJSON(w, 200, map[string]any{"dist": map[string]string{"integrity": integrityOf(name)}})
	}))
	defer npmSrv.Close()
	sumSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		m := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/lookup/"), "@v1.0.0")
		fmt.Fprintf(w, "1\n%s v1.0.0 h1:x\n%s v1.0.0/go.mod %s\n", m, m, hash1Bytes("go.mod", []byte("module "+m+"\n")))
	}))
	defer sumSrv.Close()
	oldNPM, oldSum := npmRegistry, sumDBURL
	npmRegistry, sumDBURL = npmSrv.URL, sumSrv.URL
	defer func() { npmRegistry, sumDBURL = oldNPM, oldSum; npmRefused.Clear() }()

	pipe := func(p string) {
		if err := syscall.Mkfifo(p, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	plain := filepath.Join(t.TempDir(), "plain")
	os.WriteFile(plain, []byte("module example.com/link\n"), 0o644)
	link := func(p string) { os.Symlink(plain, p) }

	cache, store := t.TempDir(), t.TempDir()
	mod := func(name string) string {
		d := filepath.Join(cache, "cache", "download", "example.com", name, "@v")
		os.MkdirAll(d, 0o755)
		return filepath.Join(d, "v1.0.0")
	}
	pipe(mod("modpipe") + ".mod")
	link(mod("link") + ".mod")
	os.WriteFile(mod("zippipe")+".mod", []byte("module example.com/zippipe\n"), 0o644)
	pipe(mod("zippipe") + ".zip")
	within(t, "Go modules", func() {
		if n := promoteGoModules(cache, store); n != 1 { // zippipe's .mod is fine
			t.Errorf("kept %d files, want 1", n)
		}
	})

	c := &npmCache{t: t, dir: t.TempDir()}
	for name, make := range map[string]func(string){"pipe": pipe, "nlink": link} {
		c.put("make-fetch-happen:request-cache:https://registry.npmjs.org/"+name+"/-/"+name+"-1.0.0.tgz", name, name)
		os.Remove(npmFile(c.dir, name))
		make(npmFile(c.dir, name))
	}
	within(t, "npm packages", func() {
		if n := promoteNPM(c.dir, store); n != 0 {
			t.Errorf("kept %d npm packages, want none", n)
		}
	})
}
