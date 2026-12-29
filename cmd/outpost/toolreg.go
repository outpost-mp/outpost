package main

// Tools Outpost installs on a node by itself when a task needs them (no root,
// nothing in the system folders, nothing for tasks that do not use them).
//
// How a tool becomes part of this: it is in installableTools, it has an alias
// in toolAliases (the command word that needs it), an archive resolver in
// ensureToolArchive (pinned or checked hashes), a toolSpec so its version can
// be read, and an entry in autoInstallTools below. docs/using-tasks.md has the
// checklist. Per-task state (uv's package cache, Python downloads) goes to the
// task's cache folder and is deleted with it; the tool itself stays in the
// node's toolchains folder, like Go, and the Nodes page can remove it.

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// autoInstallTools are installed on one exec node the first time a task command
// starts them and no node has them.
var autoInstallTools = map[string]bool{"uv": true, "go": true, "node": true, "gcc": true}

const uvVersion = "0.13.17"

type uvPin struct{ file, sha256 string }

// uvPins are the official release archives, with the SHA-256 values Astral
// publishes next to each (checked 2026-12-27), so a download is verified
// against a value fixed in this source, not one fetched from the same place.
var uvPins = map[string]uvPin{
	"linux/amd64":   {"uv-x86_64-unknown-linux-musl.tar.gz", "fc144c577172cbfa374cba6d7c5495007e9d176cc8eea57b028797e8cce817d5"},
	"linux/arm64":   {"uv-aarch64-unknown-linux-musl.tar.gz", "3dbbf7b37a9d0af4522ac710a56b76217ee99679f4aded4b1ceb6f72ee37d825"},
	"darwin/amd64":  {"uv-x86_64-apple-darwin.tar.gz", "eb37547e938896bcaa35fb0d7e52b41cb5f62cf4e41f5ea5cc676216e8ef25ff"},
	"darwin/arm64":  {"uv-aarch64-apple-darwin.tar.gz", "12d7e5283a4107716389940d8b7b9eff3e5e8152edf3cf51b26d3a7b6736b4ab"},
	"windows/amd64": {"uv-x86_64-pc-windows-msvc.zip", "36f0b1614657755db8782842a627bc56f293a6275cfc5d14fa2d62b215646a55"},
}

func uvFileSum(p string) string {
	f, err := os.Open(p)
	if err != nil {
		return ""
	}
	defer f.Close()
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return ""
	}
	return hex.EncodeToString(h.Sum(nil))
}

// nodeJSVersion is the Node.js release that runs connector programs from npm (node_mcp.go) and tasks that need
// it. Linux only; the SHA-256 values are those of nodejs.org's SHASUMS256.txt (checked 2026-12-22).
const nodeJSVersion = "26.15.1"

var nodeJSPins = map[string]uvPin{
	"linux/amd64": {"node-v26.15.1-linux-x64.tar.gz", "1866b4e5a0116e006cdffd40c32980429760613406df18fa5e8900efd0a662cd"},
	"linux/arm64": {"node-v26.15.1-linux-arm64.tar.gz", "445cbe20f8dd106dabd470c81bcb0f7758684dac81dc2b68dffcb8af6de927b5"},
}

// zigVersion is the Zig release that serves as the C and C++ compiler on nodes without one. It is one folder that needs
// no root, no system headers and no C library of the machine, and Go's race detector works with it. It comes from the
// Python package index, whose packages hold the unchanged release; the SHA-256 values are those of the index (checked
// 2026-12-29). About 100 MB to download and 415 MB on the node's disk.
const zigVersion = "0.17.1"

var zigPins = map[string]uvPin{
	"linux/amd64": {"ziglang-0.17.1-py3-none-manylinux_2_12_x86_64.manylinux2010_x86_64.musllinux_1_1_x86_64.whl", "ea6cc5d87b033cf0aedfbc8f9549a908cae6c50ac31f1698188fa48a74524b54"},
	"linux/arm64": {"ziglang-0.17.1-py3-none-manylinux_2_17_aarch64.manylinux2014_aarch64.musllinux_1_1_aarch64.whl", "b7c5f02fccd40f89b999ee16a1f5ddced56e6182370f8affe494bcf8a28cf07e"},
}

