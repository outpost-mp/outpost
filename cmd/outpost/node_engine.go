package main

// Attached server: a model server the machine's owner runs themselves (vLLM, Strata, or anything
// else with an OpenAI-compatible API), used by this node instead of its own llama-server. See
// docs/plans/optional-engines.md, stage 1.
//
// It is set up on the node, never from the controller: `outpost engine attach` writes engine.json
// in the node's data folder and the running node picks it up. So the controller can never make a
// node call an address of its choosing, and the server's key never leaves the machine.
//
// The node still shows one model at a time: while a server is attached, its model is the node's.
// Attaching unloads the node's own llama.cpp model and the node refuses new llama.cpp loads until
// `outpost engine detach`: the two would fight over the same GPU.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"outpost/internal/netguard"
)

// engineProbeEvery is how often the node re-reads engine.json and asks the attached server which
// models it serves.
var engineProbeEvery = 30 * time.Second

// engineBusyGrace is how long after attaching the node's own model may go on finishing answers
// before it is unloaded regardless.
const engineBusyGrace = 10 * time.Minute

const engineAttachedMsg = "this node is attached to a model server its owner runs; run `outpost engine detach` on it to load models here"

// engineConfig is engine.json in the node's data folder.
type engineConfig struct {
	URL         string `json:"url"`                    // base address, without /v1
	KeyFile     string `json:"key_file,omitempty"`     // file holding the server's API key; read at each request, never sent to the controller
	Label       string `json:"label,omitempty"`        // what the web UI calls the server, e.g. "vLLM"
	Model       string `json:"model,omitempty"`        // which of the server's models this node offers ("" = the first it lists)
	AllowRemote bool   `json:"allow_remote,omitempty"` // the address may be another machine
}

func engineConfigPath(dataDir string) string { return filepath.Join(dataDir, "engine.json") }

// loadEngineConfig reads engine.json. No file is (nil, nil): nothing attached.
func loadEngineConfig(dataDir string) (*engineConfig, error) {
	b, err := os.ReadFile(engineConfigPath(dataDir))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var c engineConfig
	if err := json.Unmarshal(b, &c); err != nil {
		return nil, fmt.Errorf("engine.json: %w", err)
	}
	if err := c.normalize(); err != nil {
		return nil, fmt.Errorf("engine.json: %w", err)
	}
	return &c, nil
}

// normalize checks the settings and tidies the address. The address must be this machine
// (127.0.0.1, ::1 or localhost) unless AllowRemote is set.
func (c *engineConfig) normalize() error {
	u, err := url.Parse(strings.TrimSpace(c.URL))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return fmt.Errorf("the address must look like http://127.0.0.1:8000")
	}
	if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("the address must not carry a user name, a query or a fragment")
	}
	if !c.AllowRemote && !loopbackHost(u.Hostname()) {
		return fmt.Errorf("%s is not this machine; only 127.0.0.1, ::1 and localhost are accepted unless --allow-remote is given", u.Hostname())
	}
	u.Path = strings.TrimSuffix(strings.TrimRight(u.Path, "/"), "/v1")
	c.URL = strings.TrimRight(u.String(), "/")
	c.Label = strings.TrimSpace(c.Label)
	if c.Label == "" {
		c.Label = "attached server"
	}
	if len(c.Label) > 40 || strings.ContainsAny(c.Label, "<>\"'&\n\r\t") {
		return fmt.Errorf("the label must be at most 40 plain characters")
	}
	c.Model = strings.TrimSpace(c.Model)
	return nil
}

