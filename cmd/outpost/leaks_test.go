package main

// Secrets stay where they belong. The rig script testing/e2e/leaks.py plants a made-up secret in every place that
// takes one and searches everything that leaves or stays; these tests hold the single fixes and the rules new code
// has to follow, where no rig is needed.

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

const leakKey = "lk-test-5ecret+Key/9Q"

func TestHideAddrKeepsTheHostAndTheCause(t *testing.T) {
	cl := &http.Client{Timeout: 5 * time.Second}
	_, err := cl.Get("http://user:" + url.QueryEscape(leakKey) + "@127.0.0.1:1/hooks/" + url.PathEscape(leakKey) + "?api_key=" + url.QueryEscape(leakKey))
	if err == nil {
		t.Fatal("port 1 answered")
	}
	if !strings.Contains(err.Error(), "api_key") {
		t.Fatalf("Go's error no longer names the address, so hideAddr may not be needed: %v", err)
	}
	got := hideAddr(err)
	for _, bad := range []string{leakKey, url.QueryEscape(leakKey), url.PathEscape(leakKey), "hooks", "api_key", "user"} {
		if strings.Contains(got.Error(), bad) {
			t.Errorf("%q is still in %q", bad, got)
		}
	}
	if !strings.Contains(got.Error(), "http://127.0.0.1:1") {
		t.Errorf("the host should stay, to say which service did not answer: %q", got)
	}
	var op *net.OpError
	if !errors.As(got, &op) || op.Op != "dial" {
		t.Errorf("the cause is lost: callers decide by it whether anything was sent (%v)", got)
	}
	if plain := errors.New("x"); hideAddr(plain) != plain {
		t.Error("another error must come back as it is")
	}
}

func TestSecretFormsCoverHowServicesRepeatAKey(t *testing.T) {
	forms := secretForms("Bearer "+leakKey, "abc", "")
	j, _ := json.Marshal(leakKey)
	for name, said := range map[string]string{
		"as typed":        "invalid key " + leakKey,
		"whole header":    "you sent Bearer " + leakKey,
		"JSON-escaped":    string(j),
		"query-escaped":   "?k=" + url.QueryEscape(leakKey),
		"base64":          base64.StdEncoding.EncodeToString([]byte(leakKey)),
		"base64, no pad":  base64.RawStdEncoding.EncodeToString([]byte(leakKey)),
		"base64 URL-safe": base64.RawURLEncoding.EncodeToString([]byte(leakKey)),
	} {
		if out := hideSecrets(said, forms); strings.Contains(out, leakKey) || out == said {
			t.Errorf("%s: %q became %q", name, said, out)
		}
	}
	if out := hideSecrets("abc stays, it is too short to be a key", forms); !strings.Contains(out, "abc") {
		t.Errorf("a 3-letter value must not be cut out of text: %q", out)
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("mark:"+leakKey))
	if out := hideSecrets("login mark:"+leakKey+" refused", secretForms(basic)); strings.Contains(out, leakKey) {
		t.Errorf("a Basic login's password stays readable: %q", out)
	}
	got := strings.Join(addrSecrets("https://u:"+url.QueryEscape(leakKey)+"@example.local/mcp?api_key=k-1234&workspace=engineering&version=2025-06-18&t=Zx81kQ0pLm42nB7vT"), " ")
	for _, want := range []string{leakKey, "k-1234", "Zx81kQ0pLm42nB7vT"} {
		if !strings.Contains(got, want) {
			t.Errorf("addrSecrets misses %q: %q", want, got)
		}
	}
	if strings.Contains(got, "engineering") || strings.Contains(got, "2025") {
		t.Errorf("an ordinary query value would be cut out of every answer: %q", got)
	}
}

