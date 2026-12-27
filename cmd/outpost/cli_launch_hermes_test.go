package main

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func hermesTestEnv(t *testing.T) {
	launchEnvClean(t)
	t.Setenv("HERMES_MANAGED_DIR", "")
	old := hermesSystemScope
	hermesSystemScope = filepath.Join(t.TempDir(), "none")
	t.Cleanup(func() { hermesSystemScope = old })
}

// hermesFileOf reads the settings file a --dry-run names.
func hermesFileOf(t *testing.T, out string) (map[string]any, string) {
	t.Helper()
	_, rest, ok := strings.Cut(out, "HERMES_MANAGED_DIR=")
	if !ok {
		t.Fatalf("no settings folder in\n%s", out)
	}
	dir, _, _ := strings.Cut(rest, "\n")
	b, err := os.ReadFile(filepath.Join(dir, "config.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg, string(b)
}

func TestLaunchHermes(t *testing.T) {
	hermesTestEnv(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 65536}}, 65536)
	defer srv.Close()
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	t.Setenv("OUTPOST_MCP_TOKEN", "mcp")

	code, out, errOut := runWith(t, "launch", "hermes", "--local", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run")
	if code != 0 || errOut != "" {
		t.Fatalf("local: %d %s", code, errOut)
	}
	if !strings.Contains(out, "hermes '--provider' 'custom:outpost-launch' '-m' 'auto'") && !strings.Contains(out, "hermes --provider custom:outpost-launch -m auto") {
		t.Fatalf("command:\n%s", out)
	}
	cfg, text := hermesFileOf(t, out)
	model := cfg["model"].(map[string]any)
	p := cfg["providers"].(map[string]any)[hermesProvider].(map[string]any)
	if model["provider"] != "custom:outpost-launch" || model["context_length"] != float64(65536) || model["base_url"] != "" ||
		p["api"] != srv.URL+"/v1" || p["key_env"] != launchTokenVar {
		t.Fatalf("settings:\n%s", text)
	}
	if ca, _ := p["ssl_ca_cert"].(string); filepath.Ext(ca) != ".pem" {
		t.Fatalf("certificate: %s", text)
	}
	if strings.Contains(text, `"chat"`) {
		t.Fatalf("the token is in the file: %s", text)
	}

	// Hermes's own home is not the person's: a running gateway of theirs would not see these settings.
	if !strings.Contains(out, "HERMES_HOME=") || !strings.Contains(out, "unset HERMES_PROFILE") || strings.Contains(out, filepath.Join(os.Getenv("HOME"), ".hermes")) {
		t.Fatalf("home:\n%s", out)
	}
	code, _, errOut = runWith(t, "launch", "hermes", "--controller", srv.URL, "--dry-run")
	if code != 2 || !strings.Contains(errOut, "--local") {
		t.Fatalf("without --local: %d %s", code, errOut)
	}
}

func TestLaunchHermesSmallContextStops(t *testing.T) {
	hermesTestEnv(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 32768}}, 32768)
	defer srv.Close()
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	for _, model := range []string{"auto", "qwen"} {
		code, out, errOut := runWith(t, "launch", "hermes", "--local", "--model", model, "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run")
		if code != cliFailed || out != "" || !strings.Contains(errOut, "32768 token context") || !strings.Contains(errOut, "at least 64000") || !strings.Contains(errOut, "--ctx 65536") {
			t.Fatalf("%s: %d %s%s", model, code, out, errOut)
		}
	}
}

func TestLaunchHermesLeavesAdministratorSettings(t *testing.T) {
	hermesTestEnv(t)
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	for _, set := range []func(){
		func() { t.Setenv("HERMES_MANAGED_DIR", t.TempDir()) },
		func() { t.Setenv("HERMES_MANAGED_DIR", ""); hermesSystemScope = t.TempDir() },
	} {
		set()
		code, _, errOut := runWith(t, "launch", "hermes", "--local", "--controller", "https://192.0.2.10:8443", "--dry-run")
		if code != cliFailed || !strings.Contains(errOut, "administrator settings") {
			t.Fatalf("%d %s", code, errOut)
		}
	}
}

func TestHermesWriteFoldersByController(t *testing.T) {
	launchEnvClean(t)
	write := func(base, model string) string {
		home, _, _, err := hermesWrite(base, hermesConfig(base, model))
		if err != nil {
			t.Fatal(err)
		}
		return home
	}
	a := write("https://192.0.2.10:8443", "one")
	if write("https://192.0.2.10:8443", "two") != a {
		t.Fatal("another model must keep the sessions")
	}
	if write("https://192.0.2.11:8443", "one") == a {
		t.Fatal("another cluster would change what a running Hermes reads")
	}
}
