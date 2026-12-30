package main

import (
	"errors"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"outpost/internal/sandbox"
)

// Nothing a node starts should contact anyone on its own. Outpost fetches models, engines and
// packages itself, when someone asks; the programs it starts get these switches so they neither
// report usage nor download behind its back. (docs/operations.md, "What contacts the internet".)

// engineQuietEnv goes into the environment of every model program a node starts: llama-server
// and its tools, ggml-rpc-server, the picture server and vLLM.
var engineQuietEnv = []string{
	"DO_NOT_TRACK=1",
	// llama.cpp: --offline as an environment variable, so a build from before the flag ignores it
	// instead of refusing to start. Outpost always passes a local file with -m.
	"LLAMA_ARG_OFFLINE=1",
	"HF_HUB_DISABLE_TELEMETRY=1",
	"RAY_USAGE_STATS_ENABLED=0",
	"OTEL_SDK_DISABLED=true",
}

// llamaOutboundArgs are llama-server arguments that make it download a model, or open its own
// tool runner or web proxy. They take the place of work Outpost does itself and checks.
var llamaOutboundArgs = map[string]bool{
	"-hf": true, "-hfr": true, "--hf-repo": true, "-hff": true, "--hf-file": true, "-hft": true, "--hf-token": true,
	"-hfd": true, "-hfrd": true, "--hf-repo-draft": true, "--spec-draft-hf": true,
	"-hfv": true, "-hfrv": true, "--hf-repo-v": true, "-hffv": true, "--hf-file-v": true,
	"-mu": true, "--model-url": true, "-mmu": true, "--mmproj-url": true, "-dr": true, "--docker-repo": true,
	"--tools": true, "--tools-runtime": true,
	"--ui-mcp-proxy": true, "--webui-mcp-proxy": true, "--ui-mcp-proxy-allow-private-urls": true,
}

// llamaTellingArgs are llama-server arguments that make it write people's prompts to the node's log or disk, or
// that replace the key Outpost gives it. A node keeps nothing of a job, and its log is shown in the web UI.
var llamaTellingArgs = map[string]bool{
	"-v": true, "--verbose": true, "--log-verbose": true, "--log-file": true, "--log-prompts-dir": true, "--api-key": true, "--api-key-file": true,
	"-cdisk": true, "--cache-disk": true, // the disk prompt cache: whole prompts, unencrypted, kept after a restart
	"-lcd": true, "--lookup-cache-dynamic": true, // a file with the word sequences of what was read and written
	"--kv-offload-dir": true, // the chats' caches in a file, unencrypted (deleted, but on the disk for as long as the model runs)
}

// llamaVerbosityArgs take a level: up to 3 (llama.cpp's own default, "info") says nothing of prompts, and lower
// numbers make it quieter. 4 and above is its debug output, which prints them.
var llamaVerbosityArgs = map[string]bool{"-lv": true, "--verbosity": true, "--log-verbosity": true}

// argName is an argument's name the way llama.cpp reads it: without a value joined by "=", and with "_" in a long
// name read as "-" (--log_file is --log-file).
func argName(a string) (name, value string, joined bool) {
	name, value, joined = strings.Cut(a, "=")
	if strings.HasPrefix(name, "--") {
		name = strings.ReplaceAll(name, "_", "-")
	}
	return name, value, joined
}

// tellingArg returns the first extra argument that would record prompts or replace the key, or "".
func tellingArg(args []string) string {
	for i, a := range args {
		name, value, joined := argName(a)
		if llamaTellingArgs[name] {
			return name
		}
		if llamaVerbosityArgs[name] {
			if !joined && i+1 < len(args) {
				value = args[i+1]
			}
			if n, err := strconv.Atoi(strings.TrimSpace(value)); err != nil || n > 3 {
				return name
			}
		}
	}
	return ""
}

// outboundArg returns the first extra argument that would make llama-server fetch or run things
// on its own, or "". The "-default" presets (--fim-qwen-7b-default and the like) download a model.
func outboundArg(args []string) string {
	for _, a := range args {
		name, _, _ := argName(a)
		if llamaOutboundArgs[name] || strings.HasPrefix(name, "--") && strings.HasSuffix(name, "-default") && name != "--spec-default" {
			return name
		}
	}
	return ""
}

// ---- the network lock ----
//
// With the "Phoning home" setting on, llama.cpp's programs start
// behind sandbox.WrapNetLock: they can listen, and connect only to the pooling helpers. vLLM is
// not locked: its worker processes talk to each other over loopback TCP on ports Outpost does not
// know, which a port rule cannot tell from an outside connection; it keeps its opt-outs.