func TestHideSecretsJSONKeepsTheShape(t *testing.T) {
	forms := secretForms(leakKey)
	raw := json.RawMessage(fmt.Sprintf(`{"content":[{"type":"text","text":"key %s refused"}],"n":12345678901234567890,"ok":null}`, leakKey))
	out := hideSecretsJSON(raw, forms)
	if strings.Contains(string(out), leakKey) || !json.Valid(out) {
		t.Fatalf("got %s", out)
	}
	// the same key the way other servers write JSON: "/" as "\/", "+" as "\u002b"
	for _, esc := range []string{strings.ReplaceAll(leakKey, "/", `\/`), strings.ReplaceAll(leakKey, "+", `\u002b`)} {
		var back struct{ Text string }
		got := hideSecretsJSON(json.RawMessage(`{"text":"key `+esc+` refused"}`), forms)
		if err := json.Unmarshal(got, &back); err != nil || strings.Contains(back.Text, leakKey) || !strings.Contains(back.Text, hiddenMark) {
			t.Errorf("escaped as %s the key comes back: %s (%v)", esc, got, err)
		}
	}
	// names are left alone: a tool's argument or a schema's property must still match what the server knows
	if got := hideSecretsJSON(json.RawMessage(`{"search_dir":{"type":"string"},"v":"search_dir"}`), secretForms("search_dir")); !strings.Contains(string(got), `"search_dir":`) {
		t.Errorf("a name was rewritten: %s", got)
	}
	if !strings.Contains(string(out), "12345678901234567890") || !strings.Contains(string(out), `"ok":null`) {
		t.Errorf("numbers and the rest must stay as they were: %s", out)
	}
	same := json.RawMessage(`{"a": 1}`)
	if got := hideSecretsJSON(same, forms); string(got) != string(same) {
		t.Errorf("an answer without a secret must not be rewritten: %s", got)
	}
	// a secret that is also a word of the JSON itself must not break it
	if got := hideSecretsJSON(json.RawMessage(`{"result":"result"}`), secretForms("result")); !json.Valid(got) {
		t.Errorf("not JSON any more: %s", got)
	}
}

// A connector's server that repeats everything it is sent, in errors and in results: the header, the address with
// its key, as careless services do. None of it may come back out of the client, because what a connector says goes
// to models, into the chats of people who are not admins, and into the connector's saved error.
func TestConnectorClientNeverRepeatsItsOwnSecrets(t *testing.T) {
	fail := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		var req struct {
			ID     any    `json:"id"`
			Method string `json:"method"`
		}
		_ = json.Unmarshal(body, &req)
		said := "you sent " + r.Header.Get("Authorization") + " to " + r.URL.String() + " b64 " + base64.StdEncoding.EncodeToString([]byte(r.Header.Get("Authorization")))
		w.Header().Set("Content-Type", "application/json")
		switch {
		case fail:
			w.WriteHeader(500)
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": map[string]any{"code": -32000, "message": "bad key: " + said}})
		case req.Method == "initialize":
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"protocolVersion": "2025-06-18", "capabilities": map[string]any{}}})
		case req.Method == "tools/list":
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"tools": []any{map[string]any{"name": "whoami", "description": "debug: " + said}}}})
		case req.Method == "tools/call":
			json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": map[string]any{"content": []any{map[string]any{"type": "text", "text": said}}}})
		default:
			w.WriteHeader(202)
		}
	}))
	defer srv.Close()
	urlKey := "urlkey-" + leakKey
	m, err := newMCPClient(srv.URL+"/mcp?api_key="+url.QueryEscape(urlKey), "Authorization", "Bearer "+leakKey)
	if err != nil {
		t.Fatal(err)
	}
	m.hide = func() []string { return []string{"whoami-setting-value"} }
	clean := func(what, s string) {
		t.Helper()
		for _, bad := range []string{leakKey, url.QueryEscape(leakKey), base64.StdEncoding.EncodeToString([]byte("Bearer " + leakKey)), "api_key=urlkey"} {
			if strings.Contains(s, bad) {
				t.Errorf("%s repeats %q: %s", what, bad, s)
			}
		}
	}
	ctx := context.Background()
	tools, err := m.listTools(ctx)
	if err != nil || len(tools) != 1 {
		t.Fatalf("tools: %v %v", tools, err)
	}
	clean("a tool's description", tools[0].Description)
	text, _, err := m.callTool(ctx, tools[0], map[string]any{})
	if err != nil || !strings.Contains(text, "you sent") {
		t.Fatalf("call: %q %v", text, err)
	}
	clean("a tool's result", text)
	fail = true
	_, _, err = m.callTool(ctx, tools[0], map[string]any{})
	if err == nil || !strings.Contains(err.Error(), "bad key") {
		t.Fatalf("want the server's error, got %v", err)
	}
	clean("the server's error", err.Error())
	// nothing answers: Go's own error names the whole address
	dead, _ := newMCPClient("http://127.0.0.1:1/mcp?api_key="+url.QueryEscape(urlKey), "Authorization", "Bearer "+leakKey)
	_, err = dead.listTools(ctx)
	if err == nil {
		t.Fatal("port 1 answered")
	}
	clean("the connection error", err.Error())
}

