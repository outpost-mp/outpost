package main

import (
	"bytes"
	"cmp"
	"compress/gzip"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Tests for what surrounds a model server, that mutation testing (testing/mutate) showed were missing: the model that is
// back after a restart, the check that llama.cpp runs on this machine, a download straight from Hugging Face, and the
// model that is unloaded because nobody asked.

func TestModelIsBackAfterARestart(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	starts := func(what string, want bool) {
		t.Helper()
		s.llama.stop()
		s.started()
		s.autoload()
		if name, ready, _, _ := s.llama.status(); (name == "m" && ready) != want {
			t.Errorf("%s: %q runs, ready %v", what, name, ready)
		}
		if l := s.started(); (l[0] != "") != want {
			t.Errorf("%s: started %q", what, l)
		}
	}
	starts("nothing was loaded", false)
	s.saveAutoload(&ModelLoad{Name: "m", GPULayers: "0", Ctx: 1024})
	starts("a model was loaded", true)
	if s.llama.opts.Ctx != 1024 {
		t.Errorf("loaded with %+v", s.llama.opts)
	}

	good, _ := os.ReadFile(s.autoloadPath())
	os.WriteFile(s.autoloadPath()+".bak", good, 0o644)
	os.WriteFile(s.autoloadPath(), []byte("{"), 0o644)
	starts("the note of it is damaged, its copy is not", true)
	os.WriteFile(s.autoloadPath()+".bak", []byte("{"), 0o644)
	starts("both are damaged", false)
	os.WriteFile(s.autoloadPath(), []byte("{}"), 0o644)
	starts("a note without a model", false)

	s.saveAutoload(&ModelLoad{Name: "gone", GPULayers: "0"})
	starts("its files are gone", false)
	if e := s.lastErr(); e != "" {
		t.Errorf("a model that was removed is no failure to show: %q", e)
	}
	s.saveAutoload(&ModelLoad{Name: "m", Engine: engineVLLM})
	starts("it ran on vLLM, which is gone", false)
	s.saveAutoload(&ModelLoad{Name: "m", Engine: "something new"})
	starts("it ran on a program this version does not know", false)

	// A pool's keys never go to the disk, and the controller loads that model again itself.
	s.saveAutoload(&ModelLoad{Name: "m"})
	os.WriteFile(s.autoloadPath()+".bak", good, 0o644)
	s.saveAutoload(&ModelLoad{Name: "m", RPCPeers: []RPCPeer{{Addr: "192.0.2.5:8444", Token: "secret"}}})
	if fileExists(s.autoloadPath()) || fileExists(s.autoloadPath()+".bak") {
		t.Error("a note is left behind")
	}
	starts("it was pooled", false)

	s.saveAutoload(&ModelLoad{Name: "m", GPULayers: "0"})
	cur := filepath.Join(s.llamaDir(), "current.json")
	rec, _ := os.ReadFile(cur)
	os.Remove(cur)
	starts("no llama.cpp", false)
	if e := s.lastErr(); e != "" {
		t.Errorf("no llama.cpp yet: %q", e)
	}
	os.WriteFile(cur, rec, 0o644)
	starts("all is well again", true)
	s.saveAutoload(nil)
	starts("it was unloaded", false)
}

// Whether llama.cpp runs on this machine, and in plain words what is missing when it does not.
func TestCheckThatAProgramRuns(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-ins are shell scripts")
	}
	dir := t.TempDir()
	server := filepath.Join(dir, "llama-server")
	check := func(script string) string {
		t.Helper()
		if err := os.WriteFile(server, []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		return checkBinaryRuns(server, "llama-server", "llama.cpp", "version:")
	}
	missing := func(lib string) string {
		return `echo "llama-server: error while loading shared libraries: ` + lib + `: cannot open shared object file" >&2; exit 127`
	}
	for _, tc := range []struct{ name, script, want string }{
		{"it runs", "exit 0", ""},
		{"it says its version and ends with an error", "echo Version: 1; exit 1", ""},
		{"another fault", "echo one; echo two; exit 3", "llama-server " + binaryNotHere + ": exit status 3 one | two"},
		{"a library with a known package", missing("libvulkan.so.1"), "llama.cpp needs libvulkan.so.1, " + binaryNoLib + ". Install it with: sudo apt install -y libvulkan1"},
		{"a library nobody knows", missing("libx.so.9"), "llama.cpp needs the system library libx.so.9, " + binaryNoLib + "."},
		{"in its own folder", `[ "$(pwd -P)" = "$(cd "$(dirname "$0")" && pwd -P)" ]`, ""},
	} {
		if got := check(tc.script); got != tc.want {
			t.Errorf("%s:\n got %q\nwant %q", tc.name, got, tc.want)
		}
	}
	if got := check("echo \"/lib/libc.so.6: version \\`GLIBC_9.99' not found\" >&2; exit 1"); !strings.HasPrefix(got, glibcTooOldMarker+": this build needs glibc 9.99") {
		t.Errorf("an old system: %q", got)
	}
	if got := glibcTooOld("version `GLIBC_9.99' not found", ""); !strings.HasSuffix(got, "has glibc an older version") {
		t.Errorf("a system that does not say its version: %q", got)
	}

	old := binaryCheckWait
	binaryCheckWait = time.Second
	defer func() { binaryCheckWait = old }()
	if got := check("exec sleep 60"); got != "llama-server "+binaryNotHere+": "+binaryTooSlow {
		t.Errorf("a program that hangs: %q", got)
	}
	binaryCheckWait = old

	// A library that Outpost brings along is put beside the program, once.
	const lib = "libatomic.so.1"
	if bundledLibs[lib] == nil {
		return
	}
	if got := check(`[ -s "$(dirname "$0")/` + lib + `" ] && exit 0; ` + missing(lib)); got != "" {
		t.Errorf("a library that Outpost has: %q", got)
	}
	if got := check(missing(lib)); !strings.Contains(got, "needs "+lib) {
		t.Errorf("it is there and still not found: %q", got)
	}
}

// A program that is still open for writing, because a process started meanwhile holds it, is tried again.
func TestCheckWaitsForABusyProgram(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("only Linux refuses it, and the stand-in is a shell script")
	}
	p := filepath.Join(t.TempDir(), "llama-server")
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY, 0o755)
	if err != nil {
		t.Fatal(err)
	}
	f.WriteString("#!/bin/sh\necho version: 1.2\n")
	if err := exec.Command(p).Run(); !errors.Is(err, syscall.ETXTBSY) {
		f.Close()
		t.Skipf("this kernel starts it all the same: %v", err)
	}
	time.AfterFunc(200*time.Millisecond, func() { f.Close() })
	if got := checkBinaryRuns(p, "llama-server", "llama.cpp", "version:"); got != "" {
		t.Error(got)
	}
	again, err := os.OpenFile(p, os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	time.AfterFunc(200*time.Millisecond, func() { again.Close() })
	if v, ok := toolVersion(p, toolSpec{name: "x", versionArg: []string{"--version"}}); !ok || v != "1.2" {
		t.Errorf("a tool: %q %v", v, ok)
	}
}

