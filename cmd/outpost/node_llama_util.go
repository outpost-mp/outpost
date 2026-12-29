package main

// Autoload after reboot, runtime checks, model fetch and chat payload. Split out of node_llama.go.

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"time"

	"outpost/internal/store"
	"outpost/transfer"
)

// ---------- autoload: reload the last model after a reboot or update ----------

func (n *Node) autoloadPath() string { return filepath.Join(n.llamaDir(), "autoload.json") }

func (n *Node) saveAutoload(ml *ModelLoad) {
	if ml == nil || len(ml.RPCPeers) > 0 { // a TLS pool's tokens stay off the disk; the controller restarts pooled models itself
		forgetUnsaved(n.autoloadPath()) // or the model that was unloaded comes back once there is room
		os.Remove(n.autoloadPath() + ".bak")
		os.Remove(n.autoloadPath())
		return
	}
	_ = os.MkdirAll(n.llamaDir(), 0o755)
	b, _ := json.Marshal(ml)
	_ = keepFile("the model to reload", n.autoloadPath(), b, 0o644, keepNoOld)
}

// savedAutoload is the load saved for the next restart, or nil.
func (n *Node) savedAutoload() *ModelLoad {
	if _, err := os.Lstat(n.autoloadPath()); err != nil {
		return nil // an older version removes the file and not its copy: nothing is to be loaded
	}
	var ml ModelLoad
	if _, err := store.ReadEither(n.autoloadPath(), func(b []byte) error { ml = ModelLoad{}; return json.Unmarshal(b, &ml) }); err != nil || ml.Name == "" {
		return nil
	}
	return &ml
}

func (n *Node) autoload() {
	n.autoloadAs(nextTicket())
}

// loadBack loads the model again that ran before a pool was tried in its place and failed (model.back): with the pool
// not there, the node would be left without a model. What is asked for after its ticket was taken wins.
func (n *Node) loadBack(ticket int) {
	for end := time.Now().Add(5 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		n.llama.mu.Lock()
		empty, loading := n.llama.srv == nil && n.llama.cold == nil, n.llama.loading > 0
		n.llama.mu.Unlock()
		if !empty || n.vllm.active() || n.llama.actedSince(ticket) || time.Now().After(end) {
			return
		}
		if !loading { // the failed load reports first and ends then
			break
		}
	}
	n.autoloadAs(ticket)
}

// autoloadAs loads the saved model, if there is one, for the request that holds ticket.
func (n *Node) autoloadAs(ticket int) {
	if n.ext.attached() {
		log.Printf("autoload: skipped, a model server is attached (outpost engine status)")
		return
	}
	saved := n.savedAutoload()
	if saved == nil {
		return
	}
	ml := *saved
	if ml.Engine == engineVLLM {
		if rec, _ := n.vllm.installed(); rec == nil {
			return
		}
		if _, err := n.modelManifest(ml.Name); err != nil {
			return
		}
		log.Printf("reloading %s on vLLM (it was loaded before)", ml.Name)
		n.vllm.arrived(ticket)
		n.llama.arrived(ticket, "")
		n.vllm.load(ml, ticket)
		return
	}
	if ml.Engine != "" || n.currentRuntime() == nil {
		return
	}
	if ml.pooled() {
		return // pooled models are started by the controller once the helpers are back
	}
	if _, err := n.modelManifest(ml.Name); err != nil {
		return
	}
	log.Printf("reloading %s (it was loaded before)", ml.Name)
	n.llama.arrived(ticket, ml.Name)
	n.llama.loadAt(ml, ticket)
}

// missingLibRe matches the dynamic loader's message for a missing library.
var missingLibRe = regexp.MustCompile(`error while loading shared libraries: ([^:\s]+)`)

// aptPackage names the Debian/Ubuntu package for libraries llama.cpp and Node.js need.
var aptPackage = map[string]string{
	"libgomp.so.1": "libgomp1", "libvulkan.so.1": "libvulkan1", "libssl.so.3": "libssl3",
	"libcrypto.so.3": "libssl3", "libstdc++.so.6": "libstdc++6", "libgcc_s.so.1": "libgcc-s1", "libatomic.so.1": "libatomic1",
}

// glibcTooOldMarker starts the message for a build that needs a newer glibc
// than this machine has. The controller looks for it to try an older release.
const glibcTooOldMarker = "glibc too old"

var glibcNeedRe = regexp.MustCompile("version `GLIBC_([0-9.]+)' not found")

// glibcTooOld turns the loader's "version `GLIBC_2.38' not found" into a plain
// message. It returns "" when the output is not that error.
func glibcTooOld(out, have string) string {
	m := glibcNeedRe.FindStringSubmatch(out)
	if m == nil {
		return ""
	}
	if have == "" {
		have = "an older version"
	}
	return fmt.Sprintf("%s: this build needs glibc %s or newer, this machine has glibc %s", glibcTooOldMarker, m[1], have)
}

