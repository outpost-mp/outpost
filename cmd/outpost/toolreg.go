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
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"
)

// autoInstallTools are installed on one exec node the first time a task command
// starts them and no node has them.
var autoInstallTools = map[string]bool{"uv": true, "go": true}

const uvVersion = "0.13.13"

type uvPin struct{ file, sha256 string }

// uvPins are the official release archives, with the SHA-256 values Astral
// publishes next to each (checked 2026-12-06), so a download is verified
// against a value fixed in this source, not one fetched from the same place.
var uvPins = map[string]uvPin{
	"linux/amd64":   {"uv-x86_64-unknown-linux-musl.tar.gz", "926d1122d4033fc7ff0d710d65430d98fdb2fad1fd527ee7fb78ad244910a271"},
	"linux/arm64":   {"uv-aarch64-unknown-linux-musl.tar.gz", "f6eab0649a3544e687ef5ecacac27130054fbbb53251f9bc97302bd10cd95fbe"},
	"darwin/amd64":  {"uv-x86_64-apple-darwin.tar.gz", "3d03adbdd9f943190a6cc21042396d084f5389a2f2fdeea947616ed8f39d90f5"},
	"darwin/arm64":  {"uv-aarch64-apple-darwin.tar.gz", "9e859ab62a9ad9a37ad8f33bb6982fd1529f1d6cd166355b77eb30fec703a5e5"},
	"windows/amd64": {"uv-x86_64-pc-windows-msvc.zip", "b656d0fee47bfac6d2656743c74131b248aaadcfa7359fa0b0c05b07d8ed576a"},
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
			c.autoInstallTool(ctx, t, execs, tool)
		}
	}
	return c.execNodesWith(execs, need)
}

func (c *Controller) autoInstallTool(ctx context.Context, t *Task, execs []string, tool string) {
	autoToolMu.Lock()
	defer autoToolMu.Unlock()
	for _, id := range execs { // somebody has it (or may have it: an old agent without an inventory)
		tools, known := c.nodeTools(id)
		if !known || hasTool(tools, tool) {
			return
		}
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
		if tool == "uv" {
			if _, ok := uvPins[h.OS+"/"+h.Arch]; !ok {
				continue
			}
		} else if tool != "go" && toolPlatformOK(tool, h.OS, h.Arch) != nil {
			continue
		}
		if t != nil {
			t.logf("info", "This task needs %s and no node that runs commands has it; installing it on %s.", installableTools[tool], c.nodeLabel(id))
		}
		if err := c.installToolchainOn(ctx, id, tool, false); err != nil {
			if t != nil {
				t.logf("warn", "Could not install %s on %s: %v", installableTools[tool], c.nodeLabel(id), err)
			}
			continue
		}
		deadline := time.Now().Add(autoToolWait)
		for time.Now().Before(deadline) && ctx.Err() == nil {
			if tools, _ := c.nodeTools(id); hasTool(tools, tool) {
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
			select {
			case <-ctx.Done():
				return
			case <-time.After(2 * time.Second):
			}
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

// installedToolBins are the bin folders of tools Outpost installed on this node
// (other than Go, which has its own slot) that exist now: they go on a sandboxed job's PATH.
func (n *Node) installedToolBins() []string {
	var out []string
	for _, d := range []string{filepath.Join(n.toolchainDir(), "uv", "bin"), filepath.Join(n.toolchainDir(), "node", "bin")} {
		if st, err := os.Stat(d); err == nil && st.IsDir() {
			out = append(out, d)
		}
	}
	return out
}
