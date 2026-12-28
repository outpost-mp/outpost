package main

// Hermes Agent (Nous Research) as a sealed app: where its image is, how it starts and what Outpost tells it.
// sealed.go has the whole.

import (
	"encoding/json"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"

	"outpost/internal/ociimage"
)

const (
	hermesWebPort = 9120
	hermesHost    = "hermes.outpost.internal"
)

var hermesKind = &sealedKind{
	ID: "hermes", Name: "Hermes",
	Registry: "https://registry-1.docker.io", Image: "nousresearch/hermes-agent", Tag: "stable",
	RegistryEnv: "OUTPOST_HERMES_REGISTRY", PortEnv: "OUTPOST_HERMES_PORT", Port: 8446,
	UIDs: 1_900_000_000, Format: "2",
	Program: "opt/hermes/.venv/bin/hermes", Host: hermesHost, Ready: "/api/status", MinCtx: hermesMinCtx,
	SkillDir: "skills",
	version: func(root *os.Root, _ *ociimage.Image) string {
		var s struct {
			Display string `json:"displayVersion"`
		}
		if b, err := root.ReadFile("opt/hermes/install-stamp.json"); err != nil || json.Unmarshal(b, &s) != nil {
			return ""
		}
		return s.Display
	},
	managed: func() (string, []byte) { return "config.yaml", hermesManaged() },
	launch:  hermesLaunch,
	sign: func(h http.Header, token string) {
		h.Set("Authorization", "Bearer "+token)
		h.Set("X-Forwarded-Proto", "https")
		h.Set("X-Forwarded-Host", hermesHost)
	},
}

// hermesManaged is Hermes's managed settings: they win over what is set inside it, so it always thinks with the models of
// this cluster and always has Outpost's tools. JSON is YAML too.
func hermesManaged() []byte {
	room := map[string]any{"auto": map[string]any{"context_window": hermesMinCtx}}
	b, _ := json.MarshalIndent(map[string]any{
		"model":     map[string]any{"provider": "custom:outpost", "default": "auto", "api_mode": "chat_completions", "context_length": hermesMinCtx},
		"providers": map[string]any{"outpost": map[string]any{"name": "outpost", "api": sealedAPI + "/v1", "key_env": "OUTPOST_KEY", "api_mode": "chat_completions", "default_model": "auto", "models": map[string]any{"auto": map[string]any{"context_length": hermesMinCtx}}}},
		// Some parts of Hermes ask how much "auto" holds by the provider's name alone, and assume 256,000 tokens when nothing says.
		"model_overrides": map[string]any{"custom:outpost": room, "outpost": room, "custom": room},
		"mcp_servers":     map[string]any{"outpost": map[string]any{"url": sealedAPI + "/mcp"}},
		"webapp":          map[string]any{"enabled": true, "host": "127.0.0.1", "port": hermesWebPort, "public_url": "https://" + hermesHost},
		"telemetry":       map[string]any{"shared_metrics": map[string]any{"enabled": false}},
	}, "", "  ")
	return b
}

func hermesLaunch(v *sealedVersion, token string) sealedLaunch {
	env := slices.DeleteFunc(slices.Clone(v.Env), func(e string) bool { return strings.HasPrefix(e, "HERMES_DASHBOARD_") })
	env = append(env, "HERMES_HOME=/opt/data", "HERMES_MANAGED_DIR="+sealedSockets+"/managed", "HERMES_DASHBOARD_SESSION_TOKEN="+token, "XDG_RUNTIME_DIR=/tmp/hermes-runtime")
	return sealedLaunch{Args: []string{"/opt/hermes/.venv/bin/hermes", "gateway", "run"}, Env: env, Dir: "/opt/data", WebPort: hermesWebPort}
}

var sealedAPI = "http://127.0.0.1:" + strconv.Itoa(sealedAPIPort)