// localGlibc returns this machine's glibc version ("2.35"), or "" if unknown.
func localGlibc() string {
	if runtime.GOOS != "linux" {
		return ""
	}
	f := strings.Fields(cmdOut("getconf", "GNU_LIBC_VERSION"))
	if len(f) == 2 && f[0] == "glibc" {
		return f[1]
	}
	return ""
}

// checkLlamaRuns runs llama-server --version, supplying bundled libraries the
// system is missing. It returns "" on success or a message saying what to do.
func checkLlamaRuns(server string) string {
	return checkBinaryRuns(server, "llama-server", "llama.cpp", "version:")
}

// The words of checkBinaryRuns for a program that does not start on this machine. The controller looks for them
// (saysNotHere), so they stay as they are: nodes of other versions say them too.
const (
	binaryNotHere = "does not run here"
	binaryNoLib   = "which this machine does not have"
	binaryNoStart = "still fails to start after supplying bundled libraries"
	binaryTooSlow = "it did not answer in time"
)

// binaryCheckWait is how long a program gets to say its version.
var binaryCheckWait = 20 * time.Second

// checkBinaryRuns runs `server --version`, supplying bundled libraries the system
// is missing (written next to the binary; llamaEnv puts that folder on the library
// path). okMarker is text in the output that shows the program started even though
// it exited non-zero. It returns "" on success or a message saying what to do.
func checkBinaryRuns(server, exeName, product, okMarker string) string {
	dir := filepath.Dir(server)
	for attempt := 0; attempt < 6; attempt++ {
		ctx, cancel := context.WithTimeout(context.Background(), binaryCheckWait)
		out, err := runFresh(func() *exec.Cmd {
			cmd := exec.CommandContext(ctx, server, "--version")
			cmd.Dir = dir
			cmd.Env = llamaEnv(dir)
			cmd.WaitDelay = childWaitDelay
			return cmd
		})
		slow := ctx.Err() != nil // it was stopped; on Windows that looks like an exit of its own
		cancel()
		if err == nil || bytes.Contains(bytes.ToLower(out), []byte(okMarker)) {
			return ""
		}
		if slow {
			return exeName + " " + binaryNotHere + ": " + binaryTooSlow
		}
		if msg := glibcTooOld(string(out), localGlibc()); msg != "" {
			return msg
		}
		m := missingLibRe.FindSubmatch(out)
		if m == nil {
			return fmt.Sprintf("%s "+binaryNotHere+": %v %s", exeName, err, strings.TrimSpace(lastLines(string(out), 3)))
		}
		lib := string(m[1])
		gz, ok := bundledLibs[lib]
		if ok {
			if _, statErr := os.Stat(filepath.Join(dir, lib)); statErr != nil {
				if werr := writeGunzip(filepath.Join(dir, lib), gz); werr == nil {
					log.Printf("supplied %s from the Outpost binary", lib)
					continue
				} else {
					return fmt.Sprintf("could not write %s: %v", lib, werr)
				}
			}
		}
		if pkg, ok := aptPackage[lib]; ok {
			return fmt.Sprintf("%s needs %s, "+binaryNoLib+". Install it with: sudo apt install -y %s", product, lib, pkg)
		}
		return fmt.Sprintf("%s needs the system library %s, "+binaryNoLib+".", product, lib)
	}
	return exeName + " " + binaryNoStart
}

// runFresh runs a program that may just have been written. Linux refuses to start a file that is open for writing, and a
// process that the node started elsewhere meanwhile holds it open for a moment, until it has become its own program.
func runFresh(cmd func() *exec.Cmd) (out []byte, err error) {
	for try := 0; ; try++ {
		if out, err = cmd().CombinedOutput(); !errors.Is(err, syscall.ETXTBSY) || try == 40 {
			return out, err
		}
		time.Sleep(50 * time.Millisecond)
	}
}

func writeGunzip(dst string, gz []byte) error {
	zr, err := gzip.NewReader(bytes.NewReader(gz))
	if err != nil {
		return err
	}
	defer zr.Close()
	tmp := dst + ".tmp"
	f, err := os.OpenFile(tmp, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o755)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, zr); err != nil {
		f.Close()
		os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return renameSynced(tmp, dst)
}

// llamaKeepDirs is the folder names under the llama folder that are not builds and
// must never be pruned (the pooling cache).
var llamaKeepDirs = map[string]bool{"rpc-cache": true}

