package main

import (
	"archive/tar"
	"compress/gzip"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

// A tarball whose entries go through a link that leads outside must not unpack there.
func TestExtractTarGzStaysInside(t *testing.T) {
	skipNoSymlinks(t)
	pack := func(hs ...tar.Header) string {
		p := filepath.Join(t.TempDir(), "a.tar.gz")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		gz := gzip.NewWriter(f)
		tw := tar.NewWriter(gz)
		for _, h := range hs {
			h.Mode = 0o755
			if h.Typeflag == tar.TypeReg {
				h.Size = 2
			}
			if err := tw.WriteHeader(&h); err != nil {
				t.Fatal(err)
			}
			if h.Typeflag == tar.TypeReg {
				tw.Write([]byte("hi"))
			}
		}
		tw.Close()
		gz.Close()
		f.Close()
		return p
	}
	outside := t.TempDir()
	for name, a := range map[string]string{
		"file under a link": pack(tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: outside}, tar.Header{Name: "d/x", Typeflag: tar.TypeReg}),
		"folder under it":   pack(tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: outside}, tar.Header{Name: "d/sub/", Typeflag: tar.TypeDir}),
		"link under it":     pack(tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: outside}, tar.Header{Name: "d/l", Typeflag: tar.TypeSymlink, Linkname: "y"}),
		"link by link":      pack(tar.Header{Name: "a", Typeflag: tar.TypeSymlink, Linkname: "."}, tar.Header{Name: "a/l", Typeflag: tar.TypeSymlink, Linkname: ".."}, tar.Header{Name: "l/x", Typeflag: tar.TypeReg}),
		"dangling link":     pack(tar.Header{Name: "d", Typeflag: tar.TypeSymlink, Linkname: filepath.Join(outside, "new")}, tar.Header{Name: "d", Typeflag: tar.TypeReg}),
	} {
		top := t.TempDir()
		dest := filepath.Join(top, "dest")
		if err := os.Mkdir(dest, 0o755); err != nil {
			t.Fatal(err)
		}
		_ = extractTarGz(a, dest) // refusing the entry and refusing the archive are both fine
		if left, _ := os.ReadDir(top); len(left) != 1 {
			t.Errorf("%s: written above the folder", name)
		}
		if left, _ := os.ReadDir(outside); len(left) != 0 {
			t.Errorf("%s: written outside the folder: %v", name, left[0].Name())
			os.RemoveAll(filepath.Join(outside, left[0].Name()))
		}
	}
	// What real llama.cpp builds hold still unpacks.
	dest := t.TempDir()
	good := pack(tar.Header{Name: "b/", Typeflag: tar.TypeDir}, tar.Header{Name: "b/libx.so.1", Typeflag: tar.TypeReg},
		tar.Header{Name: "b/libx.so", Typeflag: tar.TypeSymlink, Linkname: "libx.so.1"})
	if err := extractTarGz(good, dest); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(filepath.Join(dest, "b", "libx.so")); err != nil || string(b) != "hi" {
		t.Errorf("the library link: %q %v", b, err)
	}
}

func TestDanglingLinkIsOutside(t *testing.T) {
	skipNoSymlinks(t)
	root, outside := t.TempDir(), t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "new.txt"), filepath.Join(root, "out")); err != nil {
		t.Fatal(err)
	}
	if withinRootResolved(root, filepath.Join(root, "out")) || withinRootResolved(root, filepath.Join(root, "out", "deeper")) {
		t.Error("a link to a file that does not exist yet counts as inside")
	}
	if !withinRootResolved(root, filepath.Join(root, "new", "file.txt")) {
		t.Error("a plain new file must be fine")
	}
}

func TestBrowseAnswerFits(t *testing.T) {
	if s := cutRunes("aé", 2); s != "a" {
		t.Errorf("cut inside a character: %q", s)
	}
	for _, unit := range []string{"plain ", "\"\n", "\x01", "é"} {
		r := &browseResult{Title: "T", Text: strings.Repeat(unit, 40000/len(unit)), Notes: []string{"n"}}
		r.fit(browseMaxAnswer)
		if n := len(r.encode()); n > browseMaxAnswer {
			t.Errorf("%q: %d bytes", unit, n)
		}
		if !utf8.ValidString(r.Text) || r.Text == "" {
			t.Errorf("%q: text broken or gone", unit)
		}
		if strings.Count(r.Text, browseCut) > 1 {
			t.Errorf("%q: more than one note about the cut", unit)
		}
	}
	short := &browseResult{Text: "hello"}
	if short.fit(browseMaxAnswer); short.Text != "hello" {
		t.Errorf("a short page was changed: %q", short.Text)
	}
}

func TestDocxBackgroundDrawing(t *testing.T) {
	doc := func(inner string) []byte {
		return officeZip("", map[string]string{"word/document.xml": `<?xml version="1.0"?><w:document ` + wNS + `>` + inner + `</w:document>`})
	}
	body := `<w:body><w:p><w:r><w:t>Hi</w:t></w:r></w:p></w:body>`
	if p := officeFileProblem("a.docx", doc(`<w:background w:color="FFFFFF"><w:drawing/></w:background>`+body)); p != "" {
		t.Errorf("a page background with a drawing: %s", p)
	}
}

