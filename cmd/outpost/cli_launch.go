package main

// `outpost launch claude|codex|opencode|hermes|openclaw`: start a coding tool or agent on this machine with the cluster already
// attached, instead of copying settings by hand.
//
//   - Default: the tool runs on its own models (Claude Code with the person's Claude login) and gets
//     Outpost's MCP server (mcp_server.go, mcp_handoff.go), so it can hand work to the cluster: start chats
//     on chosen models, start tasks, fetch the results.
//   - --local: the tool runs on a cluster model instead, through the Anthropic-style API (Claude Code), the
//     OpenAI-style one (opencode) or the Responses API (Codex). It warns when no model is loaded or the
//     context is too small for the tool's long prompt.
//
// Hermes Agent and OpenClaw work with --local only, each in a home of its own (cli_launch_hermes.go,
// cli_launch_openclaw.go).
//
// The token is read from the environment only, narrowest first (OUTPOST_MCP_TOKEN, or OUTPOST_CHAT_TOKEN
// for --local, then OUTPOST_TOKEN), and reaches the tool as the environment variable OUTPOST_LAUNCH_TOKEN
// that its configuration names, never on its command line. When the controller's certificate is pinned
// (self-signed), the certificate is written to the config folder and the tool is told to trust it. No new
// server routes: list_models (MCP) and GET /v1/models give what the warnings need.

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// launchMinCtx is the smallest context that leaves room for a coding tool's system prompt and tool list
// (Claude Code's alone is around 20K tokens) plus some work.
const launchMinCtx = 32768

const launchTokenVar = "OUTPOST_LAUNCH_TOKEN"

// codexLocalReady: Codex needs /v1/responses for --local (openai_responses.go).
const codexLocalReady = true

// launchNote is added to Claude Code's system prompt in the default mode, so it knows when to use the cluster.
const launchNote = "The outpost MCP server runs work on the user's own machines with local models, for free. " +
	"Hand it work that does not need you: drafts, test writing, reviews, summaries, bulk edits described in full, second opinions. " +
	"list_models shows what is loaded; start_chat sends one self-contained request to a model and returns at once, so several can run side by side; " +
	"collect each answer with chat_reply and check it before you use it. For a larger coding job, start_task runs Outpost's planner and nodes; " +
	"follow it with task_status and fetch files with get_files. The local models cannot see your files: put what they need in the request."

var launchTools = map[string]string{
	"hermes":   "Hermes Agent (https://github.com/NousResearch/hermes-agent)",
	"claude":   "Claude Code (https://docs.claude.com/en/docs/claude-code)",
	"codex":    "OpenAI Codex CLI (https://github.com/openai/codex)",
	"opencode": "opencode (https://opencode.ai)",
	"openclaw": "OpenClaw (https://docs.openclaw.ai/install)",
}

// launchPlan is what launch runs: the program's arguments and the environment it adds or removes.
type launchPlan struct {
	Args  []string
	Env   map[string]string
	Unset []string
	// Hermes is the settings file of a Hermes run (cli_launch_hermes.go); nil for the other tools.
	Hermes map[string]any
}

// launchToolDir is the folder of a tool that launch gives a home of its own, one per controller.
func launchToolDir(tool, base string) (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(base))
	return filepath.Join(dir, "outpost", tool, hex.EncodeToString(sum[:6])), nil
}