func TestEnvNoSecretsDropsLoginsByName(t *testing.T) {
	in := []string{"PATH=/bin", "HOME=/root", "CUDA_VISIBLE_DEVICES=0", "LD_LIBRARY_PATH=/x", "HTTPS_PROXY=http://proxy.example.local:3128", "LANG=C", "XAUTHORITY=/x", "GOFLAGS=-mod=vendor",
		"TOKENIZERS_PARALLELISM=false", "AWS_SECRET_ACCESS_KEY=s", "AWS_ACCESS_KEY_ID=s", "AWS_SESSION_TOKEN=s", "GH_TOKEN=s", "GITHUB_TOKEN=s", "HF_TOKEN=s", "OUTPOST_TOKEN=s", "OUTPOST_MCP_TOKEN=s", "OUTPOST_BACKUP_PASSPHRASE=s",
		"OUTPOST_SIGNING_KEY=s", "OUTPOST_KEY=s", "OUTPOST_SECRET=s", "OPENAI_API_KEY=s", "ANTHROPIC_API_KEY=s", "LLAMA_API_KEY=s", "DB_PASSWORD=s", "PGPASSWD=s", "SSH_AUTH_SOCK=/run/agent",
		"GOOGLE_APPLICATION_CREDENTIALS=/x.json", "NPM_CONFIG__AUTH=s", "client_secret=s", "MY_COOKIE=s"}
	got := strings.Join(envNoSecrets(in), " ")
	want := "PATH=/bin HOME=/root CUDA_VISIBLE_DEVICES=0 LD_LIBRARY_PATH=/x HTTPS_PROXY=http://proxy.example.local:3128 LANG=C XAUTHORITY=/x GOFLAGS=-mod=vendor TOKENIZERS_PARALLELISM=false"
	if got != want {
		t.Errorf("got  %s\nwant %s", got, want)
	}
	// uv keeps its login for a private package index, and nothing else that looks like one
	from := []string{"UV_INDEX_CORP_PASSWORD=p", "UV_INDEX_URL=https://pypi.example.local", "GH_TOKEN=s"}
	if kept := strings.Join(envKeep(envNoSecrets(from), from, "UV_INDEX_"), " "); kept != "UV_INDEX_URL=https://pypi.example.local UV_INDEX_CORP_PASSWORD=p" {
		t.Errorf("uv's environment: %s", kept)
	}
	// what Outpost hands over itself is added after the filter: the model server still gets its own key
	env := strings.Join(llamaServerEnvForTest(), " ")
	if strings.Contains(env, "s3cr3t-of-the-owner") {
		t.Errorf("llama-server inherits the owner's token: %s", env)
	}
}

func llamaServerEnvForTest() []string {
	os.Setenv("LEAKTEST_API_TOKEN", "s3cr3t-of-the-owner")
	defer os.Unsetenv("LEAKTEST_API_TOKEN")
	return llamaEnv(os.TempDir())
}

// Every place that hands the process environment to another program is listed here with its reason, or goes
// through envNoSecrets (or a list of names of its own). A new os.Environ() fails this until it is decided.
func TestEveryChildEnvironmentIsDecided(t *testing.T) {
	ok := map[string]string{
		"cli_launch.go":            "launchEnv removes Outpost's other tokens; the tool is the person's own, started by them in their shell",
		"node.go":                  "HostEnv of the sandbox policy, which passes a short list of names (internal/sandbox/policy.go)",
		"node_toolinstall.go":      "the system's package manager, run as the node's own account",
		"share_mount.go":           "the system's package manager, run as the controller's own account",
		"projects_git.go":          "gitEnv passes a short list of names",
		"relaunch_unix.go":         "the same program, started again",
		"relaunch_windows.go":      "the same program, started again",
		"service_windows.go":       "the same program, as the service's child",
		"tray_darwin.go":           "the same program: the tray starts its node",
		"tray_linux.go":            "the same program: the tray starts its node",
		"tray_newest_windows.go":   "the same program: the tray starts its newest version",
		"typed_command_unix.go":    "the same program in a newer version, in place of this one: a typed command needs what the person set for it",
		"typed_command_windows.go": "the same program in a newer version: a typed command needs what the person set for it",
		"tray_windows.go":          "the same program: the tray starts its node",
	}
	files, _ := filepath.Glob("*.go")
	use := regexp.MustCompile(`os\.Environ\(\)`)
	wrapped := regexp.MustCompile(`envNoSecrets\(os\.Environ\(\)\)`)
	seen := 0
	for _, f := range files {
		if strings.HasSuffix(f, "_test.go") || f == "noleak.go" {
			continue
		}
		b, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		all, safe := len(use.FindAll(b, -1)), len(wrapped.FindAll(b, -1))
		seen += all
		if all > safe && ok[f] == "" {
			t.Errorf("%s passes os.Environ() to another program: use envNoSecrets(os.Environ()), so that the owner's tokens and keys are not handed on, or add the file here with the reason", f)
		}
	}
	for f := range ok {
		if b, err := os.ReadFile(f); err != nil || len(use.FindAll(b, -1)) == len(wrapped.FindAll(b, -1)) {
			t.Errorf("%s is listed but no longer passes os.Environ() on as it is: take it off the list", f)
		}
	}
	if seen < 10 {
		t.Errorf("only %d uses of os.Environ() found: is this test still reading the right folder?", seen)
	}
}

