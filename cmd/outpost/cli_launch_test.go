package main

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// launchStub answers the routes launch checks: /mcp (list_models), /v1/models and /api/state. Token "mcp" may use
// MCP, "chat" the /v1 API, "full" both and /api/state.
func launchStub(t *testing.T, models []mcpModel, ctx int) *httptest.Server {
	t.Helper()
	tok := func(r *http.Request) string { return strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ") }
	mux := http.NewServeMux()
	mux.HandleFunc("POST /mcp", func(w http.ResponseWriter, r *http.Request) {
		if k := tok(r); k != "mcp" && k != "full" {
			writeJSON(w, 401, map[string]string{"error": "no"})
			return
		}
		writeJSON(w, 200, map[string]any{"jsonrpc": "2.0", "id": 1, "result": map[string]any{"structuredContent": map[string]any{"models": models}}})
	})
	mux.HandleFunc("GET /v1/models", func(w http.ResponseWriter, r *http.Request) {
		if k := tok(r); k != "chat" && k != "full" {
			writeJSON(w, 401, map[string]any{"error": map[string]string{"message": "bad token"}})
			return
		}
		data := []map[string]any{{"id": "auto"}}
		for _, m := range models {
			data[0]["context_length"] = ctx
			data = append(data, map[string]any{"id": m.Model, "context_length": ctx})
		}
		writeJSON(w, 200, map[string]any{"data": data})
	})
	mux.HandleFunc("GET /api/state", func(w http.ResponseWriter, r *http.Request) {
		if tok(r) != "full" {
			writeJSON(w, 401, map[string]string{"error": "no"})
			return
		}
		writeJSON(w, 200, map[string]any{})
	})
	return httptest.NewTLSServer(mux)
}

func launchEnvClean(t *testing.T) {
	cfg := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", cfg)
	t.Setenv("HOME", cfg)
	t.Setenv("AppData", cfg)
	for _, k := range []string{"OUTPOST_TOKEN", "OUTPOST_MCP_TOKEN", "OUTPOST_CHAT_TOKEN", "NODE_EXTRA_CA_CERTS", "CODEX_CA_CERTIFICATE", "SSL_CERT_FILE", "OUTPOST_CONTROLLER", "OUTPOST_FINGERPRINT"} {
		t.Setenv(k, "")
	}
}

func TestLaunchClaudeAttachesMCP(t *testing.T) {
	launchEnvClean(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 65536}}, 65536)
	defer srv.Close()
	t.Setenv("OUTPOST_MCP_TOKEN", "mcp")
	t.Setenv("OUTPOST_TOKEN", "full") // the narrower variable wins
	code, out, errOut := runWith(t, "launch", "claude", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run", "--", "--resume")
	if code != 0 {
		t.Fatalf("launch: %d %s", code, errOut)
	}
	if strings.Contains(out+errOut, "Bearer mcp") || strings.Contains(out, "=mcp") {
		t.Fatalf("the token must not be printed: %s", out)
	}
	for _, want := range []string{"--mcp-config", srv.URL + "/mcp", "Bearer ${OUTPOST_LAUNCH_TOKEN}", "--append-system-prompt", "'--resume'", "NODE_EXTRA_CA_CERTS=", "OUTPOST_LAUNCH_TOKEN=(the token)"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if strings.Contains(errOut, "full access") || strings.Contains(errOut, "warning") {
		t.Fatalf("unexpected note: %s", errOut)
	}
	// The certificate file is the pinned one.
	i := strings.Index(out, "NODE_EXTRA_CA_CERTS=")
	path := strings.TrimSpace(strings.SplitN(out[i+len("NODE_EXTRA_CA_CERTS="):], "\n", 2)[0])
	b, err := os.ReadFile(path)
	if err != nil || !strings.Contains(string(b), "BEGIN CERTIFICATE") || filepath.Ext(path) != ".pem" {
		t.Fatalf("cert %s: %v", path, err)
	}
}

func TestLaunchWarningsAndTokens(t *testing.T) {
	launchEnvClean(t)
	srv := launchStub(t, nil, 0)
	defer srv.Close()
	fp := fpOf(srv)

	// A full-access OUTPOST_TOKEN works but earns a note; no model loaded earns a warning.
	t.Setenv("OUTPOST_TOKEN", "full")
	code, _, errOut := runWith(t, "launch", "opencode", "--controller", srv.URL, "--fingerprint", fp, "--dry-run")
	if code != 0 || !strings.Contains(errOut, "full access") || !strings.Contains(errOut, "OUTPOST_MCP_TOKEN") || !strings.Contains(errOut, "no model is loaded") {
		t.Fatalf("full token: %d %s", code, errOut)
	}

	// A chat token cannot reach MCP: a clear error before anything starts.
	t.Setenv("OUTPOST_TOKEN", "chat")
	if code, _, errOut := runWith(t, "launch", "claude", "--controller", srv.URL, "--fingerprint", fp, "--dry-run"); code != cliConnError || !strings.Contains(errOut, "MCP only") {
		t.Fatalf("chat token for MCP: %d %s", code, errOut)
	}

	// Arguments for the tool must come after --.
	if code, _, errOut := runWith(t, "launch", "claude", "--controller", srv.URL, "--dry-run", "resume"); code != 2 || !strings.Contains(errOut, "after --") {
		t.Fatalf("stray args: %d %s", code, errOut)
	}
	if code, _, _ := runWith(t, "launch", "vim"); code != 2 {
		t.Fatal("unknown tool")
	}
}

func TestLaunchLocal(t *testing.T) {
	launchEnvClean(t)
	srv := launchStub(t, []mcpModel{{Model: "qwen", Node: "gpu", Ctx: 8192}}, 8192)
	defer srv.Close()
	t.Setenv("OUTPOST_CHAT_TOKEN", "chat")
	code, out, errOut := runWith(t, "launch", "claude", "--local", "--model", "qwen", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run")
	if code != 0 {
		t.Fatalf("local: %d %s", code, errOut)
	}
	if !strings.Contains(errOut, "8192 token context") {
		t.Fatalf("small context must warn: %s", errOut)
	}
	for _, want := range []string{"ANTHROPIC_BASE_URL=" + srv.URL + "/anthropic", "ANTHROPIC_AUTH_TOKEN=(the token)", "ANTHROPIC_MODEL=qwen", "unset ANTHROPIC_API_KEY"} {
		if !strings.Contains(out, want) {
			t.Fatalf("missing %q in\n%s", want, out)
		}
	}
	if code, out, errOut := runWith(t, "launch", "codex", "--local", "--model", "qwen", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run"); code != 0 ||
		!strings.Contains(out, "model_context_window=8192") || !strings.Contains(out, `wire_api="responses"`) ||
		!strings.Contains(out, "CODEX_CA_CERTIFICATE") && !strings.Contains(errOut, "no system certificate bundle found") {
		t.Fatalf("codex local: %d %s", code, out)
	}
	if code, _, errOut := runWith(t, "launch", "claude", "--local", "--model", "llama", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run"); code != 0 || !strings.Contains(errOut, "not loaded") {
		t.Fatalf("unknown model: %d %s", code, errOut)
	}
	// An MCP-only token cannot use the model API.
	t.Setenv("OUTPOST_CHAT_TOKEN", "mcp")
	if code, _, errOut := runWith(t, "launch", "opencode", "--local", "--controller", srv.URL, "--fingerprint", fpOf(srv), "--dry-run"); code != cliConnError || !strings.Contains(errOut, "Chat only") {
		t.Fatalf("mcp token for --local: %d %s", code, errOut)
	}
}

func TestLaunchPlans(t *testing.T) {
	p, err := buildLaunchPlan("opencode", "https://192.0.2.10:8443", true, "qwen", nil)
	if err != nil {
		t.Fatal(err)
	}
	var cfg map[string]any
	if err := json.Unmarshal([]byte(p.Env["OPENCODE_CONFIG_CONTENT"]), &cfg); err != nil || cfg["model"] != "outpost/qwen" ||
		!strings.Contains(p.Env["OPENCODE_CONFIG_CONTENT"], `"baseURL":"https://192.0.2.10:8443/v1"`) || !strings.Contains(p.Env["OPENCODE_CONFIG_CONTENT"], "{env:OUTPOST_LAUNCH_TOKEN}") {
		t.Fatalf("opencode local %v %s", err, p.Env["OPENCODE_CONFIG_CONTENT"])
	}
	p, _ = buildLaunchPlan("codex", "https://192.0.2.10:8443", false, "", []string{"exec", "hi"})
	got := strings.Join(p.Args, " ")
	if got != `-c mcp_servers.outpost.url="https://192.0.2.10:8443/mcp" -c mcp_servers.outpost.bearer_token_env_var="OUTPOST_LAUNCH_TOKEN" exec hi` {
		t.Fatalf("codex %s", got)
	}
	if _, err := buildLaunchPlan("codex", "https://192.0.2.10:8443", true, "", nil); (err == nil) == !codexLocalReady {
		t.Fatalf("codex --local: %v", err)
	}
	// The token goes in OUTPOST_LAUNCH_TOKEN (and ANTHROPIC_AUTH_TOKEN for --local), and replaces values it overrides.
	p, _ = buildLaunchPlan("claude", "https://x", true, "", nil)
	env := strings.Join(launchEnv([]string{"PATH=/bin", "ANTHROPIC_API_KEY=sk", "ANTHROPIC_MODEL=old", "OUTPOST_LAUNCH_TOKEN=stale", "OUTPOST_TOKEN=wide", "OUTPOST_MCP_TOKEN=m", "OUTPOST_CHAT_TOKEN=c"}, p, "secret"), "\n")
	for _, want := range []string{"PATH=/bin", "ANTHROPIC_AUTH_TOKEN=secret", "ANTHROPIC_MODEL=auto", "OUTPOST_LAUNCH_TOKEN=secret"} {
		if !strings.Contains(env, want) {
			t.Fatalf("missing %q in %s", want, env)
		}
	}
	if strings.Contains(env, "ANTHROPIC_API_KEY") || strings.Contains(env, "=old") || strings.Contains(env, "stale") || strings.Contains(env, "OUTPOST_TOKEN") || strings.Contains(env, "_MCP_TOKEN") || strings.Contains(env, "_CHAT_TOKEN") {
		t.Fatalf("leftovers in %s", env)
	}
}

// Go's Transport makes a TLS config of its own at its first request, which is not a pinned certificate.
func TestLaunchCertOnlyForAPinnedController(t *testing.T) {
	srv := launchStub(t, nil, 0)
	defer srv.Close()
	launchEnvClean(t)
	c, _ := newCLIClientToken(cliCommon{controller: srv.URL}, "mcp", "x", io.Discard, io.Discard)
	_, _, _ = c.do("GET", "/", nil, "")
	if p, err := c.launchCert(); p != "" || err != nil {
		t.Errorf("a certificate the system judges was saved: %q %v", p, err)
	}
	c, _ = newCLIClientToken(cliCommon{controller: srv.URL, fingerprint: fpOf(srv)}, "mcp", "x", io.Discard, io.Discard)
	if p, err := c.launchCert(); p == "" || err != nil {
		t.Errorf("a pinned one was not: %q %v", p, err)
	}
}