// ensureCC is ensureUV for the C compiler.
func (c *Controller) ensureCC(ctx context.Context, goos, goarch string) (*GoRec, error) {
	pin, ok := zigPins[goos+"/"+goarch]
	if !ok {
		return nil, fmt.Errorf("Outpost installs a C compiler on Linux only, not on %s/%s; install one by hand", goos, goarch)
	}
	return c.ensurePinned(ctx, "gcc", zigVersion, pin, "https://files.pythonhosted.org/packages/py3/z/ziglang/", goos, goarch)
}

// ccPrograms are the usual names of a compiler's programs and what they are in Zig.
var ccPrograms = map[string]string{"gcc": "cc", "cc": "cc", "g++": "c++", "c++": "c++", "ar": "ar", "ranlib": "ranlib"}

// ccStarter starts TOOL of Zig. Zig refuses to run without a folder for its cache, which a system service without a
// home folder lacks; it then gets one that is removed again, so nothing of a job stays.
const ccStarter = `#!/bin/sh
zig="$(dirname "$0")/../zig"
if [ -n "$HOME$XDG_CACHE_HOME$ZIG_GLOBAL_CACHE_DIR" ]; then exec "$zig" TOOL "$@"; fi
ZIG_GLOBAL_CACHE_DIR=$(mktemp -d) || exit 1
export ZIG_GLOBAL_CACHE_DIR
trap 'rm -rf "$ZIG_GLOBAL_CACHE_DIR"' EXIT
"$zig" TOOL "$@"
`

// unpackCC unpacks Zig from its Python package into stage, with a small starter for each of ccPrograms in stage/bin.
func unpackCC(archive, stage string) error {
	tmp := filepath.Join(stage, ".x")
	defer os.RemoveAll(tmp)
	if err := extractZip(archive, tmp); err != nil {
		return err
	}
	for _, f := range []string{"zig", "lib", "LICENSE"} {
		if err := os.Rename(filepath.Join(tmp, "ziglang", f), filepath.Join(stage, f)); err != nil {
			return fmt.Errorf("the compiler's archive is not laid out as expected: %w", err)
		}
	}
	if err := os.MkdirAll(filepath.Join(stage, "bin"), 0o755); err != nil {
		return err
	}
	for name, is := range ccPrograms {
		sh := strings.ReplaceAll(ccStarter, "TOOL", is)
		if err := os.WriteFile(filepath.Join(stage, "bin", name), []byte(sh), 0o755); err != nil {
			return err
		}
	}
	return nil
}

// ensureUV makes the controller hold the pinned uv archive for a platform.
func (c *Controller) ensureUV(ctx context.Context, goos, goarch string) (*GoRec, error) {
	pin, ok := uvPins[goos+"/"+goarch]
	if !ok {
		return nil, fmt.Errorf("Outpost has no uv build for %s/%s; install uv by hand", goos, goarch)
	}
	return c.ensurePinned(ctx, "uv", uvVersion, pin, "https://github.com/astral-sh/uv/releases/download/"+uvVersion+"/", goos, goarch)
}

// ensureNodeJS is ensureUV for Node.js.
func (c *Controller) ensureNodeJS(ctx context.Context, goos, goarch string) (*GoRec, error) {
	pin, ok := nodeJSPins[goos+"/"+goarch]
	if !ok {
		return nil, fmt.Errorf("Outpost installs Node.js on Linux only, not on %s/%s; install it by hand", goos, goarch)
	}
	return c.ensurePinned(ctx, "node", nodeJSVersion, pin, "https://nodejs.org/dist/v"+nodeJSVersion+"/", goos, goarch)
}

// ensurePinned downloads an archive whose hash is fixed in this source, unless it is here already.
func (c *Controller) ensurePinned(ctx context.Context, tool, version string, pin uvPin, base, goos, goarch string) (*GoRec, error) {
	goDLMu.Lock()
	defer goDLMu.Unlock()
	dir := c.toolchainDir(tool)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, err
	}
	dst := filepath.Join(dir, pin.file)
	rec := &GoRec{Version: version, OS: goos, Arch: goarch, Archive: pin.file, SHA256: pin.sha256}
	if st, err := os.Stat(dst); err == nil && uvFileSum(dst) == pin.sha256 {
		rec.Bytes = st.Size()
		return rec, nil
	}
	url := base + pin.file
	if b := toolsDLBase(); b != "" {
		url = b + "/" + pin.file
	}
	if _, err := downloadResumable(ctx, &http.Client{}, url, "", dst, 0, func(int64) {}); err != nil {
		return nil, fmt.Errorf("download %s: %w", pin.file, err)
	}
	if uvFileSum(dst) != pin.sha256 {
		os.Remove(dst)
		return nil, fmt.Errorf("%s failed its SHA-256 check, so it was thrown away: try again", pin.file)
	}
	st, err := os.Stat(dst)
	if err != nil {
		return nil, err
	}
	rec.Bytes = st.Size()
	return rec, nil
}

