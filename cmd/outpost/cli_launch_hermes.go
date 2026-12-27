package main

// `outpost launch hermes --local`. Hermes Agent has no option that takes a whole provider from the command
// line or the environment (the key would have to go on the command line), and editing ~/.hermes/config.yaml
// would rewrite a person's settings. It also answers through a background gateway, one per Hermes home,
// which outlives the terminal: settings given to one run of the person's own home would not reach a gateway
// that is already running, or would stay in one that launch started. So launch gives Hermes a home of its
// own in Outpost's config folder (its own memory and sessions; ~/.hermes is not touched) and writes the
// provider into a settings file that Hermes reads on top of that home's config.yaml (HERMES_MANAGED_DIR,
// its "managed scope", meant for administrators). A machine that already has a managed scope is left
// alone, because ours would replace it.
//
// There is no mode with Hermes on its own model and the cluster's MCP tools, for the same gateway reason:
// that needs the person's home. They add the MCP server there themselves.

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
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

var errHermesNeedsLocal = errors.New("Hermes runs on a cluster model only: outpost launch hermes --local. " +
	"To give your own Hermes the cluster's tools instead, add the MCP server to it: " +
	"https://github.com/outpost-mp/outpost/blob/main/docs/integrations.md#hermes-agent")

// hermesConfig is the settings file of a run. Its values win over the home's own, one setting at a time.
func hermesConfig(base, model string) map[string]any {
	return map[string]any{
		"model": map[string]any{
			"provider": "custom:" + hermesProvider, "default": model,
			"base_url": "", "api_key": "", "api_mode": "chat_completions", "context_length": nil,
		},
		"providers": map[string]any{hermesProvider: map[string]any{
			"name": hermesProvider, "api": base + "/v1", "key_env": launchTokenVar,
			"api_mode": "chat_completions", "default_model": model,
		}},
	}
}

// hermesComplete adds what is known only after the controller was asked: its certificate and the context.
func hermesComplete(cfg map[string]any, pemPath string, ctx int) {
	if pemPath != "" {
		cfg["providers"].(map[string]any)[hermesProvider].(map[string]any)["ssl_ca_cert"] = pemPath
	}
	if ctx > 0 {
		cfg["model"].(map[string]any)["context_length"] = ctx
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

// hermesWrite saves cfg (JSON is YAML) and returns the Hermes home and the folder of the settings file.
// Both are per controller, so a second cluster does not change what a running Hermes reads, and stay the
// same from run to run: the home keeps its sessions, and a gateway still running reads the new file.
// Neither holds a token.
func hermesWrite(base string, cfg map[string]any) (home, settings string, body []byte, err error) {
	body, err = json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return "", "", nil, err
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", "", nil, err
	}
	sum := sha256.Sum256([]byte(base))
	dir = filepath.Join(dir, "outpost", "hermes", hex.EncodeToString(sum[:6]))
	home, settings = filepath.Join(dir, "home"), filepath.Join(dir, "settings")
	for _, d := range []string{home, settings} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return "", "", nil, err
		}
	}
	return home, settings, body, os.WriteFile(filepath.Join(settings, "config.yaml"), append(body, '\n'), 0o600)
}