// buildLaunchPlan is the pure part of launch: the tool's arguments and environment for a controller base
// URL. The token itself is not in the plan; it goes in OUTPOST_LAUNCH_TOKEN.
func buildLaunchPlan(tool, base string, local bool, model string, extra []string) (launchPlan, error) {
	p := launchPlan{Env: map[string]string{}}
	if model == "" {
		model = "auto"
	}
	switch tool {
	case "claude":
		if local {
			p.Env["ANTHROPIC_BASE_URL"] = base + "/anthropic"
			p.Env["ANTHROPIC_AUTH_TOKEN"] = "${" + launchTokenVar + "}" // filled in by launchEnv
			p.Env["ANTHROPIC_MODEL"] = model
			p.Env["ANTHROPIC_DEFAULT_HAIKU_MODEL"] = model
			p.Env["ANTHROPIC_SMALL_FAST_MODEL"] = model
			p.Unset = []string{"ANTHROPIC_API_KEY"} // would win over the token and send requests to the wrong place
			break
		}
		cfg, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{"outpost": map[string]any{
			"type": "http", "url": base + "/mcp",
			// Claude Code expands ${VAR} in headers, so the token stays out of the command line.
			"headers": map[string]string{"Authorization": "Bearer ${" + launchTokenVar + "}"},
		}}})
		p.Args = []string{"--mcp-config", string(cfg), "--append-system-prompt", launchNote}
	case "codex":
		if local && !codexLocalReady {
			return p, errors.New("Codex talks to models only through OpenAI's Responses API, which this Outpost does not serve yet. " +
				"Without --local, Codex keeps its own models and gets the cluster's tools; opencode and Claude Code can run on a cluster model with --local")
		}
		if local {
			p.Args = []string{
				"-c", "model_provider=" + tomlStr("outpost"),
				"-c", "model_providers.outpost.name=" + tomlStr("Outpost"),
				"-c", "model_providers.outpost.base_url=" + tomlStr(base+"/v1"),
				"-c", "model_providers.outpost.env_key=" + tomlStr(launchTokenVar),
				"-c", "model_providers.outpost.wire_api=" + tomlStr("responses"),
				// A slow node can be silent for minutes while it reads a long prompt; Codex's default is 5 minutes.
				"-c", "model_providers.outpost.stream_idle_timeout_ms=1800000",
				"-c", "model=" + tomlStr(model),
			}
			break
		}
		p.Args = []string{
			"-c", "mcp_servers.outpost.url=" + tomlStr(base+"/mcp"),
			"-c", "mcp_servers.outpost.bearer_token_env_var=" + tomlStr(launchTokenVar),
		}
	case "opencode":
		var cfg map[string]any
		if local {
			cfg = map[string]any{
				"provider": map[string]any{"outpost": map[string]any{
					"npm": "@ai-sdk/openai-compatible", "name": "Outpost",
					"options": map[string]any{"baseURL": base + "/v1", "apiKey": "{env:" + launchTokenVar + "}"},
					"models":  map[string]any{model: map[string]any{"name": model}},
				}},
				"model": "outpost/" + model,
			}
		} else {
			cfg = map[string]any{"mcp": map[string]any{"outpost": map[string]any{
				"type": "remote", "url": base + "/mcp", "enabled": true,
				"headers": map[string]string{"Authorization": "Bearer {env:" + launchTokenVar + "}"},
			}}}
		}
		b, _ := json.Marshal(cfg)
		p.Env["OPENCODE_CONFIG_CONTENT"] = string(b)
	case "hermes":
		if !local {
			return p, errHermesNeedsLocal
		}
		p.Hermes = hermesConfig(base, model)
		// Also as flags: a Hermes too old for the file then stops instead of using another model.
		p.Args = []string{"--provider", "custom:" + hermesProvider, "-m", model}
		// Each would take the run away from the home and the model launch gives it.
		p.Unset = []string{"HERMES_PROFILE", "HERMES_TUI_GATEWAY_URL", "HERMES_INFERENCE_PROVIDER", "HERMES_INFERENCE_MODEL"}
	case "openclaw":
		if !local {
			return p, errOpenclawNeedsLocal
		}
		p.Unset = openclawUnset
		if len(extra) == 0 {
			p.Args = []string{"gateway"} // the web page; launch prints its sign-in link (openclawLink)
			// After an update OpenClaw restarts as a program of its own otherwise, which Ctrl+C no longer reaches.
			p.Env["OPENCLAW_NO_RESPAWN"] = "1"
		}
	default:
		return p, fmt.Errorf("launch works with claude, codex, opencode, hermes or openclaw, not %q", tool)
	}
	p.Args = append(p.Args, extra...)
	return p, nil
}

