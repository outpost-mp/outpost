package main

import (
	"archive/zip"
	"bytes"
	"crypto/sha512"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"outpost/internal/sandbox"
)

func TestHash1KnownAnswer(t *testing.T) {
	// Checked against the go command (and an independent Python computation).
	if h := hash1Bytes("go.mod", []byte("module example.com/m\n")); h != "h1:flS2VctbRrTv+sBE+VKgxx6hlkMGPVz9MGOmzMYFg3k=" {
		t.Fatalf("hash1 = %s", h)
	}
}

func makeModZip(t *testing.T, p, prefix string, files map[string]string) {
	t.Helper()
	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for name, body := range files {
		w, _ := zw.Create(prefix + "/" + name)
		w.Write([]byte(body))
	}
	zw.Close()
	os.MkdirAll(filepath.Dir(p), 0o755)
	if err := os.WriteFile(p, buf.Bytes(), 0o444); err != nil {
		t.Fatal(err)
	}
}

func TestPromoteGoModules(t *testing.T) {
	t.Setenv("GOSUMDB", "")
	t.Setenv("GONOSUMDB", "")
	t.Setenv("GOPRIVATE", "private.example/*")
	cache := t.TempDir()
	store := filepath.Join(t.TempDir(), "go")
	dl := filepath.Join(cache, "cache", "download")

	// example.com/Foo is stored escaped as example.com/!foo.
	good := filepath.Join(dl, "example.com", "!foo", "@v")
	mod := "module example.com/Foo\n"
	os.MkdirAll(good, 0o755)
	os.WriteFile(filepath.Join(good, "v1.0.0.mod"), []byte(mod), 0o444)
	makeModZip(t, filepath.Join(good, "v1.0.0.zip"), "example.com/Foo@v1.0.0", map[string]string{"go.mod": mod, "a.go": "package foo\n"})
	zipSum, err := hashZip(filepath.Join(good, "v1.0.0.zip"))
	if err != nil {
		t.Fatal(err)
	}
	// A tampered zip: the database has a different hash for it.
	bad := filepath.Join(dl, "example.com", "bad", "@v")
	os.MkdirAll(bad, 0o755)
	os.WriteFile(filepath.Join(bad, "v1.0.0.mod"), []byte("module example.com/bad\n"), 0o444)
	makeModZip(t, filepath.Join(bad, "v1.0.0.zip"), "example.com/bad@v1.0.0", map[string]string{"x.go": "evil"})
	// A private module is never looked up.
	priv := filepath.Join(dl, "private.example", "x", "@v")
	os.MkdirAll(priv, 0o755)
	os.WriteFile(filepath.Join(priv, "v1.0.0.mod"), []byte("module private.example/x\n"), 0o444)

	var looked []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		looked = append(looked, r.URL.Path)
		switch r.URL.Path {
		case "/lookup/example.com/!foo@v1.0.0":
			fmt.Fprintf(w, "123\nexample.com/Foo v1.0.0 %s\nexample.com/Foo v1.0.0/go.mod %s\n\ngo.sum database tree\n", zipSum, hash1Bytes("go.mod", []byte(mod)))
		case "/lookup/example.com/bad@v1.0.0":
			fmt.Fprintf(w, "124\nexample.com/bad v1.0.0 h1:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA=\nexample.com/bad v1.0.0/go.mod %s\n", hash1Bytes("go.mod", []byte("module example.com/bad\n")))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	old := sumDBURL
	sumDBURL = srv.URL
	defer func() { sumDBURL = old }()

	if n := promoteGoModules(cache, store); n != 3 {
		t.Fatalf("added %d files, want 3 (Foo .mod and .zip, bad .mod)", n)
	}
	for _, f := range []string{"example.com/!foo/@v/v1.0.0.mod", "example.com/!foo/@v/v1.0.0.zip", "example.com/!foo/@v/v1.0.0.info", "example.com/bad/@v/v1.0.0.mod"} {
		if !fileExists(filepath.Join(store, filepath.FromSlash(f))) {
			t.Errorf("%s missing from the store", f)
		}
	}
	if fileExists(filepath.Join(store, "example.com", "bad", "@v", "v1.0.0.zip")) {
		t.Error("a zip that does not match the checksum database was stored")
	}
	if b, _ := os.ReadFile(filepath.Join(filepath.Dir(store), sandbox.GoLists, "example.com", "!foo", "@v", "list")); string(b) != "v1.0.0\n" {
		t.Errorf("list = %q", b)
	}
	if b, _ := os.ReadFile(filepath.Join(store, "example.com", "!foo", "@v", "v1.0.0.info")); !strings.Contains(string(b), `"Version":"v1.0.0"`) {
		t.Errorf("info = %s", b)
	}
	for _, p := range looked {
		if strings.Contains(p, "private") {
			t.Error("a private module was sent to the checksum database")
		}
	}
	// A second run finds everything stored and asks nothing.
	looked = nil
	if n := promoteGoModules(cache, store); n != 0 || len(looked) != 1 { // only bad's zip is looked up again
		t.Errorf("second run added %d, lookups %v", n, looked)
	}

	t.Setenv("GOSUMDB", "off")
	looked = nil
	promoteGoModules(cache, filepath.Join(t.TempDir(), "go"))
	if len(looked) != 0 {
		t.Error("promoted with the checksum database turned off")
	}
}

// npmCache is a task's npm cache as npm writes it.
type npmCache struct {
	t   *testing.T
	dir string
	n   int
}

func integrityOf(content string) string {
	sum := sha512.Sum512([]byte(content))
	return "sha512-" + base64.StdEncoding.EncodeToString(sum[:])
}

func npmFile(root, content string) string {
	sum := sha512.Sum512([]byte(content))
	return filepath.Join(root, npmTarball{digest: hex.EncodeToString(sum[:])}.file())
}

// put stores content under the hash of named, with an index line for key ("" = none).
func (c *npmCache) put(key, content, named string) {
	c.t.Helper()
	writeBytes := func(p, s string) {
		os.MkdirAll(filepath.Dir(p), 0o755)
		if err := os.WriteFile(p, []byte(s), 0o644); err != nil {
			c.t.Fatal(err)
		}
	}
	writeBytes(npmFile(c.dir, named), content)
	if key != "" {
		c.n++
		js, _ := json.Marshal(map[string]any{"key": key, "integrity": integrityOf(named), "size": len(content)})
		writeBytes(filepath.Join(c.dir, "index-v5", "aa", "bb", fmt.Sprint(c.n)), "\nnot json\n8eeea\t"+string(js))
	}
}

// SB-6: only what the public registry itself publishes under that hash is kept for other tasks.
func TestPromoteNPM(t *testing.T) {
	var mu sync.Mutex
	var asked []string
	published := map[string]string{
		"/is-odd/3.0.1":       "odd",
		"/@types%2fms/2.1.0":  "ms",
		"/tampered/1.0.0":     "the real one",
		"/damaged/1.0.0":      "damaged",
		"/pre/1.0.0-rc.1+b.2": "pre",
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		asked = append(asked, r.URL.EscapedPath())
		mu.Unlock()
		body, ok := published[r.URL.EscapedPath()]
		if !ok {
			http.NotFound(w, r)
			return
		}
		writeJSON(w, 200, map[string]any{"dist": map[string]string{"integrity": integrityOf(body)}})
	}))
	defer srv.Close()
	old := npmRegistry
	npmRegistry = srv.URL
	defer func() { npmRegistry = old; npmRefused.Clear() }()

	const reg = "make-fetch-happen:request-cache:https://registry.npmjs.org/"
	c := &npmCache{t: t, dir: filepath.Join(t.TempDir(), "_cacache")}
	keep := []string{"odd", "ms", "pre"}
	c.put(reg+"is-odd/-/is-odd-3.0.1.tgz", "odd", "odd")
	c.put(reg+"@types/ms/-/ms-2.1.0.tgz", "ms", "ms")
	c.put(reg+"pre/-/pre-1.0.0-rc.1+b.2.tgz", "pre", "pre")
	drop := []string{"no index", "other registry", "answer", "swapped", "damaged", "private"}
	c.put("", "no index", "no index")
	c.put("make-fetch-happen:request-cache:https://npm.example.com/x/-/x-1.0.0.tgz", "other registry", "other registry")
	c.put(reg+"is-odd", "answer", "answer")
	c.put(reg+"tampered/-/tampered-1.0.0.tgz", "swapped", "swapped") // published with another hash
	c.put(reg+"damaged/-/damaged-1.0.0.tgz", "bytes that are not it", "damaged")
	c.put(reg+"@corp/private/-/private-1.0.0.tgz", "private", "private") // the registry says 404

	dst := t.TempDir()
	if n := promoteNPM(c.dir, dst); n != len(keep) {
		t.Errorf("added %d, want %d (asked %v)", n, len(keep), asked)
	}
	for _, s := range keep {
		if b, err := os.ReadFile(npmFile(dst, s)); err != nil || string(b) != s {
			t.Errorf("%s not stored: %v", s, err)
		}
	}
	for _, s := range drop {
		if fileExists(npmFile(dst, s)) {
			t.Errorf("%q was stored", s)
		}
	}
	if len(asked) != 6 {
		t.Errorf("asked %v", asked)
	}
	_ = filepath.WalkDir(dst, func(p string, d os.DirEntry, err error) error {
		if strings.HasSuffix(p, ".tmp") {
			t.Errorf("left %s", p)
		}
		return nil
	})

	// The second time nothing already stored is looked up, and only what the task fetched counts as used.
	past := time.Now().Add(-time.Hour)
	seeded := npmFile(dst, "seeded")
	os.MkdirAll(filepath.Dir(seeded), 0o755)
	os.WriteFile(seeded, []byte("seeded"), 0o644)
	c.put("", "seeded", "seeded")
	os.Chtimes(seeded, past, past)
	os.Chtimes(npmFile(dst, "odd"), past, past)
	asked = nil
	if n := promoteNPM(c.dir, dst); n != 0 || len(asked) != 1 { // only the damaged one is tried again
		t.Errorf("second run added %d, asked %v", n, asked)
	}
	if st, _ := os.Stat(npmFile(dst, "odd")); time.Since(st.ModTime()) > time.Minute {
		t.Error("a package the task fetched was not marked as used")
	}
	if st, _ := os.Stat(seeded); time.Since(st.ModTime()) < time.Minute {
		t.Error("a package the task was only seeded with was marked as used")
	}
}

