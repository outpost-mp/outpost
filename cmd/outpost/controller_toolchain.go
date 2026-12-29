package main

// Controller side of toolchains on nodes (roadmap row 15): reading the tool
// inventory nodes report, routing commands to nodes that have the tool, the
// planner's description of the exec nodes, and the Go download and push.

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// minGoMinor is the oldest Go 1.x that builds Outpost (see go.mod).
const minGoMinor = 24

func (c *Controller) toolchainRoutes(mux *http.ServeMux) {
	mux.HandleFunc("POST /api/nodes/{id}/toolchain", c.auth(c.handleInstallToolchain))
	mux.HandleFunc("DELETE /api/nodes/{id}/toolchain/{tool}", c.auth(c.handleRemoveToolchain))
	mux.HandleFunc("GET /v1/toolchain/{tool}/{file}", c.counting(&c.serving, c.handleServeToolchain))
	mux.HandleFunc("POST /api/nodes/{id}/engine", c.auth(c.handleInstallEngine))
	mux.HandleFunc("DELETE /api/nodes/{id}/engine/{engine}", c.auth(c.handleRemoveEngine))
	mux.HandleFunc("POST /api/engines/{engine}/check", c.auth(c.handleCheckEngine))
	mux.HandleFunc("POST /api/nodes/{id}/attach", c.auth(c.handleAttachEngine))
	mux.HandleFunc("DELETE /api/nodes/{id}/attach", c.auth(c.handleAttachEngine))
}

// ---- inventory ----

// nodeTools returns what node id reported, and whether it reported at all.
// A node that predates the inventory has no Shell, so its tools are unknown.
func (c *Controller) nodeTools(id string) (tools []ToolInfo, known bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[id]
	if n == nil || n.Hello == nil || n.Hello.Shell == "" {
		return nil, false
	}
	return append([]ToolInfo(nil), n.Hello.Tools...), true
}

func hasTool(tools []ToolInfo, name string) bool {
	for _, t := range tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// execNodesWith narrows exec nodes to those that have every tool named. Nodes
// with no inventory (old agent versions) are kept after the confirmed ones, so
// a cluster that is only partly updated keeps working.
func (c *Controller) execNodesWith(ids []string, need []string) []string {
	if len(need) == 0 {
		return ids
	}
	var sure, unknown []string
	for _, id := range ids {
		tools, known := c.nodeTools(id)
		if !known {
			unknown = append(unknown, id)
			continue
		}
		ok := true
		for _, t := range need {
			if !hasTool(tools, t) {
				ok = false
				break
			}
		}
		if ok {
			sure = append(sure, id)
		}
	}
	return append(sure, unknown...)
}

// execArgv builds the command line that runs setup then test on a node.
func (c *Controller) execArgv(id string, cmds ...string) []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var h *Hello
	if n := c.nodes[id]; n != nil {
		h = n.Hello
	}
	if py := nodePython3(h); py != "" {
		cmds = append([]string(nil), cmds...)
		for i := range cmds {
			cmds[i] = namePython(cmds[i], py)
		}
	}
	return shellChainArgv(h, cmds...)
}

// setupArgv is execArgv(id, setup, command). A setup command of the project's own (own) was typed by a person for every
// run, so under sh it gets a shell of its own: a comment or a "cd" in it cannot reach the command, and when it fails
// the command does not run, however the command is written.
func (c *Controller) setupArgv(id string, own bool, setup, command string) []string {
	if own && setup != "" && c.shellOf(id) == shellSh {
		return c.execArgv(id, "("+setup+"\n)"+stopIfFailed+command) // not "(...) || exit", in which a "set -e" does not count
	}
	return c.execArgv(id, setup, command)
}

// shellOf is the shell a node runs commands in.
func (c *Controller) shellOf(id string) string {
	argv := c.execArgv(id, "true")
	switch argv[0] {
	case "cmd":
		return shellCmd
	case "sh":
		return shellSh
	}
	return shellPowerShell
}

// barePythonRe finds the bare word python where a command starts: at the start of the line or after ; & | ( { or a
// newline, with any VAR=value words in front. A path such as .venv/bin/python is not matched.
var barePythonRe = regexp.MustCompile(`((?:^|[;&|({\n])\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+)*)python(\s|$)`)