func TestUnpackALibrary(t *testing.T) {
	dst := filepath.Join(t.TempDir(), "lib")
	var b bytes.Buffer
	z := gzip.NewWriter(&b)
	z.Write(bytes.Repeat([]byte("library "), 5000))
	z.Close()
	if err := writeGunzip(dst, []byte("no gzip")); err == nil {
		t.Error("unpacked what is no gzip")
	}
	if err := writeGunzip(dst, b.Bytes()[:b.Len()-9]); err == nil {
		t.Error("unpacked half a file")
	}
	if left, _ := filepath.Glob(dst + "*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
	if err := writeGunzip(filepath.Join(dst, "no", "folder"), b.Bytes()); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("into no folder: %v", err)
	}
	if err := writeGunzip(dst, b.Bytes()); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dst); len(got) != 40000 {
		t.Errorf("%d bytes", len(got))
	}
}

// A download straight from Hugging Face, file by file: what the person sees of it, and that nothing wrong is kept.
func TestModelStraightFromHuggingFace(t *testing.T) {
	a, b := bytes.Repeat([]byte("a"), 3000), bytes.Repeat([]byte("b"), 1000)
	status := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		data := map[string][]byte{"/acme/m/resolve/main/a.gguf": a, "/acme/m/resolve/main/b.gguf": b}[r.URL.Path]
		if status != 0 || data == nil {
			w.WriteHeader(cmp.Or(status, 404))
			return
		}
		http.ServeContent(w, r, "f", time.Time{}, bytes.NewReader(data))
	}))
	defer srv.Close()
	n := testNode(t)
	sent := recordNodeSends(t, n)
	file := func(name string, data []byte) ModelFetchFile {
		return ModelFetchFile{ModelFile: ModelFile{Path: name, Bytes: int64(len(data)), SHA256: strings.ToUpper(sumHex(data))}, URL: srv.URL + "/acme/m/resolve/main/" + name}
	}
	fetch := func(mf ModelFetch) (reports []OpStatus, last OpStatus) {
		t.Helper()
		had := len(statusesOf(sent(), "model.fetch"))
		mf.Base = srv.URL
		n.fetchModel(mf)
		waitUntil(t, "the end of the download", func() bool {
			reports = nil
			for _, e := range sent() {
				var st OpStatus
				if e.Type == "node.op_status" && json.Unmarshal(e.Body, &st) == nil && st.Op == "model.fetch" {
					reports = append(reports, st)
				}
			}
			reports = reports[had:]
			return len(reports) > 0 && slices.Contains([]string{"done", "failed", "paused"}, reports[len(reports)-1].State)
		})
		return reports, reports[len(reports)-1]
	}
	has := func(name string) bool { _, err := n.modelManifest(name); return err == nil }

	reports, last := fetch(ModelFetch{Name: "m", Files: []ModelFetchFile{file("a.gguf", a), file("b.gguf", b)}})
	if last.State != "done" || last.BytesDone != 4000 || last.BytesTotal != 4000 || last.Progress != 1 {
		t.Fatalf("ended with %+v", last)
	}
	if first := reports[0]; first.State != "downloading" || first.BytesDone != 0 || first.BytesTotal != 4000 {
		t.Errorf("began with %+v", first)
	}
	for i, r := range reports[1:] {
		if r.BytesDone < reports[i].BytesDone || r.BytesDone > 4000 {
			t.Errorf("report %d goes back or too far: %+v after %+v", i+1, r, reports[i])
		}
	}
	m, err := n.modelManifest("m")
	if err != nil || len(m.Files) != 2 || m.Files[0].Path != "a.gguf" || m.Files[0].Bytes != 3000 || !strings.EqualFold(m.Files[1].SHA256, sumHex(b)) {
		t.Fatalf("stored as %+v, %v", m, err)
	}
	if n.readVerified()["m"] != Version {
		t.Error("its files were just checked, and the first load reads all of them again")
	}
	if err := n.verifyModel("m"); err != nil {
		t.Error(err)
	}

	status = 500 // a model that is here is not fetched again
	if reports, last = fetch(ModelFetch{Name: "m", Files: []ModelFetchFile{file("a.gguf", a)}}); last.State != "done" || len(reports) != 1 {
		t.Errorf("a model that is here: %+v", reports)
	}
	for code, token := range map[int]string{401: "", 403: "hf_x"} {
		status = code
		_, last = fetch(ModelFetch{Name: "gated", Token: token, Files: []ModelFetchFile{file("a.gguf", a)}})
		want := "acme/m is gated: accept its license on huggingface.co/acme/m"
		if token != "" {
			want = "token was refused for acme/m"
		}
		if last.State != "failed" || !strings.Contains(last.Error, "download a.gguf") || !strings.Contains(last.Error, want) || has("gated") {
			t.Errorf("%d: %+v", code, last)
		}
	}
	status = 0
	wrong := file("a.gguf", a)
	wrong.SHA256 = sumHex(b)
	if _, last = fetch(ModelFetch{Name: "wrong", Files: []ModelFetchFile{wrong}}); last.State != "failed" || !strings.Contains(last.Error, "SHA-256") || has("wrong") {
		t.Errorf("wrong contents: %+v", last)
	}
	if left, _ := filepath.Glob(filepath.Join(n.modelsDir(), "wrong", "a.gguf*")); len(left) != 0 {
		t.Errorf("wrong contents are kept: %v", left)
	}
	unknown := file("a.gguf", a)
	unknown.SHA256 = "" // Hugging Face does not say it for every file
	if _, last = fetch(ModelFetch{Name: "unknown", Files: []ModelFetchFile{unknown}}); last.State != "done" || !has("unknown") {
		t.Errorf("a checksum that is not known: %+v", last)
	}

	outside := file("a.gguf", a)
	outside.Path = "../a.gguf"
	for name, mf := range map[string]ModelFetch{
		"a path that leaves the folder": {Name: "x", Files: []ModelFetchFile{outside}},
		"a name that leaves the folder": {Name: "../x", Files: []ModelFetchFile{file("a.gguf", a)}},
		"no files":                      {Name: "x"},
	} {
		if _, last = fetch(mf); last.State != "failed" || !strings.Contains(last.Error, "bad ") || has("x") {
			t.Errorf("%s: %+v", name, last)
		}
	}
	if fileExists(filepath.Join(n.modelsDir(), "a.gguf")) || fileExists(filepath.Join(n.dataDir, "x")) {
		t.Error("something was written outside the model's folder")
	}

	// A file stands where the model's folder is to be.
	os.WriteFile(filepath.Join(n.modelsDir(), "taken"), nil, 0o644)
	if _, last = fetch(ModelFetch{Name: "taken", Files: []ModelFetchFile{file("a.gguf", a)}}); last.State != "failed" || last.Error == "" {
		t.Errorf("no folder: %+v", last)
	}
	os.MkdirAll(filepath.Join(n.modelsDir(), "nolist", "manifest.json"), 0o755)
	if _, last = fetch(ModelFetch{Name: "nolist", Files: []ModelFetchFile{file("a.gguf", a)}}); last.State != "failed" {
		t.Errorf("its list of files cannot be written: %+v", last)
	}
}