// With the registry out of reach nothing is kept, and it is not asked once per package.
func TestPromoteNPMRegistryDown(t *testing.T) {
	var asked atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked.Add(1)
		w.WriteHeader(503)
	}))
	defer srv.Close()
	old := npmRegistry
	npmRegistry = srv.URL
	defer func() { npmRegistry = old }()
	c := &npmCache{t: t, dir: t.TempDir()}
	for i := range 100 {
		s := fmt.Sprint("pkg", i)
		c.put("make-fetch-happen:request-cache:https://registry.npmjs.org/"+s+"/-/"+s+"-1.0.0.tgz", s, s)
	}
	if n := promoteNPM(c.dir, t.TempDir()); n != 0 || asked.Load() > npmLookupsAtOnce {
		t.Errorf("added %d after asking %d times", n, asked.Load())
	}
}

func TestParseNPMKey(t *testing.T) {
	for in, want := range map[string]string{
		"is-odd/-/is-odd-3.0.1.tgz": "is-odd 3.0.1", "@types/ms/-/ms-2.1.0.tgz": "@types/ms 2.1.0", "@types%2fms/-/ms-2.1.0.tgz": "@types/ms 2.1.0",
		"a/-/b-1.0.0.tgz": "", "a/-/a-.tgz": "", "a/b/-/b-1.tgz": "", "@a/-/a-1.tgz": "", "../x/-/x-1.tgz": "", "a/-/a-1.tgz?x=1": "", "a": "", "": "", "/-/-1.tgz": "",
	} {
		pkg, ver, ok := parseNPMKey(npmKeyPrefix + in)
		if got := strings.TrimSpace(pkg + " " + ver); ok != (want != "") || ok && got != want {
			t.Errorf("%q: %q %v, want %q", in, got, ok, want)
		}
	}
	if _, _, ok := parseNPMKey("make-fetch-happen:request-cache:https://registry.npmjs.org.example.com/a/-/a-1.tgz"); ok {
		t.Error("another host passed as the public registry")
	}
}

