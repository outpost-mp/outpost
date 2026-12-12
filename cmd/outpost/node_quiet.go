package main

import "strings"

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