// tomlStr quotes s as a TOML basic string (JSON's string escapes are valid TOML).
func tomlStr(s string) string { b, _ := json.Marshal(s); return string(b) }

func cliLaunch(args []string, out, errOut io.Writer) int {
	usage := func() int {
		fmt.Fprintln(errOut, "usage: outpost launch claude|codex|opencode|hermes|openclaw [--local] [--model M] [--dry-run] [-- TOOL ARGS...]")
		return 2
	}
	if len(args) == 0 || launchTools[args[0]] == "" {
		if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
			fmt.Fprintf(errOut, "error: launch works with claude, codex, opencode, hermes or openclaw, not %q\n", args[0])
		}
		return usage()
	}
	tool, rest := args[0], args[1:]
	var extra []string
	for i, a := range rest {
		if a == "--" {
			rest, extra = rest[:i], rest[i+1:]
			break
		}
	}
	var cc cliCommon
	fs := flag.NewFlagSet("launch", flag.ContinueOnError)
	local := fs.Bool("local", false, "run the tool on a cluster model instead of its own (Claude Code through the Anthropic-style API)")
	model := fs.String("model", "auto", "with --local: the loaded `model` to use (outpost models), or auto")
	dry := fs.Bool("dry-run", false, "check the token and cluster and print the command and settings, but start nothing")
	pos, ok, code := cliParse("launch", "claude|codex|opencode|hermes|openclaw [--local] [--model M] [--dry-run] [-- TOOL ARGS...]", fs, &cc, rest, 0, -1, out, errOut)
	if !ok {
		return code
	}
	if len(pos) > 0 {
		fmt.Fprintf(errOut, "error: put the tool's own arguments after --, e.g. outpost launch %s -- %s\n", tool, strings.Join(pos, " "))
		return 2
	}
	if tool == "hermes" && !*local {
		fmt.Fprintln(errOut, "error:", errHermesNeedsLocal)
		return 2
	}
	if tool == "openclaw" && !*local {
		fmt.Fprintln(errOut, "error:", errOpenclawNeedsLocal)
		return 2
	}
	tokVars := []string{"OUTPOST_MCP_TOKEN", "OUTPOST_TOKEN"}
	if *local {
		tokVars = []string{"OUTPOST_CHAT_TOKEN", "OUTPOST_TOKEN"}
	}
	token, from := "", tokVars[0]
	for _, v := range tokVars {
		if t := strings.TrimSpace(os.Getenv(v)); t != "" {
			token, from = t, v
			break
		}
	}
	c, code := newCLIClientToken(cc, token, from, out, errOut)
	if c == nil {
		return code
	}
	plan, err := buildLaunchPlan(tool, c.base, *local, *model, extra)
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return 2
	}
	if tool == "hermes" {
		if err := hermesScopeTaken(); err != nil {
			fmt.Fprintln(errOut, "error:", err)
			return cliFailed
		}
	}
	// Check the token and the cluster before starting the tool, so a mistake shows here and not as a
	// confusing error inside it.
	localCtx := 0
	if *local {
		ctx, code := c.launchCheckLocal(tool, *model, errOut)
		if code != 0 {
			return code
		}
		localCtx = ctx
		if tool == "codex" && ctx > 0 { // so Codex compacts before the local model's context is full
			plan.Args = append([]string{"-c", fmt.Sprintf("model_context_window=%d", ctx)}, plan.Args...)
		}
	} else if code := c.launchCheckMCP(errOut); code != 0 {
		return code
	}
	if from == "OUTPOST_TOKEN" {
		if _, code, err := c.do("GET", "/api/state", nil, ""); err == nil && code == 200 {
			want := "MCP only"
			if *local {
				want = "Chat only"
			}
			fmt.Fprintf(errOut, "note: OUTPOST_TOKEN has full access, and %s can use all of it. A narrower token is safer: make a %q token in Settings → Security and tokens and put it in %s.\n", tool, want, tokVars[0])
		}
	}
	pemPath, err := c.launchCert()
	if err != nil {
		fmt.Fprintln(errOut, "warning: could not save the controller's certificate for the tool:", err)
	} else if pemPath != "" && plan.Hermes == nil {
		launchTrust(tool, pemPath, &plan, errOut)
	}
	var hermesFile []byte
	var claw openclawRun
	if plan.Hermes != nil {
		hermesComplete(plan.Hermes, pemPath, localCtx)
		home, dir, body, err := hermesWrite(c.base, plan.Hermes)
		if err != nil {
			fmt.Fprintln(errOut, "error: could not write the settings for Hermes:", explainErr(err))
			return cliFailed
		}
		plan.Env["HERMES_HOME"], plan.Env["HERMES_MANAGED_DIR"], hermesFile = home, dir, body
	}
	if tool == "openclaw" {
		claw, err = openclawPrepare(c.base, *model, localCtx)
		if err == nil && !*dry {
			err = claw.save()
		}
		if err != nil {
			fmt.Fprintln(errOut, "error: could not write the settings for OpenClaw:", explainErr(err))
			return cliFailed
		}
		plan.Env["OPENCLAW_STATE_DIR"], plan.Env["OPENCLAW_CONFIG_PATH"] = claw.State, claw.File
	}
	if *dry {
		printLaunch(out, tool, plan)
		if tool == "openclaw" { // only launch's own part: the person may keep keys of other services there
			own, _ := json.MarshalIndent(openclawSettings(map[string]any{}, c.base, *model, "", localCtx), "", "  ")
			fmt.Fprintf(out, "settings that launch writes into %s:\n%s\n", claw.File, own)
		}
		if hermesFile != nil {
			fmt.Fprintf(out, "settings file %s:\n%s\n", filepath.Join(plan.Env["HERMES_MANAGED_DIR"], "config.yaml"), hermesFile)
		}
		return cliOK
	}
	bin, err := exec.LookPath(tool)
	if err != nil {
		fmt.Fprintf(errOut, "error: %s is not installed or not on PATH. Install %s first.\n", tool, launchTools[tool])
		return cliFailed
	}
	cmd := exec.Command(bin, plan.Args...)
	cmd.Env = launchEnv(os.Environ(), plan, token)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, os.Stdout, os.Stderr
	// Ctrl+C belongs to the tool (it reaches it directly from the terminal); launch only waits for it.
	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt)
	defer signal.Stop(sig)
	err = cmd.Start()
	if err == nil {
		if tool == "openclaw" && len(extra) == 0 {
			defer openclawGateway(cmd, claw.Body, errOut)()
		}
		err = cmd.Wait()
	}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			return ee.ExitCode()
		}
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliFailed
	}
	return cliOK
}

