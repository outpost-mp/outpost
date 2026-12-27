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

// openclawSaved saves the settings as a launch does and reads the file back.
func openclawSaved(t *testing.T, base, model string, ctx int) (map[string]any, string, string) {
	t.Helper()
	r, err := openclawPrepare(base, model, ctx)
	if err == nil {
		err = r.save()
	}
	if err != nil {
		t.Fatal(err)
	}
	file := r.File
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
	if r, _ := openclawPrepare(srv.URL, "auto", 65536); r.old != nil {
		t.Fatal("--dry-run wrote the settings file")
	}
	cfg, text, file := openclawSaved(t, srv.URL, "auto", 65536)
	p := jsonObj(cfg, "models", "providers", openclawProvider)
	m := p["models"].([]any)[0].(map[string]any)
	if p["baseUrl"] != srv.URL+"/v1" || p["apiKey"].(map[string]any)["id"] != launchTokenVar || p["apiKey"].(map[string]any)["source"] != "env" || m["id"] != "auto" || m["contextWindow"] != float64(65536) ||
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
	for _, want := range []string{"OPENCLAW_STATE_DIR=", "NODE_EXTRA_CA_CERTS=", "OPENCLAW_NO_RESPAWN=1", "unset OPENCLAW_PROFILE", "unset OPENCLAW_CONTAINER", "unset OPENCLAW_GATEWAY_URL"} {
		if !strings.Contains(out, want) {
			t.Fatalf("no %s in\n%s", want, out)
		}
	}

	// What the person changed in OpenClaw stays; only what launch owns is written again.
	jsonObj(cfg, "tools", "exec")["mode"] = "full"
	jsonObj(cfg, "channels", "telegram")["botToken"] = "their-secret"
	delete(jsonObj(cfg, "gateway"), "port")
	jsonObj(cfg, "agents", "defaults")["model"] = "other/model"
	b, _ := json.Marshal(cfg)
	if err := os.WriteFile(file, b, 0o600); err != nil {
		t.Fatal(err)
	}
	code, out, errOut = run("--local", "--model", "qwen", "--", "chat")
	if code != 0 {
		t.Fatalf("again: %d %s", code, errOut)
	}
	if strings.Contains(out, "their-secret") {
		t.Fatalf("--dry-run shows the person's own keys:\n%s", out)
	}
	cfg, text, _ = openclawSaved(t, srv.URL, "qwen", 65536)
	if jsonObj(cfg, "tools", "exec")["mode"] != "full" || jsonObj(cfg, "channels", "telegram")["botToken"] != "their-secret" ||
		jsonObj(cfg, "gateway")["port"] != float64(openclawPort) ||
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
	cfg, _, file := openclawSaved(t, srv.URL, "auto", 65536)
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
