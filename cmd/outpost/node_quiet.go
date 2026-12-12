package main

import (
	"log"
	"net"
	"os/exec"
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

// outboundArg returns the first extra argument that would make llama-server fetch or run things
// on its own, or "". The "-default" presets (--fim-qwen-7b-default and the like) download a model.
func outboundArg(args []string) string {
	for _, a := range args {
		name, _, _ := strings.Cut(a, "=")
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

// relockWait and relockGiveUp pace relockLoaded: how often it looks for a quiet moment, and when it stops.
var relockWait, relockGiveUp = 10 * time.Second, time.Hour

// relockLoad loads the model again (a test replaces it).
var relockLoad = func(l *llamaMgr, ml ModelLoad) { l.load(ml) }

// relockLoaded brings the running chat model in line with the setting after it changed, or after the
// node heard it for the first time (a node that restarts loads its model before the controller's
// settings arrive). The model is loaded again, with the same options, at the first moment no request
// is running, so no answer is cut off. Only llama-server is reloaded: the embedding, speech and
// picture servers stop on their own after a few idle minutes, and restarting a pooling helper would
// break the pooled model on another node.
func (n *Node) relockLoaded() {
	if !n.relocking.CompareAndSwap(false, true) {
		return
	}
	defer n.relocking.Store(false)
	if ok, _ := sandbox.NetLockAvailable(); !ok {
		return
	}
	l := n.llama
	for end := time.Now().Add(relockGiveUp); time.Now().Before(end); time.Sleep(relockWait) {
		l.mu.Lock()
		running, ready, busy, locked, ml := l.cmd != nil, l.ready, l.busy, l.locked, l.opts
		l.mu.Unlock()
		want := n.netLock.Load()
		if !running || locked == want {
			return // nothing loaded (the next load follows the setting), or it already matches
		}
		if !ready || busy > 0 || n.vllm.busyNow() > 0 || n.tuning() {
			continue
		}
		state := map[bool]string{true: "with", false: "without"}[want]
		log.Printf("reloading %s %s the network lock (Phoning home setting)", ml.Name, state)
		relockLoad(l, ml)
		return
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
