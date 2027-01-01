package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strings"
)

// Saving the Settings page. A new setting needs a field in settingsForm, a few lines in the group it belongs to
// below, and a line in settingsFormCases (settings_roundtrip_test.go).

// settingsForm is what the page sends: only the fields that are to change.
type settingsForm struct {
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
	PlanCheck        *bool          `json:"plan_check"`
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

// settingsChange is one save under way. The groups change set, a copy of the settings, and nothing else: c still has
// the old settings, and whatever else has to happen goes into placed or then. So a group may refuse the form at any
// point, and a save that fails has changed nothing.
type settingsChange struct {
	c      *Controller
	req    *settingsForm
	set    Settings
	keys   settingsKeys
	placed []func() // run once the settings are saved, before c.mu is let go
	then   []func() // run after that, without the lock
	push   bool     // the nodes have to be told
}

// settingsKeys are the form's secrets, encrypted; nil = not sent, "" = remove it.
type settingsKeys struct {
	anthropic, hf, openRouter, brave, github, ntfy *string
}

// encryptKeys runs before the lock: it reads the key file, and makes it the first time.
func (c *Controller) encryptKeys(req *settingsForm) (k settingsKeys, err error) {
	var ntfy *string
	if req.Notify != nil {
		ntfy = req.Notify.NtfyToken
	}
	for _, f := range []struct{ in, out **string }{{&req.AnthropicKey, &k.anthropic}, {&req.HFToken, &k.hf}, {&req.OpenRouterKey, &k.openRouter},
		{&req.BraveKey, &k.brave}, {&req.GitHubToken, &k.github}, {&ntfy, &k.ntfy}} {
		if *f.in == nil {
			continue
		}
		enc := ""
		if v := strings.TrimSpace(**f.in); v != "" {
			if enc, err = c.encrypt(v); err != nil {
				return k, err
			}
		}
		*f.out = &enc
	}
	return k, nil
}

func (c *Controller) handleSaveSettings(w http.ResponseWriter, r *http.Request) {
	var req settingsForm
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxJSONBody)).Decode(&req); err != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	keys, err := c.encryptKeys(&req)
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	if code, err := c.changeSettings(r, &req, keys); err != nil {
		writeJSON(w, code, map[string]string{"error": err.Error()})
		return
	}
	writeJSON(w, 200, c.settingsView())
}

// changeSettings saves what the form asks for and does what follows from it, or changes nothing and says why.
func (c *Controller) changeSettings(r *http.Request, req *settingsForm, keys settingsKeys) (code int, err error) {
	var s *settingsChange
	code = 500
	err = c.saveSettings(func(set *Settings) error {
		s = &settingsChange{c: c, req: req, set: *set, keys: keys} // anew each time: saveSettings may ask twice
		for _, group := range []func() error{s.notifyLocked, s.planningLocked, s.chatLocked, s.modelsLocked, s.nodesLocked, s.accessLocked, s.updatesLocked} {
			if err := group(); err != nil {
				code = 400
				return err
			}
		}
		if req.KeepCalls != nil && *req.KeepCalls != c.settings.KeepCalls {
			was, now := c.settings.KeepCalls, *req.KeepCalls
			s.then = append(s.then, func() { c.audit(r, "settings.keep_calls", fmt.Sprintf("%d -> %d", was, now)) })
		}
		*set = s.set
		return nil
	}, func() {
		for _, f := range s.placed {
			f()
		}
	})
	if err != nil {
		return code, err
	}
	for _, f := range s.then {
		f()
	}
	if s.push {
		c.pushNodeSettings()
	}
	return 200, nil
}

// setTo and setOff put a field of the form, if it was sent, where it belongs. setOff is for a switch that is stored
// the other way round, because its default is on.
func setTo[T any](in *T, out *T) {
	if in != nil {
		*out = *in
	}
}

func setOff(in *bool, off *bool) {
	if in != nil {
		*off = !*in
	}
}

func setTrimmed(in *string, out *string) {
	if in != nil {
		*out = strings.TrimSpace(*in)
	}
}

