package main

import (
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func init() { pyLibsAuto = false } // no test fetches from PyPI unless it asks to

func TestPyMinorAndPythonArgv(t *testing.T) {
	for in, want := range map[string]string{"3.12.3": "3.12", "Python 3.9.18": "3.9", "3.13": "3.13", "": "", "3": ""} {
		if got := pyMinor(in); got != want {
			t.Errorf("pyMinor(%q) = %q, want %q", in, got, want)
		}
	}
	for argv, want := range map[string]bool{"python3": true, "/usr/bin/python3.12": true, "python": true, `C:\Python312\python.exe`: true,
		"python3-config": false, "sh": false, "/opt/uv/bin/uv": false, "pythonw": false} {
		if got := isPythonArgv([]string{argv, "main.py"}); got != want {
			t.Errorf("isPythonArgv(%q) = %v, want %v", argv, got, want)
		}
	}
	if isPythonArgv(nil) {
		t.Error("no argv is not Python")
	}
}

// fakeUVNode is a node whose tool list holds a Python and a uv that is a shell script: it writes an
// openpyxl folder into --target, or fails when FAKE_PYLIBS_FAIL is set.
func fakeUVNode(t *testing.T) *Node {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in uv is a shell script")
	}
	dir := t.TempDir()
	uv := filepath.Join(dir, "uv")
	script := `#!/bin/sh
[ -n "$FAKE_PYLIBS_FAIL" ] && { echo "error: no network" >&2; exit 1; }
prev=""; for a in "$@"; do [ "$prev" = "--target" ] && target="$a"; prev="$a"; done
mkdir -p "$target/openpyxl" && echo "# stand-in" > "$target/openpyxl/__init__.py"
echo "$@" > "` + filepath.Join(dir, "uv-args") + `"
`
	if err := os.WriteFile(uv, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	py := filepath.Join(dir, "python3")
	if err := os.WriteFile(py, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.Symlink(py, filepath.Join(dir, "python"))
	yes := true
	pyLibsTestConfined = &yes
	t.Cleanup(func() { pyLibsTestConfined = nil })
	n := &Node{dataDir: filepath.Join(dir, "data")}
	n.tools.list = []ToolInfo{{Name: "python", Cmd: "python3", Version: "3.12.3", Path: py}, {Name: "uv", Cmd: "uv", Path: uv}}
	n.tools.at = time.Now()
	return n
}

func TestPyLibsFetchAndPath(t *testing.T) {
	n := fakeUVNode(t)
	if got := n.pyLibsSite("3.12"); got != "" {
		t.Fatalf("nothing fetched yet, got %q", got)
	}
	// A failed fetch leaves nothing behind that a job would import.
	t.Setenv("FAKE_PYLIBS_FAIL", "1")
	if err := n.fetchPyLibsNow(); err == nil {
		t.Fatal("a failing uv must be an error")
	}
	if n.pyLibsSite("3.12") != "" {
		t.Fatal("a failed fetch must not leave a usable folder")
	}
	if _, err := os.Stat(filepath.Join(n.pyLibsDir(), "site.new")); err == nil {
		t.Fatal("the staging folder was left behind")
	}
	t.Setenv("FAKE_PYLIBS_FAIL", "")
	if err := n.fetchPyLibsNow(); err != nil {
		t.Fatal(err)
	}
	site := n.pyLibsSite("3.12")
	if site == "" {
		t.Fatal("the packages should be there after a fetch")
	}
	if _, err := os.Stat(filepath.Join(site, "openpyxl", "__init__.py")); err != nil {
		t.Fatal(err)
	}
	args, _ := os.ReadFile(filepath.Join(filepath.Dir(n.tools.list[1].Path), "uv-args"))
	for _, want := range append([]string{"--only-binary", "--python " + n.tools.list[0].Path, "--target"}, pyLibPins...) {
		if !strings.Contains(string(args), want) {
			t.Errorf("uv was not called with %q: %s", want, args)
		}
	}
	// Fetched for Python 3.12: another Python, or other versions of the packages, do not use it.
	if n.pyLibsSite("3.13") != "" {
		t.Error("packages fetched for 3.12 must not be used by 3.13")
	}
	old := pyLibPins
	pyLibPins = []string{"openpyxl==9.9.9"}
	if n.pyLibsSite("3.12") != "" {
		t.Error("packages of other versions must not be used")
	}
	pyLibPins = old

	if tl := n.pyLibsTool(n.tools.list); tl == nil || tl.Name != pyLibsToolName || tl.Path != site {
		t.Errorf("the tool list entry is wrong: %+v", tl)
	}
	// Only a job that starts this node's own Python gets the path; a job's own PYTHONPATH stays in front.
	py := n.tools.list[0].Path
	if got := n.pyLibsEnv([]string{"sh", "main.sh"}, nil); got != "" {
		t.Errorf("a shell job got PYTHONPATH %q", got)
	}
	if got := n.pyLibsEnv([]string{py, "main.py"}, nil); got != site {
		t.Errorf("PYTHONPATH = %q, want %q", got, site)
	}
	if got := n.pyLibsEnv([]string{filepath.Join(filepath.Dir(py), "python"), "main.py"}, nil); got != site {
		t.Errorf("a link to the same Python should get the path, got %q", got)
	}
	if got := n.pyLibsEnv([]string{py, "main.py"}, map[string]string{"PYTHONPATH": "/job/lib"}); got != "/job/lib"+string(os.PathListSeparator)+site {
		t.Errorf("a job's own PYTHONPATH should stay in front: %q", got)
	}
	// Another interpreter (a project's own environment) is left alone.
	other := filepath.Join(t.TempDir(), "python3")
	_ = os.WriteFile(other, []byte("#!/bin/sh\n"), 0o755)
	if got := n.pyLibsEnv([]string{other, "main.py"}, nil); got != "" {
		t.Errorf("another Python got PYTHONPATH %q", got)
	}
	// Where jobs could write to Outpost's folders, nothing is shared and nothing is fetched.
	no := false
	pyLibsTestConfined = &no
	if got := n.pyLibsEnv([]string{py, "main.py"}, nil); got != "" {
		t.Errorf("an unconfined node shared the packages: %q", got)
	}
	if n.pyLibsTool(n.tools.list) != nil {
		t.Error("an unconfined node must not list the packages")
	}
	var skip pyLibsSkip
	if err := n.fetchPyLibsNow(); !errors.As(err, &skip) {
		t.Errorf("an unconfined node must not fetch: %v", err)
	}
}

// With real uv and Python on the machine and OUTPOST_PYLIBS_REAL=1, fetch the real packages and import them.
func TestPyLibsReal(t *testing.T) {
	if os.Getenv("OUTPOST_PYLIBS_REAL") != "1" {
		t.Skip("set OUTPOST_PYLIBS_REAL=1 to fetch the real packages from PyPI")
	}
	yes := true
	pyLibsTestConfined = &yes
	t.Cleanup(func() { pyLibsTestConfined = nil })
	n := &Node{dataDir: t.TempDir()}
	tools := n.toolInventory(true)
	py, ok := pythonTool(tools)
	if !ok || !hasTool(tools, "uv") {
		t.Skip("needs python and uv")
	}
	if err := n.fetchPyLibsNow(); err != nil {
		t.Fatal(err)
	}
	site := n.pyLibsSite(pyMinor(py.Version))
	if site == "" {
		t.Fatal("no site folder")
	}
	cmd := exec.Command(py.Path, "-c", "import openpyxl, docx; print(openpyxl.__version__)")
	cmd.Env = append(os.Environ(), "PYTHONPATH="+site)
	out, err := cmd.CombinedOutput()
	if err != nil || !strings.Contains(string(out), "3.1.5") {
		t.Fatalf("import failed: %v: %s", err, out)
	}
}
