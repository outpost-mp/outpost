package main

// `outpost launch openclaw --local`. OpenClaw is a personal assistant that runs commands and, when set up for
// it, answers in messaging apps. It has no option that takes a whole provider from the command line, and one
// state folder belongs to one running copy (its gateway), so launch gives it a folder of its own in Outpost's
// config folder and never touches ~/.openclaw. There it owns a few settings (the cluster as model provider,
// which model answers) and writes them again at every launch; everything else in that settings file is the
// person's, also what they change in OpenClaw's own web page. A new file starts with commands asking first:
// OpenClaw's own default runs any command without asking, which is a lot to give a small local model.
//
// Without arguments launch runs OpenClaw's gateway in the foreground and prints a sign-in link for its web page.
// The terminal chat (`-- chat`) is not the default: it cannot show the question before a command, so with
// asking on every command fails there.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"reflect"
	"strconv"
	"syscall"
	"time"

	"outpost/internal/platform"
	"outpost/internal/store"
)

const (
	// openclawWantCtx is the context OpenClaw's and Ollama's guides ask of a local model.
	openclawWantCtx = 64000
	// openclawMinCtx is where OpenClaw's own setup stops offering a model: its instructions and tools alone
	// are about 10,000 tokens.
	openclawMinCtx = 16384
	// openclawPort keeps the gateway of this copy apart from the person's own (18789; OpenClaw asks for 120 between two).
	openclawPort = 19089

	openclawProvider = "outpost-launch"
	// openclawStartWait: the first start also sets up its database (9 seconds on a test machine).
	openclawStartWait = 3 * time.Minute
)

var errOpenclawNeedsLocal = errors.New("OpenClaw runs on a cluster model only: outpost launch openclaw --local. " +
	"To give your own OpenClaw the cluster's tools instead, add the MCP server to it: " +
	"https://github.com/outpost-mp/outpost/blob/main/docs/integrations.md#openclaw")

// openclawUnset would each take the run away from the folder and the settings launch gives it.
var openclawUnset = []string{"OPENCLAW_PROFILE", "OPENCLAW_HOME", "OPENCLAW_AGENT_DIR", "OPENCLAW_WORKSPACE_DIR",
	"OPENCLAW_GATEWAY_URL", "OPENCLAW_GATEWAY_PORT", "OPENCLAW_GATEWAY_TOKEN", "OPENCLAW_GATEWAY_PASSWORD",
	"OPENCLAW_CONTAINER", "OPENCLAW_LOAD_SHELL_ENV"}

// openclawModel is the provider entry for the cluster. The token is a reference to the environment, not
// "${OUTPOST_LAUNCH_TOKEN}": OpenClaw fills such text in and saves the result in its state folder
// (agents/main/agent/models.json), where it would stay, and win over a newer token.
func openclawModel(base, model string, ctx int) map[string]any {
	if ctx <= 0 {
		ctx = launchMinCtx // unknown until a model is loaded; OpenClaw would assume 200,000
	}
	return map[string]any{
		"baseUrl": base + "/v1", "apiKey": map[string]any{"source": "env", "provider": "default", "id": launchTokenVar}, "api": "openai-completions",
		"timeoutSeconds": int(apiAnswerTimeout.Seconds()), // a slow node may read the first prompt for minutes
		"models": []any{map[string]any{
			"id": model, "name": "Outpost " + model, "input": []string{"text"},
			"cost":          map[string]int{"input": 0, "output": 0, "cacheRead": 0, "cacheWrite": 0},
			"contextWindow": ctx, "maxTokens": min(8192, ctx/4),
			// Lets /think in OpenClaw switch a model's thinking off and on; ignored for models that do not think.
			"reasoning": true, "compat": map[string]any{"thinkingFormat": "qwen-chat-template"},
		}},
	}
}

// openclawSettings puts launch's settings into cfg, the settings file as it is (nil for a new one).
func openclawSettings(cfg map[string]any, base, model, workspace string, ctx int) map[string]any {
	if cfg == nil {
		cfg = map[string]any{}
		jsonObj(cfg, "agents", "defaults")["workspace"] = workspace
		jsonObj(cfg, "tools", "exec")["mode"] = "ask"
	}
	if gw := jsonObj(cfg, "gateway"); gw["port"] == nil {
		gw["port"] = openclawPort
	}
	jsonObj(cfg, "gateway")["mode"] = "local"
	jsonObj(cfg, "models", "providers")[openclawProvider] = openclawModel(base, model, ctx)
	jsonObj(cfg, "agents", "defaults", "model")["primary"] = openclawProvider + "/" + model
	return cfg
}

// jsonObj returns the object at path in m, making (or replacing what is not an object) on the way.
func jsonObj(m map[string]any, path ...string) map[string]any {
	for _, k := range path {
		next, ok := m[k].(map[string]any)
		if !ok {
			next = map[string]any{}
			m[k] = next
		}
		m = next
	}
	return m
}