// namePython puts py for the bare word python in a command, but not in a quoted text.
func namePython(cmd, py string) string {
	var b strings.Builder
	from := 0
	for _, m := range barePythonRe.FindAllStringSubmatchIndex(quotesOut(cmd), -1) {
		b.WriteString(cmd[from:m[3]] + py) // m[3] to m[4] is the word
		from = m[4]
	}
	return b.String() + cmd[from:]
}

// nodePython3 is "python3" for a node that is not Windows and reports its Python under that name: many Linux and
// macOS machines have no plain "python", and planners write it anyway, so a test command would end in
// "python: not found". "" leaves commands as written.
func nodePython3(h *Hello) string {
	if h == nil || h.OS == "windows" {
		return ""
	}
	for _, t := range h.Tools {
		if t.Name == "python" && t.Cmd == "python3" {
			return "python3"
		}
	}
	return ""
}

func toolLabel(t ToolInfo) string {
	if t.Version == "" {
		return t.Name
	}
	return t.Name + " " + t.Version
}

// toolsPrompt describes the exec nodes for the planner, so test_command and
// setup_command use tools and shell syntax that exist. Empty when no node can run commands.
func (c *Controller) toolsPrompt() string {
	execs := c.execNodes()
	if len(execs) == 0 {
		return ""
	}
	var b strings.Builder
	b.WriteString("\n\nCommands (setup_command, test_command) run on these nodes, and each one goes to a node that has the tool it starts with. Use only tools listed here, or go, node and uv, which are installed when a command starts with them; if the project needs one nobody has, choose another approach.\n")
	posh := false
	for _, id := range execs {
		tools, known := c.nodeTools(id)
		c.mu.Lock()
		shell := ""
		if n := c.nodes[id]; n != nil && n.Hello != nil {
			shell = n.Hello.Shell
		}
		c.mu.Unlock()
		if shell == "" {
			shell = shellSh
		}
		var names []string
		for _, t := range tools {
			if t.Name == pyLibsToolName { // only Run code's Python gets these; a task's commands do not
				continue
			}
			names = append(names, toolLabel(t))
		}
		list := strings.Join(names, ", ")
		switch {
		case !known:
			list = "unknown (old agent)"
		case list == "":
			list = "none"
		}
		fmt.Fprintf(&b, "- %s: shell %s; tools: %s\n", c.nodeLabel(id), shell, list)
		if shell == shellPowerShell {
			posh = true
		}
	}
	if posh {
		b.WriteString("Nodes with shell powershell run Windows PowerShell 5.1: no && or ||, no sh syntax; write plain commands that also work there (separate steps with ;). Prefer test commands that behave the same in sh and PowerShell.\n")
	}
	return b.String()
}

// ---- Go download ----

// goFile is one entry of go.dev/dl/?mode=json.
type goRelease struct {
	Version string `json:"version"`
	Stable  bool   `json:"stable"`
	Files   []struct {
		Filename string `json:"filename"`
		OS       string `json:"os"`
		Arch     string `json:"arch"`
		SHA256   string `json:"sha256"`
		Size     int64  `json:"size"`
		Kind     string `json:"kind"`
	} `json:"files"`
}

// GoRec is the Go archive the controller holds for one platform.
type GoRec struct {
	Version string `json:"version"`
	OS      string `json:"os"`
	Arch    string `json:"arch"`
	Archive string `json:"archive"`
	SHA256  string `json:"sha256"`
	Bytes   int64  `json:"bytes"`
}

var goDLMu sync.Mutex // one Go download at a time

func goDLBase() string {
	if u := os.Getenv("OUTPOST_GO_DL"); u != "" { // tests point this at a stub
		return strings.TrimRight(u, "/")
	}
	return "https://go.dev/dl"
}

func (c *Controller) toolchainDir(tool string) string {
	return filepath.Join(c.dataDir, "toolchains", tool)
}

var goVerRe = regexp.MustCompile(`^go(\d+)\.(\d+)`)

func goAtLeast(v string, minor int) bool {
	m := goVerRe.FindStringSubmatch(v)
	if m == nil {
		return false
	}
	maj, _ := strconv.Atoi(m[1])
	min, _ := strconv.Atoi(m[2])
	return maj > 1 || (maj == 1 && min >= minor)
}