// unpackUV unpacks a uv archive into stage/bin (the tar holds one folder, the zip none).
func unpackUV(archive, stage string) error {
	tmp := filepath.Join(stage, ".x")
	var err error
	if strings.HasSuffix(archive, ".zip") {
		err = extractZip(archive, tmp)
	} else {
		err = extractTarGz(archive, tmp)
	}
	if err != nil {
		return err
	}
	bin := filepath.Join(stage, "bin")
	if err := os.MkdirAll(bin, 0o755); err != nil {
		return err
	}
	found := false
	_ = filepath.WalkDir(tmp, func(p string, d os.DirEntry, _ error) error {
		if d == nil || d.IsDir() {
			return nil
		}
		switch strings.TrimSuffix(d.Name(), ".exe") {
		case "uv", "uvx":
			if os.Rename(p, filepath.Join(bin, d.Name())) == nil {
				_ = os.Chmod(filepath.Join(bin, d.Name()), 0o755)
				found = found || strings.TrimSuffix(d.Name(), ".exe") == "uv"
			}
		}
		return nil
	})
	os.RemoveAll(tmp)
	if !found {
		return fmt.Errorf("the uv archive has no uv program")
	}
	return nil
}

// unpackNodeJS unpacks the one folder of a Node.js archive into stage.
func unpackNodeJS(archive, stage string) error {
	tmp := filepath.Join(stage, ".x")
	if err := extractTarGz(archive, tmp); err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	tops, _ := os.ReadDir(tmp)
	if len(tops) != 1 {
		return fmt.Errorf("the Node.js archive is not laid out as expected")
	}
	for _, d := range []string{"bin", "lib", "LICENSE"} {
		if err := os.Rename(filepath.Join(tmp, tops[0].Name(), d), filepath.Join(stage, d)); err != nil {
			return err
		}
	}
	return nil
}

var autoToolMu sync.Mutex // one automatic install at a time

const autoToolWait = 5 * time.Minute

// execNodesWithAuto is execNodesWith that first installs, on one node, any tool
// in need that autoInstallTools allows and no exec node has. t may be nil.
func (c *Controller) execNodesWithAuto(ctx context.Context, t *Task, execs, need []string) []string {
	for _, tool := range need {
		if autoInstallTools[tool] && ctx.Err() == nil {
			c.autoInstallTool(ctx, t, execs, tool, "", false)
		}
	}
	return c.execNodesWith(execs, need)
}