// openclawRun is what launch found out about one run.
type openclawRun struct {
	State, File, workspace string // per controller, and the same from run to run
	Body                   []byte // the settings file as it should be
	old                    []byte // and as it is
}

// openclawPrepare works out the settings file and writes nothing.
func openclawPrepare(base, model string, ctx int) (r openclawRun, err error) {
	dir, err := launchToolDir("openclaw", base)
	if err != nil {
		return r, err
	}
	r = openclawRun{State: filepath.Join(dir, "state"), File: filepath.Join(dir, "openclaw.json"), workspace: filepath.Join(dir, "workspace")}
	var cfg map[string]any
	r.old, err = os.ReadFile(r.File)
	switch {
	case errors.Is(err, os.ErrNotExist):
	case err != nil:
		return r, err
	default:
		if err := json.Unmarshal(r.old, &cfg); err != nil || cfg == nil {
			return r, fmt.Errorf("%s is not plain JSON (OpenClaw also reads comments, launch does not): fix it, or move it away to start fresh", r.File)
		}
	}
	r.Body, err = json.MarshalIndent(openclawSettings(cfg, base, model, r.workspace, ctx), "", "  ")
	r.Body = append(r.Body, '\n')
	return r, err
}

// save makes the folders and the settings file. A file that already says the same is left alone, because a
// running gateway writes it too (launch also runs small commands beside it, such as `-- dashboard`).
func (r openclawRun) save() error {
	for _, d := range []string{r.State, r.workspace} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			return err
		}
	}
	var a, b any
	if json.Unmarshal(r.old, &a) == nil && json.Unmarshal(r.Body, &b) == nil && reflect.DeepEqual(a, b) {
		return nil
	}
	return store.WriteFileAtomic(r.File, r.Body, 0o600)
}

// openclawGateway goes with a gateway that was just started as cmd: it prints the sign-in link of the web page
// once that answers, and hands on a request to stop, which would otherwise end only launch and leave the
// gateway running. The returned function ends both.
func openclawGateway(cmd *exec.Cmd, settings []byte, errOut io.Writer) func() {
	ctx, cancel := context.WithCancel(context.Background())
	term := make(chan os.Signal, 1)
	signal.Notify(term, syscall.SIGTERM)
	go func() {
		for {
			select {
			case <-ctx.Done():
				return
			case <-term:
				cmd.Process.Signal(platform.OSInterrupt())
			}
		}
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		link, err := openclawLink(ctx, cmd, openclawPortOf(settings))
		switch {
		case ctx.Err() != nil:
		case err != nil:
			fmt.Fprintf(errOut, "\nnote: no sign-in link for OpenClaw's web page (%s). In a second terminal: outpost launch openclaw --local -- dashboard\n\n", explainErr(err))
		default:
			fmt.Fprintf(errOut, "\nOpenClaw is ready. Open this link on this computer (it works once, for 10 minutes; do not share it):\n\n  %s\n\nCtrl+C stops OpenClaw.\n\n", link)
		}
	}()
	return func() { signal.Stop(term); cancel(); <-done }
}

// openclawLink waits for the gateway and asks OpenClaw for a sign-in link, which only the owner of its folder can get.
func openclawLink(ctx context.Context, gateway *exec.Cmd, port int) (string, error) {
	addr := net.JoinHostPort("127.0.0.1", strconv.Itoa(port))
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	err := errors.New("its gateway did not answer at " + addr)
	for end, tries := time.Now().Add(openclawStartWait), 0; time.Now().Before(end) && tries < 6; {
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-tick.C:
		}
		conn, dialErr := net.DialTimeout("tcp", addr, time.Second)
		if dialErr != nil {
			continue
		}
		conn.Close()
		tries++
		one, cancel := context.WithTimeout(ctx, time.Minute)
		ask := exec.CommandContext(one, gateway.Path, "dashboard", "--json", "--browser-only")
		ask.Env, ask.WaitDelay = gateway.Env, 5*time.Second
		b, runErr := ask.Output()
		cancel()
		var r struct {
			URL string `json:"browserUrl"`
		}
		if i := bytes.IndexByte(b, '{'); i >= 0 {
			json.Unmarshal(b[i:], &r)
		}
		if r.URL != "" {
			return r.URL, nil
		}
		if err = runErr; err == nil {
			err = errors.New("openclaw dashboard gave none")
		}
	}
	return "", err
}

// openclawPortOf is the gateway's port in the settings file, which the person may have changed.
func openclawPortOf(settings []byte) int {
	var cfg struct {
		Gateway struct {
			Port int `json:"port"`
		} `json:"gateway"`
	}
	if json.Unmarshal(settings, &cfg); cfg.Gateway.Port > 0 {
		return cfg.Gateway.Port
	}
	return 18789 // OpenClaw's own default
}
