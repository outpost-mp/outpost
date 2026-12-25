package main

import (
	"bytes"
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"outpost/internal/llm"
	"outpost/internal/netguard"
)

// Settings live in <data>/settings.json. Secrets (Claude and OpenRouter API
// keys, Hugging Face token) are encrypted with AES-256-GCM using <data>/secret.key, so they never
// sit in plain text in the settings file or in backups of it alone.
type Settings struct {
	AnthropicKeyEnc     string         `json:"anthropic_key_enc,omitempty"`
	HFTokenEnc          string         `json:"hf_token_enc,omitempty"`
	ClaudeModel         string         `json:"claude_model"`
	DefaultCapUSD       float64        `json:"default_cap_usd"`
	MonthlyCapAsked     bool           `json:"monthly_cap_asked,omitempty"` // the first-key prompt for a monthly cap was answered (set by the Spending cap call)
	PowerPriceKWh       float64        `json:"power_price_kwh,omitempty"`   // price of one kWh for the energy estimate on the Spending page; 0 = show kWh only (energy.go)
	MonthlyCapUSD       float64        `json:"monthly_cap_usd,omitempty"`   // all cloud planner calls in a calendar month; 0 = off (spend.go)
	LocalOnly           bool           `json:"local_only,omitempty"`        // local-only mode: no connection leaves the local network (internal/netguard)
	LocalNode           bool           `json:"local_node,omitempty"`        // run a node on this controller (controller_localnode.go)
	WakeForWork         bool           `json:"wake_for_work,omitempty"`     // Wake-on-LAN offline nodes when a task waits for a worker (wol.go)
	Advisor             string         `json:"advisor,omitempty"`           // advisor.go: "" = off, "model:NAME", "claude:MODEL" or "openrouter:MODEL"
	DefaultPlanner      string         `json:"default_planner"`             // "auto" (new installs), "auto_api", "claude", "openrouter" or "node:<id>"
	SchedulesPaused     bool           `json:"schedules_paused,omitempty"`  // Pause all on the Scheduled page (templates.go)
	AutoOrder           []string       `json:"auto_order,omitempty"`        // providers "Auto (local + API)" tries, in order: local, claude, openrouter; empty = all three in that order
	OpenRouterKeyEnc    string         `json:"openrouter_key_enc,omitempty"`
	OpenRouterModel     string         `json:"openrouter_model,omitempty"`
	BraveKeyEnc         string         `json:"brave_key_enc,omitempty"`          // Brave Search API key: failover for the built-in web search
	SearxngURL          string         `json:"searxng_url,omitempty"`            // own SearXNG server for the built-in web search (websearch.go)
	ChatSkillsOff       bool           `json:"chat_skills_off,omitempty"`        // chats may not use skills (skills_chat.go); on by default
	SkillsOff           []string       `json:"skills_off,omitempty"`             // skills turned off, for the single-password setup without accounts
	ChatClusterToolsOff bool           `json:"chat_cluster_tools_off,omitempty"` // chats may not use the cluster tools (cluster_tools.go); on by default
	ChatWebSearch       bool           `json:"chat_web_search,omitempty"`        // chats get a Claude web search brief first (paid per search)
	ChatSearchWith      string         `json:"chat_search_with,omitempty"`       // "" (Claude), "openrouter" or "local" (the model calls built-in search tools): who runs the chat search
	WebSearch           bool           `json:"web_search,omitempty"`             // Claude or OpenRouter planner may search the web (paid per search)
	WebAllowPrivate     bool           `json:"web_allow_private,omitempty"`      // pasted links may reach internal addresses
	MCPPrograms         bool           `json:"connector_programs,omitempty"`     // connectors may be programs on a node (controller_mcp.go); off unless switched on
	ConnectorOAuth      bool           `json:"connector_oauth,omitempty"`        // admins may sign connectors in with OAuth (connectors_oauth.go); off unless switched on
	BackupEnabled       bool           `json:"backup_enabled,omitempty"`
	BackupDir           string         `json:"backup_dir,omitempty"`
	BackupPassEnc       string         `json:"backup_pass_enc,omitempty"`
	AutoResumeOff       bool           `json:"auto_resume_off,omitempty"` // default is on
	BestOfN             string         `json:"best_of_n,omitempty"`       // "off", "hard" (default) or "all": extra copies of subtasks on idle nodes, a judge picks one
	AgentOff            bool           `json:"agent_off,omitempty"`       // fixers and investigators use single-shot requests instead of tools
	Instructions        string         `json:"instructions,omitempty"`    // standing rules copied into every new task (OUTPOST.md text)
	MCPAllowPaid        bool           `json:"mcp_allow_paid,omitempty"`  // tasks started over MCP may use Claude or OpenRouter (mcp_server.go); default local only
	MCPAllowApprove     bool           `json:"mcp_allow_approve,omitempty"`
	MemoryOff           bool           `json:"memory_off,omitempty"`          // memory.go: leave remembered facts out of chats and project conversations
	ModelCopiesAsked    bool           `json:"model_copies_asked,omitempty"`  // the one-time upgrade check of KeepModelCopies has run (migrateModelCopies)
	ModelSource         string         `json:"model_source,omitempty"`        // model_source.go: where models are downloaded from instead of huggingface.co (a mirror or proxy)
	ModelShares         []ModelShare   `json:"model_shares,omitempty"`        // model_share.go: model folders on the network (mounted by the OS), read only
	KeepModelCopies     bool           `json:"keep_model_copies,omitempty"`   // keep the controller's copy of a model after a node holds it (default: free it)
	SetupWizard         string         `json:"setup_wizard,omitempty"`        // setup_wizard.go: "" (not decided yet), "due" (fresh install, show it) or "done"
	MemorySuggestOff    bool           `json:"memory_suggest_off,omitempty"`  // memory.go: no "Remember …?" suggestions under answers   // MCP clients may approve plans; default the owner approves in the web UI
	TrustedProxies      string         `json:"trusted_proxies,omitempty"`     // trustedproxy.go: reverse proxies whose X-Forwarded-For is believed
	InstanceName        string         `json:"instance_name,omitempty"`       // brand.go: name shown in the sidebar and tab title; blank = Outpost
	InstanceAccent      string         `json:"instance_accent,omitempty"`     // brand.go: accent preset id; blank = the default blue
	APICORSOrigins      []string       `json:"api_cors_origins,omitempty"`    // browser origins allowed to call /v1, /anthropic and /ollama (api_core.go)
	OwnNet              string         `json:"own_net,omitempty"`             // ownnet.go: off | on | chat (default): programs contacting the internet on their own
	RunCodeDefault      bool           `json:"run_code_default,omitempty"`    // new chats start with Run code on, for a controller without accounts (userprefs.go)
	ChatRecall          bool           `json:"chat_recall,omitempty"`         // chats may look up past chats and memory, for a controller without accounts (recall.go); off by default
	ChatInstructions    string         `json:"chat_instructions,omitempty"`   // default instructions for new chats (chat_versions.go)
	ChatPersonas        []ChatPersona  `json:"chat_personas,omitempty"`       // named instruction sets a chat can start from (chat_personas.go)
	PoolingEnabled      *bool          `json:"pooling_enabled,omitempty"`     // memory pooling (llama.cpp RPC); nil until decided, then off unless a pool already existed
	PoolingNotice       bool           `json:"pooling_notice,omitempty"`      // pooling was switched on by the upgrade because a pool existed; shown once
	AutoFreeOff         bool           `json:"auto_free_off,omitempty"`       // default is on: a node short of disk space deletes least recently used models the controller can copy back
	GitHubUpdatesOff    bool           `json:"github_updates_off,omitempty"`  // default is on: check this repo's releases and download newer binaries
	GitHubAutoInstall   bool           `json:"github_auto_install,omitempty"` // also update idle nodes and the controller by itself
	GitHubCheckHours    int            `json:"github_check_hours,omitempty"`  // hours between release checks; 0 = default (6), minimum 1
	GitHubRepo          string         `json:"github_repo,omitempty"`         // repository trusted for updates: owner/repo on github.com, else its full https:// (or http://) address; empty = ghDefaultRepo
	UpdateHostKind      string         `json:"update_host_kind,omitempty"`    // server type of GitHubRepo: "" = by host name or ask the server, github | gitlab | gitea (update_source.go)
	LlamaBuild          string         `json:"llama_build,omitempty"`         // llama.cpp build tag all nodes are held to (e.g. b6789); empty = the newest release, the default
	LlamaRepo           string         `json:"llama_repo,omitempty"`          // GitHub owner/name llama.cpp builds are downloaded from; empty = ggml-org/llama.cpp
	GitHubTokenEnc      string         `json:"github_token_enc,omitempty"`    // optional read-only token for a private repo; controller only
	GitHubBranch        string         `json:"github_branch,omitempty"`       // update channel: "" = Stable releases, else a branch build slug (controller_ghupdate.go)
	GitHubHoldVersion   string         `json:"github_hold_version,omitempty"` // set by a rollback: auto-install skips this version and older
	Sandbox             string         `json:"sandbox,omitempty"`             // default sandbox for exec jobs on nodes: off | basic | strict; empty = basic
	HealthAmber         int            `json:"health_amber,omitempty"`        // node health: points for amber (0 = default 5)
	HealthRed           int            `json:"health_red,omitempty"`          // node health: points for red (0 = default 15)
	KVCache             string         `json:"kv_cache,omitempty"`            // chat caches on nodes: keep (until the chat is deleted) | session | off; empty = keep (controller_kvcache.go)
	KeepCalls           int            `json:"keep_calls,omitempty"`          // callcapture.go: keep the exact text of this many recent model calls in memory for a day; 0 = off (the default)
	IdleUnload          string         `json:"idle_unload,omitempty"`         // default idle unload wait for nodes, as typed ("1hr", "30m", "0" = never); empty = 1 hour
	CleanupDays         int            `json:"cleanup_days,omitempty"`        // remove old round copies, screenshots and result zips of tasks finished this many days ago (0 = never)
	CleanupBuilds       bool           `json:"cleanup_builds,omitempty"`      // also remove their build outputs
	Placement           string         `json:"placement,omitempty"`           // model placement mode: "" or "auto", "ask" or "loaded" (placement.go)
	PlacementAutoGB     int            `json:"placement_auto_gb,omitempty"`   // biggest download started without asking in auto mode; 0 = 20
	Roles               []RoleCfg      `json:"roles,omitempty"`               // the Ready models lineup (placement.go)
	Notify              NotifySettings `json:"notify"`

	// The models Anthropic listed for the saved key, and when (claude_settings.go).
	ClaudeModels   []llm.ClaudeModel `json:"claude_models,omitempty"`
	ClaudeModelsAt int64             `json:"claude_models_at,omitempty"` // Unix seconds
}

