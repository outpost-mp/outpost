package main

import (
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// openclawFileOf reads the settings file a --dry-run names.
func openclawFileOf(t *testing.T, out string) (map[string]any, string, string) {
	t.Helper()
	_, rest, ok := strings.Cut(out, "OPENCLAW_CONFIG_PATH=")
	if !ok {
		t.Fatalf("no settings file in\n%s", out)
	}
	file, _, _ := strings.Cut(rest, "\n")
	b, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal(b, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg, string(b), file
}

func TestLaunchOpenclaw(t *testing.T) {
	launchEnvClean(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 65536}}, 65536)
	defer srv.Close()
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	t.Setenv("OUTPOST_MCP_TOKEN", "mcp")
	run := func(args ...string) (int, string, string) {
		return runWith(t, append([]string{"launch", "openclaw", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run"}, args...)...)
	}

	code, out, errOut := run("--local")
	if code != 0 || errOut != "" {
		t.Fatalf("local: %d %s", code, errOut)
	}
	cfg, text, file := openclawFileOf(t, out)
	p := jsonObj(cfg, "models", "providers", openclawProvider)
	m := p["models"].([]any)[0].(map[string]any)
	if p["baseUrl"] != srv.URL+"/v1" || p["apiKey"] != "${OUTPOST_LAUNCH_TOKEN}" || m["id"] != "auto" || m["contextWindow"] != float64(65536) ||
		jsonObj(cfg, "agents", "defaults", "model")["primary"] != "outpost-launch/auto" || jsonObj(cfg, "gateway")["mode"] != "local" {
		t.Fatalf("settings:\n%s", text)
	}
	if jsonObj(cfg, "tools", "exec")["mode"] != "ask" {
		t.Fatalf("a new home must ask before it runs commands:\n%s", text)
	}
	if strings.Contains(text, `"chat"`) {
		t.Fatalf("the token is in the file: %s", text)
	}
	if !strings.Contains(out, "openclaw gateway") && !strings.Contains(out, "openclaw 'gateway'") {
		t.Fatalf("command:\n%s", out)
	}
	for _, want := range []string{"OPENCLAW_STATE_DIR=", "NODE_EXTRA_CA_CERTS=", "unset OPENCLAW_PROFILE", "unset OPENCLAW_GATEWAY_URL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %s in\n%s", want, out)
		}
	}

	// What the person changed in OpenClaw stays; only what launch owns is written again.
	jsonObj(cfg, "tools", "exec")["mode"] = "full"
	jsonObj(cfg, "channels", "telegram")["enabled"] = true
	jsonObj(cfg, "agents", "defaults")["model"] = "other/model"
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("--local", "--model", "qwen", "--", "chat")
	if code != 0 {
		t.Fatalf("again: %d %s", code, errOut)
	}
	cfg, text, _ = openclawFileOf(t, out)
	if jsonObj(cfg, "tools", "exec")["mode"] != "full" || jsonObj(cfg, "channels", "telegram")["enabled"] != true ||
		jsonObj(cfg, "agents", "defaults", "model")["primary"] != "outpost-launch/qwen" {
		t.Fatalf("settings of the person:\n%s", text)
	}
	if !strings.Contains(out, "openclaw chat") && !strings.Contains(out, "openclaw 'chat'") {
		t.Fatalf("own arguments replace the gateway:\n%s", out)
	}

	// A file launch cannot read is left as it is.
	if err := os.WriteFile(file, []byte("{ // mine\n}"), 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut = run("--local")
	if b, _ := os.ReadFile(file); code != cliFailed || !strings.Contains(errOut, "not plain JSON") || string(b) != "{ // mine\n}" {
		t.Fatalf("comments: %d %s\n%s", code, errOut, b)
	}

	if code, _, errOut = run(); code != 2 || !strings.Contains(errOut, "--local") {
		t.Fatalf("without --local: %d %s", code, errOut)
	}
}

func TestLaunchOpenclawContext(t *testing.T) {
	launchEnvClean(t)
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	for _, c := range []struct {
		ctx, code int
		want      string
	}{{8192, cliFailed, "error: "}, {32768, 0, "warning: "}} {
		srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: c.ctx}}, c.ctx)
		code, _, errOut := runWith(t, "launch", "openclaw", "--local", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run")
		srv.Close()
		if code != c.code || !strings.HasPrefix(errOut, c.want) || !strings.Contains(errOut, "--ctx 65536") {
			t.Fatalf("%d: %d %s", c.ctx, code, errOut)
		}
	}
}

// The gateway runs until it ends by itself; launch asks the same program for the sign-in link meanwhile.
func TestLaunchOpenclawPrintsTheLink(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("the stand-in is a shell script")
	}
	launchEnvClean(t)
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 65536}}, 65536)
	defer srv.Close()
	page := httptest.NewServer(nil) // stands in for the gateway's port
	defer page.Close()
	dir := t.TempDir()
	script := `#!/bin/sh
case "$1" in
gateway) i=0; while [ ! -f "$OPENCLAW_STATE_DIR/asked" ] && [ $i -lt 100 ]; do sleep 0.1; i=$((i+1)); done; sleep 0.5; exit 7 ;;
dashboard) echo "a note first"; echo '{"browserUrl":"http://127.0.0.1/#one-time"}'; : > "$OPENCLAW_STATE_DIR/asked" ;;
esac
`
	if err := os.WriteFile(filepath.Join(dir, "openclaw"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	args := []string{"launch", "openclaw", "--local", "--controller", srv.URL, "--fingerprint", fpOf(srv)}
	_, out, _ := runWith(t, append(args, "--dry-run")...)
	cfg, _, file := openclawFileOf(t, out)
	var port int
	fmt.Sscanf(page.URL, "http://127.0.0.1:%d", &port)
	jsonObj(cfg, "gateway")["port"] = port
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, _, errOut := runWith(t, args...)
	if code != 7 || !strings.Contains(errOut, "http://127.0.0.1/#one-time") {
		t.Fatalf("%d %s", code, errOut)
	}
}
