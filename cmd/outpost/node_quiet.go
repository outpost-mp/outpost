package main

import (
	"log"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"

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
// With the "programs contacting the internet on their own" setting on, llama.cpp's programs start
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
func (n *Node) lockEngineNet(cmd *exec.Cmd, connect ...int) {
	if n == nil || !n.netLock.Load() {
		return
	}
	if err := sandbox.WrapNetLock(cmd, connect); err != nil {
		netLockWarn.Do(func() { log.Printf("model programs run without the network lock on this machine: %v", err) })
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