func defaultSettings() Settings {
	return Settings{ClaudeModel: defaultClaudeModel, DefaultCapUSD: 2, DefaultPlanner: "auto"}
}

func (c *Controller) settingsPath() string { return filepath.Join(c.dataDir, "settings.json") }

func (c *Controller) loadSettings() {
	c.settings = defaultSettings()
	local := false
	if err := c.loadList("settings", c.settingsPath(), "The defaults are in use: look through Settings, and turn Nightly backup on again if you had it.", func(b []byte) error {
		c.settings = defaultSettings()
		local = local || bytes.Contains(b, []byte(`"local_only": true`))
		return json.Unmarshal(b, &c.settings)
	}); err != nil {
		c.settings = defaultSettings()
		c.settings.LocalOnly = local // what is left of the file says so: do not go out to the internet behind the owner's back
	}
	c.settingsInEffectLocked()
	if !c.settings.knowsClaude(c.settings.ClaudeModel) {
		c.settings.ClaudeModel = defaultClaudeModel
	}
	if c.settings.DefaultCapUSD <= 0 {
		c.settings.DefaultCapUSD = 2
	}
	if !captureChoices[c.settings.KeepCalls] {
		c.settings.KeepCalls = 0
	}
	c.setShares(c.settings.ModelShares)
	c.settingsSaved, _ = json.MarshalIndent(c.settings, "", "  ")
}