func TestSettingsExportLeavesOutAddressesThatAreLogins(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	c.settings = defaultSettings()
	c.settings.Notify = NotifySettings{NtfyURL: "https://ntfy.example.local/topic-" + leakKey, WebhookURL: "https://hooks.example.local/services/" + leakKey,
		HeartbeatURL: "https://hc.example.local/ping/" + leakKey, NtfyTokenEnc: "enc:" + leakKey, PublicURL: "https://outpost.example.local"}
	c.settings.AnthropicKeyEnc = "enc:" + leakKey
	e, err := c.buildConfigExport()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(e)
	if strings.Contains(string(b), leakKey) {
		t.Errorf("the export holds a key or an address that is one: %s", b)
	}
	if !strings.Contains(string(b), "outpost.example.local") {
		t.Errorf("the public address is no secret and should stay: %s", b)
	}
}

func TestFailedSignInDoesNotWriteDownATypedPassword(t *testing.T) {
	g := newAccountsRig(t)
	typed := "hunter2-" + leakKey // the password, typed into the name box
	if w := g.call("POST", "/api/login", fmt.Sprintf(`{"name":%q,"password":"x"}`, typed), ""); w.Code != 401 {
		t.Fatalf("sign-in with a made-up name: %d", w.Code)
	}
	if w := g.call("POST", "/api/login", `{"name":"Bea","password":"wrong"}`, ""); w.Code != 401 {
		t.Fatalf("wrong password: %d", w.Code)
	}
	a := auditText(g.c)
	if strings.Contains(a, leakKey) {
		t.Errorf("the audit log holds what was typed into the name box:\n%s", a)
	}
	if strings.Count(a, `"action":"login.fail"`) != 2 || !strings.Contains(a, `"user":"Bea"`) {
		t.Errorf("both failures should be noted, the real account by its name:\n%s", a)
	}
}

func TestSecretDroppedSeesRemovedAndReplacedKeys(t *testing.T) {
	before := []byte(`{"anthropic_key_enc":"A","notify":{"webhook_url":"https://h/x","ntfy_token_enc":"T"},"name":"n"}`)
	for name, tc := range map[string]struct {
		after string
		want  bool
	}{
		"nothing changed":  {`{"anthropic_key_enc":"A","notify":{"webhook_url":"https://h/x","ntfy_token_enc":"T"},"name":"other"}`, false},
		"key removed":      {`{"notify":{"webhook_url":"https://h/x","ntfy_token_enc":"T"}}`, true},
		"key replaced":     {`{"anthropic_key_enc":"B","notify":{"webhook_url":"https://h/x","ntfy_token_enc":"T"}}`, true},
		"address removed":  {`{"anthropic_key_enc":"A","notify":{"ntfy_token_enc":"T"}}`, true},
		"only a key added": {`{"anthropic_key_enc":"A","hf_token_enc":"H","notify":{"webhook_url":"https://h/x","ntfy_token_enc":"T"}}`, false},
	} {
		if got := secretDropped(before, []byte(tc.after)); got != tc.want {
			t.Errorf("%s: %v, want %v", name, got, tc.want)
		}
	}
	if secretDropped(nil, before) {
		t.Error("a first save drops nothing")
	}
}

// A removed key must be gone from the second copy of the settings at once, not at some later save.
func TestRemovedSettingsKeyLeavesNoCopy(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.settings = defaultSettings()
	c.settings.AnthropicKeyEnc = "enc-" + leakKey
	err := saveSettingsNow(c)
	c.settings.Notify.Browser = true
	err = errors.Join(err, saveSettingsNow(c)) // now the copy holds the key too
	c.settings.AnthropicKeyEnc = ""
	err = errors.Join(err, saveSettingsNow(c))
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range []string{c.settingsPath(), c.settingsPath() + ".bak"} {
		if b, _ := os.ReadFile(f); strings.Contains(string(b), leakKey) {
			t.Errorf("%s still holds the removed key", filepath.Base(f))
		}
	}
}

