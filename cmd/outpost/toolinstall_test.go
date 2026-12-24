package main

import (
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestEnsureChromiumAndOpenSCAD(t *testing.T) {
	chrome := zipOf(t, map[string]string{"chrome-linux64/chrome": "x"})
	hits := 0
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/chrome-for-testing.json":
			w.Write([]byte(`{"channels":{"Stable":{"version":"131.0.1.2","downloads":{"chrome":[
			 {"platform":"linux64","url":"` + srv.URL + `/c/linux64.zip"},{"platform":"win64","url":"` + srv.URL + `/c/win64.zip"}]}}}}`))
		case strings.HasPrefix(r.URL.Path, "/c/"):
			hits++
			w.Write(chrome)
		case strings.HasSuffix(r.URL.Path, ".AppImage"):
			w.Write([]byte("appimage"))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	t.Setenv("OUTPOST_TOOLS_DL", srv.URL)
	c := &Controller{dataDir: t.TempDir()}
	rec, err := c.ensureToolArchive(t.Context(), "chromium", "linux", "amd64")
	if err != nil || rec.Archive != "chrome-linux64-131.0.1.2.zip" || rec.Bytes != int64(len(chrome)) || len(rec.SHA256) != 64 {
		t.Fatalf("chromium: %+v %v", rec, err)
	}
	if rec2, err := c.ensureToolArchive(t.Context(), "chromium", "linux", "amd64"); err != nil || rec2.SHA256 != rec.SHA256 || hits != 1 {
		t.Fatalf("second call should reuse the download: %+v %v hits=%d", rec2, err, hits)
	}
	if rec, err := c.ensureToolArchive(t.Context(), "openscad", "linux", "amd64"); err != nil || rec.Archive != "OpenSCAD-2021.01-x86_64.AppImage" || rec.Version != "2021.01" {
		t.Fatalf("openscad: %+v %v", rec, err)
	}
	if _, err := c.ensureToolArchive(t.Context(), "chromium", "darwin", "arm64"); err == nil || !strings.Contains(err.Error(), "Linux and Windows") {
		t.Errorf("mac should be refused with a reason: %v", err)
	}
	if _, err := c.ensureToolArchive(t.Context(), "chromium", "linux", "arm64"); err == nil {
		t.Error("linux arm64 has no Chrome for Testing build")
	}
}

func TestNodeUnpacksTools(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("fake tools are shell scripts")
	}
	n := &Node{dataDir: t.TempDir()}
	root := n.toolchainDir()
	os.MkdirAll(root, 0o755)

	// Chromium: unpack, start once, install into toolchains/chromium.
	arch := filepath.Join(root, "c.zip")
	os.WriteFile(arch, zipOf(t, map[string]string{"chrome-linux64/chrome": "#!/bin/sh\necho Google Chrome for Testing 131.0.1.2\n"}), 0o644)
	stage := filepath.Join(root, "chromium")
	if err := unpackTool("chromium", arch, stage); err != nil {
		t.Fatal(err)
	}
	if v, ok := toolVersion(toolTestPath("chromium", stage), toolSpecFor("chromium")); !ok || v != "131.0.1.2" {
		t.Fatalf("chromium test start: %q %v", v, ok)
	}

	// OpenSCAD: a fake AppImage that unpacks itself like the real one.
	img := "#!/bin/sh\nif [ \"$1\" = --appimage-extract ]; then mkdir -p squashfs-root; printf '#!/bin/sh\\necho OpenSCAD version 2021.01 $QT_QPA_PLATFORM\\n' > squashfs-root/AppRun; chmod +x squashfs-root/AppRun; fi\n"
	arch = filepath.Join(root, "o.AppImage")
	os.WriteFile(arch, []byte(img), 0o755)
	stage = filepath.Join(root, "openscad")
	os.MkdirAll(stage, 0o755)
	if err := unpackTool("openscad", arch, stage); err != nil {
		t.Fatal(err)
	}
	out, _ := execOut(toolTestPath("openscad", stage))
	if !strings.Contains(out, "OpenSCAD version 2021.01 offscreen") {
		t.Fatalf("wrapper output: %q", out)
	}

	tools := n.toolInventory(true)
	for _, name := range []string{"chromium", "openscad"} {
		found := false
		for _, tl := range tools {
			if tl.Name == name {
				found = true
				if !tl.Managed {
					t.Errorf("%s not flagged as installed by Outpost: %+v", name, tl)
				}
			}
		}
		if !found {
			t.Errorf("%s missing from inventory: %+v", name, tools)
		}
	}
	if !strings.Contains(strings.Join(n.execEnv(), "\n"), filepath.Join(root, "openscad", "bin")) {
		t.Error("exec PATH lacks the installed OpenSCAD")
	}

	// Remove deletes only Outpost's copy.
	n.removeToolFiles("openscad")
	if _, err := os.Stat(filepath.Join(root, "openscad")); err == nil {
		t.Error("openscad folder should be gone")
	}
	if _, err := os.Stat(filepath.Join(root, "chromium")); err != nil {
		t.Error("chromium should stay")
	}
}