// launchEnv is the tool's environment: this one, minus plan.Unset, plus plan.Env, with the token in
// OUTPOST_LAUNCH_TOKEN and wherever plan.Env names ${OUTPOST_LAUNCH_TOKEN} as a whole value.
func launchEnv(base []string, p launchPlan, token string) []string {
	// The other Outpost tokens stay out of the tool's reach: it gets only the one launch chose.
	drop := map[string]bool{launchTokenVar: true, "OUTPOST_TOKEN": true, "OUTPOST_MCP_TOKEN": true, "OUTPOST_CHAT_TOKEN": true}
	for _, k := range p.Unset {
		drop[k] = true
	}
	for k := range p.Env {
		drop[k] = true
	}
	var env []string
	for _, kv := range base {
		k, _, _ := strings.Cut(kv, "=")
		if runtime.GOOS == "windows" {
			k = strings.ToUpper(k)
		}
		if drop[k] {
			continue
		}
		env = append(env, kv)
	}
	keys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		v := p.Env[k]
		if v == "${"+launchTokenVar+"}" {
			v = token
		}
		env = append(env, k+"="+v)
	}
	return append(env, launchTokenVar+"="+token)
}

func printLaunch(out io.Writer, tool string, p launchPlan) {
	keys := make([]string, 0, len(p.Env))
	for k := range p.Env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	fmt.Fprintln(out, "environment:")
	for _, k := range keys {
		v := p.Env[k]
		if v == "${"+launchTokenVar+"}" {
			v = "(the token)"
		}
		fmt.Fprintf(out, "  %s=%s\n", k, v)
	}
	fmt.Fprintf(out, "  %s=(the token)\n", launchTokenVar)
	for _, k := range p.Unset {
		fmt.Fprintf(out, "  unset %s\n", k)
	}
	q := []string{tool}
	for _, a := range p.Args {
		q = append(q, shellQuote(a))
	}
	fmt.Fprintln(out, "command:")
	fmt.Fprintln(out, "  "+strings.Join(q, " "))
}