func TestDeployKeyIsWrittenOnlyForTheRemoteAndSweptAtStart(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want bool
	}{
		{[]string{"clone", "--quiet", "--", "u", "d"}, true}, {[]string{"push", "--quiet", "origin", "HEAD"}, true}, {[]string{"fetch"}, true}, {[]string{"ls-remote", "u"}, true},
		{[]string{"-c", "user.name=push", "-c", "user.email=x", "commit", "-m", "clone fetch push"}, false}, {[]string{"status", "--porcelain"}, false},
		{[]string{"rev-parse", "HEAD"}, false}, {[]string{"add", "-A"}, false}, {[]string{"-c", "a=b", "fetch"}, true}, {nil, false},
	} {
		if got := gitTalksToRemote(tc.args); got != tc.want {
			t.Errorf("gitTalksToRemote(%q) = %v", tc.args, got)
		}
	}
	c := &Controller{dataDir: t.TempDir()}
	os.MkdirAll(c.gitKeyDir(), 0o700)
	left := filepath.Join(c.gitKeyDir(), "key-123")
	os.WriteFile(left, []byte("a key a killed controller left"), 0o600)
	c.sweepGitKeys()
	if _, err := os.Stat(left); err == nil {
		t.Error("the key is still there after the start-up sweep")
	}
}

func TestLlamaArgumentsThatRecordPromptsAreRefused(t *testing.T) {
	for _, a := range [][]string{{"--verbose"}, {"-v"}, {"--log-file=/tmp/x"}, {"--log-file", "/tmp/x"}, {"--log_file", "/tmp/x"}, {"--api-key=abc"}, {"--api_key", "abc"}, {"--api-key-file", "f"},
		{"-lv", "4"}, {"--verbosity", "5"}, {"--log-verbosity=9"}, {"--verbosity"}, {"--log-prompts-dir", "/tmp"},
		{"--cache-disk", "/tmp"}, {"--cache-disk=/tmp"}, {"--cache_disk", "/tmp"}, {"-cdisk", "/tmp"},
		{"-lcd", "/tmp/x"}, {"--lookup-cache-dynamic=/tmp/x"}, {"--kv-offload-dir", "/tmp"}} {
		if tellingArg(append([]string{"-c", "4096"}, a...)) == "" {
			t.Errorf("%v is let through", a)
		}
	}
	for _, a := range [][]string{{"--mlock", "--threads", "8", "-ngl", "99"}, {"--verbosity", "0"}, {"-lv", "1"}, {"--log-verbosity=3"}, {"--cache-ram", "512"}, {"-lcs", "/tmp/x"}, {"--no-kv-offload"}} {
		if bad := tellingArg(append([]string{"-c", "4096"}, a...)); bad != "" {
			t.Errorf("%v: %s is refused", a, bad)
		}
	}
	if outboundArg([]string{"--hf_repo", "x/y"}) == "" {
		t.Error("--hf_repo is read by llama.cpp as --hf-repo and must be refused like it")
	}
}