// A model unloaded because nobody asked is loaded for the next request; when that fails the person hears why, and the next
// request tries again.
func TestIdleModelThatDoesNotComeBack(t *testing.T) {
	s := newStartNode(t)
	s.model("m", "m.gguf")
	l := s.llama
	if l.coldModel() != "" {
		t.Error("nothing was loaded yet")
	}
	l.load(ModelLoad{Name: "m", GPULayers: "0"})
	if l.coldModel() != "" {
		t.Error("a model that runs is not an idle one")
	}

	l.setIdleAfter(time.Minute)
	l.touch()
	l.mu.Lock()
	used := l.lastUsed
	l.mu.Unlock()
	if time.Since(used) > time.Minute || l.idleCheck(used.Add(time.Minute-1)) {
		t.Error("unloaded before its time")
	}
	if !l.idleCheck(used.Add(time.Minute)) || l.coldModel() != "m" {
		t.Errorf("not unloaded when its time was up: %q", l.coldModel())
	}
	if l.idleCheck(used.Add(time.Hour)) {
		t.Error("unloaded twice")
	}

	if e := l.wake("other"); e != nil || l.coldModel() != "m" {
		t.Errorf("a request for another model: %v, %q", e, l.coldModel())
	}
	s.refuse("-m")
	for range 2 {
		if e := l.wake("m"); e == nil || !e.Retryable || !strings.Contains(e.Message, "after idle unload failed") || !strings.Contains(e.Message, "cannot use -m") {
			t.Fatalf("got %+v", e)
		}
		if l.coldModel() != "m" {
			t.Fatal("the model is forgotten, so no request loads it again")
		}
	}
	s.refuse()
	l.pause = once("start:spawned", func() { l.stopIf(l.begin()) })
	if e := l.wake("m"); e == nil || !e.Retryable || !strings.Contains(e.Message, "replaced") || l.coldModel() != "" {
		t.Errorf("unloaded by the person meanwhile: %+v, %q", e, l.coldModel())
	}
	l.pause = nil

	l.load(ModelLoad{Name: "m", GPULayers: "0"})
	if _, err := l.unloadNow("test"); err != nil {
		t.Fatal(err)
	}
	s.refuse("-m")
	l.pause = once("wake:failed", func() { l.stop() })
	if e := l.wake(""); e == nil || l.coldModel() != "" {
		t.Errorf("unloaded by the person as it failed: %+v, %q", e, l.coldModel())
	}
	l.pause = nil
	s.refuse()

	l.load(ModelLoad{Name: "m", GPULayers: "0"})
	if _, err := l.unloadNow("test"); err != nil {
		t.Fatal(err)
	}
	if e := l.wake(""); e != nil {
		t.Fatalf("any model will do: %v", e)
	}
	if name, ready, _, _ := l.status(); name != "m" || !ready {
		t.Errorf("%q, ready %v", name, ready)
	}
	if e := l.wake("m"); e != nil {
		t.Errorf("it runs: %v", e)
	}
}