func execOut(path string) (string, error) {
	b, err := execCombined(path)
	return string(b), err
}

func TestToolRecommendations(t *testing.T) {
	c := &Controller{nodes: map[string]*NodeRec{}, conns: map[string]*nodeConn{}, lastHB: map[string]*Heartbeat{}}
	if got := c.toolRecsLocked(); got != nil {
		t.Fatalf("no exec node, no notice: %+v", got)
	}
	add := func(id, name, os_, arch string, tools ...string) {
		h := &Hello{OS: os_, Arch: arch, Shell: "sh"}
		for _, tl := range tools {
			h.Tools = append(h.Tools, ToolInfo{Name: tl})
		}
		c.nodes[id] = &NodeRec{ID: id, Name: name, ExecEnabled: true, Hello: h}
		c.conns[id] = &nodeConn{}
	}
	add("w", "Win", "windows", "amd64", "go")
	add("m", "Mac", "darwin", "arm64", "go")
	add("l", "Lin", "linux", "amd64", "go")
	recs := c.toolRecsLocked()
	if len(recs) != 2 || recs[0].Tool != "chromium" || recs[1].Tool != "openscad" {
		t.Fatalf("recs: %+v", recs)
	}
	if ns := recs[0].Nodes; len(ns) != 2 || ns[0].ID != "l" || ns[1].ID != "w" {
		t.Errorf("Linux first, Mac left out: %+v", ns)
	}
	// Once any exec node has Chromium the notice goes away.
	c.nodes["m"].Hello.Tools = append(c.nodes["m"].Hello.Tools, ToolInfo{Name: "chromium"})
	if recs := c.toolRecsLocked(); len(recs) != 1 || recs[0].Tool != "openscad" {
		t.Errorf("after chromium appeared: %+v", recs)
	}
	// Only a Mac: the notice says why nothing can be offered.
	d := &Controller{nodes: map[string]*NodeRec{"m": c.nodes["m"]}, conns: c.conns, lastHB: c.lastHB}
	if recs := d.toolRecsLocked(); len(recs) != 1 || recs[0].Reason == "" || len(recs[0].Nodes) != 0 {
		t.Errorf("mac only: %+v", recs)
	}
}

func execCombined(path string) ([]byte, error) { return exec.Command(path).CombinedOutput() }

func TestParseMissingLibsReportsAllAtOnce(t *testing.T) {
	out := "\tlinux-vdso.so.1 (0x00007ffc)\n\tlibasound.so.2 => not found\n\tlibnss3.so => not found\n\tlibc.so.6 => /lib/x86_64-linux-gnu/libc.so.6 (0x7f)\n\tlibasound.so.2 => not found\n"
	got := parseMissingLibs(out)
	if len(got) != 2 || got[0] != "libasound.so.2" || got[1] != "libnss3.so" {
		t.Errorf("parseMissingLibs: %v", got)
	}
	if m := loaderMissingRe.FindStringSubmatch("./chrome: error while loading shared libraries: libgbm.so.1: cannot open shared object file"); m == nil || m[1] != "libgbm.so.1" {
		t.Errorf("loader message: %v", m)
	}
	if n := len(resolveChromePkgs()); n != len(chromeLibPkgs) {
		t.Errorf("one package per entry, got %d of %d", n, len(chromeLibPkgs))
	}
}