func TestPreviewTargetsRefuseFlagNames(t *testing.T) {
	if os.PathSeparator != '/' {
		t.Skip("file names")
	}
	task := &Task{ID: "t1", dir: t.TempDir()}
	repo := task.repoDir()
	os.MkdirAll(repo, 0o755)
	for _, n := range []string{"--flag.html", "ok.html"} {
		if err := os.WriteFile(filepath.Join(repo, n), []byte("<p>x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	task.Touched = []string{"--flag.html", "ok.html"}
	got := append(previewTargets(task, &Plan{}), previewTargets(task, &Plan{PreviewPage: "--flag.html"})...)
	if len(got) != 2 {
		t.Fatalf("targets: %+v", got)
	}
	for _, tg := range got {
		if strings.HasPrefix(tg.Page, "-") {
			t.Errorf("target %q would be read as a browser option", tg.Page)
		}
	}
}

// An app that never answers must give an error, not two pictures of an error page.
func TestAppShotScriptNeedsAnAnswer(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script")
	}
	for _, bin := range []string{"sh", "curl", "pkill"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	script := strings.Replace(appShotScript, "$i -lt 40", "$i -lt 1", 1)
	if script == appShotScript {
		t.Fatal("the wait loop moved: fix this test")
	}
	run := func(url string) (string, int, bool) {
		dir := t.TempDir()
		chrome := filepath.Join(dir, "chrome")
		os.WriteFile(chrome, []byte("#!/bin/sh\necho ran >> browser.log\n"), 0o755)
		cmd := exec.Command("sh", "-c", script, "sh", chrome, "echo cannot start; sleep 60 & wait", url, "--x")
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "http_proxy=http://127.0.0.1:9", "no_proxy=")
		cmd.WaitDelay = 2 * time.Second
		out, _ := cmd.CombinedOutput()
		_, err := os.Stat(filepath.Join(dir, "browser.log"))
		return string(out), cmd.ProcessState.ExitCode(), err == nil
	}
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	dead := "http://" + l.Addr().String() + "/"
	l.Close()
	if out, code, ran := run(dead); code != 97 || ran || !strings.Contains(out, "cannot start") {
		t.Errorf("nothing listening: exit %d, browser ran %v, %q", code, ran, out)
	}
	mute, err := net.Listen("tcp", "127.0.0.1:0") // takes the connection and says nothing
	if err != nil {
		t.Fatal(err)
	}
	defer mute.Close()
	if _, code, ran := run("http://" + mute.Addr().String() + "/"); code != 97 || ran {
		t.Errorf("an app that never answers: exit %d, browser ran %v", code, ran)
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { http.Error(w, "login", 401) }))
	defer srv.Close()
	if _, _, ran := run(srv.URL); !ran {
		t.Error("an app that answers with an error page still gets its screenshots")
	}
}

func TestGoArchiveCleanupKeepsOthers(t *testing.T) {
	data := goTarball(t)
	name := "go1.24.7.linux-amd64.tar.gz"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/" || r.URL.Path == "" {
			w.Write([]byte(`[{"version":"go1.24.7","stable":true,"files":[{"filename":"` + name + `","os":"linux","arch":"amd64","sha256":"` + sha256Hex(data) + `","size":` + itoa(len(data)) + `,"kind":"archive"}]}]`))
			return
		}
		w.Write(data)
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_GO_DL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	dir := c.toolchainDir("go")
	os.MkdirAll(dir, 0o755)
	old, other := filepath.Join(dir, "go1.23.0.linux-amd64.tar.gz"), filepath.Join(dir, "go1.23.0.linux-arm64.tar.gz")
	os.WriteFile(old, []byte("x"), 0o644)
	os.WriteFile(other, []byte("x"), 0o644)
	if _, err := c.ensureGo(t.Context(), "linux", "amd64"); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("the older archive for the same platform was kept")
	}
	if _, err := os.Stat(other); err != nil {
		t.Error("the archive for another platform was deleted")
	}
}

func TestPlainJobCachesStayInTheTask(t *testing.T) {
	n := &Node{dataDir: t.TempDir()}
	dir := t.TempDir()
	env := strings.Join(n.cacheEnv(dir, false), "\n")
	for _, k := range []string{"GOPATH", "XDG_CACHE_HOME"} {
		if !strings.Contains(env, k+"="+dir) {
			t.Errorf("%s does not point into the task's cache", k)
		}
	}
}

// Where no sandbox ends what a command leaves behind (macOS, or switched off), the previewed app kept running when it was
// not the start command's own child ("cd web && go run .", a server that restarts itself on changes). It held its port, so the
// next preview showed the old app.
func TestAppShotScriptStopsTheWholeApp(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("sh script")
	}
	for _, bin := range []string{"sh", "curl"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skip("no " + bin)
		}
	}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	defer srv.Close()
	dir := t.TempDir()
	chrome := filepath.Join(dir, "chrome")
	os.WriteFile(chrome, []byte("#!/bin/sh\nsleep 0.5\nexit 3\n"), 0o755) // time for the app to start
	app := "true; sh -c 'sh -c \"echo \\$\\$ > app.pid; exec sleep 60\"; true'; true"
	cmd := exec.CommandContext(t.Context(), "sh", "-c", appShotScript, "sh", chrome, app, srv.URL, "--x")
	cmd.Dir = dir
	setProcGroup(cmd) // as the node starts it
	cmd.WaitDelay = 5 * time.Second
	defer killProcGroup(cmd)
	out, _ := cmd.CombinedOutput()
	if code := cmd.ProcessState.ExitCode(); code != 3 {
		t.Errorf("exit %d, want the browser's 3: %s", code, out)
	}
	b, err := os.ReadFile(filepath.Join(dir, "app.pid"))
	pid, _ := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid == 0 {
		t.Fatalf("the app did not start: %v %s", err, out)
	}
	for i := 0; i < 100; i++ {
		if exec.Command("kill", "-0", strconv.Itoa(pid)).Run() != nil {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Error("the app still runs")
}