func waitGone(t *testing.T, p string) {
	t.Helper()
	for i := 0; i < 200; i++ {
		// A retired cache is first moved to "<name>.gone-<hex>" and deleted from there, so the folder
		// is only gone once those are gone too (or the test's temp folder is removed under the delete).
		left, _ := filepath.Glob(p + ".gone-*")
		if _, err := os.Stat(p); os.IsNotExist(err) && len(left) == 0 {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s was not deleted", p)
}

func TestCacheScopes(t *testing.T) {
	t.Setenv("GOSUMDB", "off")
	n := newTestPeerNode(t)

	// A task cache lives across jobs and goes when the task ends.
	d1, rel1 := n.acquireCache("task_a", "job1")
	d2, rel2 := n.acquireCache("task_a", "job2")
	if d1 != d2 {
		t.Fatal("two jobs of one task got different caches")
	}
	ro := filepath.Join(d1, "gomod", "x")
	os.MkdirAll(ro, 0o755)
	os.WriteFile(filepath.Join(ro, "f"), []byte("x"), 0o444)
	os.Chmod(ro, 0o555) // the go command leaves the module cache read-only
	rel1()
	n.closeCacheScope("task_a") // job2 still runs
	time.Sleep(50 * time.Millisecond)
	if _, err := os.Stat(d1); err != nil {
		t.Fatal("cache deleted while a job still used it")
	}
	rel2()
	waitGone(t, d1)

	// A job without a task gets a cache of its own, gone when it ends.
	d3, rel3 := n.acquireCache("", "job3")
	if !strings.HasSuffix(d3, "job_job3") {
		t.Fatalf("one-off cache %s", d3)
	}
	rel3()
	waitGone(t, d3)

	// A cache no one closes expires.
	d4, rel4 := n.acquireCache("task_b", "job4")
	rel4()
	n.mu.Lock()
	n.scopes["task_b"].last = time.Now().Add(-2 * cacheScopeTTL)
	n.mu.Unlock()
	n.expireCacheScopes()
	waitGone(t, d4)
}

func TestCacheSeededFromStore(t *testing.T) {
	n := newTestPeerNode(t)
	f := filepath.Join(n.npmStoreDir(), "content-v2", "sha512", "ab", "cd", "ef")
	os.MkdirAll(filepath.Dir(f), 0o755)
	os.WriteFile(f, []byte("pkg"), 0o644)
	d, rel := n.acquireCache("task_c", "job1")
	defer rel()
	if b, err := os.ReadFile(filepath.Join(d, "npm", "_cacache", "content-v2", "sha512", "ab", "cd", "ef")); err != nil || string(b) != "pkg" {
		t.Fatalf("npm cache not seeded: %v", err)
	}
	// SB-7: a single command is not made to wait for a copy of the whole store.
	d1, rel1 := n.acquireCache("", "job2")
	defer rel1()
	if _, err := os.Stat(filepath.Join(d1, "npm")); err == nil {
		t.Error("a command without a task got a copy of the store")
	}
	env := strings.Join(n.cacheEnv(d, true), "\n")
	if !strings.Contains(env, "GOPROXY=file://") || !strings.Contains(env, "GOMODCACHE="+filepath.Join(d, "gomod")) {
		t.Errorf("env: %s", env)
	}
}

// What older releases kept without checking goes at the first start.
func TestSweepRemovesUncheckedNPM(t *testing.T) {
	n := newTestPeerNode(t)
	old := filepath.Join(n.pkgStoreDir(), "npm", "_cacache", "content-v2", "sha512", "ab", "cd", "ef")
	kept := filepath.Join(n.npmStoreDir(), "content-v2", "sha512", "ab", "cd", "ef")
	cut := kept + ".1a2b3c4d.tmp"
	for _, p := range []string{old, kept, cut} {
		os.MkdirAll(filepath.Dir(p), 0o755)
		os.WriteFile(p, []byte("x"), 0o644)
	}
	n.sweepCaches()
	if fileExists(old) || fileExists(cut) || !fileExists(kept) {
		t.Errorf("old kept %v, checked kept %v", fileExists(old), fileExists(kept))
	}
}

func TestCapStore(t *testing.T) {
	store := t.TempDir()
	v := filepath.Join(store, "go", "m", "@v")
	os.MkdirAll(v, 0o755)
	old := time.Now().Add(-time.Hour)
	for i, name := range []string{"v1.0.0.mod", "v1.0.0.zip", "v1.1.0.mod", "v1.1.0.zip"} {
		p := filepath.Join(v, name)
		os.WriteFile(p, bytes.Repeat([]byte("x"), 100), 0o644)
		if i < 2 {
			os.Chtimes(p, old, old)
		}
	}
	capStore(store, 250)
	if fileExists(filepath.Join(v, "v1.0.0.mod")) || !fileExists(filepath.Join(v, "v1.1.0.zip")) {
		t.Error("the cap should drop the oldest files first")
	}
	if b, _ := os.ReadFile(filepath.Join(store, sandbox.GoLists, "m", "@v", "list")); string(b) != "v1.1.0\n" {
		t.Errorf("list = %q", b)
	}
}

func TestMatchGlobs(t *testing.T) {
	for _, c := range []struct {
		g, p string
		want bool
	}{
		{"private.example", "private.example/x/y", true},
		{"*.corp.example", "git.corp.example/a", true},
		{"github.com/me/*", "github.com/me/repo/sub", true},
		{"github.com/me/*", "github.com/other/repo", false},
		{"", "github.com/a/b", false},
	} {
		if got := matchGlobs(c.g, c.p); got != c.want {
			t.Errorf("matchGlobs(%q, %q) = %v", c.g, c.p, got)
		}
	}
}

// SB-5: a task that runs again while its previous cache is still being retired must get a folder that the
// retirement does not delete.
func TestCacheReacquiredWhileRetiring(t *testing.T) {
	t.Setenv("GOSUMDB", "off")
	n := newTestPeerNode(t)
	d1, rel1 := n.acquireCache("task_r", "job1")
	os.WriteFile(filepath.Join(d1, "old"), []byte("x"), 0o644)

	n.storeMu.Lock() // a retirement in progress holds this for as long as its checks take
	rel1()
	n.closeCacheScope("task_r")
	d2, rel2 := n.acquireCache("task_r", "job2")
	if d2 != d1 {
		t.Fatalf("second run got %s, want %s", d2, d1)
	}
	if _, err := os.Stat(filepath.Join(d2, "old")); err == nil {
		t.Fatal("the second run was given the cache that is being retired")
	}
	if err := os.WriteFile(filepath.Join(d2, "new"), []byte("y"), 0o644); err != nil {
		t.Fatal(err)
	}
	n.storeMu.Unlock()

	deadline := time.Now().Add(10 * time.Second)
	for {
		entries, _ := os.ReadDir(n.cacheRoot())
		if len(entries) == 1 && entries[0].Name() == "task_r" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("retired cache not removed: %v", entries)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if _, err := os.Stat(filepath.Join(d2, "new")); err != nil {
		t.Fatal("the running job's cache was deleted by the earlier retirement")
	}
	rel2()
	n.closeCacheScope("task_r")
	waitGone(t, d2)
}

// A zip of a few KB can unpack to many GB; the check stops at the size the go command allows.
func TestHashZipStopsAtTheSizeLimit(t *testing.T) {
	p := filepath.Join(t.TempDir(), "x.zip")
	f, err := os.Create(p)
	if err != nil {
		t.Fatal(err)
	}
	z := zip.NewWriter(f)
	block := make([]byte, 1<<20)
	for i := range 3 { // each under the limit, together over it
		w, _ := z.Create(fmt.Sprint("f", i))
		for range maxPackage >> 20 / 2 {
			w.Write(block)
		}
	}
	z.Close()
	f.Close()
	if _, err := hashZip(p); !errors.Is(err, errPackageTooBig) {
		t.Fatalf("a zip that unpacks to %d MB: %v", 3*(maxPackage>>20/2), err)
	}
	small := filepath.Join(t.TempDir(), "go.mod")
	os.WriteFile(small, []byte("0123456789"), 0o644)
	if _, err := readPlainFile(small, 9); !errors.Is(err, errPackageTooBig) {
		t.Errorf("a file over its limit: %v", err)
	}
	if b, err := readPlainFile(small, 10); err != nil || len(b) != 10 {
		t.Errorf("a file at its limit: %d bytes, %v", len(b), err)
	}
}

func TestHashZipRefusesCountlessFiles(t *testing.T) {
	defer func(n int) { maxModFiles = n }(maxModFiles)
	maxModFiles = 3000
	for n, ok := range map[int]bool{3000: true, 3001: false} {
		p := filepath.Join(t.TempDir(), "x.zip")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		z := zip.NewWriter(f)
		for i := range n {
			z.Create(fmt.Sprintf("a/long/enough/name/for/headers/to/cross/a/megabyte/of/reading/%0400d", i))
		}
		z.Close()
		f.Close()
		if _, err := hashZip(p); (err == nil) != ok || err != nil && !errors.Is(err, errPackageTooBig) {
			t.Errorf("%d files: %v", n, err)
		}
	}
}

// G-1: the clean-up at the start of a node checks old packages for minutes, and then deleted the cache of a task that had
// gone on meanwhile, with its command running.
func TestSweepLeavesTheCacheOfARunningJob(t *testing.T) {
	n := newTestPeerNode(t)
	asked, answer := make(chan struct{}, 9), make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		asked <- struct{}{}
		<-answer
		w.WriteHeader(404)
	}))
	defer srv.Close()
	old := sumDBURL
	sumDBURL = srv.URL
	defer func() { sumDBURL = old }()

	put := func(p ...string) string {
		f := filepath.Join(append([]string{n.cacheRoot()}, p...)...)
		if err := errors.Join(os.MkdirAll(filepath.Dir(f), 0o755), os.WriteFile(f, []byte("module example.com/m\n"), 0o644)); err != nil {
			t.Fatal(err)
		}
		return f
	}
	put("task_a", "gomod", "cache", "download", "example.com", "m", "@v", "v1.0.0.mod")
	put("task_b", "go-build", "old.o")
	kept := put("task_c", "go-build", "old.o")
	put("task_d.gone-1a2b3c4d", "x") // left by a crash

	_, releaseC := n.acquireCache("task_c", "job0") // there before the clean-up looks
	defer releaseC()
	done := make(chan struct{})
	go func() { n.sweepCaches(); close(done) }()
	<-asked
	dir, release := n.acquireCache("task_b", "job1") // while it is busy with task_a
	defer release()
	mine := filepath.Join(dir, "running.o")
	if err := os.WriteFile(mine, []byte("x"), 0o644); err != nil {
		t.Fatal(err)
	}
	close(answer)
	<-done
	if !fileExists(mine) || !fileExists(kept) {
		t.Errorf("files of running jobs: started meanwhile %v, before %v", fileExists(mine), fileExists(kept))
	}
	left, _ := os.ReadDir(n.cacheRoot())
	var names []string
	for _, e := range left {
		names = append(names, e.Name())
	}
	if strings.Join(names, " ") != "task_b task_c" {
		t.Errorf("caches left: %v", names)
	}
}