func TestChromeWrapperPutsFetchedLibsOnPath(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("shell script")
	}
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
	os.MkdirAll(filepath.Join(dir, "chrome-linux64"), 0o755)
	os.WriteFile(filepath.Join(dir, "chrome-linux64", "chrome"), []byte("#!/bin/sh\necho \"Google Chrome for Testing 131.0.1.2 $LD_LIBRARY_PATH\"\n"), 0o755)
	os.WriteFile(filepath.Join(dir, "bin", "chrome"), []byte(chromeWrapper()), 0o755)
	if got := toolTestPath("chromium", dir); got != filepath.Join(dir, "bin", "chrome") {
		t.Fatalf("test path should be the wrapper once it exists: %s", got)
	}
	out, err := execOut(filepath.Join(dir, "bin", "chrome"))
	if err != nil || !strings.Contains(out, filepath.Join(dir, "libs", "root", "usr/lib/x86_64-linux-gnu")) || !strings.Contains(out, "/nss") {
		t.Errorf("wrapper output: %q %v", out, err)
	}
	if v, ok := toolVersion(filepath.Join(dir, "bin", "chrome"), toolSpecFor("chromium")); !ok || v != "131.0.1.2" {
		t.Errorf("version through wrapper: %q %v", v, ok)
	}
}

// Node.js that lacks a library Outpost carries gets it inside its own folder; the wrapper keeps arguments and what
// Node.js starts itself working. One that lacks something else is left alone and the message names the package.
func TestNodeGetsTheLibraryTheMachineLacks(t *testing.T) {
	const lib = "libatomic.so.1"
	if bundledLibs[lib] == nil {
		t.Skip("not carried on this platform")
	}
	setup := func(lib string) string {
		dir := t.TempDir()
		os.MkdirAll(filepath.Join(dir, "bin"), 0o755)
		os.WriteFile(filepath.Join(dir, "bin", "node"), []byte("#!/bin/sh\nIFS=:\nfor d in $LD_LIBRARY_PATH; do if [ -s \"$d/"+lib+"\" ]; then echo \"v26.0.1 $2\"; exit 0; fi; done\necho \"node: error while loading shared libraries: "+lib+": cannot open shared object file\" >&2; exit 127\n"), 0o755)
		return dir
	}
	dir := setup(lib)
	if !supplyNodeLibs(dir) {
		t.Fatal("not supplied")
	}
	node := filepath.Join(dir, "bin", "node")
	if v, ok := toolVersion(node, toolSpecFor("node")); !ok || v != "26.0.1" {
		t.Errorf("version through the wrapper: %q %v", v, ok)
	}
	if out, err := exec.Command(node, "-e", "two words").CombinedOutput(); err != nil || strings.TrimSpace(string(out)) != "v26.0.1 two words" {
		t.Errorf("arguments: %q %v", out, err)
	}
	link := filepath.Join(t.TempDir(), "node")
	if err := os.Symlink(node, link); err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command(link, "-e", "x").CombinedOutput(); err != nil {
		t.Errorf("through a link: %s %v", out, err)
	}
	if supplyNodeLibs(dir) {
		t.Error("nothing is missing now")
	}
	dir = setup("libother.so.9")
	if supplyNodeLibs(dir) || fileExists(filepath.Join(dir, "libexec")) {
		t.Error("changed although the library is not carried")
	}
	if s := missingLibsText("Node.js", []string{"libother.so.9"}); !strings.Contains(s, "libother.so.9") || strings.Contains(s, "apt-get") {
		t.Error(s)
	}
	if s := missingLibsText("Node.js", []string{lib, "libstdc++.so.6"}); !strings.Contains(s, "sudo apt-get install libatomic1 libstdc++6,") {
		t.Error(s)
	}
}