// migrateModelCopies runs once, after the models are loaded. Before "free the controller's copy" existed, a model
// stored on the controller stayed there; after updating, the new default would delete every such copy the first time
// it reached a node, including a seed copy for a cluster without internet. So an install that already has stored
// models keeps copying as before (change it under Settings → Models); a fresh install gets the new default.
func (c *Controller) migrateModelCopies() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.settings.ModelCopiesAsked {
		return
	}
	for _, m := range c.models {
		if m.Storage != "direct" {
			c.settings.KeepModelCopies = true
			log.Printf("keeping model copies on the controller as before; change it under Settings → Models")
			break
		}
	}
	c.settings.ModelCopiesAsked = true
	c.saveSettingsKeptLocked()
}

// settingsInEffectLocked tells the parts that keep a setting of their own what c.settings says now. c.mu must be held.
func (c *Controller) settingsInEffectLocked() {
	netguard.SetOn(c.settings.LocalOnly)
	c.settings.TrustedProxies = setTrustedProxies(c.settings.TrustedProxies)
	c.healthLog().setThresholds(healthAmberOf(c.settings), healthRedOf(c.settings))
}

// putSettingsLocked saves s and puts it in the place of the settings; when it cannot be saved, nothing has changed.
// c.mu must be held.
func (c *Controller) putSettingsLocked(s Settings) error {
	if err := c.writeSettingsLocked(s); err != nil {
		return err
	}
	c.settings = s
	c.settingsInEffectLocked()
	return nil
}

func (c *Controller) writeSettingsLocked(s Settings) error {
	b, _ := json.MarshalIndent(s, "", "  ")
	if err := writeFileAtomicBackup(c.settingsPath(), b, 0o600); err != nil {
		return errors.New(explainErr(err))
	}
	c.settingsSaved = b
	refreshCopy(c.settingsPath()) // a key, token or address that was just cleared must not stay readable in the previous copy
	return nil
}

// saveSettingsLocked saves the settings, or puts back the ones that were saved last and returns the error, so that a
// change that was reported as failed is not in effect until the next restart. c.mu must be held.
func (c *Controller) saveSettingsLocked() error {
	err := c.writeSettingsLocked(c.settings)
	if err == nil {
		return nil
	}
	if c.settingsSaved != nil {
		old := defaultSettings()
		if json.Unmarshal(c.settingsSaved, &old) == nil {
			c.settings = old
			c.settingsInEffectLocked()
		}
	}
	return err
}

// saveSettingsKeptLocked is for changes the controller makes itself, with nobody to tell that they failed: the change
// stays in effect and is saved as soon as the disk takes it. c.mu must be held.
func (c *Controller) saveSettingsKeptLocked() {
	b, _ := json.MarshalIndent(c.settings, "", "  ")
	_ = keepFile("the settings", c.settingsPath(), b, 0o600, keepBackup)
	c.settingsSaved = b
}

// secretKeyMu makes the first creation of secret.key happen once: two first saves at the same moment
// would otherwise each write a key, and the value encrypted with the losing key would be lost.
var secretKeyMu sync.Mutex

// readSecretKey reads <data>/secret.key. A missing file is os.ErrNotExist; a file that cannot be read
// or is not 32 bytes long is an error that names the file. It never writes.
func readSecretKey(dataDir string) ([]byte, error) {
	p := filepath.Join(dataDir, "secret.key")
	b, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, fmt.Errorf("the key file %s could not be read (%v). The stored keys and passwords need it, so it is left as it is: fix the file or restore it from a backup", p, err)
	}
	if len(b) != 32 {
		return nil, fmt.Errorf("the key file %s is damaged (%d bytes, should be 32). It is left as it is: restore it from a backup, or delete it and enter the stored keys and passwords again in Settings", p, len(b))
	}
	return b, nil
}