// autoInstallTool installs a tool on the first of the nodes where that works, unless one of them has it already, in
// the version asked for or a newer one ("" is any). A version is tried on one node only: the command can run without it.
// once: what failed for this task is not tried again for its next command, which would wait for it again.
func (c *Controller) autoInstallTool(ctx context.Context, t *Task, execs []string, tool, version string, once bool) {
	has := func() bool { // somebody has it (or may have it: an old agent without an inventory)
		return slices.ContainsFunc(execs, func(id string) bool { return c.hasVersion(id, tool, version) })
	}
	for !autoToolMu.TryLock() { // another task's install can take minutes: do not wait for it needlessly, or when stopped
		if has() {
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(100 * time.Millisecond):
		}
	}
	defer autoToolMu.Unlock()
	if has() || ctx.Err() != nil {
		return
	}
	key := strings.TrimSpace(tool + " " + version)
	if once && t.toolTold(key) {
		return
	}
	for _, id := range execs {
		c.mu.Lock()
		online := c.peekLiveLocked(id).conn != nil
		var h Hello
		if n := c.nodes[id]; n != nil && n.Hello != nil {
			h = *n.Hello
		}
		c.mu.Unlock()
		if !online {
			continue
		}
		if !autoInstallable(tool, h.OS, h.Arch) {
			continue
		}
		if version != "" { // the newest that Outpost can get may still be too old
			rec, err := c.ensureToolArchive(ctx, tool, h.OS, h.Arch)
			if err != nil || compareVersions(rec.Version, version) < 0 {
				if t != nil && err != nil {
					t.logf("warn", "Could not get a newer %s for %s: %v", installableTools[tool], c.nodeLabel(id), explainErr(err))
				}
				return
			}
			if t != nil {
				t.logf("info", "The project asks for %s %s and no node that runs commands has it; installing %s on %s.", installableTools[tool], version, rec.Version, c.nodeLabel(id))
			}
		} else if t != nil {
			t.logf("info", "This task needs %s and no node that runs commands has it; installing it on %s.", installableTools[tool], c.nodeLabel(id))
		}
		if err := c.installToolchainOn(ctx, id, tool, false); err != nil {
			if t != nil {
				t.logf("warn", "Could not install %s on %s: %v", installableTools[tool], c.nodeLabel(id), err)
			}
			if version != "" {
				return
			}
			continue
		}
		for deadline := time.Now().Add(autoToolWait); ctx.Err() == nil; {
			if c.hasVersion(id, tool, version) {
				return
			}
			c.mu.Lock()
			op := c.peekLiveLocked(id).op
			failed := op != nil && op.Op == "toolchain" && op.Target == tool && op.State == "failed"
			msg := ""
			if failed {
				msg = op.Error
			}
			c.mu.Unlock()
			if failed {
				if t != nil {
					t.logf("warn", "Installing %s on %s failed: %s", installableTools[tool], c.nodeLabel(id), shortText(msg, 200))
				}
				break
			}
			if time.Now().After(deadline) {
				if t != nil {
					t.logf("warn", "Installing %s on %s takes too long; going on without waiting for it.", installableTools[tool], c.nodeLabel(id))
				}
				break
			}
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
		}
		if version != "" {
			return
		}
	}
}

// hostToolBins are the folders of the machine's own tools as the node found them. A node started from a shell can have
// more on its PATH than a sandboxed command gets, and would report a tool that commands then cannot find.
func (n *Node) hostToolBins() []string {
	n.tools.mu.Lock()
	defer n.tools.mu.Unlock()
	var out []string
	for _, t := range n.tools.list { // the last scan: a job starts none (it waits for one that is running)
		if d := filepath.Dir(t.Path); !t.Managed && t.Path != "" && !slices.Contains(out, d) {
			out = append(out, d)
		}
	}
	return out
}

// browserEnvNames are the variables that name a browser to test tools: Karma and others read the first, Puppeteer the
// second. Playwright reads none, so a script passes one of them as its executable path; the third is Outpost's own.
var browserEnvNames = []string{"CHROME_BIN", "PUPPETEER_EXECUTABLE_PATH", "OUTPOST_CHROMIUM"}

// withBrowserEnv tells a command where the node's Chromium is. What the job set itself stays.
func (n *Node) withBrowserEnv(env map[string]string) map[string]string {
	n.tools.mu.Lock()
	i := slices.IndexFunc(n.tools.list, func(t ToolInfo) bool { return t.Name == "chromium" && t.Path != "" })
	path := ""
	if i >= 0 {
		path = n.tools.list[i].Path
	}
	n.tools.mu.Unlock()
	if path == "" {
		return env
	}
	out := map[string]string{}
	for _, k := range browserEnvNames {
		out[k] = path
		if v := os.Getenv(k); v != "" { // the node's owner chose one, and the sandbox passes only what it is given here
			out[k] = v
		}
	}
	maps.Copy(out, env)
	return out
}

// installedToolBins are the bin folders of tools Outpost installed on this node
// (other than Go, which has its own slot) that exist now: they go on a sandboxed job's PATH.
func (n *Node) installedToolBins() []string {
	var out []string
	for _, d := range []string{filepath.Join(n.toolchainDir(), "uv", "bin"), filepath.Join(n.toolchainDir(), "node", "bin"), filepath.Join(n.toolchainDir(), "gcc", "bin")} {
		if st, err := os.Stat(d); err == nil && st.IsDir() && !n.yieldsToSystem(d) {
			out = append(out, d)
		}
	}
	return out
}

// yieldsToSystem: dir holds the C compiler that Outpost installed, and the machine has got a GCC of its own since.
func (n *Node) yieldsToSystem(dir string) bool {
	if dir != filepath.Join(n.toolchainDir(), "gcc", "bin") {
		return false
	}
	_, err := exec.LookPath("gcc")
	return err == nil
}