// launchCheckMCP checks that the token reaches the MCP server and says when no model is loaded.
func (c *cliClient) launchCheckMCP(errOut io.Writer) int {
	body := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"list_models","arguments":{}}}`
	b, code, err := c.do("POST", "/mcp", strings.NewReader(body), "application/json")
	if err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		return cliConnError
	}
	switch code {
	case 200:
	case 401:
		fmt.Fprintln(errOut, "error: the controller refused the token for its MCP server: it needs a token with \"MCP only\" or Full access (Settings → Security and tokens), in OUTPOST_MCP_TOKEN")
		return cliConnError
	case 403:
		fmt.Fprintln(errOut, "error: the controller refused this token's account for its MCP server: the account is switched off, or the controller is older than this program and lets only admins use it.")
		return cliConnError
	default:
		fmt.Fprintln(errOut, "error:", apiError(code, b))
		return cliConnError
	}
	var r struct {
		Result struct {
			Structured struct {
				Models []mcpModel `json:"models"`
			} `json:"structuredContent"`
		} `json:"result"`
	}
	if json.Unmarshal(b, &r) == nil && len(r.Result.Structured.Models) == 0 {
		fmt.Fprintln(errOut, "warning: no model is loaded on the cluster, so the hand-off tools have nothing to run on until one is (outpost models load MODEL)")
	}
	return 0
}

// launchCheckLocal checks the token against /v1/models and warns about a missing model or a small context.
// It returns the model's context size, 0 when unknown.
func (c *cliClient) launchCheckLocal(tool, model string, errOut io.Writer) (int, int) {
	var r struct {
		Data []struct {
			ID  string `json:"id"`
			Ctx int    `json:"context_length"`
			// Loaded is false for a library model the first request loads; older controllers list only loaded ones and leave it out.
			Loaded *bool `json:"loaded"`
		} `json:"data"`
	}
	if _, err := c.getJSON("/v1/models", &r); err != nil {
		fmt.Fprintln(errOut, "error:", explainErr(err))
		fmt.Fprintln(errOut, "--local needs a token with \"Chat only\" or Full access (Settings → Security and tokens), in OUTPOST_CHAT_TOKEN")
		return 0, cliConnError
	}
	if model == "" {
		model = "auto"
	}
	found, ctx, loaded, onDemand := false, 0, 0, false
	for _, d := range r.Data {
		if d.Ctx > 0 && d.ID != "auto" && (d.Loaded == nil || *d.Loaded) {
			loaded++
		}
		if d.ID == model {
			found, ctx, onDemand = true, d.Ctx, d.ID != "auto" && d.Loaded != nil && !*d.Loaded
		}
	}
	if tool == "hermes" && ctx > 0 && ctx < hermesMinCtx {
		what := fmt.Sprintf("%q is loaded with a %d token context", model, ctx)
		switch {
		case onDemand:
			what = fmt.Sprintf("%q is not loaded, and a request would load it with a %d token context", model, ctx)
		case loaded == 0:
			what = fmt.Sprintf("no model is loaded, and a request would load one with a %d token context", ctx)
		case model == "auto":
			what = fmt.Sprintf("with auto the answer may come from a model with a %d token context", ctx)
		}
		fmt.Fprintf(errOut, "error: %s, and Hermes needs at least %d. Load a model with more (outpost models load MODEL --ctx 65536)%s, then run this again.\n",
			what, hermesMinCtx, map[bool]string{true: " or name one with --model", false: ""}[model == "auto" && loaded > 1])
		return ctx, cliFailed
	}
	if tool == "openclaw" && ctx > 0 && ctx < openclawMinCtx {
		fmt.Fprintf(errOut, "error: %q answers with a %d token context, and OpenClaw's instructions and tools alone take about 10,000. Load a model with more (outpost models load MODEL --ctx 65536), then run this again.\n", model, ctx)
		return ctx, cliFailed
	}
	switch {
	case onDemand:
		fmt.Fprintf(errOut, "warning: %q is not loaded yet: %s's first request loads it, which can take minutes, with its default context. To choose the context, load it first: outpost models load MODEL --ctx 65536\n", model, tool)
	case loaded == 0:
		fmt.Fprintf(errOut, "warning: no model is loaded on the cluster; %s's first request waits for one or fails. Load one first: outpost models load MODEL --ctx 65536\n", tool)
	case !found:
		fmt.Fprintf(errOut, "warning: %q is not loaded on any node now (outpost models lists the library; outpost status shows what is loaded)\n", model)
	case tool == "openclaw" && ctx > 0 && ctx < openclawWantCtx:
		fmt.Fprintf(errOut, "warning: %q answers with a %d token context; OpenClaw works best with %d or more: outpost models load MODEL --ctx 65536\n", model, ctx, openclawWantCtx)
	case ctx > 0 && ctx < launchMinCtx:
		fmt.Fprintf(errOut, "warning: the model is loaded with a %d token context; %s's own prompt and tools take about 20K tokens, so use %d or more: outpost models load MODEL --ctx 65536\n", ctx, tool, launchMinCtx)
	}
	return ctx, 0
}

// launchCert writes the controller's pinned certificate to the config folder and
// returns its path; "" when the certificate is not pinned (a certificate the system already trusts).
func (c *cliClient) launchCert() (string, error) {
	tr, _ := c.http.Transport.(*http.Transport)
	if tr == nil || !c.pinned {
		return "", nil
	}
	u, err := url.Parse(c.base)
	if err != nil || u.Scheme != "https" {
		return "", err
	}
	host := u.Host
	if u.Port() == "" {
		host += ":443"
	}
	conn, err := tls.DialWithDialer(&net.Dialer{Timeout: 10 * time.Second}, "tcp", host, tr.TLSClientConfig.Clone()) // the pin check runs here
	if err != nil {
		return "", err
	}
	defer conn.Close()
	// Only the certificate the controller serves now, and the root that signed it if the controller sent it
	// (launchRoots): the tool trusts this file for everything, so an older certificate sent along after a swap
	// must not become one of its roots.
	certs := conn.ConnectionState().PeerCertificates
	if len(certs) == 0 {
		return "", errors.New("the server showed no certificate: check that the address is an Outpost controller")
	}
	trust, issuer := launchRoots(certs)
	if issuer != "" && c.errOut != nil {
		fmt.Fprintf(c.errOut, "note: the controller's certificate was issued by %q, and the controller does not send that authority's certificate. A tool that checks certificates the usual way needs it: put the authority's certificate after the controller's own in Settings → Security and tokens → HTTPS certificate, or add it to the tool yourself\n", issuer)
	}
	var buf bytes.Buffer
	for _, x := range trust {
		pem.Encode(&buf, &pem.Block{Type: "CERTIFICATE", Bytes: x.Raw})
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	dir = filepath.Join(dir, "outpost", "certs")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	name := strings.NewReplacer(":", "_", "[", "", "]", "").Replace(host) + ".pem"
	p := filepath.Join(dir, name)
	return p, os.WriteFile(p, buf.Bytes(), 0o644)
}

// launchRoots is what a tool is told to trust for a controller whose certificate (certs[0]) passed the pin
// check. A certificate that signed itself is its own root. One issued by an authority, such as the
// controller's own (controller_ca.go), is believed by Node and most other tools only when they hold the
// authority's certificate, so the root that the controller sent along comes first; issuer is set when it
// sent none. Certificates sent for a handoff after a swap never become a root: only what signed the pinned
// certificate, step by step, is taken.
func launchRoots(certs []*x509.Certificate) (trust []*x509.Certificate, issuer string) {
	leaf := certs[0]
	if bytes.Equal(leaf.RawIssuer, leaf.RawSubject) {
		return []*x509.Certificate{leaf}, ""
	}
	cur := leaf
	for step := 0; step < 8; step++ {
		var next *x509.Certificate
		for _, c := range certs[1:] {
			if c.IsCA && bytes.Equal(c.RawSubject, cur.RawIssuer) && cur.CheckSignatureFrom(c) == nil {
				next = c
				break
			}
		}
		if next == nil {
			break
		}
		cur = next
		if bytes.Equal(cur.RawIssuer, cur.RawSubject) {
			return []*x509.Certificate{cur, leaf}, ""
		}
	}
	// No root came along. One from a public authority needs none: the tool has those already.
	inter := x509.NewCertPool()
	for _, c := range certs[1:] {
		inter.AddCert(c)
	}
	if _, err := leaf.Verify(x509.VerifyOptions{Intermediates: inter, KeyUsages: []x509.ExtKeyUsage{x509.ExtKeyUsageAny}}); err == nil {
		return []*x509.Certificate{leaf}, ""
	}
	return []*x509.Certificate{leaf}, leaf.Issuer.CommonName
}

// systemCABundles are where Linux and macOS keep the trusted roots as one PEM file.
var systemCABundles = []string{"/etc/ssl/certs/ca-certificates.crt", "/etc/pki/tls/certs/ca-bundle.crt", "/etc/ssl/ca-bundle.pem", "/etc/ssl/cert.pem"}

// launchTrust tells the tool to trust the controller's certificate. Node-based tools (Claude Code, opencode)
// add NODE_EXTRA_CA_CERTS to their roots. Codex replaces its roots with the bundle it is given, so it gets the
// system's roots plus the controller's, or nothing when no system bundle is found (Windows).
func launchTrust(tool, pemPath string, p *launchPlan, errOut io.Writer) {
	if tool != "codex" {
		if os.Getenv("NODE_EXTRA_CA_CERTS") == "" {
			p.Env["NODE_EXTRA_CA_CERTS"] = pemPath
		} else {
			fmt.Fprintf(errOut, "note: NODE_EXTRA_CA_CERTS is already set, so %s trusts only what it names; add %s to it if the controller's certificate is refused\n", tool, pemPath)
		}
		return
	}
	if os.Getenv("CODEX_CA_CERTIFICATE") != "" || os.Getenv("SSL_CERT_FILE") != "" {
		fmt.Fprintf(errOut, "note: CODEX_CA_CERTIFICATE or SSL_CERT_FILE is already set; add %s to that bundle if the controller's certificate is refused\n", pemPath)
		return
	}
	own, err := os.ReadFile(pemPath)
	if err != nil {
		return
	}
	for _, sys := range systemCABundles {
		roots, err := os.ReadFile(sys)
		if err != nil || len(roots) == 0 {
			continue
		}
		combined := strings.TrimSuffix(pemPath, ".pem") + "-with-system.pem"
		if os.WriteFile(combined, append(append(roots, '\n'), own...), 0o644) == nil {
			p.Env["CODEX_CA_CERTIFICATE"] = combined
			return
		}
	}
	fmt.Fprintf(errOut, "note: no system certificate bundle found; if Codex refuses the controller's certificate, install %s as a trusted certificate or give the controller one from a known authority\n", pemPath)
}