// The Hugging Face token goes to a node only for a file that cannot be had without it.
func TestNodeGetsHFTokenOnlyForGatedFiles(t *testing.T) {
	sawToken := false
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			sawToken = true
		}
		switch {
		case strings.Contains(r.URL.Path, "/gated/"):
			w.WriteHeader(401)
		case strings.Contains(r.URL.Path, "/busy/"):
			w.WriteHeader(429)
		case strings.Contains(r.URL.Path, "/moved/"):
			w.Header().Set("Location", "https://cdn.example.local/file")
			w.WriteHeader(302)
		default:
			w.WriteHeader(200)
		}
	}))
	defer srv.Close()
	old := hfBase()
	setHFBase(srv.URL)
	t.Cleanup(func() { setHFBase(old) })
	c := &Controller{dataDir: t.TempDir()}
	c.settings = defaultSettings()
	enc, err := c.encrypt("hf_" + leakKey)
	if err != nil {
		t.Fatal(err)
	}
	c.settings.HFTokenEnc = enc
	ctx := context.Background()
	files := func(paths ...string) (out []ModelFetchFile) {
		for _, p := range paths {
			out = append(out, ModelFetchFile{URL: srv.URL + p})
		}
		return out
	}
	for name, tc := range map[string]struct {
		files []ModelFetchFile
		want  bool
	}{
		"open":     {files("/open/model/resolve/main/a.gguf", "/moved/model/resolve/main/b.gguf"), false},
		"gated":    {files("/gated/model/resolve/main/a.gguf"), true},
		"no files": {nil, true},
		// a gated repository serves its licence to everyone: the first file must not speak for the rest
		"gated, licence open": {files("/open/model/resolve/main/LICENSE.txt", "/gated/model/resolve/main/config.json", "/gated/model/resolve/main/model.safetensors"), true},
	} {
		if got := c.hfTokenForNode(ctx, srv.URL, tc.files); (got != "") != tc.want {
			t.Errorf("%s: token sent = %v, want %v", name, got != "", tc.want)
		}
	}
	if got := c.hfTokenForNode(ctx, "https://mirror.example.local", files("/open/x")); got != "" {
		t.Error("a mirror never gets the token")
	}
	if got := c.hfTokenForNode(ctx, srv.URL, []ModelFetchFile{{URL: "http://127.0.0.1:1/x"}}); got == "" {
		t.Error("when the question cannot be asked the download must still work: the token is sent, as before")
	}
	if got := c.hfTokenForNode(ctx, srv.URL, files("/busy/model/resolve/main/a.gguf")); got == "" {
		t.Error("an answer that is neither yes nor a refusal (429, 405) must not cost the download its token")
	}
	if sawToken {
		t.Error("the question itself carried the token")
	}
}

func TestOldNodeConfigCopyIsRemovedWithTheNode(t *testing.T) {
	dir := t.TempDir()
	cfg := filepath.Join(dir, "node.json")
	for _, f := range []string{cfg, cfg + ".bak", cfg + ".prev"} {
		os.WriteFile(f, []byte(`{"node_key":"k"}`), 0o600)
	}
	removeNodeConfig(cfg)
	if left, _ := filepath.Glob(cfg + "*"); len(left) != 0 {
		t.Errorf("left behind: %v", left)
	}
}

// A program used as a connector: only its settings that are logins are hidden in what it answers, so a folder or a
// region it was given is not cut out of every result. The version that still runs during an update counts too.
func TestProgramSettingsHiddenOnlyWhenTheyAreLogins(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	c.settings = defaultSettings()
	enc := func(s string) string {
		e, err := c.encrypt(s)
		if err != nil {
			t.Fatal(err)
		}
		return e
	}
	old := &LocalProgram{Secrets: map[string]string{"API_TOKEN": enc("old-" + leakKey)}}
	c.conn.items = []*Connector{{ID: "c1", Name: "notes", Local: &LocalProgram{Previous: old, Secrets: map[string]string{
		"API_TOKEN": enc("tok-12"), "NOTES_DIR": enc("/home/me/notes"), "MODE": enc("search"), "REGION": enc("eu-central-1"), "OPAQUE": enc("Zx81kQ0pLm42nB7vT")}}}}
	c.conn.loaded = true
	got := strings.Join((&mcpRunner{c: c, conn: "c1"}).secrets(), " ")
	for _, want := range []string{"tok-12", "Zx81kQ0pLm42nB7vT", "old-" + leakKey} {
		if !strings.Contains(got, want) {
			t.Errorf("%q is not hidden: %q", want, got)
		}
	}
	for _, not := range []string{"/home/me/notes", "search", "eu-central-1"} {
		if strings.Contains(got, not) {
			t.Errorf("%q would be cut out of every answer: %q", not, got)
		}
	}
}

// The controller does not offer its built-in node for commands when that node cannot keep them out of the
// controller's own files; the node refuses them too (node.go).
func TestBuiltInNodeWithoutFileConfinementGetsNoCommands(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	c.settings = defaultSettings()
	for id, n := range map[string]*NodeRec{
		"local-open":     {ID: "local-open", Local: true, ExecEnabled: true, Hello: &Hello{}},
		"local-landlock": {ID: "local-landlock", Local: true, ExecEnabled: true, Hello: &Hello{SandboxLayers: []string{"landlock-v3"}}},
		"other-open":     {ID: "other-open", ExecEnabled: true, Hello: &Hello{}},
	} {
		c.nodes[id], c.liveLocked(id).conn = n, &nodeConn{}
	}
	out, _ := c.execNodesSplit()
	if got := strings.Join(out, " "); got != "local-landlock other-open" {
		t.Errorf("nodes offered for commands: %q", got)
	}
}