// notifyLocked: notifications, and the address that is told the controller is alive.
func (s *settingsChange) notifyLocked() error {
	nr := s.req.Notify
	if nr == nil {
		return nil
	}
	ns := &s.set.Notify
	was := *ns
	setTo(nr.Browser, &ns.Browser)
	setTo(nr.Actions, &ns.Actions)
	setTrimmed(nr.NtfyURL, &ns.NtfyURL)
	setTrimmed(nr.WebhookURL, &ns.WebhookURL)
	setTrimmed(nr.PublicURL, &ns.PublicURL)
	if urlOrigin(was.NtfyURL) != urlOrigin(ns.NtfyURL) {
		ns.NtfyTokenEnc = "" // the saved token is for the other server (an import does the same)
	}
	setTo(s.keys.ntfy, &ns.NtfyTokenEnc)
	if nr.Heartbeat != nil {
		u, err := checkHeartbeatURL(*nr.Heartbeat)
		if err != nil {
			return err
		}
		ns.HeartbeatURL = u
		s.then = append(s.then, s.c.wakeHeartbeat)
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
		s.placed = append(s.placed, s.c.nt.dropActs) // links already sent stop working (notify_actions.go); c.mu then actMu is the allowed order
	}
	return nil
}

// planningLocked: who plans and advises, what it may cost, and how tasks are worked on.
func (s *settingsChange) planningLocked() error {
	req, set := s.req, &s.set
	setTo(s.keys.anthropic, &set.AnthropicKeyEnc)
	setTo(s.keys.openRouter, &set.OpenRouterKeyEnc)
	setTrimmed(req.OpenRouterModel, &set.OpenRouterModel)
	if req.ClaudeModel != nil && set.knowsClaude(*req.ClaudeModel) {
		set.ClaudeModel = *req.ClaudeModel
	}
	if v := req.DefaultCapUSD; v != nil && *v != set.DefaultCapUSD {
		if *v <= 0 || *v > 1000 {
			return errors.New("the default spending cap per task must be more than 0 and at most 1000 dollars")
		}
		set.DefaultCapUSD = *v
	}
	if req.Advisor != nil {
		set.Advisor = normAdvisor(*req.Advisor)
	}
	if v := req.DefaultPlanner; v != nil && *v != set.DefaultPlanner {
		if err := s.c.knownPlannerLocked(*v); err != nil {
			return err
		}
		set.DefaultPlanner = *v
	}
	if req.AutoOrder != nil {
		set.AutoOrder = normAutoOrder(*req.AutoOrder)
	}
	setOff(req.AutoResume, &set.AutoResumeOff)
	if req.BestOfN != nil {
		set.BestOfN = normBestOf(*req.BestOfN)
	}
	setTo(req.PlanCheck, &set.PlanCheck)
	setOff(req.AgentMode, &set.AgentOff)
	setTo(req.WebSearch, &set.WebSearch)
	if req.Instructions != nil {
		set.Instructions = clipInstructions(*req.Instructions)
	}
	return nil
}

// chatLocked: chats, what is remembered, web search, and what is kept of model calls.
func (s *settingsChange) chatLocked() error {
	req, set, c := s.req, &s.set, s.c
	setTo(s.keys.brave, &set.BraveKeyEnc)
	if req.SearxngURL != nil {
		v, err := normSearxngURL(*req.SearxngURL)
		if err != nil {
			return err
		}
		set.SearxngURL = v
	}
	if req.ChatInstr != nil {
		set.ChatInstructions = clipChatInstructions(*req.ChatInstr)
	}
	if req.ChatPersonas != nil {
		set.ChatPersonas = cleanPersonas(*req.ChatPersonas)
	}
	setOff(req.ChatSkills, &set.ChatSkillsOff)
	setOff(req.ChatClusterTools, &set.ChatClusterToolsOff)
	setTo(req.ChatWebSearch, &set.ChatWebSearch)
	if req.ChatSearchWith != nil {
		if v := strings.TrimSpace(*req.ChatSearchWith); v == "openrouter" || v == "local" {
			set.ChatSearchWith = v
		} else {
			set.ChatSearchWith = "" // Claude
		}
	}
	setOff(req.MemoryOn, &set.MemoryOff)
	setOff(req.MemorySuggest, &set.MemorySuggestOff)
	if req.KVCache != nil {
		mode := normKVMode(*req.KVCache)
		if mode == "" {
			return errors.New("chat caches must be keep, session or off")
		}
		if mode != normKVMode(set.KVCache) {
			set.KVCache = mode
			// Every chat starts again with a new key, and the nodes delete what they hold:
			// a cache made under one rule is not kept under another.
			s.then = append(s.then, func() { go c.kvForgetAll() })
		}
	}
	if req.KeepCalls != nil && *req.KeepCalls != set.KeepCalls {
		if !captureChoices[*req.KeepCalls] {
			return errors.New("keep the last 10, 25 or 50 calls, or 0 for off")
		}
		set.KeepCalls = *req.KeepCalls
		if set.KeepCalls == 0 {
			s.then = append(s.then, c.clearCaptures)
		}
	}
	return nil
}

