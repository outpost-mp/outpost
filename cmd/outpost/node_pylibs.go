package main

// The Excel and Word packages for Run code (owner's decision, 2026-12-17).
//
// Models asked to change a spreadsheet or a Word file reach for openpyxl and python-docx first. On a node
// without them the import fails and the model builds the file by hand from zip and XML, which was the most
// repeated cause of failed or damaged Office files in the live lab runs. So a node that runs Python jobs
// and has uv fetches the two packages once, into <toolchains>/pylibs/site, and puts that folder on
// PYTHONPATH for Python jobs. Nothing goes into the binary and nothing is installed into the system's
// Python. The toolchains folder is read-only inside the sandbox, so a job can import the packages and not
// change them. The fetch is the node's own (as with a vLLM install or a model from Hugging Face), never
// the job's: a job's network stays as closed as before. Local-only mode stops the fetch. All of it happens
// only on a node whose sandbox keeps jobs out of that folder (Linux with Landlock); elsewhere jobs run as before.

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
	"outpost/internal/sandbox"
)

// pyLibPins are the packages and versions fetched; their own needs (et-xmlfile, lxml, typing_extensions)
// come with them. Only the versions are pinned: lxml is a compiled package with one file per Python
// version and platform, so there is no single hash to hold here.
var pyLibPins = []string{"openpyxl==3.1.5", "python-docx==1.2.0"}

const (
	pyLibsToolName  = "pylibs" // the name in the node's tool list (Hello.Tools)
	pyLibsTimeout   = 5 * time.Minute
	pyLibsRetryWait = 30 * time.Minute
)

// pyLibsMark is written beside the packages when a fetch finished: what was fetched, and for which Python.
type pyLibsMark struct {
	Pins   []string `json:"pins"`
	Python string   `json:"python"` // "3.12": compiled packages fit one minor version
}

// pyLibsAuto lets a node fetch the packages by itself (tests turn it off so no test reaches PyPI by accident).
var pyLibsAuto = os.Getenv("OUTPOST_NO_PYLIBS") != "1"

// pyLibsTestConfined stands in for the sandbox check in tests.
var pyLibsTestConfined = swappableOf[*bool](nil)

type pyLibsState struct {
	mu      sync.Mutex
	running bool
	failed  time.Time
}

func (n *Node) pyLibsDir() string { return filepath.Join(n.toolchainDir(), "pylibs") }

// pyMinor is "3.12" from "Python 3.12.3" or "3.12.3"; "" when it cannot be read.
func pyMinor(version string) string {
	f := strings.Fields(version)
	if len(f) == 0 {
		return ""
	}
	p := strings.Split(f[len(f)-1], ".")
	if len(p) < 2 || p[0] == "" || p[1] == "" {
		return ""
	}
	return p[0] + "." + p[1]
}

func pythonTool(tools []ToolInfo) (ToolInfo, bool) {
	for _, t := range tools {
		if t.Name == "python" {
			return t, true
		}
	}
	return ToolInfo{}, false
}

// pyLibsSite is the folder to put on PYTHONPATH, or "" when the packages are not there or were fetched
// for another Python or another set of versions.
func (n *Node) pyLibsSite(python string) string {
	b, err := os.ReadFile(filepath.Join(n.pyLibsDir(), "ok.json"))
	if err != nil {
		return ""
	}
	var m pyLibsMark
	if json.Unmarshal(b, &m) != nil || m.Python == "" || m.Python != python || strings.Join(m.Pins, ",") != strings.Join(pyLibPins, ",") {
		return ""
	}
	site := filepath.Join(n.pyLibsDir(), "site")
	if st, err := os.Stat(site); err != nil || !st.IsDir() {
		return ""
	}
	return site
}

// pyLibsTool is the entry for the node's tool list, so the controller knows this node's Python has the
// packages; nil when it has not.
func (n *Node) pyLibsTool(tools []ToolInfo) *ToolInfo {
	py, ok := pythonTool(tools)
	if !ok || !n.pyLibsConfined() {
		return nil
	}
	site := n.pyLibsSite(pyMinor(py.Version))
	if site == "" {
		return nil
	}
	return &ToolInfo{Name: pyLibsToolName, Cmd: pyLibsToolName, Version: strings.Join(pyLibPins, ", "), Path: site, Managed: true}
}

