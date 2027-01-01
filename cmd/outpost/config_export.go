package main

// Config export: settings, saved and scheduled tasks and node labels as one
// readable JSON file, with no keys, tokens or passwords (every field ending in
// _enc is left out), so a setup can be diffed, kept in git or copied to a
// second cluster. Importing never touches the secrets already on this
// controller and does not run anything.

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strings"
	"time"
)

const configExportFormat = 1

type nodeConfig struct {
	Name   string   `json:"name"`
	Labels []string `json:"labels,omitempty"`
}

type configExport struct {
	Format     int                   `json:"format"`
	Outpost    string                `json:"outpost"`
	Exported   time.Time             `json:"exported"`
	Settings   map[string]any        `json:"settings"`
	Templates  []*Template           `json:"templates"`
	NodeLabels map[string]nodeConfig `json:"node_labels"` // by node id
}

// exportedNever are settings that are a login in themselves although they are stored as an address: whoever has a
// webhook address, a notification topic or a monitor's ping address can use it. An import keeps this controller's own.
var exportedNever = map[string]bool{"webhook_url": true, "ntfy_url": true, "heartbeat_url": true}

// stripSecrets removes every key ending in _enc and every key of exportedNever, at any depth.
func stripSecrets(v any) any {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			// In any spelling: the decoder that reads the file back matches names without regard to case.
			if lk := strings.ToLower(k); strings.HasSuffix(lk, "_enc") || exportedNever[lk] {
				delete(x, k)
				continue
			}
			x[k] = stripSecrets(val)
		}
	case []any:
		for i := range x {
			x[i] = stripSecrets(x[i])
		}
	}
	return v
}

// exportedOnlyOn are switches that a file only ever turns on. Off is left out, because turning one off here for the sake
// of another controller's file does harm: connections out of the network open, a node stops, paused schedules start, or
// the controller's copies of models are deleted.
var exportedOnlyOn = map[string]bool{"local_only": true, "local_node": true, "schedules_paused": true, "keep_model_copies": true}

// addSwitchesOff writes the switches of t that are off into its settings m. The settings file leaves them out, and an
// import that does not find a switch leaves it on where it is on. Not those that are stored the other way round
// (memory_off): false would switch on what somebody switched off here, such as deleting models when a disk is full.
func addSwitchesOff(m map[string]any, t reflect.Type) {
	for i := range t.NumField() {
		name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ",")
		if _, there := m[name]; there || strings.HasSuffix(name, "_off") {
			continue
		}
		if t.Field(i).Type.Kind() == reflect.Bool && !exportedOnlyOn[name] && importedSettingFields[name] != "keep" {
			m[name] = false
		}
	}
}

func (c *Controller) buildConfigExport() (*configExport, error) {
	c.mu.Lock()
	sb, err := json.Marshal(c.settings)
	tb, tplErr := json.Marshal(c.templates) // encoded here: the schedule loop and runs change the live records under c.mu
	labels := map[string]nodeConfig{}
	for id, n := range c.nodes {
		if len(n.Labels) > 0 {
			labels[id] = nodeConfig{Name: n.Name, Labels: n.Labels}
		}
	}
	c.mu.Unlock()
	if err = errors.Join(err, tplErr); err != nil {
		return nil, err
	}
	tpl := []*Template{}
	if err := json.Unmarshal(tb, &tpl); err != nil {
		return nil, err
	}
	var settings map[string]any
	if err := json.Unmarshal(sb, &settings); err != nil {
		return nil, err
	}
	addSwitchesOff(settings, reflect.TypeFor[Settings]())
	if notify, ok := settings["notify"].(map[string]any); ok {
		addSwitchesOff(notify, reflect.TypeFor[NotifySettings]())
	}
	stripSecrets(settings)
	delete(settings, "last_backup") // what happened to this controller's own backup, with its folder: no setting
	delete(settings, "backup_anew") // likewise
	return &configExport{Format: configExportFormat, Outpost: Version, Exported: time.Now().UTC(), Settings: settings, Templates: tpl, NodeLabels: labels}, nil
}