// modelsLocked: where models and llama.cpp come from and how they are kept.
func (s *settingsChange) modelsLocked() error {
	req, set, c := s.req, &s.set, s.c
	setTo(s.keys.hf, &set.HFTokenEnc)
	if s.keys.hf != nil {
		s.placed = append(s.placed, c.retryLoadsLocked) // a model that failed for lack of access may load now
	}
	if req.ModelSource != nil {
		v, err := cleanModelSource(*req.ModelSource)
		if err != nil {
			return err
		}
		set.ModelSource = v
	}
	setTo(req.KeepModelCopies, &set.KeepModelCopies)
	setOff(req.AutoFree, &set.AutoFreeOff)
	if req.LlamaBuild != nil {
		if *req.LlamaBuild != "" && !llamaBuildRe.MatchString(strings.TrimSpace(*req.LlamaBuild)) {
			return errors.New("the llama.cpp build is a release tag such as b6789")
		}
		set.LlamaBuild = strings.TrimSpace(*req.LlamaBuild)
	}
	if req.LlamaRepo != nil {
		v := strings.TrimSpace(*req.LlamaRepo)
		if *req.LlamaRepo != "" && !llamaRepoRe.MatchString(v) {
			return errors.New("the llama.cpp repository is a GitHub owner/name such as ggml-org/llama.cpp")
		}
		if v == llamaDefaultRepo {
			v = ""
		}
		set.LlamaRepo = v // latestReleases refetches when the repository differs from the cached list's
	}
	if req.IdleUnload != nil {
		v := strings.TrimSpace(*req.IdleUnload)
		if v != "" {
			if _, err := parseIdleDuration(*req.IdleUnload); err != nil {
				return err
			}
		}
		set.IdleUnload = v
		s.push = true
	}
	if req.PoolingEnabled != nil {
		if c.poolingOnLocked() && !*req.PoolingEnabled {
			s.then = append(s.then, c.disablePooling)
		}
		set.PoolingEnabled = req.PoolingEnabled
		set.PoolingNotice = false
	}
	return nil
}

// nodesLocked: how nodes behave.
func (s *settingsChange) nodesLocked() error {
	req, set, c := s.req, &s.set, s.c
	setTo(req.WakeForWork, &set.WakeForWork)
	if req.LocalNode != nil && *req.LocalNode != set.LocalNode {
		set.LocalNode = *req.LocalNode
		if set.LocalNode {
			s.then = append(s.then, c.startLocalNode)
		} else {
			s.then = append(s.then, c.stopLocalNode)
		}
	}
	if req.Sandbox != nil {
		mode := normSandbox(*req.Sandbox)
		if mode == "" {
			return errors.New("sandbox must be off, basic or strict")
		}
		set.Sandbox = mode
		s.push = true
	}
	if req.HealthAmber != nil || req.HealthRed != nil {
		amber, red := healthAmberOf(*set), healthRedOf(*set)
		setTo(req.HealthAmber, &amber)
		setTo(req.HealthRed, &red)
		if amber < 1 || red <= amber || red > 1000 {
			return errors.New("red must be more points than amber, and amber at least 1")
		}
		set.HealthAmber, set.HealthRed = amber, red
	}
	return nil
}