// G-2: the store's own list of versions came before the proxy's, so "x@latest" was the newest version some earlier task had
// used, and "x@v1.5" failed. Without the network the store's list is all there is.
func TestStoreDoesNotHideNewerGoVersions(t *testing.T) {
	if _, err := exec.LookPath("go"); err != nil {
		t.Skip(err)
	}
	mk := func(vers ...string) string {
		store := t.TempDir()
		v := filepath.Join(store, "go", "example.com", "m", "@v")
		if err := os.MkdirAll(v, 0o755); err != nil {
			t.Fatal(err)
		}
		for _, x := range vers {
			os.WriteFile(filepath.Join(v, x+".mod"), []byte("module example.com/m\n"), 0o644)
			os.WriteFile(filepath.Join(v, x+".info"), []byte(`{"Version":"`+x+`"}`), 0o644)
			makeModZip(t, filepath.Join(v, x+".zip"), "example.com/m@"+x, map[string]string{"go.mod": "module example.com/m\n", "m.go": "package m\n"})
		}
		return store
	}
	n := newTestPeerNode(t)
	n.dataDir = t.TempDir()
	if err := os.Rename(mk("v1.0.0", "v1.1.0"), n.pkgStoreDir()); err != nil {
		t.Fatal(err)
	}
	oldList := filepath.Join(n.pkgStoreDir(), "go", "example.com", "m", "@v", "list") // as older versions left it
	if err := os.WriteFile(oldList, []byte("v1.0.0\nv1.1.0\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	n.sweepCaches()
	if fileExists(oldList) {
		t.Error("the list of an older version is still there")
	}
	public := mk("v1.0.0", "v1.1.0", "v1.5.0", "v1.5.1")
	os.WriteFile(filepath.Join(public, "go", "example.com", "m", "@v", "list"), []byte("v1.0.0\nv1.1.0\nv1.5.0\nv1.5.1\n"), 0o644)
	upstream := sandbox.FileURL(filepath.Join(public, "go"))

	goCmd := func(network bool, args ...string) string {
		dir := t.TempDir()
		os.WriteFile(filepath.Join(dir, "go.mod"), []byte("module x\n\ngo 1.20\n\nrequire example.com/m v1.1.0\n"), 0o644)
		os.WriteFile(filepath.Join(dir, "x.go"), []byte("package x\n\nimport _ \"example.com/m\"\n"), 0o644)
		c := exec.Command("go", args...)
		c.Dir = dir
		c.Env = append(os.Environ(), "GOPROXY="+sandbox.GoProxy(n.pkgStoreDir(), upstream, network), "GONOSUMDB=*", "GOFLAGS=-mod=mod -modcacherw",
			"GOMODCACHE="+filepath.Join(dir, "mod"), "GOTOOLCHAIN=local", "GOWORK=off")
		b, err := c.CombinedOutput()
		return strings.TrimSpace(fmt.Sprintf("%s %v", strings.TrimSpace(string(b)), err))
	}
	for _, c := range []struct {
		network bool
		query   string
		want    string
	}{
		{true, "latest", "v1.5.1"}, {true, "v1.5", "v1.5.1"}, {true, ">=v1.2.0", "v1.5.0"}, {true, "v1.1.0", "v1.1.0"},
		{false, "latest", "v1.1.0"}, {false, "v1.0.0", "v1.0.0"},
	} {
		if got := goCmd(c.network, "list", "-m", "example.com/m@"+c.query); got != "example.com/m "+c.want+" <nil>" {
			t.Errorf("network %v, @%s: %s, want %s", c.network, c.query, got, c.want)
		}
	}
	for _, network := range []bool{true, false} { // the usual case: exact versions in go.mod
		if got := goCmd(network, "build", "./..."); !strings.HasSuffix(got, "<nil>") {
			t.Errorf("network %v: go build: %s", network, got)
		}
	}
}