// pickGo chooses the newest stable release that is new enough and has an archive for the platform.
func pickGo(rels []goRelease, goos, goarch string) (*GoRec, error) {
	for _, r := range rels {
		if !r.Stable || !goAtLeast(r.Version, minGoMinor) {
			continue
		}
		for _, f := range r.Files {
			if f.Kind == "archive" && f.OS == goos && f.Arch == goarch && f.SHA256 != "" {
				return &GoRec{Version: strings.TrimPrefix(r.Version, "go"), OS: goos, Arch: goarch, Archive: f.Filename, SHA256: f.SHA256, Bytes: f.Size}, nil
			}
		}
	}
	return nil, fmt.Errorf("no stable Go 1.%d or newer for %s/%s", minGoMinor, goos, goarch)
}

// heldGoPath is the note about the Go archive the controller has for a platform (its version and checksum).
func (c *Controller) heldGoPath(goos, goarch string) string {
	return filepath.Join(c.toolchainDir("go"), "held-"+goos+"-"+goarch+".json")
}

// heldGo is the Go archive already on the controller, or nil: another node can have it while go.dev cannot be reached.
func (c *Controller) heldGo(goos, goarch string) *GoRec {
	b, err := os.ReadFile(c.heldGoPath(goos, goarch))
	var rec GoRec
	if err != nil || json.Unmarshal(b, &rec) != nil || !toolFileRe.MatchString(rec.Archive) || rec.SHA256 == "" {
		return nil
	}
	if !strings.EqualFold(uvFileSum(filepath.Join(c.toolchainDir("go"), rec.Archive)), rec.SHA256) {
		return nil
	}
	return &rec
}

// ensureGo makes sure the controller holds the newest official Go archive for
// a platform, checked against the SHA-256 that go.dev publishes.
func (c *Controller) ensureGo(ctx context.Context, goos, goarch string) (*GoRec, error) {
	goDLMu.Lock()
	defer goDLMu.Unlock()
	req, _ := http.NewRequestWithContext(ctx, "GET", goDLBase()+"/?mode=json", nil)
	resp, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		if rec := c.heldGo(goos, goarch); rec != nil && netguard.Unreachable(err) {
			log.Printf("go.dev could not be reached (%v); using Go %s, which the controller has", explainErr(err), rec.Version)
			return rec, nil
		}
		return nil, fmt.Errorf("go.dev: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		return nil, fmt.Errorf("go.dev: %s", httpSays(resp.StatusCode))
	}
	var rels []goRelease
	if err := json.NewDecoder(resp.Body).Decode(&rels); err != nil {
		return nil, fmt.Errorf("go.dev list: %w", err)
	}
	rec, err := pickGo(rels, goos, goarch)
	if err != nil {
		return nil, err
	}
	dir := c.toolchainDir("go")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, rec.Archive)
	sum, err := downloadResumable(ctx, &http.Client{}, goDLBase()+"/"+rec.Archive, "", dst, rec.Bytes, func(int64) {})
	if err != nil {
		return nil, fmt.Errorf("download %s: %w", rec.Archive, err)
	}
	if !strings.EqualFold(sum, rec.SHA256) {
		os.Remove(dst)
		return nil, fmt.Errorf("%s failed its SHA-256 check, so it was thrown away: try again", rec.Archive)
	}
	if b, err := json.Marshal(rec); err == nil {
		_ = writeFileAtomic(c.heldGoPath(goos, goarch), b, 0o644)
	}
	// Keep only the newest archive for each platform.
	if i := strings.Index(rec.Archive, "."+goos+"-"+goarch); i >= 0 {
		suffix := rec.Archive[i:] // with the whole ending: ".tar.gz", not only ".gz"
		entries, _ := os.ReadDir(dir)
		for _, e := range entries {
			if n := e.Name(); n != rec.Archive && strings.HasSuffix(n, suffix) {
				os.Remove(filepath.Join(dir, n))
			}
		}
	}
	return rec, nil
}

var toolFileRe = regexp.MustCompile(`^[A-Za-z0-9._-]+$`)