// checkSecretKey is the start-up check: a secret.key that is there but unusable stops the controller
// with a message, instead of being replaced by a new key that can read none of the stored secrets.
func checkSecretKey(dataDir string) error {
	if _, err := readSecretKey(dataDir); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// secretKey returns the key that encrypts stored secrets. It makes a new one only when secret.key
// does not exist; any other problem is returned and the file is not touched.
func (c *Controller) secretKey() ([]byte, error) {
	secretKeyMu.Lock()
	defer secretKeyMu.Unlock()
	b, err := readSecretKey(c.dataDir)
	if err == nil {
		return b, nil
	}
	if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	k := make([]byte, 32)
	if _, err := rand.Read(k); err != nil {
		return nil, err
	}
	if err := writeFileAtomic(filepath.Join(c.dataDir, "secret.key"), k, 0o600); err != nil {
		return nil, err
	}
	return k, nil
}

func (c *Controller) encrypt(plain string) (string, error) {
	k, err := c.secretKey()
	if err != nil {
		return "", err
	}
	blk, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(blk)
	nonce := make([]byte, gcm.NonceSize())
	_, _ = rand.Read(nonce)
	return base64.StdEncoding.EncodeToString(gcm.Seal(nonce, nonce, []byte(plain), nil)), nil
}

func (c *Controller) decrypt(enc string) (string, error) {
	if enc == "" {
		return "", nil
	}
	k, err := c.secretKey()
	if err != nil {
		return "", err
	}
	raw, err := base64.StdEncoding.DecodeString(enc)
	if err != nil {
		return "", err
	}
	blk, _ := aes.NewCipher(k)
	gcm, _ := cipher.NewGCM(blk)
	if len(raw) < gcm.NonceSize() {
		return "", errors.New("bad secret")
	}
	out, err := gcm.Open(nil, raw[:gcm.NonceSize()], raw[gcm.NonceSize():], nil)
	return string(out), err
}

func (c *Controller) anthropicKey() string {
	c.mu.Lock()
	enc := c.settings.AnthropicKeyEnc
	c.mu.Unlock()
	k, _ := c.decrypt(enc)
	return k
}

func (c *Controller) hfToken() string {
	c.mu.Lock()
	enc := c.settings.HFTokenEnc
	c.mu.Unlock()
	k, _ := c.decrypt(enc)
	return k
}

func keyHint(k string) string {
	if len(k) < 8 {
		return ""
	}
	return "…" + k[len(k)-4:]
}

func (c *Controller) settingsView() map[string]any {
	ak, hf, ork, brk := c.anthropicKey(), c.hfToken(), c.openRouterKey(), c.braveKey()
	fails, locked := c.lockoutStatus()
	c.mu.Lock()
	defer c.mu.Unlock()
	netOnline, netCant := c.netUnlockedLocked()
	v := map[string]any{
		"own_net_online": netOnline, "own_net_unlocked": netCant, "setup_wizard_due": c.settings.SetupWizard == wizardDue,
		"has_anthropic_key": ak != "", "anthropic_key_hint": keyHint(ak),
		"has_hf_token": hf != "", "claude_model": c.settings.ClaudeModel,
		"has_openrouter_key": ork != "", "openrouter_key_hint": keyHint(ork), "openrouter_model": c.settings.OpenRouterModel,
		"has_brave_key": brk != "", "brave_key_hint": keyHint(brk), "searxng_url": c.settings.SearxngURL,
		"openrouter_label": openRouterLabel(c.settings.OpenRouterModel),
		"default_cap_usd":  c.settings.DefaultCapUSD, "default_planner": c.settings.DefaultPlanner, "advisor": c.settings.Advisor, "auto_order": normAutoOrder(c.settings.AutoOrder), "monthly_cap_usd": c.settings.MonthlyCapUSD, "monthly_cap_asked": c.settings.MonthlyCapAsked,
		"claude_models": c.settings.claudeModelsView(), "login_failures": fails, "locked_ips": locked,
		"local_only": c.settings.LocalOnly, "own_net": normOwnNet(c.settings.OwnNet), "wake_for_work": c.settings.WakeForWork, "local_node": c.settings.LocalNode,
		"auto_resume": !c.settings.AutoResumeOff, "best_of_n": normBestOf(c.settings.BestOfN),
		"agent_mode": !c.settings.AgentOff, "web_search": c.settings.WebSearch, "chat_web_search": c.settings.ChatWebSearch, "chat_cluster_tools": !c.settings.ChatClusterToolsOff, "chat_skills": !c.settings.ChatSkillsOff, "chat_search_with": c.settings.ChatSearchWith, "web_allow_private": c.settings.WebAllowPrivate, "connector_oauth": c.settings.ConnectorOAuth, "connector_programs": c.settings.MCPPrograms,
		"auto_free": !c.settings.AutoFreeOff, "pooling_enabled": c.poolingOnLocked(), "pooling_notice": c.settings.PoolingNotice,
		"github_repo": c.updShownLocked().URL(), "update_host": c.updShownLocked().label(), "github_repo_default": defaultSource().URL(), "update_host_kind": c.settings.UpdateHostKind, "github_token_set": c.settings.GitHubTokenEnc != "",
		"github_updates": !c.settings.GitHubUpdatesOff, "github_auto_install": c.settings.GitHubAutoInstall, "github_check_hours": int(c.ghIntervalLocked() / time.Hour),
		"sandbox":      effectiveSandbox(c.settings.Sandbox, ""),
		"health_amber": healthAmberOf(c.settings), "health_red": healthRedOf(c.settings),
		"llama_build": c.settings.LlamaBuild, "llama_repo": c.settings.LlamaRepo, "llama_repo_default": llamaDefaultRepo,
		"kv_cache":   normKVMode(c.settings.KVCache),
		"keep_calls": c.settings.KeepCalls, "idle_unload": c.settings.IdleUnload, "idle_unload_effective": formatIdleDuration(idleUnloadFor(c.settings.IdleUnload, "")),
		"instructions": c.settings.Instructions, "chat_instructions": c.settings.ChatInstructions, "chat_personas": personasOrEmpty(c.settings.ChatPersonas), "api_cors_origins": c.settings.APICORSOrigins, "instance_name": c.settings.InstanceName, "instance_accent": c.settings.InstanceAccent, "trusted_proxies": c.settings.TrustedProxies, "mcp_allow_paid": c.settings.MCPAllowPaid, "mcp_allow_approve": c.settings.MCPAllowApprove, "memory_on": !c.settings.MemoryOff, "memory_suggest": !c.settings.MemorySuggestOff, "keep_model_copies": c.settings.KeepModelCopies, "model_source": c.settings.ModelSource, "backup_enabled": c.settings.BackupEnabled, "last_backup": c.lastBackup, "backup_dir": c.settings.BackupDir, "has_backup_pass": c.settings.BackupPassEnc != "",
	}
	for k, x := range c.notifyView() {
		v[k] = x
	}
	v["defaults"] = settingsDefaults()
	return v
}

// settingsDefaults is what a fresh install shows for the settings the Settings page marks when they
// differ (a quiet "Changed" with a Reset next to the field, web/settings.js). Keys and value types are those
// of settingsView, and TestSettingsDefaultsMatchAFreshView keeps them in step.
func settingsDefaults() map[string]any {
	d := defaultSettings()
	return map[string]any{
		"default_planner": d.DefaultPlanner, "advisor": d.Advisor, "claude_model": d.ClaudeModel, "default_cap_usd": d.DefaultCapUSD,
		"web_search": d.WebSearch, "chat_web_search": d.ChatWebSearch, "chat_cluster_tools": !d.ChatClusterToolsOff, "chat_skills": !d.ChatSkillsOff,
		"chat_search_with": d.ChatSearchWith, "web_allow_private": d.WebAllowPrivate,
		"auto_resume": !d.AutoResumeOff, "best_of_n": normBestOf(d.BestOfN), "agent_mode": !d.AgentOff,
		"local_only": d.LocalOnly, "own_net": normOwnNet(d.OwnNet), "wake_for_work": d.WakeForWork, "local_node": d.LocalNode,
		"auto_free": !d.AutoFreeOff, "pooling_enabled": d.PoolingEnabled != nil && *d.PoolingEnabled, "keep_model_copies": d.KeepModelCopies, "model_source": d.ModelSource,
		"github_updates": !d.GitHubUpdatesOff, "github_auto_install": d.GitHubAutoInstall,
		"sandbox": effectiveSandbox(d.Sandbox, ""), "health_amber": healthAmberOf(d), "health_red": healthRedOf(d),
		"llama_build": d.LlamaBuild, "llama_repo": d.LlamaRepo, "kv_cache": normKVMode(d.KVCache), "idle_unload": d.IdleUnload,
		"memory_on": !d.MemoryOff, "memory_suggest": !d.MemorySuggestOff, "keep_calls": d.KeepCalls,
	}
}

func (c *Controller) handleGetSettings(w http.ResponseWriter, r *http.Request) {
	if !c.me(r).isAdmin() { // the cluster's settings hold keys, update sources and notification targets: admins only
		c.mu.Lock()
		models := c.settings.claudeModelsView() // for the model picker of a task
		c.mu.Unlock()
		writeJSON(w, 200, map[string]any{"limited": true, "claude_models": models})
		return
	}
	c.refreshClaudeModels()
	writeJSON(w, 200, c.settingsView())
}

func (c *Controller) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req struct {
		AnthropicKey    *string   `json:"anthropic_key"`
		HFToken         *string   `json:"hf_token"`
		ClaudeModel     *string   `json:"claude_model"`
		DefaultCapUSD   *float64  `json:"default_cap_usd"`
		LocalOnly       *bool     `json:"local_only"`
		OwnNet          *string   `json:"own_net"`
		WakeForWork     *bool     `json:"wake_for_work"`
		LocalNode       *bool     `json:"local_node"`
		Advisor         *string   `json:"advisor"`
		DefaultPlanner  *string   `json:"default_planner"`
		AutoOrder       *[]string `json:"auto_order"`
		HealthAmber     *int      `json:"health_amber"`
		HealthRed       *int      `json:"health_red"`
		OpenRouterKey   *string   `json:"openrouter_key"`
		BraveKey        *string   `json:"brave_key"`
		SearxngURL      *string   `json:"searxng_url"`
		OpenRouterModel *string   `json:"openrouter_model"`
		Notify          *struct {
			Browser    *bool           `json:"browser"`
			Actions    *bool           `json:"actions"`
			NtfyURL    *string         `json:"ntfy_url"`
			NtfyToken  *string         `json:"ntfy_token"`
			WebhookURL *string         `json:"webhook_url"`
			PublicURL  *string         `json:"public_url"`
			Heartbeat  *string         `json:"heartbeat_url"`
			DigestHour *int            `json:"digest_hour"`
			Events     map[string]bool `json:"events"`
		} `json:"notify"`
		AutoResume       *bool          `json:"auto_resume"`
		BestOfN          *string        `json:"best_of_n"`
		Instructions     *string        `json:"instructions"`
		ChatInstr        *string        `json:"chat_instructions"`
		ChatPersonas     *[]ChatPersona `json:"chat_personas"` // the whole list; replaces it
		CORSOrigins      *[]string      `json:"api_cors_origins"`
		InstanceName     *string        `json:"instance_name"`
		InstanceAccent   *string        `json:"instance_accent"`
		TrustedProxies   *string        `json:"trusted_proxies"`
		MCPAllowPaid     *bool          `json:"mcp_allow_paid"`
		MCPAllowApprove  *bool          `json:"mcp_allow_approve"`
		MemoryOn         *bool          `json:"memory_on"`
		KeepModelCopies  *bool          `json:"keep_model_copies"`
		SetupWizardDone  *bool          `json:"setup_wizard_done"`
		ModelSource      *string        `json:"model_source"` // "" = huggingface.co
		MemorySuggest    *bool          `json:"memory_suggest"`
		WebSearch        *bool          `json:"web_search"`
		ChatWebSearch    *bool          `json:"chat_web_search"`
		ChatClusterTools *bool          `json:"chat_cluster_tools"`
		ChatSkills       *bool          `json:"chat_skills"`
		ChatSearchWith   *string        `json:"chat_search_with"`
		AgentMode        *bool          `json:"agent_mode"`
		WebAllowPrivate  *bool          `json:"web_allow_private"`
		ConnectorOAuth   *bool          `json:"connector_oauth"`
		MCPPrograms      *bool          `json:"connector_programs"`
		PoolingEnabled   *bool          `json:"pooling_enabled"`
		AutoFree         *bool          `json:"auto_free"`
		GitHubUpdates    *bool          `json:"github_updates"`
		GitHubAuto       *bool          `json:"github_auto_install"`
		GitHubCheckHours *int           `json:"github_check_hours"` // 0 = default
		GitHubRepo       *string        `json:"github_repo"`
		UpdateHostKind   *string        `json:"update_host_kind"` // "" = automatic, github | gitlab | gitea
		LlamaBuild       *string        `json:"llama_build"`      // "" = newest
		LlamaRepo        *string        `json:"llama_repo"`       // "" = ggml-org/llama.cpp
		GitHubToken      *string        `json:"github_token"`     // "" removes
		KVCache          *string        `json:"kv_cache"`         // keep | session | off
		IdleUnload       *string        `json:"idle_unload"`      // "" = default (1 hour)
		KeepCalls        *int           `json:"keep_calls"`       // 0 (off), 10, 25 or 50
		Sandbox          *string        `json:"sandbox"`          // off | basic | strict
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	if req.ModelSource != nil {
		if _, err := cleanModelSource(*req.ModelSource); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.LlamaBuild != nil && *req.LlamaBuild != "" && !llamaBuildRe.MatchString(strings.TrimSpace(*req.LlamaBuild)) {
		writeJSON(w, 400, map[string]string{"error": "the llama.cpp build is a release tag such as b6789"})
		return
	}
	if req.LlamaRepo != nil && *req.LlamaRepo != "" && !llamaRepoRe.MatchString(strings.TrimSpace(*req.LlamaRepo)) {
		writeJSON(w, 400, map[string]string{"error": "the llama.cpp repository is a GitHub owner/name such as ggml-org/llama.cpp"})
		return
	}
	if req.KeepCalls != nil && !captureChoices[*req.KeepCalls] {
		writeJSON(w, 400, map[string]string{"error": "keep the last 10, 25 or 50 calls, or 0 for off"})
		return
	}
	if req.IdleUnload != nil && strings.TrimSpace(*req.IdleUnload) != "" {
		if _, err := parseIdleDuration(*req.IdleUnload); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	if req.GitHubCheckHours != nil && *req.GitHubCheckHours != 0 && (*req.GitHubCheckHours < ghMinHours || *req.GitHubCheckHours > ghMaxHours) {
		writeJSON(w, 400, map[string]string{"error": fmt.Sprintf("check interval must be %d to %d hours", ghMinHours, ghMaxHours)})
		return
	}
	if req.KVCache != nil && normKVMode(*req.KVCache) == "" {
		writeJSON(w, 400, map[string]string{"error": "chat caches must be keep, session or off"})
		return
	}
	if req.Sandbox != nil && normSandbox(*req.Sandbox) == "" {
		writeJSON(w, 400, map[string]string{"error": "sandbox must be off, basic or strict"})
		return
	}
	var sxURL *string
	if req.SearxngURL != nil {
		v, err := normSearxngURL(*req.SearxngURL)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		sxURL = &v
	}
	var akEnc, hfEnc, orEnc, brEnc *string
	for _, s := range []struct {
		in  *string
		out **string
	}{{req.AnthropicKey, &akEnc}, {req.OpenRouterKey, &orEnc}, {req.BraveKey, &brEnc}} {
		if s.in == nil {
			continue
		}
		v := strings.TrimSpace(*s.in)
		enc := ""
		if v != "" {
			var err error
			if enc, err = c.encrypt(v); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		*s.out = &enc
	}
	if req.HFToken != nil {
		v := strings.TrimSpace(*req.HFToken)
		enc := ""
		if v != "" {
			var err error
			if enc, err = c.encrypt(v); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		hfEnc = &enc
	}
	var srcNew updSource
	if req.GitHubRepo != nil || req.UpdateHostKind != nil {
		c.mu.Lock()
		repo, kind := c.settings.GitHubRepo, c.settings.UpdateHostKind
		c.mu.Unlock()
		if req.GitHubRepo != nil {
			repo = *req.GitHubRepo
		}
		if req.UpdateHostKind != nil {
			kind = strings.TrimSpace(*req.UpdateHostKind)
		}
		r, err := parseUpdateSource(repo, kind)
		if err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
		srcNew = r
		if req.UpdateHostKind != nil {
			srcNew.Kind = kind // the owner's choice, even where the host name already said it
			if name, _, _ := strings.Cut(r.Host, ":"); knownHostKinds[name] != "" {
				srcNew.Kind = ""
			}
		}
	}
	var ghTokEnc *string
	if req.GitHubToken != nil {
		enc := ""
		if v := strings.TrimSpace(*req.GitHubToken); v != "" {
			var err error
			if enc, err = c.encrypt(v); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		ghTokEnc = &enc
	}
	hbURL := ""
	if req.Notify != nil && req.Notify.Heartbeat != nil {
		var err error
		if hbURL, err = checkHeartbeatURL(*req.Notify.Heartbeat); err != nil {
			writeJSON(w, 400, map[string]string{"error": err.Error()})
			return
		}
	}
	var ntfyEnc *string
	if req.Notify != nil && req.Notify.NtfyToken != nil {
		enc := ""
		if v := strings.TrimSpace(*req.Notify.NtfyToken); v != "" {
			var err error
			if enc, err = c.encrypt(v); err != nil {
				writeJSON(w, 500, map[string]string{"error": err.Error()})
				return
			}
		}
		ntfyEnc = &enc
	}
	// Checked before anything is changed: a refused request must leave every setting as it was.
	var amber, red int
	if req.HealthAmber != nil || req.HealthRed != nil {
		c.mu.Lock()
		amber, red = healthAmberOf(c.settings), healthRedOf(c.settings)
		c.mu.Unlock()
		if req.HealthAmber != nil {
			amber = *req.HealthAmber
		}
		if req.HealthRed != nil {
			red = *req.HealthRed
		}
		if amber < 1 || red <= amber || red > 1000 {
			writeJSON(w, 400, map[string]string{"error": "red must be more points than amber, and amber at least 1"})
			return
		}
	}
	c.mu.Lock()
	// The change is made to a copy, which takes the place of the settings only once it is saved: until then nothing
	// here may touch c, and what else has to happen goes into placed or then. A save that fails has changed nothing.
	set := c.settings
	set.Notify.Events = maps.Clone(set.Notify.Events) // the only part that is changed in place
	var placed []func()                               // run once it is saved, before the lock is let go
	var then []func()                                 // run after that, without the lock
	if nr := req.Notify; nr != nil {
		ns := &set.Notify
		was := *ns
		if nr.Browser != nil {
			ns.Browser = *nr.Browser
		}
		if nr.Actions != nil {
			ns.Actions = *nr.Actions
		}
		for _, f := range []struct {
			in  *string
			out *string
		}{{nr.NtfyURL, &ns.NtfyURL}, {nr.WebhookURL, &ns.WebhookURL}, {nr.PublicURL, &ns.PublicURL}} {
			if f.in != nil {
				*f.out = strings.TrimSpace(*f.in)
			}
		}
		if ntfyEnc != nil {
			ns.NtfyTokenEnc = *ntfyEnc
		}
		if nr.Heartbeat != nil {
			ns.HeartbeatURL = hbURL
		}
		if nr.DigestHour != nil && *nr.DigestHour >= 0 && *nr.DigestHour <= 23 {
			ns.DigestHour = *nr.DigestHour
			if ns.DigestHour == 0 {
				ns.DigestHour = 24 // 0 in the file means "default (8)"; midnight is stored as 24
			}
		}
		for _, e := range notifyEvents {
			if on, ok := nr.Events[e.ID]; ok {
				if ns.Events == nil {
					ns.Events = map[string]bool{}
				}
				ns.Events[e.ID] = on
			}
		}
		if (was.Actions && !ns.Actions) || was.NtfyURL != ns.NtfyURL || was.NtfyTokenEnc != ns.NtfyTokenEnc || was.PublicURL != ns.PublicURL {
			placed = append(placed, c.nt.dropActs) // links already sent stop working (notify_actions.go); c.mu then actMu is the allowed order
		}
	}
	if akEnc != nil {
		set.AnthropicKeyEnc = *akEnc
	}
	if hfEnc != nil {
		set.HFTokenEnc = *hfEnc
	}
	if orEnc != nil {
		set.OpenRouterKeyEnc = *orEnc
	}
	if brEnc != nil {
		set.BraveKeyEnc = *brEnc
	}
	if sxURL != nil {
		set.SearxngURL = *sxURL
	}
	if req.AutoResume != nil {
		set.AutoResumeOff = !*req.AutoResume
	}
	if req.BestOfN != nil {
		set.BestOfN = normBestOf(*req.BestOfN)
	}
	if req.OpenRouterModel != nil {
		set.OpenRouterModel = strings.TrimSpace(*req.OpenRouterModel)
	}
	if req.ClaudeModel != nil {
		if set.knowsClaude(*req.ClaudeModel) {
			set.ClaudeModel = *req.ClaudeModel
		}
	}
	localOnlyChanged := false
	if req.LocalOnly != nil && *req.LocalOnly != set.LocalOnly {
		set.LocalOnly = *req.LocalOnly
		localOnlyChanged = true
	}
	if req.OwnNet != nil && normOwnNet(*req.OwnNet) != normOwnNet(set.OwnNet) {
		set.OwnNet = normOwnNet(*req.OwnNet)
		localOnlyChanged = true // pushed to the nodes the same way
	}
	if req.WakeForWork != nil {
		set.WakeForWork = *req.WakeForWork
	}
	localChange := req.LocalNode != nil && *req.LocalNode != set.LocalNode
	if localChange {
		set.LocalNode = *req.LocalNode
	}
	if req.DefaultCapUSD != nil && *req.DefaultCapUSD > 0 && *req.DefaultCapUSD <= 1000 {
		set.DefaultCapUSD = *req.DefaultCapUSD
	}
	if req.Advisor != nil {
		set.Advisor = normAdvisor(*req.Advisor)
	}
	if req.DefaultPlanner != nil {
		set.DefaultPlanner = *req.DefaultPlanner
	}
	if req.AutoOrder != nil {
		set.AutoOrder = normAutoOrder(*req.AutoOrder)
	}
	if req.Instructions != nil {
		set.Instructions = clipInstructions(*req.Instructions)
	}
	if req.MCPAllowPaid != nil {
		set.MCPAllowPaid = *req.MCPAllowPaid
	}
	if req.MCPAllowApprove != nil {
		set.MCPAllowApprove = *req.MCPAllowApprove
	}
	if req.MemoryOn != nil {
		set.MemoryOff = !*req.MemoryOn
	}
	if req.KeepModelCopies != nil {
		set.KeepModelCopies = *req.KeepModelCopies
	}
	if req.SetupWizardDone != nil && *req.SetupWizardDone {
		set.SetupWizard = wizardDone // finished or closed with Finish later; never set back to due
	}
	if req.ModelSource != nil {
		set.ModelSource, _ = cleanModelSource(*req.ModelSource) // validated above
	}
	if req.MemorySuggest != nil {
		set.MemorySuggestOff = !*req.MemorySuggest
	}
	if req.TrustedProxies != nil {
		_, kept := parseProxyList(*req.TrustedProxies)
		set.TrustedProxies = strings.Join(kept, "\n")
	}
	if req.InstanceName != nil {
		set.InstanceName = cleanInstanceName(*req.InstanceName)
	}
	if req.InstanceAccent != nil {
		set.InstanceAccent = cleanInstanceAccent(*req.InstanceAccent)
	}
	if req.CORSOrigins != nil {
		set.APICORSOrigins = normCORSOrigins(*req.CORSOrigins)
	}
	if req.ChatInstr != nil {
		set.ChatInstructions = clipChatInstructions(*req.ChatInstr)
	}
	if req.ChatPersonas != nil {
		set.ChatPersonas = cleanPersonas(*req.ChatPersonas)
	}
	if req.WebSearch != nil {
		set.WebSearch = *req.WebSearch
	}
	if req.ChatSkills != nil {
		set.ChatSkillsOff = !*req.ChatSkills
	}
	if req.ChatClusterTools != nil {
		set.ChatClusterToolsOff = !*req.ChatClusterTools
	}
	if req.ChatWebSearch != nil {
		set.ChatWebSearch = *req.ChatWebSearch
	}
	if req.ChatSearchWith != nil {
		if v := strings.TrimSpace(*req.ChatSearchWith); v == "openrouter" || v == "local" {
			set.ChatSearchWith = v
		} else {
			set.ChatSearchWith = "" // Claude
		}
	}
	if req.AgentMode != nil {
		set.AgentOff = !*req.AgentMode
	}
	if req.WebAllowPrivate != nil {
		set.WebAllowPrivate = *req.WebAllowPrivate
	}
	if req.ConnectorOAuth != nil {
		set.ConnectorOAuth = *req.ConnectorOAuth
	}
	if req.MCPPrograms != nil && *req.MCPPrograms != set.MCPPrograms {
		set.MCPPrograms = *req.MCPPrograms
		localOnlyChanged = true // pushed to the nodes the same way
		then = append(then, func() { go c.mcpSwitched(*req.MCPPrograms) })
	}
	if req.GitHubRepo != nil || req.UpdateHostKind != nil {
		old := c.updSourceLocked()
		oldKind := set.UpdateHostKind
		set.GitHubRepo = srcNew.stored()
		if req.UpdateHostKind != nil {
			set.UpdateHostKind = srcNew.Kind
		}
		if srcNew.URL() != old.URL() || set.UpdateHostKind != oldKind { // another repository: its versions and rollback hold are unrelated
			set.GitHubHoldVersion = ""
			placed = append(placed, func() { c.ghState = ghUpdateState{} })
		}
		// A saved token belongs to the old server; never send it to a different one.
		if srcNew.origin() != old.origin() && ghTokEnc == nil && set.GitHubTokenEnc != "" {
			set.GitHubTokenEnc = ""
			then = append(then, func() {
				log.Printf("update repository moved to %s: the saved access token was removed", srcNew.origin())
			})
		}
	}
	if ghTokEnc != nil {
		set.GitHubTokenEnc = *ghTokEnc
	}
	if req.AutoFree != nil {
		set.AutoFreeOff = !*req.AutoFree
	}
	if req.GitHubUpdates != nil {
		set.GitHubUpdatesOff = !*req.GitHubUpdates
	}
	if req.GitHubAuto != nil {
		set.GitHubAutoInstall = *req.GitHubAuto
	}
	if req.GitHubCheckHours != nil {
		set.GitHubCheckHours = *req.GitHubCheckHours
	}
	if req.HealthAmber != nil || req.HealthRed != nil {
		set.HealthAmber, set.HealthRed = amber, red
	}
	if req.LlamaBuild != nil {
		set.LlamaBuild = strings.TrimSpace(*req.LlamaBuild)
	}
	if req.LlamaRepo != nil {
		r := strings.TrimSpace(*req.LlamaRepo)
		if r == llamaDefaultRepo {
			r = ""
		}
		set.LlamaRepo = r // latestReleases refetches when the repository differs from the cached list's
	}
	idleChanged := localOnlyChanged
	if req.KVCache != nil && normKVMode(*req.KVCache) != normKVMode(set.KVCache) {
		set.KVCache = normKVMode(*req.KVCache)
		// Every chat starts again with a new key, and the nodes delete what they hold:
		// a cache made under one rule is not kept under another.
		then = append(then, func() { go c.kvForgetAll() })
	}
	if req.KeepCalls != nil && *req.KeepCalls != set.KeepCalls {
		was := set.KeepCalls
		set.KeepCalls = *req.KeepCalls
		if *req.KeepCalls == 0 {
			then = append(then, c.clearCaptures)
		}
		then = append(then, func() { c.audit(r, "settings.keep_calls", fmt.Sprintf("%d -> %d", was, *req.KeepCalls)) })
	}
	if req.IdleUnload != nil {
		set.IdleUnload = strings.TrimSpace(*req.IdleUnload)
		idleChanged = true
	}
	if req.Sandbox != nil {
		set.Sandbox = normSandbox(*req.Sandbox)
		idleChanged = true // pushes node settings
	}
	poolingOff := false
	if req.PoolingEnabled != nil {
		poolingOff = c.poolingOnLocked() && !*req.PoolingEnabled
		set.PoolingEnabled = req.PoolingEnabled
		set.PoolingNotice = false
	}
	err := c.putSettingsLocked(set)
	if err == nil {
		for _, f := range placed {
			f()
		}
	}
	c.mu.Unlock()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	for _, f := range then {
		f()
	}
	if req.Notify != nil && req.Notify.Heartbeat != nil {
		c.wakeHeartbeat()
	}
	if poolingOff {
		c.disablePooling()
	}
	if localChange {
		if *req.LocalNode {
			c.startLocalNode()
		} else {
			c.stopLocalNode()
		}
	}
	if idleChanged {
		c.pushNodeSettings()
	}
	writeJSON(w, 200, c.settingsView())
}

// normAutoOrder keeps the known providers of "Auto (local + API)" once each, in
// the given order; nothing valid means the default order.
func normAutoOrder(in []string) []string {
	var out []string
	seen := map[string]bool{}
	for _, p := range in {
		if (p == "local" || p == "claude" || p == "openrouter") && !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		return []string{"local", "claude", "openrouter"}
	}
	return out
}
