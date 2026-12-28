package main

// OpenClaw as a sealed app: where its image is, how it starts and what Outpost tells it. sealed.go has the whole;
// `outpost launch openclaw` (cli_launch_openclaw.go) is the other way to run it, on a person's own machine.
//
// Its gateway believes whoever connects over the box's loopback with the name below ("trusted proxy"). Every program in
// a box can do that, and gains nothing by it: they all run as the same account, which owns OpenClaw's files.
//
// OpenClaw has no managed settings that win over a person's, so the box puts Outpost's into its settings file before
// every start (sealedMerge). It is done in there, not by the controller, because the file is the box's own.

import (
	"net/http"
	"os"
	"slices"

	"outpost/internal/ociimage"
)

const (
	openclawWebPort = 18789
	openclawHost    = "openclaw.outpost.internal"
	openclawOwner   = "owner" // what each person is called in their own OpenClaw
	openclawCtx     = openclawWantCtx
)

var openclawKind = &sealedKind{
	ID: "openclaw", Name: "OpenClaw",
	Registry: "https://ghcr.io", Image: "openclaw/openclaw", Tag: "latest",
	RegistryEnv: "OUTPOST_OPENCLAW_REGISTRY", PortEnv: "OUTPOST_OPENCLAW_PORT", Port: 8447,
	UIDs: 1_950_000_000, Format: "2",
	Program: "app/openclaw.mjs", Host: openclawHost, Ready: "/readyz", MinCtx: openclawCtx,
	SkillDir: "state/skills",
	version:  func(_ *os.Root, im *ociimage.Image) string { return im.Labels["org.opencontainers.image.version"] },
	launch:   openclawLaunch,
	sign: func(h http.Header, _ string) {
		h.Set("X-Outpost-User", openclawOwner)
		h.Set("X-Forwarded-Proto", "https")
		h.Set("X-Forwarded-Host", openclawHost)
		h.Set("X-Forwarded-For", "192.0.2.1") // it wants one that is not this machine; whose it is stays here
	},
}

func openclawLaunch(v *sealedVersion, _ string) sealedLaunch {
	env := append(slices.Clone(v.Env), "OPENCLAW_STATE_DIR=/opt/data/state", "OPENCLAW_CONFIG_PATH=/opt/data/openclaw.json",
		"OPENCLAW_NO_RESPAWN=1", "OPENCLAW_NO_AUTO_UPDATE=1", "DO_NOT_TRACK=1", "CLAWHUB_DISABLE_TELEMETRY=1",
		"NO_COLOR=1", "XDG_CACHE_HOME=/opt/data/.cache", "NPM_CONFIG_PREFIX=/opt/data/.local")
	return sealedLaunch{
		Args: []string{"/usr/local/bin/node", "/app/openclaw.mjs", "gateway"}, Env: env, Dir: "/app", WebPort: openclawWebPort,
		Merge: &sealedMerge{File: "/opt/data/openclaw.json", Set: openclawSealed(), New: map[string]any{
			"agents.defaults.workspace":     "/opt/data/workspace",
			"browser.enabled":               false, // the image has none
			"models.catalogRefresh.enabled": false, // other makers' models: nothing to do here
		}},
	}
}

// openclawSealed are the settings that Outpost owns, by their place in the file.
func openclawSealed() map[string]any {
	model := openclawModel(sealedAPI, "auto", openclawCtx)
	model["apiKey"] = "not-needed" // the socket says whose request it is
	return map[string]any{
		"gateway.mode": "local", "gateway.port": openclawWebPort, "gateway.bind": "loopback",
		"gateway.publicOrigin": "https://" + openclawHost, "gateway.trustedProxies": []string{"127.0.0.1"},
		"gateway.controlUi.allowedOrigins": []string{"https://" + openclawHost},
		"gateway.auth": map[string]any{
			"mode":           "trusted-proxy",
			"identityScopes": map[string]any{openclawOwner: []string{"operator.admin"}},
			"trustedProxy": map[string]any{
				"userHeader": "x-outpost-user", "allowUsers": []string{openclawOwner}, "allowLoopback": true,
				"deviceAutoApprove": map[string]any{"enabled": true}, // every new browser of the same person
			},
		},
		"models.providers.outpost":           model,
		"agents.defaults.model.primary":      "outpost/auto",
		"mcp.servers.outpost":                map[string]any{"url": sealedAPI + "/mcp", "transport": "streamable-http"},
		"proxy.proxyUrl":                     sealedProxy, // the only way out
		"proxy.enabled":                      true,
		"tools.web.fetch.useTrustedEnvProxy": true, // a box cannot look up names; Outpost's proxy does, and checks where they lead
	}
}