// pruneLlamaBuilds deletes old llama.cpp build folders and leftover archives in root.
// It keeps the current build, the previous one (for rollback or a fallback variant such
// as a compat or CPU build), any folder in keep (builds a running llama-server or
// ggml-rpc-server was started from), and the pooling cache. Models are never touched
// (they live elsewhere). An empty current or previous is ignored.
func pruneLlamaBuilds(root, current, previous string, keep ...string) {
	protect := map[string]bool{}
	for _, p := range append([]string{current, previous}, keep...) {
		if p != "" {
			protect[filepath.Clean(p)] = true
		}
	}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		p := filepath.Join(root, e.Name())
		switch {
		case e.IsDir():
			if protect[p] || llamaKeepDirs[e.Name()] {
				continue
			}
			if err := os.RemoveAll(p); err != nil {
				log.Printf("llama.cpp: could not remove old build %s: %v", e.Name(), explainErr(err))
			} else {
				log.Printf("llama.cpp: removed old build %s", e.Name())
			}
		case strings.HasSuffix(e.Name(), ".tar.gz"), strings.HasSuffix(e.Name(), ".zip"), strings.HasSuffix(e.Name(), ".part"):
			// A download or extraction that was interrupted. Skip fresh files: a download
			// may be in progress.
			if info, err := e.Info(); err == nil && time.Since(info.ModTime()) > time.Hour {
				os.Remove(p)
			}
		}
	}
}

// runningBuildDirs lists the build folders that a running llama-server or
// ggml-rpc-server was started from. Both run in their build's folder; the command's path is Outpost's own
// program when the network lock is on.
func (n *Node) runningBuildDirs() []string {
	var out []string
	buildOf := func(dir string) string { // the program can be in a folder inside its build's
		return firstNonEmpty(buildFolderOf(n.llamaDir(), dir), dir)
	}
	if n.llama != nil {
		n.llama.mu.Lock()
		if c := n.llama.srv; c != nil && c.cmd.Dir != "" {
			out = append(out, buildOf(c.cmd.Dir))
		}
		n.llama.mu.Unlock()
	}
	if n.rpc != nil {
		n.rpc.mu.Lock()
		if c := n.rpc.srv; c != nil && c.cmd.Dir != "" {
			out = append(out, buildOf(c.cmd.Dir))
		}
		n.rpc.mu.Unlock()
	}
	return out
}

// buildFolderOf returns the folder directly under root that contains path, or "".
func buildFolderOf(root, path string) string {
	rel, err := filepath.Rel(root, path)
	if err != nil || rel == "." || strings.HasPrefix(rel, "..") {
		return ""
	}
	return filepath.Join(root, strings.SplitN(filepath.ToSlash(rel), "/", 2)[0])
}

// pruneOldBuildsAtStart cleans up after a node that was updated before pruning existed
// or crashed mid-install: keeps the current build and the most recently installed other one.
func (n *Node) pruneOldBuildsAtStart() {
	cur := n.currentRuntime()
	if cur == nil {
		return
	}
	root := n.llamaDir()
	curDir := buildFolderOf(root, cur.ServerPath)
	if curDir == "" {
		return
	}
	prev, prevTime := "", time.Time{}
	entries, _ := os.ReadDir(root)
	for _, e := range entries {
		p := filepath.Join(root, e.Name())
		if !e.IsDir() || p == curDir || llamaKeepDirs[e.Name()] {
			continue
		}
		if info, err := e.Info(); err == nil && info.ModTime().After(prevTime) {
			prev, prevTime = p, info.ModTime()
		}
	}
	pruneLlamaBuilds(root, curDir, prev, n.runningBuildDirs()...)
}