func (c *Controller) handleConfigExport(w http.ResponseWriter, r *http.Request) {
	e, err := c.buildConfigExport()
	if err != nil {
		writeJSON(w, 500, map[string]string{"error": err.Error()})
		return
	}
	b, _ := json.MarshalIndent(e, "", "  ")
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="outpost-config-%s.json"`, time.Now().Format("2006-01-02")))
	w.Write(b)
}

// importedSettingFields lists every Settings field (by json name) and what an import does with it, so that a
// field added later cannot slip through unchecked: TestImportCoversEverySetting fails until it is listed.
// "check" values go through the same rule the Settings page applies (cleanImportedSettingsLocked); "keep" values
// are never taken from a file (secrets are not in it at all, the rest are this controller's own state).
// Where updates and llama.cpp builds come from, and whether they install by themselves, is "keep" too: a
// file must not be able to point a controller at another source of programs.
var importedSettingFields = map[string]string{
	"anthropic_key_enc": "keep", "claude_models": "keep", "claude_models_at": "keep", "hf_token_enc": "keep", "openrouter_key_enc": "keep", "brave_key_enc": "keep", "github_token_enc": "keep", "backup_pass_enc": "keep",
	"last_backup": "keep", "backup_anew": "keep", "monthly_cap_asked": "keep", "model_copies_asked": "keep", "pooling_notice": "keep", "github_hold_version": "keep", "backup_enabled": "keep", "backup_dir": "keep", "run_code_default": "keep", "chat_recall": "keep", "keep_calls": "keep",
	"claude_model": "check", "default_cap_usd": "check", "power_price_kwh": "check", "monthly_cap_usd": "check", "local_only": "check", "own_net": "check", "local_node": "check",
	"wake_for_work": "check", "default_planner": "check", "advisor": "check", "schedules_paused": "check", "auto_order": "check", "openrouter_model": "check",
	"chat_cluster_tools_off": "check", "chat_skills_off": "check", "skills_off": "keep", "chat_web_search": "check", "chat_search_with": "check", "web_search": "check", "web_allow_private": "keep", "connector_oauth": "keep", "connector_programs": "keep",
	"auto_resume_off": "check", "best_of_n": "check", "plan_check": "check", "agent_off": "check", "instructions": "check", "mcp_allow_paid": "keep", "mcp_allow_approve": "keep",
	"memory_off": "check", "keep_model_copies": "check", "setup_wizard": "keep", "model_source": "check", "model_shares": "keep", "model_shares_gone": "keep", "memory_suggest_off": "check", "trusted_proxies": "keep", "api_cors_origins": "keep", "instance_name": "check", "instance_accent": "check",
	"chat_instructions": "check", "chat_personas": "check", "pooling_enabled": "check", "auto_free_off": "check", "github_updates_off": "check",
	"github_auto_install": "keep", "github_check_hours": "check", "github_repo": "keep", "update_host_kind": "keep", "llama_build": "check",
	"llama_repo": "keep", "github_branch": "keep", "sandbox": "check", "searxng_url": "check", "health_amber": "check", "health_red": "check", "idle_unload": "check", "kv_cache": "check",
	"cleanup_days": "check", "cleanup_builds": "check", "placement": "check", "placement_auto_gb": "check", "roles": "check", "notify": "check",
}

// importSideEffects is what must happen after the lock is released, as the Settings handler does it.
type importSideEffects struct {
	poolingOff bool
	localNode  *bool
	kvChanged  bool // the chat cache setting changed: forget every key (controller_kvcache.go)
}

// cleanImportedSettingsLocked puts next (this controller's settings with the file's values laid over them)
// through the rules the Settings handlers use; a value no page could have saved is put back to prev's. c.mu is held.
func (c *Controller) cleanImportedSettingsLocked(next *Settings, prev Settings) (fx importSideEffects) {
	// This controller's own state, never taken from a file.
	next.MonthlyCapAsked, next.ModelCopiesAsked, next.PoolingNotice = prev.MonthlyCapAsked, prev.ModelCopiesAsked, prev.PoolingNotice
	next.GitHubHoldVersion, next.BackupEnabled, next.BackupDir = prev.GitHubHoldVersion, prev.BackupEnabled, prev.BackupDir
	next.LastBackup = prev.LastBackup
	next.RunCodeDefault = prev.RunCodeDefault // a person's own switch, never taken from a file
	next.KeepCalls = prev.KeepCalls           // keeping people's prompts is turned on here by hand, never by a file (callcapture.go)
	// Where programs come from is set on the Updates and Models pages, never by a file.
	next.GitHubRepo, next.UpdateHostKind, next.GitHubBranch, next.GitHubAutoInstall, next.LlamaRepo = prev.GitHubRepo, prev.UpdateHostKind, prev.GitHubBranch, prev.GitHubAutoInstall, prev.LlamaRepo
	next.InstanceName, next.InstanceAccent = cleanInstanceName(next.InstanceName), cleanInstanceAccent(next.InstanceAccent)
	next.ClaudeModels, next.ClaudeModelsAt = prev.ClaudeModels, prev.ClaudeModelsAt // read with this controller's own key
	if !next.knowsClaude(next.ClaudeModel) {
		next.ClaudeModel = prev.ClaudeModel
	}
	if next.DefaultCapUSD <= 0 || next.DefaultCapUSD > 1000 {
		next.DefaultCapUSD = prev.DefaultCapUSD
	}
	if next.PowerPriceKWh < 0 || next.PowerPriceKWh > 1000 {
		next.PowerPriceKWh = prev.PowerPriceKWh
	}
	if next.MonthlyCapUSD < 0 || next.MonthlyCapUSD > 100000 {
		next.MonthlyCapUSD = prev.MonthlyCapUSD
	}
	switch p := next.DefaultPlanner; {
	case p == "auto" || p == "auto_api" || p == "claude" || p == "openrouter" || strings.HasPrefix(p, "node:"):
	default:
		next.DefaultPlanner = prev.DefaultPlanner
	}
	next.Advisor = normAdvisor(next.Advisor)
	next.AutoOrder = normAutoOrder(next.AutoOrder)
	if v, err := normSearxngURL(next.SearxngURL); err == nil {
		next.SearxngURL = v
	} else {
		next.SearxngURL = prev.SearxngURL
	}
	next.OpenRouterModel = strings.TrimSpace(next.OpenRouterModel)
	next.BestOfN = normBestOf(next.BestOfN)
	next.Instructions = clipInstructions(next.Instructions)
	next.ChatInstructions = clipChatInstructions(next.ChatInstructions)
	next.ChatPersonas = cleanPersonas(next.ChatPersonas)
	_, proxies, _ := parseProxyList(next.TrustedProxies)
	next.TrustedProxies = strings.Join(proxies, "\n")
	if v, err := cleanModelSource(next.ModelSource); err == nil {
		next.ModelSource = v
	} else {
		next.ModelSource = prev.ModelSource
	}
	next.APICORSOrigins = normCORSOrigins(next.APICORSOrigins)
	if v := strings.TrimSpace(next.ChatSearchWith); v == "openrouter" || v == "local" {
		next.ChatSearchWith = v
	} else {
		next.ChatSearchWith = ""
	}
	if next.GitHubCheckHours != 0 && (next.GitHubCheckHours < ghMinHours || next.GitHubCheckHours > ghMaxHours) {
		next.GitHubCheckHours = prev.GitHubCheckHours
	}
	if v := normKVMode(next.KVCache); v != "" {
		next.KVCache = v
	} else {
		next.KVCache = prev.KVCache
	}
	if next.Sandbox != "" {
		if v := normSandbox(next.Sandbox); v != "" {
			next.Sandbox = v
		} else {
			next.Sandbox = prev.Sandbox
		}
	}
	// A file may make the sandbox stricter, never weaker ("" is the default, basic).
	if rank := func(m string) int { return strings.Index("off basic strict", effectiveSandbox(m, "")) }; rank(next.Sandbox) < rank(prev.Sandbox) {
		next.Sandbox = prev.Sandbox
	}
	if v := strings.TrimSpace(next.LlamaBuild); v == "" || llamaBuildRe.MatchString(v) {
		next.LlamaBuild = v
	} else {
		next.LlamaBuild = prev.LlamaBuild
	}
	if next.IdleUnload = strings.TrimSpace(next.IdleUnload); next.IdleUnload != "" {
		if _, err := parseIdleDuration(next.IdleUnload); err != nil {
			next.IdleUnload = prev.IdleUnload
		}
	}
	if next.HealthAmber != 0 || next.HealthRed != 0 {
		a, r := healthAmberOf(*next), healthRedOf(*next)
		if a < 1 || r <= a || r > 1000 {
			next.HealthAmber, next.HealthRed = prev.HealthAmber, prev.HealthRed
		}
	}
	if next.CleanupDays < 0 || next.CleanupDays > cleanupMaxDays {
		next.CleanupDays = prev.CleanupDays
	}
	switch next.Placement {
	case "", placeAsk, placeLoaded:
	case placeAuto:
		next.Placement = ""
	default:
		next.Placement = prev.Placement
	}
	if next.PlacementAutoGB != 0 && (next.PlacementAutoGB < 1 || next.PlacementAutoGB > 1000) {
		next.PlacementAutoGB = prev.PlacementAutoGB
	}
	for _, rc := range next.Roles {
		ok := false
		for _, role := range placeRoles {
			ok = ok || rc.Role == role
		}
		if !ok || (rc.Keep != "" && rc.Keep != "always" && rc.Keep != "demand") {
			next.Roles = prev.Roles
			break
		}
	}
	ns := &next.Notify
	ns.NtfyURL, ns.WebhookURL, ns.PublicURL = strings.TrimSpace(ns.NtfyURL), strings.TrimSpace(ns.WebhookURL), strings.TrimSpace(ns.PublicURL)
	if urlOrigin(ns.NtfyURL) != urlOrigin(prev.Notify.NtfyURL) {
		ns.NtfyTokenEnc = "" // the saved access token never follows the file to another server
	}
	if ns.DigestHour < 0 || ns.DigestHour > 24 {
		ns.DigestHour = prev.Notify.DigestHour
	}
	if v, err := checkHeartbeatURL(ns.HeartbeatURL); err == nil {
		ns.HeartbeatURL = v
	} else {
		ns.HeartbeatURL = prev.Notify.HeartbeatURL
	}
	for k := range ns.Events {
		known := false
		for _, e := range notifyEvents {
			known = known || e.ID == k
		}
		if !known {
			delete(ns.Events, k)
		}
	}
	// What the Settings handler does after saving.
	fx.kvChanged = normKVMode(prev.KVCache) != normKVMode(next.KVCache)
	fx.poolingOff = prev.PoolingEnabled != nil && *prev.PoolingEnabled && next.PoolingEnabled != nil && !*next.PoolingEnabled
	if next.LocalNode != prev.LocalNode {
		v := next.LocalNode
		fx.localNode = &v
	}
	return fx
}

// urlOrigin is the scheme and host of an address, in lower case ("" for none).
func urlOrigin(s string) string {
	u, err := url.Parse(strings.TrimSpace(s))
	if err != nil {
		return s
	}
	return strings.ToLower(u.Scheme + "://" + u.Host)
}

// settingsWithFile is cur with a file's values laid over it (taken, and the same encoded as b). It shares nothing with
// cur: decoding into a plain copy writes through its pointers, lists and maps into the settings that are in use, also
// when the file is refused. A list in the file replaces the list here; decoded over it, what an entry leaves out would
// keep the value of the entry that had its place.
func settingsWithFile(cur Settings, taken map[string]any, b []byte) (Settings, error) {
	var next Settings
	own, err := json.Marshal(cur)
	if err != nil {
		return next, err
	}
	if err := json.Unmarshal(own, &next); err != nil {
		return next, err
	}
	none := map[string]any{}
	for k, v := range taken {
		if _, list := v.([]any); list {
			none[k] = nil
		}
	}
	nb, _ := json.Marshal(none)
	if err := json.Unmarshal(nb, &next); err != nil {
		return next, err
	}
	return next, json.Unmarshal(b, &next)
}

// applyConfigImport merges an export into this controller: settings fields in the file replace the same fields
// here after the checks the Settings page makes (secrets stay), templates are added or updated by id, labels are
// applied to nodes with the same id. importer is the person importing: new saved tasks become theirs.
func (c *Controller) applyConfigImport(e *configExport, importer string) (settings, templates, labels int, err error) {
	if e.Format != configExportFormat {
		return 0, 0, 0, fmt.Errorf("this config file has format %d, which this version cannot read: update this controller, or export the file again", e.Format)
	}
	stripSecrets(e.Settings) // a hand-edited file cannot plant keys either
	// "keep" settings are never taken from a file: leave them out before the
	// file is laid over this controller's settings, so a keep field added to
	// the table later cannot slip through either.
	// Only names spelled exactly as in the table: the decoder below would also match "Sandbox" or
	// "SANDBOX" to a field, past any rule that goes by the name.
	taken := make(map[string]any, len(e.Settings))
	for k, v := range e.Settings {
		if importedSettingFields[k] == "check" {
			taken[k] = v
		}
	}
	b, err := json.Marshal(taken)
	if err != nil {
		return
	}
	// Saved tasks first, outside the lock (the checks read settings, projects and accounts themselves).
	importer = ownerID(importer)
	type prepared struct {
		t         *Template
		headlessK bool // the saved task may run unattended
	}
	var prep []prepared
	for _, t := range e.Templates {
		if t == nil || t.ID == "" {
			continue
		}
		if t.Request.Project != "" && c.getProject(t.Request.Project) == nil {
			t.Request.Project = "" // a project of the other cluster
		}
		if c.plannerGone(t.Request.Planner) {
			t.Request.Planner = "auto" // and a node of it: a node here plans instead, never a paid default
		}
		c.mu.Lock()
		owner := importer
		if old := c.templateLocked(t.ID); old != nil {
			owner = ownerID(old.Owner)
		}
		c.mu.Unlock()
		prep = append(prep, prepared{t, !t.Headless || c.scheduleAllowed(t.Request, owner) == nil})
	}
	var fx importSideEffects
	capChanged := false
	// Before the rest changes: a failed import changes nothing. A file can carry local-only mode, which handleConfigImport
	// pushes to the nodes; an import may change where notifications go, so links already sent stop working.
	if err = c.saveSettings(func(s *Settings) error {
		next, err := settingsWithFile(*s, taken, b)
		if err != nil {
			return fmt.Errorf("settings: %w", err)
		}
		fx = c.cleanImportedSettingsLocked(&next, c.settings)
		capChanged = next.MonthlyCapUSD != s.MonthlyCapUSD
		*s = next
		return nil
	}, c.nt.dropActs); err != nil {
		return
	}
	c.mu.Lock()
	settings = len(taken) // the others are this controller's own and stay as they were
	for _, pr := range prep {
		t := pr.t
		if t.Schedule != nil {
			if t.Schedule.check() != nil {
				t.Schedule, t.NextRun = nil, nil
			} else {
				n := t.Schedule.next(time.Now())
				t.NextRun = &n
			}
		}
		if !pr.headlessK {
			t.Headless = false
		}
		if old := c.templateLocked(t.ID); old != nil {
			// What the file may change is the task itself; who owns it, when it ran and its history stay.
			old.Name, old.Request, old.Schedule, old.NextRun = t.Name, t.Request, t.Schedule, t.NextRun
			old.Headless = t.Headless
			if t.Paused != nil && old.Paused == nil {
				old.Paused = t.Paused
			}
		} else {
			c.templates = append(c.templates, &Template{ID: t.ID, Owner: importer, Name: t.Name, Request: t.Request, Created: time.Now(),
				Schedule: t.Schedule, NextRun: t.NextRun, Headless: t.Headless, Paused: t.Paused}) // no history, no chain: those ids belong to the other cluster
		}
		templates++
	}
	for id, nc := range e.NodeLabels {
		if n := c.nodes[id]; n != nil {
			n.Labels = normLabels(nc.Labels)
			labels++
		}
	}
	c.saveTemplatesLocked()
	c.saveNodesLocked()
	c.mu.Unlock()
	c.templatesSavedNow()
	c.nodesSavedNow()
	if capChanged {
		c.wakeMonthlyPaused()
	}
	if fx.kvChanged {
		go c.kvForgetAll()
	}
	if fx.poolingOff {
		c.disablePooling()
	}
	if fx.localNode != nil {
		if *fx.localNode {
			c.startLocalNode()
		} else {
			c.stopLocalNode()
		}
	}
	return
}

func (c *Controller) handleConfigImport(w http.ResponseWriter, r *http.Request) {
	var e configExport
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4<<20)).Decode(&e); err != nil {
		writeJSON(w, 400, map[string]string{"error": "not an Outpost config file: " + err.Error()})
		return
	}
	s, t, l, err := c.applyConfigImport(&e, c.me(r).ID)
	if err != nil {
		writeJSON(w, 400, map[string]string{"error": err.Error()})
		return
	}
	c.pushNodeSettings()
	writeJSON(w, 200, map[string]int{"settings": s, "templates": t, "labels": l})
}