// netLockState is Hello.NetLock: "ok", or why this machine cannot lock a model program's network.
func netLockState() string {
	if ok, why := sandbox.NetLockAvailable(); !ok {
		return why
	}
	return "ok"
}

var netLockWarn sync.Once

// lockEngineNet puts a model program behind the network lock when the controller asked for it.
// connect lists the TCP ports it may still connect to. A machine that cannot lock runs the program
// as before: the setting never stops a model from loading.
func (n *Node) lockEngineNet(cmd *exec.Cmd, connect ...int) bool {
	if n == nil || !n.netLock.Load() {
		return false
	}
	if err := sandbox.WrapNetLock(cmd, connect); err != nil {
		netLockWarn.Do(func() { log.Printf("model programs run without the network lock on this machine: %v", err) })
		return false
	}
	return true
}

// netLockFile keeps the last Phoning home setting the node heard, so that after a restart its model
// starts the way the controller wants before the controller's settings arrive. No file: locked,
// because the default setting (Per chat) locks.
func (n *Node) netLockFile() string { return filepath.Join(n.dataDir, "engine-net-lock") }

func (n *Node) loadNetLockState() {
	b, err := os.ReadFile(n.netLockFile())
	n.netLock.Store(err != nil || strings.TrimSpace(string(b)) != "0")
}

func (n *Node) saveNetLockState(on bool) {
	v := "0"
	if on {
		v = "1"
	}
	if err := os.WriteFile(n.netLockFile(), []byte(v+"\n"), 0o600); err != nil {
		log.Printf("could not save the Phoning home setting: %v", explainErr(err))
	}
}

// relockWait and relockGiveUp pace relockLoaded: how often it looks for a quiet moment, and when it stops.
var relockWait, relockGiveUp = 10 * time.Second, time.Hour

// relockLoad loads the model again after relockLoaded unloaded it (a test replaces it).
var relockLoad = func(l *llamaMgr, name string) { _ = l.wake(name) }

// errRelocked says that the model already runs the way the setting wants.
var errRelocked = errors.New("the model already follows the setting")

// relockLoaded brings the running chat model in line with the Phoning home setting after it changed.
// At a quiet moment (loaded, ready, no answer running, no load or check in progress) it unloads the
// model the way an idle unload does and loads it again at once: a request that arrives in between
// waits for the reload instead of failing, and a load or unload someone starts meanwhile wins. It
// reloads what was asked for (the saved autoload), not the node's own additions, so its automatic
// choices are made again. Pooled models are left to the controller, like an idle unload leaves them;
// they follow the setting at their next load. The embedding, speech and picture servers stop on their
// own after a few idle minutes.
func (n *Node) relockLoaded() {
	if !n.relocking.CompareAndSwap(false, true) {
		return
	}
	defer n.relocking.Store(false)
	if ok, _ := sandbox.NetLockAvailable(); !ok {
		return
	}
	l := n.llama
	tries := 0
	for end := time.Now().Add(relockGiveUp); time.Now().Before(end) && tries < 3; time.Sleep(relockWait) {
		if n.tuning() || n.vllm.busyNow() > 0 {
			continue
		}
		want := n.netLock.Load()
		// What was asked for, when that is saved: not the node's own additions.
		name, err := l.goCold(func() error {
			switch {
			case l.loading > 0:
				return errUnloadLoading
			case l.stateLocked().answers() && l.locked == want:
				return errRelocked
			}
			return nil
		}, n.savedAutoload())
		switch {
		case errors.Is(err, errUnloadNothing), errors.Is(err, errRelocked):
			return // nothing is loaded, and the next load (or idle wake) follows the setting; or it does already
		case errors.Is(err, errUnloadPooled):
			log.Printf("the pooled model keeps its network lock state until the controller loads it again")
			return
		case err != nil:
			continue
		}
		tries++
		log.Printf("reloading %s %s the network lock (Phoning home setting)", name, map[bool]string{true: "with", false: "without"}[want])
		relockLoad(l, name)
	}
}

// addrPorts returns the ports of host:port addresses.
func addrPorts(addrs []string) []int {
	var out []int
	for _, a := range addrs {
		if _, p, err := net.SplitHostPort(a); err == nil {
			if n, err := strconv.Atoi(p); err == nil && n > 0 && n < 65536 {
				out = append(out, n)
			}
		}
	}
	return out
}