// fetchModelUntil downloads a model straight from Hugging Face (resumable, verified
// by SHA-256 when Hugging Face provides one), until ctx is cancelled (node_fetch_stop.go).
func (n *Node) fetchModelUntil(ctx context.Context, mf ModelFetch) {
	op := "model.fetch"
	var total int64
	for _, f := range mf.Files {
		total += f.Bytes
	}
	var doneBytes int64
	fail := func(format string, a ...any) {
		if ctx.Err() != nil { // paused by the controller (model.fetch.stop): the partial files stay for the next try
			log.Printf("model %s: download paused at %s of %s", mf.Name, humanBytes(doneBytes), humanBytes(total))
			n.opStatus(op, mf.Name, "paused", doneBytes, total, "")
			return
		}
		msg := advised(fmt.Sprintf(format, a...))
		log.Printf("model %s: %s", mf.Name, msg)
		n.opStatus(op, mf.Name, "failed", 0, total, msg)
	}
	if !validName(mf.Name) || len(mf.Files) == 0 {
		fail("bad model name")
		return
	}
	defer n.markModelBusy(mf.Name)()
	if _, err := n.modelManifest(mf.Name); err == nil {
		n.opStatus(op, mf.Name, "done", total, total, "")
		return
	}
	dir := filepath.Join(n.modelsDir(), mf.Name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		fail("%v", err)
		return
	}
	var have int64
	for _, f := range mf.Files {
		have += storedBytes(filepath.Join(dir, f.Path))
	}
	if doneBytes = have; ctx.Err() != nil { // stopped while it waited for its turn
		fail("stopped")
		return
	}
	doneBytes = 0
	release, err := n.reserveRoom(total-have, total, mf.Name, mf.Reclaim)
	if err != nil {
		fail("%v", err)
		return
	}
	defer release()
	names := make([]string, len(mf.Files))
	for i, f := range mf.Files {
		names[i] = f.Path
	}
	downloaded := markDownloading(dir, names)
	n.opStatus(op, mf.Name, "downloading", 0, total, "")
	client := &http.Client{}
	var before int64
	files := make([]ModelFile, 0, len(mf.Files))
	for _, f := range mf.Files {
		if !validName(f.Path) || !strings.HasPrefix(f.URL, modelBaseOf(mf.Base)+"/") {
			fail("bad file %q", f.Path)
			return
		}
		dst := filepath.Join(dir, f.Path)
		base := before
		if err := transfer.SettlePart(dst+".part", f.SHA256); err != nil { // of a copy from other nodes that stopped
			fail("%s: %v", f.Path, err)
			return
		}
		sum, err := downloadResumable(ctx, client, f.URL, mf.Token, dst, f.Bytes, func(d int64) {
			doneBytes = base + d
			n.opStatus(op, mf.Name, "downloading", base+d, total, "")
		})
		if err != nil {
			fail("download %s: %v%s", f.Path, hideAddr(err), hfAccessHint(err, mf.Token != "", f.URL, modelBaseOf(mf.Base)))
			return
		}
		if f.SHA256 != "" && !strings.EqualFold(sum, f.SHA256) {
			os.Remove(dst)
			fail("%s failed its SHA-256 check; it was deleted, try again", f.Path)
			return
		}
		before += f.Bytes
		files = append(files, ModelFile{Path: f.Path, SHA256: sum, Bytes: f.Bytes})
	}
	b, _ := json.MarshalIndent(modelManifest{Name: mf.Name, Files: files}, "", "  ")
	if err := writeFileAtomic(filepath.Join(dir, "manifest.json"), b, 0o644); err != nil {
		fail("%v", err)
		return
	}
	downloaded()
	n.markVerified(mf.Name, true)
	n.touchModel(mf.Name)
	log.Printf("model %s downloaded from Hugging Face (%s)", mf.Name, humanBytes(total))
	n.resendHello() // before "done": the controller checks the model list next
	n.opStatus(op, mf.Name, "done", total, total, "")
}

// chatPayload turns messages into llama-server's OpenAI-style form. A message
// with images becomes a list of content parts (text, then one image_url data
// URI per image); plain messages are sent unchanged.
func chatPayload(msgs []ChatMessage) []any {
	out := make([]any, 0, len(msgs))
	for _, m := range msgs {
		msg := map[string]any{"role": m.Role, "content": m.Content}
		if len(m.Images) > 0 {
			parts := []map[string]any{{"type": "text", "text": m.Content}}
			for _, img := range m.Images {
				parts = append(parts, map[string]any{"type": "image_url", "image_url": map[string]string{"url": img}})
			}
			msg["content"] = parts
		}
		if len(m.ToolCalls) > 0 { // agent mode
			msg["tool_calls"] = sendableCalls(m.ToolCalls)
		}
		if m.ToolCallID != "" { // also beside a picture: a program's tool may answer with one
			msg["tool_call_id"] = m.ToolCallID
		}
		if m.Reasoning != "" {
			msg["reasoning_content"] = m.Reasoning
		}
		out = append(out, msg)
	}
	return out
}

// hfAccessHint says what to do when Hugging Face refuses a download because the
// file's repository is gated (401 or 403): accept its license on huggingface.co and
// give Outpost a token. Empty for every other error.
func hfAccessHint(err error, haveToken bool, url, base string) string {
	msg := err.Error()
	if !strings.Contains(msg, "Hugging Face: 401") && !strings.Contains(msg, "Hugging Face: 403") {
		return ""
	}
	repo := strings.TrimPrefix(url, base+"/")
	if parts := strings.SplitN(repo, "/", 3); len(parts) >= 2 {
		repo = parts[0] + "/" + parts[1]
	}
	if haveToken {
		return fmt.Sprintf(". The Hugging Face token was refused for %s: open huggingface.co/%s while signed in to the token's account and accept the license, then try again", repo, repo)
	}
	return fmt.Sprintf(". %s is gated: accept its license on huggingface.co/%s, create a read token at huggingface.co/settings/tokens and save it in Outpost under Settings, API keys, Hugging Face, then try again", repo, repo)
}
