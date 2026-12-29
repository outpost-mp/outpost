package main

import (
	"archive/zip"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"runtime"
	"slices"
	"strings"
	"testing"
)

// The compiler is started under its usual names, with the arguments as they were given.
func TestUnpackCC(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Outpost installs it on Linux only")
	}
	write := func(files map[string]string) string {
		p := filepath.Join(t.TempDir(), "zig.whl")
		f, err := os.Create(p)
		if err != nil {
			t.Fatal(err)
		}
		defer f.Close()
		zw := zip.NewWriter(f)
		for name, body := range files {
			h := &zip.FileHeader{Name: name}
			h.SetMode(0o755)
			w, err := zw.CreateHeader(h)
			if err != nil {
				t.Fatal(err)
			}
			w.Write([]byte(body))
		}
		if err := zw.Close(); err != nil {
			t.Fatal(err)
		}
		return p
	}
	stage := filepath.Join(t.TempDir(), "with space")
	if err := unpackCC(write(map[string]string{
		"ziglang/zig":         "#!/bin/sh\nfor a; do echo \"[$a]\"; done\n",
		"ziglang/lib/std.zig": "x", "ziglang/LICENSE": "MIT", "ziglang/__main__.py": "x",
	}), stage); err != nil {
		t.Fatal(err)
	}
	for name, is := range ccPrograms {
		out, err := exec.Command(filepath.Join(stage, "bin", name), "-c", "a b.c").CombinedOutput()
		if want := "[" + is + "]\n[-c]\n[a b.c]\n"; err != nil || string(out) != want {
			t.Errorf("%s: %v %q", name, err, out)
		}
	}
	cmd := exec.Command(filepath.Join(stage, "bin", "gcc"), "--version") // no home folder: a cache for this run only
	tmp := t.TempDir()
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "TMPDIR=" + tmp}
	if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "[--version]") {
		t.Errorf("without a home folder: %v %s", err, out)
	}
	if left, _ := os.ReadDir(tmp); len(left) > 0 {
		t.Errorf("left behind: %v", left)
	}
	var got []string
	es, _ := os.ReadDir(stage)
	for _, e := range es {
		got = append(got, e.Name())
	}
	if want := []string{"LICENSE", "bin", "lib", "zig"}; !reflect.DeepEqual(got, want) {
		t.Errorf("unpacked %v", got)
	}
	if err := unpackCC(write(map[string]string{"other/zig": "x"}), filepath.Join(t.TempDir(), "s")); err == nil || !strings.Contains(err.Error(), "laid out") {
		t.Errorf("another layout: %v", err)
	}
}

// Outpost's compiler steps back once the machine has a GCC of its own.
func TestSystemCompilerWins(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Outpost installs it on Linux only")
	}
	n, empty, sys := testNode(t), t.TempDir(), t.TempDir()
	bin := filepath.Join(n.toolchainDir(), "gcc", "bin")
	os.MkdirAll(bin, 0o755)
	os.WriteFile(filepath.Join(sys, "gcc"), []byte("#!/bin/sh\n"), 0o755)
	for path, want := range map[string]bool{empty: true, sys: false} {
		t.Setenv("PATH", path)
		if got := slices.Contains(n.installedToolBins(), bin); got != want {
			t.Errorf("sandboxed, PATH %s: %v", path, got)
		}
		if got := strings.Contains(strings.Join(n.execEnv(), "\n"), bin); got != want {
			t.Errorf("without a sandbox, PATH %s: %v", path, got)
		}
	}
}

// Commands learn where the node's browser is; what the job or the node's owner chose stays.
func TestCommandsKnowTheBrowser(t *testing.T) {
	for _, k := range browserEnvNames {
		t.Setenv(k, "")
	}
	n := testNode(t)
	job := map[string]string{"CHROME_BIN": "/mine", "A": "b"}
	n.tools.list = nil
	if got := n.withBrowserEnv(job); !reflect.DeepEqual(got, job) {
		t.Errorf("no browser: %v", got)
	}
	n.tools.list = []ToolInfo{{Name: "go", Path: "/go"}, {Name: "chromium", Path: "/c/chrome"}}
	t.Setenv("OUTPOST_CHROMIUM", "/owner")
	want := map[string]string{"CHROME_BIN": "/mine", "A": "b", "PUPPETEER_EXECUTABLE_PATH": "/c/chrome", "OUTPOST_CHROMIUM": "/owner"}
	if got := n.withBrowserEnv(job); !reflect.DeepEqual(got, want) {
		t.Errorf("got %v", got)
	}
	if len(job) != 2 {
		t.Errorf("the job's own map changed: %v", job)
	}
}