// accessLocked: what may reach out, who may call in, connectors, and what the page itself remembers.
func (s *settingsChange) accessLocked() error {
	req, set, c := s.req, &s.set, s.c
	if req.LocalOnly != nil && *req.LocalOnly != set.LocalOnly {
		set.LocalOnly = *req.LocalOnly
		s.push = true
	}
	if req.OwnNet != nil && normOwnNet(*req.OwnNet) != normOwnNet(set.OwnNet) {
		set.OwnNet = normOwnNet(*req.OwnNet)
		s.push = true
	}
	setTo(req.WebAllowPrivate, &set.WebAllowPrivate)
	setTo(req.MCPAllowPaid, &set.MCPAllowPaid)
	setTo(req.MCPAllowApprove, &set.MCPAllowApprove)
	setTo(req.ConnectorOAuth, &set.ConnectorOAuth)
	if req.MCPPrograms != nil && *req.MCPPrograms != set.MCPPrograms {
		on := *req.MCPPrograms
		set.MCPPrograms = on
		s.push = true
		s.then = append(s.then, func() { go c.mcpSwitched(on) })
	}
	if req.TrustedProxies != nil {
		_, kept, bad := parseProxyList(*req.TrustedProxies)
		if len(bad) > 0 {
			return fmt.Errorf("%q is not an address or a range: write each proxy like 192.0.2.10 or 192.0.2.0/24", bad[0])
		}
		set.TrustedProxies = strings.Join(kept, "\n")
	}
	if req.CORSOrigins != nil {
		for _, o := range *req.CORSOrigins {
			if strings.TrimSpace(o) != "" && len(normCORSOrigins([]string{o})) == 0 {
				return fmt.Errorf("%q is not a web address without a path: write each origin like https://app.example.local or http://192.0.2.10:3000", o)
			}
		}
		if len(*req.CORSOrigins) > maxCORSOrigins {
			return fmt.Errorf("at most %d origins can be saved", maxCORSOrigins)
		}
		set.APICORSOrigins = normCORSOrigins(*req.CORSOrigins)
	}
	if req.InstanceName != nil {
		set.InstanceName = cleanInstanceName(*req.InstanceName)
	}
	if req.InstanceAccent != nil {
		set.InstanceAccent = cleanInstanceAccent(*req.InstanceAccent)
	}
	if req.SetupWizardDone != nil && *req.SetupWizardDone {
		set.SetupWizard = wizardDone // finished or closed with Finish later; never set back to due
	}
	return nil
}

// updatesLocked: where updates come from and how they are installed.
func (s *settingsChange) updatesLocked() error {
	req, set, c := s.req, &s.set, s.c
	if req.GitHubRepo != nil || req.UpdateHostKind != nil {
		repo, kind := set.GitHubRepo, set.UpdateHostKind
		setTo(req.GitHubRepo, &repo)
		setTrimmed(req.UpdateHostKind, &kind)
		src, err := parseUpdateSource(repo, kind)
		if err != nil {
			return err
		}
		old, oldKind := c.updSourceLocked(), set.UpdateHostKind
		if req.UpdateHostKind != nil {
			host := src.Host
			src.Kind = kind // the owner's choice, even where the host name already said it
			if name, _, _ := strings.Cut(host, ":"); knownHostKinds[name] != "" {
				src.Kind = ""
			}
			set.UpdateHostKind = src.Kind
		}
		set.GitHubRepo = src.stored()
		if src.URL() != old.URL() || set.UpdateHostKind != oldKind { // another repository: its versions and rollback hold are unrelated
			set.GitHubHoldVersion = ""
			s.placed = append(s.placed, func() { c.ghState = ghUpdateState{} })
		}
		// A saved token belongs to the old server; never send it to a different one.
		if src.origin() != old.origin() && s.keys.github == nil && set.GitHubTokenEnc != "" {
			set.GitHubTokenEnc = ""
			s.then = append(s.then, func() { log.Printf("update repository moved to %s: the saved access token was removed", src.origin()) })
		}
	}
	setTo(s.keys.github, &set.GitHubTokenEnc)
	setOff(req.GitHubUpdates, &set.GitHubUpdatesOff)
	setTo(req.GitHubAuto, &set.GitHubAutoInstall)
	if h := req.GitHubCheckHours; h != nil {
		if *h != 0 && (*h < ghMinHours || *h > ghMaxHours) {
			return fmt.Errorf("check interval must be %d to %d hours", ghMinHours, ghMaxHours)
		}
		set.GitHubCheckHours = *h
	}
	return nil
}