func (c *Controller) handleServeToolchain(w http.ResponseWriter, r *http.Request) {
	if c.nodeFromBearer(r) == nil {
		writeJSON(w, 401, ErrInfo{Code: "bad_key", Message: "unknown node key"})
		return
	}
	tool, file := r.PathValue("tool"), r.PathValue("file")
	if installableTools[tool] == "" || !toolFileRe.MatchString(file) || strings.Contains(file, "..") {
		writeJSON(w, 404, ErrInfo{Code: "no_toolchain", Message: "no such toolchain file"})
		return
	}
	p := filepath.Join(c.toolchainDir(tool), file)
	if _, err := os.Stat(p); err != nil {
		writeJSON(w, 404, ErrInfo{Code: "no_toolchain", Message: "that file is not on the controller"})
		return
	}
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeFile(w, r, p)
}

// sendToolInstall is a variable for the tests, which have no node on the other end.
var sendToolInstall = func(nc *nodeConn, id string, ti ToolInstall) error { return nc.send("toolchain.install", ti) }

// installToolchainOn downloads Go for the node's platform (once) and tells the node to install it.
func (c *Controller) installToolchainOn(ctx context.Context, id, tool string, libs bool) error {
	c.mu.Lock()
	var hello Hello
	if n := c.nodes[id]; n != nil && n.Hello != nil {
		hello = *n.Hello
	}
	nc := c.peekLiveLocked(id).conn
	c.mu.Unlock()
	if nc == nil {
		return fmt.Errorf("%s is offline", c.nodeLabel(id))
	}
	c.setNodeOp(id, OpStatus{Op: "toolchain", Target: tool, State: "preparing"})
	if libs { // retry after installing system libraries: nothing to download
		return nc.send("toolchain.install", ToolInstall{Tool: tool, Libs: true})
	}
	rec, err := c.ensureToolArchive(ctx, tool, hello.OS, hello.Arch)
	if err != nil {
		c.setNodeOp(id, OpStatus{Op: "toolchain", Target: tool, State: "failed", Error: explainErr(err)})
		return err
	}
	return sendToolInstall(nc, id, ToolInstall{Tool: tool, Version: rec.Version, Archive: rec.Archive, SHA256: rec.SHA256, Bytes: rec.Bytes})
}

// handleInstallToolchain: POST /api/nodes/{id}/toolchain {"tool":"go"}. The node
// is the user's choice, so each exec node gets Go only when asked.
func (c *Controller) handleInstallToolchain(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("id")
	var req struct {
		Tool string `json:"tool"`
		Libs bool   `json:"libs"`
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req) != nil || req.Tool == "" {
		writeJSON(w, 400, map[string]string{"error": "name the tool to install"})
		return
	}
	if installableTools[req.Tool] == "" {
		writeJSON(w, 400, map[string]string{"error": "Outpost can install Go, Chromium, OpenSCAD, uv, Node.js and a C compiler; other tools are detected, not installed"})
		return
	}
	c.mu.Lock()
	n, nc := c.nodes[id], c.peekLiveLocked(id).conn
	exec := n != nil && n.ExecEnabled
	c.mu.Unlock()
	switch {
	case n == nil:
		writeJSON(w, 404, map[string]string{"error": gone("node")})
		return
	case nc == nil:
		writeJSON(w, 409, map[string]string{"error": msgNodeOffline})
		return
	case !exec:
		writeJSON(w, 409, map[string]string{"error": "this node does not allow commands: turn on Allow commands in its details on the Nodes page first"})
		return
	}
	go func() {
		if err := c.installToolchainOn(context.Background(), id, req.Tool, req.Libs); err != nil {
			c.setNodeOp(id, OpStatus{Op: "toolchain", Target: req.Tool, State: "failed", Error: explainErr(err)})
		}
	}()
	writeJSON(w, 202, map[string]bool{"ok": true})
}

// missingToolsNote names what no exec node has, for the task log.
func (c *Controller) missingToolsNote(execs, need []string) string {
	var missing []string
	for _, t := range need {
		found := false
		for _, id := range execs {
			if tools, known := c.nodeTools(id); known && hasTool(tools, t) {
				found = true
			}
		}
		if !found {
			missing = append(missing, t)
		}
	}
	sort.Strings(missing)
	return strings.Join(missing, ", ")
}