func loopbackHost(h string) bool {
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// extEngine is the node's view of the attached server. A nil *extEngine means none can be
// attached (tests that build a bare Node); every method is safe on nil.
type extEngine struct {
	attachMu sync.Mutex // one attach or detach from the controller at a time
	n        *Node
	mu       sync.Mutex
	cfg      *engineConfig // nil = nothing attached
	stamp    string        // size and time of engine.json when cfg was read
	since    time.Time     // when cfg was read
	model    string        // the model this node offers from the server ("" until the server answered)
	ready    bool
	busy     int
	lastErr  string
}

func newExtEngine(n *Node) *extEngine {
	e := &extEngine{n: n}
	e.reload()
	return e
}

// engineHTTP talks to the attached server: no proxy from the environment (the server is normally on
// this machine) and no redirects (a local address must not hand the request, and its key, elsewhere).
func engineHTTP(timeout time.Duration) *http.Client {
	return &http.Client{Timeout: timeout, Transport: engineTransport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

// In local-only mode netguard refuses an --allow-remote address outside the local network.
var engineTransport = &http.Transport{Proxy: nil, MaxIdleConns: 4, IdleConnTimeout: 90 * time.Second,
	ResponseHeaderTimeout: 30 * time.Minute, DialContext: netguard.DialContext((&net.Dialer{Timeout: 10 * time.Second}).DialContext)}

// reload re-reads engine.json when it changed. It returns true when what is attached changed.
func (e *extEngine) reload() bool {
	if e == nil {
		return false
	}
	stamp := ""
	if st, err := os.Stat(engineConfigPath(e.n.dataDir)); err == nil {
		stamp = fmt.Sprintf("%d %d", st.Size(), st.ModTime().UnixNano())
	}
	e.mu.Lock()
	same := stamp == e.stamp
	e.mu.Unlock()
	if same {
		return false
	}
	cfg, err := loadEngineConfig(e.n.dataDir)
	e.mu.Lock()
	defer e.mu.Unlock()
	e.stamp, e.since = stamp, time.Now()
	e.cfg, e.model, e.ready, e.lastErr = cfg, "", false, ""
	switch {
	case err != nil:
		e.lastErr = explainErr(err)
		log.Printf("the attached model server is not used: %v", explainErr(err))
	case cfg != nil:
		log.Printf("attached server: using %s at %s", cfg.Label, cfg.URL)
	default:
		log.Printf("attached server: none")
	}
	return true
}

func (e *extEngine) attached() bool {
	if e == nil {
		return false
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.cfg != nil
}

// sinceAttach is how long ago the current engine.json was read.
func (e *extEngine) sinceAttach() time.Duration {
	e.mu.Lock()
	defer e.mu.Unlock()
	return time.Since(e.since)
}

// key reads the server's API key from its file. No key file is no key.
func (c *engineConfig) key() (string, error) {
	if c.KeyFile == "" {
		return "", nil
	}
	f, err := os.Open(c.KeyFile)
	if err != nil {
		return "", fmt.Errorf("the key file cannot be read: %w", err)
	}
	defer f.Close()
	b, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return "", fmt.Errorf("the key file cannot be read: %w", err)
	}
	return strings.TrimSpace(string(b)), nil
}

// engineModels asks the server which models it serves (GET /v1/models).
func engineModels(ctx context.Context, cfg *engineConfig) ([]string, error) {
	key, err := cfg.key()
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequestWithContext(ctx, "GET", cfg.URL+"/v1/models", nil)
	if err != nil {
		return nil, err
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	resp, err := engineHTTP(10 * time.Second).Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s does not answer at %s: %v", cfg.Label, cfg.URL, err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	switch {
	case resp.StatusCode == 401 || resp.StatusCode == 403:
		return nil, fmt.Errorf("%s refused the key (%s)", cfg.Label, resp.Status)
	case resp.StatusCode != 200:
		return nil, fmt.Errorf("%s answered /v1/models with %s", cfg.Label, httpSays(resp.StatusCode))
	}
	var list struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	if json.Unmarshal(b, &list) != nil {
		return nil, fmt.Errorf("%s gave an answer to /v1/models that is not a model list", cfg.Label)
	}
	var out []string
	for _, m := range list.Data {
		if id := strings.TrimSpace(m.ID); validEngineModel(id) {
			out = append(out, id)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%s serves no model yet", cfg.Label)
	}
	return out, nil
}

// validEngineModel keeps odd names from a server out of the controller: printable, no spaces
// or markup, at most 200 bytes. Repo-style names with a slash ("org/model") are fine.
func validEngineModel(id string) bool {
	if id == "" || len(id) > 200 {
		return false
	}
	for _, r := range id {
		if r <= ' ' || r == 0x7f || strings.ContainsRune("<>\"'&\\", r) {
			return false
		}
	}
	return true
}

// pickEngineModel is the model the node offers: the one named in the settings, else the first.
func pickEngineModel(cfg *engineConfig, models []string) (string, error) {
	if cfg.Model == "" {
		return models[0], nil
	}
	if slices.Contains(models, cfg.Model) {
		return cfg.Model, nil
	}
	return "", fmt.Errorf("%s does not serve %s; it serves %s", cfg.Label, cfg.Model, strings.Join(models, ", "))
}

// probe asks the server once and records the result. It returns true when the node's state changed.
func (e *extEngine) probe(ctx context.Context) bool {
	if e == nil {
		return false
	}
	changed := e.reload()
	e.mu.Lock()
	cfg := e.cfg
	e.mu.Unlock()
	if cfg == nil {
		return changed
	}
	model, ready, msg := "", false, ""
	models, err := engineModels(ctx, cfg)
	if err == nil {
		model, err = pickEngineModel(cfg, models)
	}
	if err != nil {
		msg = err.Error()
	} else {
		ready = true
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cfg != cfg {
		return true // re-attached while the server was asked; the next probe reports
	}
	if !ready {
		model = e.model // keep showing the model while the server is away
	}
	if model != e.model || ready != e.ready || msg != e.lastErr {
		if msg != "" && msg != e.lastErr {
			log.Printf("attached server: %s", msg)
		} else if ready && !e.ready {
			log.Printf("attached server: %s serves %s", cfg.Label, model)
		}
		e.model, e.ready, e.lastErr = model, ready, msg
		changed = true
	}
	return changed
}

func (e *extEngine) loop(ctx context.Context) {
	if e == nil {
		return
	}
	t := time.NewTicker(engineProbeEvery)
	defer t.Stop()
	for {
		pctx, cancel := context.WithTimeout(ctx, 15*time.Second)
		before := e.info()
		changed := e.probe(pctx)
		cancel()
		if !sameAttach(before, e.info()) { // attached or detached with the command on this machine: only a hello says so
			e.n.resendHello()
		}
		if e.n.releaseLlamaForEngine() {
			changed = true
		}
		if changed {
			e.n.pushHeartbeat()
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// engineInUse reports whether the attached server, not llama-server, is this node's model right now.
// A llama.cpp model that is still loaded (the half minute after attaching) keeps answering until
// releaseLlamaForEngine has stopped it.
func (n *Node) engineInUse() bool {
	if !n.ext.attached() {
		return false
	}
	return n.llama.look().model == ""
}

// releaseLlamaForEngine unloads the node's own llama.cpp model once a server is attached, and
// forgets it for the next start. It returns true when there was one.
func (n *Node) releaseLlamaForEngine() bool {
	if !n.ext.attached() {
		return false
	}
	m := firstNonEmpty(n.vllm.modelName(), n.llama.look().model)
	if m == "" {
		return false
	}
	if _, err := n.takeGPU(gpuOwn, 0); err != nil {
		return false // an answer is being written: let it finish, and look again at the next pass
	}
	log.Printf("attached server: %s was unloaded, the attached server is this node's model now", m)
	return true
}

// observe fills the heartbeat when the attached server is the node's model.
func (e *extEngine) observe(hb *Heartbeat) {
	if e == nil {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cfg == nil {
		if e.lastErr != "" && hb.LlamaError == "" && hb.LoadedModel == "" {
			hb.LlamaError = e.lastErr // an engine.json that cannot be used
		}
		return
	}
	hb.Engine = e.cfg.Label // set whenever a server is attached: the controller then leaves the node's model alone
	if hb.LoadedModel != "" {
		return // the node's own model is still being unloaded
	}
	hb.LoadedModel, hb.InferenceRdy, hb.InferenceBusy = e.model, e.ready && e.model != "", e.busy
	hb.LlamaError = e.lastErr
	hb.IdleUnloaded, hb.GPUYielding = false, false
}

// chat answers one request on the attached server. It sends only the standard OpenAI fields:
// llama-server's own (cache_prompt, return_progress, id_slot, sampler extras) are left out, so
// there is no reading progress and no chat cache on these models.
func (e *extEngine) chat(ctx context.Context, spec InferenceSpec, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	e.mu.Lock()
	cfg, model, ready, why := e.cfg, e.model, e.ready, e.lastErr
	if cfg == nil || !ready || model == "" {
		e.mu.Unlock()
		if why == "" {
			why = "the attached server is not ready"
		}
		return nil, errf("inference_unavailable", true, "%s", why)
	}
	if spec.Model != "" && spec.Model != model {
		e.mu.Unlock()
		return nil, errf("model_missing", true, "the node serves %s, not %s: load it there, or pick a node that has it", model, spec.Model)
	}
	e.busy++
	e.mu.Unlock()
	defer func() {
		e.mu.Lock()
		e.busy--
		e.mu.Unlock()
	}()
	key, err := cfg.key()
	if err != nil {
		return nil, errf("inference_unavailable", true, "%v", err)
	}
	return engineChat(ctx, cfg, key, model, spec, true, emit, prog, tool)
}

// engineChatBody is the request for an attached server. extras adds the two fields that are
// not in every server (chat_template_kwargs, a JSON schema); a server that refuses them is asked
// again without.
func engineChatBody(model string, spec InferenceSpec, extras bool) map[string]any {
	body := map[string]any{"model": model, "messages": chatPayload(spec.Messages), "stream": true,
		"stream_options": map[string]bool{"include_usage": true}}
	p := spec.Params
	if p.Temperature != nil {
		body["temperature"] = *p.Temperature
	}
	if p.MaxTokens > 0 {
		body["max_tokens"] = p.MaxTokens
	}
	if len(p.Stop) > 0 {
		body["stop"] = p.Stop
	}
	if len(spec.Tools) > 0 {
		body["tools"] = spec.Tools
		if len(p.ToolChoice) > 0 {
			body["tool_choice"] = p.ToolChoice
		}
	}
	if p.TopP != nil {
		body["top_p"] = *p.TopP
	}
	if p.Seed != nil {
		body["seed"] = *p.Seed
	}
	if p.PresencePenalty != nil {
		body["presence_penalty"] = *p.PresencePenalty
	}
	if p.FrequencyPenalty != nil {
		body["frequency_penalty"] = *p.FrequencyPenalty
	}
	if len(p.ResponseFormat) > 0 && len(p.JSONSchema) == 0 {
		body["response_format"] = p.ResponseFormat
	}
	if extras {
		if p.NoThink {
			body["chat_template_kwargs"] = map[string]any{"enable_thinking": false}
		}
		if len(p.JSONSchema) > 0 {
			body["response_format"] = map[string]any{"type": "json_schema", "json_schema": map[string]any{"name": "answer", "schema": p.JSONSchema}}
		}
	}
	return body
}

func engineHasExtras(spec InferenceSpec) bool {
	return spec.Params.NoThink || len(spec.Params.JSONSchema) > 0
}

func engineChat(outer context.Context, cfg *engineConfig, key, model string, spec InferenceSpec, extras bool, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	b, _ := json.Marshal(engineChatBody(model, spec, extras))
	ctx, cancelReq := context.WithCancel(outer)
	defer cancelReq()
	req, err := http.NewRequestWithContext(ctx, "POST", cfg.URL+"/v1/chat/completions", bytes.NewReader(b))
	if err != nil {
		return nil, errf("bad_request", false, "%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	start := time.Now()
	resp, err := engineHTTP(0).Do(req)
	if err != nil {
		if ctx.Err() != nil {
			return nil, nil // cancelled or timed out; the caller sets the status
		}
		log.Printf("%s took no request or gave no answer: %v", cfg.Label, err)
		return nil, errf("inference_unavailable", true, "%s closed the connection without answering, or does not run", cfg.Label)
	}
	defer resp.Body.Close()
	if resp.StatusCode != 200 {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 4096))
		text := strings.TrimSpace(string(msg))
		if (resp.StatusCode == 400 || resp.StatusCode == 422) && extras && engineHasExtras(spec) {
			log.Printf("attached server refused the request (%s); asking again with standard fields only", text)
			resp.Body.Close()
			cancelReq()
			return engineChat(outer, cfg, key, model, spec, false, emit, prog, tool)
		}
		return engineRetrySchema(outer, cfg, key, model, spec, extras, engineRefused(cfg.Label, resp.Status, resp.StatusCode, msg), emit, prog, tool)
	}
	quiet := watchStall(ctx, cancelReq, len(spec.Tools) > 0)
	out, fail := readChatStream(outer, ctx, cancelReq, resp.Body, chatStreamOpts{model: model, thinkBudget: spec.Params.ThinkBudget, maxTokens: spec.Params.MaxTokens, start: start, alive: quiet.alive,
		hung: func() *ErrInfo {
			if quiet.stalled.Load() {
				return stalledErr()
			}
			return nil
		}}, emit, prog, tool)
	if fail != nil {
		cancelReq()
		return engineRetrySchema(outer, cfg, key, model, spec, extras, fail, emit, prog, tool)
	}
	return out, nil
}

// engineBadJSON is how Strata says that the model's answer did not match the asked JSON form. It
// does not hold the model to the form as llama-server and vLLM do: it checks the answer afterwards
// and refuses it, with status 502 and error code structured_output_failed.
const engineBadJSON = "did not return valid JSON"

// engineRefused is refusedErr for an attached server. A busy server (429, its queue timed out) is
// worth another try, and a model's malformed answer says nothing against the node.
func engineRefused(label, status string, code int, body []byte) *ErrInfo {
	switch {
	case code == http.StatusTooManyRequests:
		return errf("inference_unavailable", true, "%s", serverRefusal(label, status, body))
	case bytes.Contains(body, []byte("structured_output_failed")):
		return errf("inference_failed", false, "%s: the model %s (%s)", label, engineBadJSON, serverRefusal(label, status, body))
	}
	return refusedErr(label, status, code, body)
}

// engineRetrySchema asks once more without the JSON schema when the server refused the answer for
// not matching it. The caller's prompt still asks for JSON, and reads the answer leniently.
func engineRetrySchema(outer context.Context, cfg *engineConfig, key, model string, spec InferenceSpec, extras bool, fail *ErrInfo, emit func(reasoning bool, text string), prog func(promptProgress), tool func(ToolDelta)) (*InferenceOutput, *ErrInfo) {
	if !extras || len(spec.Params.JSONSchema) == 0 || !strings.Contains(fail.Message, engineBadJSON) {
		return nil, fail
	}
	log.Printf("%s could not give an answer that matches the JSON schema; asking again without it", cfg.Label)
	spec.Params.JSONSchema = nil
	return engineChat(outer, cfg, key, model, spec, extras, emit, prog, tool)
}

// ---- attach from the web UI (an admin, through the controller) ----

func engineKeyPath(dataDir string) string { return filepath.Join(dataDir, "engine.key") }

// info is what the node tells the controller about the attached server: never the key.
func (e *extEngine) info() *AttachInfo {
	if e == nil {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.cfg == nil {
		return nil
	}
	return &AttachInfo{URL: e.cfg.URL, Label: e.cfg.Label, Model: e.cfg.Model, HasKey: e.cfg.KeyFile != "", Remote: e.cfg.AllowRemote}
}

func sameAttach(a, b *AttachInfo) bool {
	if a == nil || b == nil {
		return a == b
	}
	return *a == *b
}

// attachFromController attaches (or, with an empty address, detaches) a model server at the
// controller's request. The address must be this machine: a server elsewhere is set up on the
// node itself with `outpost engine attach --allow-remote`, so that nobody who only got into an
// admin account can send this node's chats to a machine of their choosing. The server is asked
// for its models before anything is written; when it does not answer, nothing changes.
func (n *Node) attachFromController(ea EngineAttach) {
	const op = "engine.attach"
	err := n.doAttach(ea)
	if err != nil {
		log.Printf("attach from the controller: %v", explainErr(err))
		n.opStatus(op, "", "failed", 0, 0, err.Error())
		return
	}
	pctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	n.ext.probe(pctx)
	cancel()
	n.opStatus(op, "", "done", 0, 0, "") // the answer does not wait for the node's own model to stop, which can take minutes
	n.resendHello()
	n.pushHeartbeat()
	n.releaseLlamaForEngine()
	n.pushHeartbeat()
}

func (n *Node) doAttach(ea EngineAttach) error {
	if n.ext == nil {
		return errors.New("this node cannot attach a server")
	}
	n.ext.attachMu.Lock()
	defer n.ext.attachMu.Unlock()
	old, _ := loadEngineConfig(n.dataDir)
	if old != nil && old.AllowRemote {
		return errors.New("this node's server was set up on the node for another machine (--allow-remote); change or detach it there")
	}
	if strings.TrimSpace(ea.URL) == "" { // detach
		if err := os.Remove(engineConfigPath(n.dataDir)); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		os.Remove(engineKeyPath(n.dataDir))
		return nil
	}
	cfg := engineConfig{URL: ea.URL, Label: ea.Label, Model: ea.Model} // AllowRemote stays false: this machine only
	if err := cfg.normalize(); err != nil {
		return errors.New(strings.Replace(err.Error(), "unless --allow-remote is given", "from the web UI; for a server on another machine run `outpost engine attach --allow-remote` on the node", 1))
	}
	if cfg.Model != "" && !validEngineModel(cfg.Model) {
		return errors.New("that model name cannot be used")
	}
	key := strings.TrimSpace(ea.Key)
	if len(key) > 4000 || strings.ContainsAny(key, "\r\n") {
		return errors.New("the key must be one line")
	}
	keyNew := engineKeyPath(n.dataDir) + ".new"
	defer os.Remove(keyNew)
	if key == "" {
		// No new key: keep the one from an earlier web attach to the same address, so a label can be changed without typing it again.
		// Also a key file named on the node's command line: the file stays where its owner put it.
		if old != nil && old.URL == cfg.URL {
			cfg.KeyFile = old.KeyFile
		}
	} else {
		if err := os.WriteFile(keyNew, []byte(key+"\n"), 0o600); err != nil {
			return err
		}
		cfg.KeyFile = keyNew
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	models, err := engineModels(ctx, &cfg)
	if err != nil {
		return fmt.Errorf("the server at %s did not answer, so nothing was changed: %v", cfg.URL, err)
	}
	if _, err := pickEngineModel(&cfg, models); err != nil {
		return fmt.Errorf("nothing was changed: %v", err)
	}
	if cfg.KeyFile == keyNew {
		if err := os.Rename(keyNew, engineKeyPath(n.dataDir)); err != nil {
			return err
		}
		cfg.KeyFile = engineKeyPath(n.dataDir)
	} else if cfg.KeyFile == "" {
		os.Remove(engineKeyPath(n.dataDir))
	}
	b, _ := json.MarshalIndent(cfg, "", "  ")
	return writeFileAtomic(engineConfigPath(n.dataDir), b, 0o600)
}

// forgetAttached removes the key an admin typed in the web UI when the node leaves its cluster, and
// the attachment that used it. An attachment the machine's owner made with the command, with a key
// file of their own or none, is theirs and stays.
func (n *Node) forgetAttached() {
	key := engineKeyPath(n.dataDir)
	if cfg, err := loadEngineConfig(n.dataDir); err == nil && cfg != nil && cfg.KeyFile == key {
		_ = os.Remove(engineConfigPath(n.dataDir))
	}
	_ = os.Remove(key)
	_ = os.Remove(key + ".new")
}

// ---- the command: outpost engine attach | detach | status ----

func engineUsage() error {
	return errors.New(`usage:
  outpost engine attach --url http://127.0.0.1:8000 [--key-file FILE] [--label NAME] [--model NAME] [--allow-remote]
  outpost engine detach
  outpost engine status
Run it on the node's machine with the rights the node was installed with (sudo on Linux and macOS,
an administrator prompt on Windows). The running node picks the change up within half a minute.`)
}

func runEngineCmd(args []string, out io.Writer) error {
	if len(args) == 0 {
		return engineUsage()
	}
	fsf := flag.NewFlagSet("engine "+args[0], flag.ContinueOnError)
	fsf.SetOutput(io.Discard)
	data := fsf.String("data", defaultDataDir("node"), "node data directory")
	addr := fsf.String("url", "", "address of the server, e.g. http://127.0.0.1:8000")
	keyFile := fsf.String("key-file", "", "file that holds the server's API key")
	label := fsf.String("label", "", "name shown in the web UI, e.g. vLLM")
	model := fsf.String("model", "", "which of the server's models to offer (default: the first it lists)")
	remote := fsf.Bool("allow-remote", false, "accept an address that is not this machine")
	if err := fsf.Parse(args[1:]); err != nil || fsf.NArg() > 0 {
		return engineUsage()
	}
	path := engineConfigPath(*data)
	if _, err := os.Stat(filepath.Join(*data, "node.json")); err != nil {
		return fmt.Errorf("no node is set up in %s (pass --data, or run with the rights the node was installed with)", *data)
	}
	switch args[0] {
	case "attach":
		cfg := &engineConfig{URL: *addr, KeyFile: *keyFile, Label: *label, Model: *model, AllowRemote: *remote}
		if cfg.KeyFile != "" {
			abs, err := filepath.Abs(cfg.KeyFile)
			if err != nil {
				return err
			}
			cfg.KeyFile = abs
		}
		if err := cfg.normalize(); err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		models, err := engineModels(ctx, cfg)
		if err == nil {
			_, err = pickEngineModel(cfg, models)
		}
		if err != nil {
			return fmt.Errorf("%w\nNothing was changed. Start the server first, then attach", err)
		}
		b, _ := json.MarshalIndent(cfg, "", "  ")
		if err := writeEngineConfig(*data, b); err != nil {
			return err
		}
		pick, _ := pickEngineModel(cfg, models)
		fmt.Fprintf(out, "Attached %s at %s. This node will offer %s.\n", cfg.Label, cfg.URL, pick)
		if len(models) > 1 {
			fmt.Fprintf(out, "The server also serves: %s. Pick another with --model.\n", strings.Join(slices.DeleteFunc(slices.Clone(models), func(m string) bool { return m == pick }), ", "))
		}
		if cfg.KeyFile == "" {
			fmt.Fprintln(out, "Warning: no key file. Anything on this machine, including commands Outpost runs for tasks, can use the server. Start it with an API key and pass --key-file.")
		}
		if cfg.AllowRemote && strings.HasPrefix(cfg.URL, "http://") && !loopbackHost(mustHost(cfg.URL)) {
			fmt.Fprintln(out, "Warning: plain http to another machine. Prompts, answers and the key cross the network unencrypted.")
		}
		fmt.Fprintln(out, "The running node picks this up within half a minute. It unloads its own llama.cpp model, if one is loaded, and loads no other while a server is attached.")
		fmt.Fprintln(out, "Outpost does not control what this server logs or keeps.")
		return nil
	case "detach":
		if err := os.Remove(path); err != nil {
			if errors.Is(err, os.ErrNotExist) {
				fmt.Fprintln(out, "No server is attached.")
				return nil
			}
			return err
		}
		// A key typed in the web UI was kept here for this attachment only. A key file the owner
		// named with --key-file is theirs and stays where it is.
		_ = os.Remove(engineKeyPath(*data))
		fmt.Fprintln(out, "Detached. The node goes back to its own llama.cpp models within half a minute.")
		return nil
	case "status":
		// From here on with the node's own rights: what engine.json says decides which file is read and where it is sent.
		if err := asNodeAccount(*data); err != nil {
			return err
		}
		cfg, err := loadEngineConfig(*data)
		if err != nil {
			return err
		}
		if cfg == nil {
			fmt.Fprintln(out, "No server is attached.")
			return nil
		}
		fmt.Fprintf(out, "Attached: %s at %s\n", cfg.Label, cfg.URL)
		if cfg.KeyFile != "" {
			fmt.Fprintf(out, "Key file: %s\n", cfg.KeyFile)
		} else {
			fmt.Fprintln(out, "Key file: none")
		}
		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()
		models, err := engineModels(ctx, cfg)
		if err != nil {
			fmt.Fprintf(out, "State: not ready: %v\n", err)
			return nil
		}
		pick, err := pickEngineModel(cfg, models)
		if err != nil {
			fmt.Fprintf(out, "State: not ready: %v\n", err)
			return nil
		}
		fmt.Fprintf(out, "State: ready, offering %s (the server lists: %s)\n", pick, strings.Join(models, ", "))
		return nil
	}
	return engineUsage()
}

// writeEngineConfig writes engine.json and gives it node.json's owner. The command usually runs as
// root while the folder may belong to the node's own account (install node --user), so it stays
// inside the folder and never follows a link planted there (as install.go does): the file is
// created fresh under a random name, and the owner is set on the name itself, not on a link's target.
func writeEngineConfig(dataDir string, b []byte) error {
	r, err := os.OpenRoot(dataDir)
	if err != nil {
		return err
	}
	defer r.Close()
	if err := writeRootFile(r, "engine.json", b, 0o600); err != nil {
		return err
	}
	if st, err := r.Lstat("node.json"); err == nil {
		if uid, gid, ok := fileOwner(st); ok {
			_ = r.Lchown("engine.json", uid, gid)
		}
	}
	return nil
}

func mustHost(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	return u.Hostname()
}
