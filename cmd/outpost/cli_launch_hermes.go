package main

// `outpost launch hermes`. Hermes Agent has no option that takes a whole provider from the command line or
// the environment (the key would have to go on the command line), and editing ~/.hermes/config.yaml would
// rewrite a person's settings. It does read one more config file on top of theirs from HERMES_MANAGED_DIR
// (its "managed scope", meant for administrators): launch writes such a file in Outpost's own folder and
// points this one run at it. Nothing in the Hermes folder is written by launch, and a plain `hermes` is as
// before. A machine that already has a managed scope is left alone, because ours would replace it.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// hermesMinCtx is the smallest context Hermes Agent starts with (MINIMUM_CONTEXT_LENGTH in its source).
const hermesMinCtx = 64000

// hermesProvider is not "outpost", so settings a person added by hand under that name do not mix in.
const hermesProvider = "outpost-launch"

// hermesSystemScope is where an administrator puts Hermes settings for the whole machine.
var hermesSystemScope = "/etc/hermes"

// hermesConfig is the overlay for one run. Its values win over the person's own, one setting at a time, so
// every setting that could send the conversation elsewhere is named, empty ones included.
func hermesConfig(base string, local bool, model string) map[string]any {
	if !local {
		return map[string]any{"mcp_servers": map[string]any{"outpost": map[string]any{
			"url": base + "/mcp", "enabled": true,
			"headers": map[string]any{"Authorization": "Bearer ${" + launchTokenVar + "}"},
		}}}
	}
	return map[string]any{
		"model": map[string]any{
			"provider": "custom:" + hermesProvider, "default": model,
			"base_url": "", "api_key": "", "api_mode": "chat_completions", "context_length": nil,
		},
		"providers": map[string]any{hermesProvider: map[string]any{
			"name": hermesProvider, "api": base + "/v1", "key_env": launchTokenVar,
			"api_mode": "chat_completions", "default_model": model,
		}},
		// A fallback would answer from somewhere else when the cluster is slow or down.
		"fallback_providers": []any{},
		"fallback_model":     nil,
	}
}

// hermesComplete adds what is known only after the controller was asked: its certificate and the context.
func hermesComplete(cfg map[string]any, pemPath string, ctx int) {
	if p, ok := cfg["providers"].(map[string]any); ok {
		entry := p[hermesProvider].(map[string]any)
		if pemPath != "" {
			entry["ssl_ca_cert"] = pemPath
		}
		if ctx > 0 {
			cfg["model"].(map[string]any)["context_length"] = ctx
		}
		return
	}
	if pemPath != "" {
		cfg["mcp_servers"].(map[string]any)["outpost"].(map[string]any)["ssl_verify"] = pemPath
	}
}

func hermesScopeTaken() error {
	dir := os.Getenv("HERMES_MANAGED_DIR")
	if dir == "" {
		if st, err := os.Stat(hermesSystemScope); err != nil || !st.IsDir() {
			return nil
		}
		dir = hermesSystemScope
	}
	return fmt.Errorf("this machine already has administrator settings for Hermes in %s, and launch would replace them for this run. "+
		"Set Hermes up by hand instead: https://github.com/outpost-mp/outpost/blob/main/docs/integrations.md#hermes-agent", dir)
}

// hermesWrite saves cfg (JSON is YAML) and returns its folder. The folder is named after the content, so a
// second launch with other settings does not change the ones a running Hermes reads. It holds no token.
func hermesWrite(cfg map[string]any) (dir string, body []byte, err error) {
	body, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", nil, err
	}
	base, err := os.UserConfigDir()
	if err != nil {
		return "", nil, err
	}
	sum := sha256.Sum256(body)
	dir = filepath.Join(base, "outpost", "hermes", hex.EncodeToString(sum[:6]))
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", nil, err
	}
	return dir, body, os.WriteFile(filepath.Join(dir, "config.yaml"), append(body, '\n'), 0o600)
}