// isPythonArgv reports whether a job starts Python itself (Run code does: argv is the interpreter and a file).
func isPythonArgv(argv []string) bool {
	if len(argv) == 0 {
		return false
	}
	b := strings.TrimSuffix(strings.ToLower(filepath.Base(strings.ReplaceAll(argv[0], `\`, "/"))), ".exe")
	return b == "python" || b == "python3" || (strings.HasPrefix(b, "python3.") && len(b) > len("python3."))
}

// pyLibsConfined reports whether jobs on this node cannot write to the toolchains folder: the sandbox is on
// and has its file layer (Landlock). Only then are the packages shared between jobs. PYTHONPATH comes before
// the standard library, so where a job could write there (sandbox off, an old kernel, Windows, macOS) one
// job could leave code that every later Python job runs.
func (n *Node) pyLibsConfined() bool {
	if yes := pyLibsTestConfined.get(); yes != nil {
		return *yes
	}
	return n.filesConfined()
}

// filesConfined reports whether commands on this node are kept to their own folder: the sandbox is on and has its
// file layer (Landlock).
func (n *Node) filesConfined() bool {
	mode := n.sandboxMode()
	if mode == sandboxOff {
		return false
	}
	for _, l := range sandboxLayers(mode) {
		if strings.HasPrefix(l, "landlock") {
			return true
		}
	}
	return false
}

// samePath reports whether two paths name the same file once links are followed.
func samePath(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	if p, err := exec.LookPath(a); err == nil {
		a = p
	}
	ra, err1 := filepath.EvalSymlinks(a)
	rb, err2 := filepath.EvalSymlinks(b)
	return err1 == nil && err2 == nil && ra == rb
}

// pyLibsEnv is the PYTHONPATH value for a job that starts this node's own Python, "" when there is nothing
// to add. Another interpreter (a project's .venv/bin/python, a second Python version) is left alone: the
// packages would hide its own, and the compiled ones fit one Python version. A job that brings its own
// PYTHONPATH keeps it in front. A node that has no packages yet starts fetching them in the background;
// this job runs without them and a later one gets them.
func (n *Node) pyLibsEnv(argv []string, env map[string]string) string {
	if !isPythonArgv(argv) || !n.pyLibsConfined() {
		return ""
	}
	py, ok := pythonTool(n.toolInventory(false))
	if !ok || !samePath(argv[0], py.Path) {
		return ""
	}
	site := n.pyLibsSite(pyMinor(py.Version))
	if site == "" {
		go n.fetchPyLibs()
		return ""
	}
	if own := env["PYTHONPATH"]; own != "" {
		return own + string(os.PathListSeparator) + site
	}
	return site
}

// fetchPyLibsIfExec fetches the packages on a node that is allowed to run commands; others never need them.
func (n *Node) fetchPyLibsIfExec() {
	n.mu.Lock()
	on := n.execEnabled
	n.mu.Unlock()
	if on {
		n.fetchPyLibs()
	}
}

// fetchPyLibs gets the packages with uv, once at a time, and not again for a while after a failure.
func (n *Node) fetchPyLibs() {
	if !pyLibsAuto {
		return
	}
	st := &n.pyLibs
	st.mu.Lock()
	if st.running || (!st.failed.IsZero() && time.Since(st.failed) < pyLibsRetryWait) {
		st.mu.Unlock()
		return
	}
	st.running = true
	st.mu.Unlock()
	err := n.fetchPyLibsNow()
	st.mu.Lock()
	st.running = false
	var skip pyLibsSkip
	if err != nil && !errors.As(err, &skip) { // "no uv yet" and the like are tried again at the next chance
		st.failed = time.Now()
	}
	st.mu.Unlock()
	if err != nil {
		if errors.As(err, &skip) {
			return // not an event worth a log line each time
		}
		log.Printf("Excel and Word packages for Run code were not fetched: %v", explainErr(err))
		return
	}
	log.Printf("Excel and Word packages for Run code are ready (%s)", strings.Join(pyLibPins, ", "))
	n.toolInventory(true)
	n.resendHello()
}

type pyLibsSkip string

func (e pyLibsSkip) Error() string { return string(e) }

func (n *Node) fetchPyLibsNow() error {
	if netguard.On() {
		return pyLibsSkip("Local-only mode is on, so nothing is fetched")
	}
	if !n.pyLibsConfined() {
		return pyLibsSkip("this node's sandbox does not keep jobs out of Outpost's folders, so the packages are not shared here")
	}
	tools := n.toolInventory(false)
	py, ok := pythonTool(tools)
	minor := pyMinor(py.Version)
	if !ok || minor == "" || py.Path == "" {
		return pyLibsSkip("this node's Python version could not be read")
	}
	var uv string
	for _, t := range tools {
		if t.Name == "uv" {
			uv = firstNonEmpty(t.Path, t.Cmd)
		}
	}
	if uv == "" {
		return pyLibsSkip("uv is not on this node yet")
	}
	dir := n.pyLibsDir()
	stage := filepath.Join(dir, "site.new")
	cache := filepath.Join(dir, "fetch-cache")
	_ = os.RemoveAll(stage)
	defer os.RemoveAll(cache)
	defer os.RemoveAll(stage)
	if err := os.MkdirAll(stage, 0o755); err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), pyLibsTimeout)
	defer cancel()
	args := append([]string{"pip", "install", "--quiet", "--no-config", "--only-binary", ":all:", "--python", py.Path, "--target", stage}, pyLibPins...)
	cmd := exec.CommandContext(ctx, uv, args...)
	cmd.Env = append(append(uvBaseEnv(), sandbox.QuietEnv...), "UV_CACHE_DIR="+cache, "UV_LINK_MODE=copy", "UV_NO_CONFIG=1", "UV_PYTHON_DOWNLOADS=never")
	setProcGroup(cmd)
	cmd.WaitDelay = 5 * time.Second
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("uv pip install: %v: %s", err, shortText(strings.TrimSpace(string(out)), 400))
	}
	// A leftover mark must never vouch for a half-replaced folder: it goes first and comes back last.
	_ = os.Remove(filepath.Join(dir, "ok.json"))
	site := filepath.Join(dir, "site")
	if err := os.RemoveAll(site); err != nil {
		return err
	}
	if err := os.Rename(stage, site); err != nil {
		return err
	}
	b, _ := json.Marshal(pyLibsMark{Pins: pyLibPins, Python: minor})
	return writeFileAtomic(filepath.Join(dir, "ok.json"), b, 0o644)
}
