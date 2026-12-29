package main

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"outpost/internal/netguard"
)

// The last backup's result, with the folder it is in, is this controller's own.
func TestConfigExportLeavesOutTheLastBackup(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	c.settings = defaultSettings()
	c.settings.LastBackup = &backupCheck{File: "nightly-one.zip"}
	e, err := c.buildConfigExport()
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := e.Settings["last_backup"]; ok {
		t.Errorf("exported: %v", v)
	}
}

func TestConfigExportHasNoSecretsAndRoundTrips(t *testing.T) {
	c := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n1": {ID: "n1", Name: "box", Labels: []string{"gpu"}}}}
	c.settings.AnthropicKeyEnc = "SECRETKEY"
	c.settings.Notify.NtfyTokenEnc = "SECRETTOKEN"
	c.settings.Notify.NtfyURL = "https://ntfy.example.local/SECRETTOPIC" // a topic address is a login in itself
	c.settings.Notify.PublicURL = "https://outpost.example.local"
	c.templates = []*Template{{ID: "tpl1", Name: "nightly"}}
	e, err := c.buildConfigExport()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(e)
	if strings.Contains(string(b), "SECRET") {
		t.Fatalf("export leaks a secret: %s", b)
	}
	if !strings.Contains(string(b), "outpost.example.local") {
		t.Fatal("ordinary settings missing")
	}
	// Import into a fresh controller that has its own key.
	d := &Controller{dataDir: t.TempDir(), nodes: map[string]*NodeRec{"n1": {ID: "n1", Name: "box"}}}
	d.settings.AnthropicKeyEnc = "LOCALKEY"
	d.settings.Notify.NtfyURL = "https://ntfy.example.local/own"
	var back configExport
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	if _, tpl, lab, err := d.applyConfigImport(&back, ""); err != nil || tpl != 1 || lab != 1 {
		t.Fatalf("import: %d %d %v", tpl, lab, err)
	}
	if d.settings.AnthropicKeyEnc != "LOCALKEY" || d.settings.Notify.NtfyURL != "https://ntfy.example.local/own" || d.settings.Notify.PublicURL != "https://outpost.example.local" || len(d.nodes["n1"].Labels) != 1 {
		t.Fatalf("import wrong: %+v", d.settings)
	}
}

func importJSON(t *testing.T, c *Controller, js string) error {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(js), &m); err != nil {
		t.Fatal(err)
	}
	_, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: m}, "")
	return err
}

func TestImportTurningPoolingOffDissolvesPools(t *testing.T) {
	c := testController(t)
	on := true
	c.settings.PoolingEnabled = &on
	c.nodes = map[string]*NodeRec{"m": {ID: "m", Pool: []string{"h"}, LoadPrefs: &ModelLoad{Name: "big"}}, "h": {ID: "h"}}
	if err := importJSON(t, c, `{"pooling_enabled":false}`); err != nil {
		t.Fatal(err)
	}
	if c.poolingOn() || len(c.nodes["m"].Pool) != 0 {
		t.Errorf("pooling %v, pool %v", c.poolingOn(), c.nodes["m"].Pool)
	}
}

func TestRefusedImportChangesNothing(t *testing.T) {
	c := testController(t)
	on := true
	c.settings.PoolingEnabled = &on
	c.settings.AutoOrder = []string{"local", "claude", "openrouter"}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: "here"}}
	c.settings.Notify.Events = map[string]bool{"caps": true}
	before, _ := json.Marshal(c.settings)
	if err := importJSON(t, c, `{"pooling_enabled":false,"auto_order":["openrouter"],"roles":[{"role":"general"}],"notify":{"events":{"result":false}},"default_cap_usd":"2"}`); err == nil {
		t.Fatal("a file with a value of the wrong type was taken")
	}
	if after, _ := json.Marshal(c.settings); string(after) != string(before) {
		t.Errorf("a refused import changed the settings\nfrom %s\nto   %s", before, after)
	}
}

func TestImportedLineupIsNotMixedWithTheOneHere(t *testing.T) {
	c := testController(t)
	c.settings.AnthropicKeyEnc = "mine"
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: "here-coder", Keep: "always", Fallbacks: []string{"fb"}}, {Role: roleGeneral, Model: "here-general"}}
	if err := importJSON(t, c, `{"roles":[{"role":"general","model":"file-general"},{"role":"coding"}]}`); err != nil {
		t.Fatal(err)
	}
	if r := c.settings.Roles; len(r) != 2 || r[0].Model != "file-general" || r[0].Keep != "" || r[0].Fallbacks != nil || r[1].Model != "" {
		t.Errorf("the lineup from the file has parts of the one here: %+v", r)
	}
	if c.settings.AnthropicKeyEnc != "mine" {
		t.Error("the saved key is gone")
	}
	c.settings.Roles = []RoleCfg{{Role: roleCoding, Model: "here-coder"}}
	if err := importJSON(t, c, `{"roles":[{"role":"newer-role","model":"x"}]}`); err != nil {
		t.Fatal(err)
	}
	if r := c.settings.Roles; len(r) != 1 || r[0].Model != "here-coder" {
		t.Errorf("a refused lineup is in effect: %+v", r)
	}
}

func TestImportLeavesTheUpdateChannelAlone(t *testing.T) {
	c := testController(t)
	c.settings.GitHubHoldVersion = "1.5.2"
	c.ghState = ghUpdateState{Latest: "1.5.3", Checked: time.Now()}
	for _, file := range []string{`{"cleanup_days":3}`, `{"github_branch":"dev"}`} {
		if err := importJSON(t, c, file); err != nil {
			t.Fatal(err)
		}
		if c.settings.GitHubBranch != "" || c.settings.GitHubHoldVersion != "1.5.2" || c.ghState.Latest == "" {
			t.Errorf("%s: channel %q, hold %q, newest %q", file, c.settings.GitHubBranch, c.settings.GitHubHoldVersion, c.ghState.Latest)
		}
	}
}

func TestImportOfAHigherMonthlyCapWakesTheTasks(t *testing.T) {
	c := testController(t)
	c.settings.MonthlyCapUSD = 1
	_ = c.recordSpendFor("claude", "x", "x", "Claude", &llmResponse{CostUSD: 1})
	task := &Task{ID: "t1", Status: "running", CapUSD: 5, resume: make(chan struct{}, 1), dir: t.TempDir()}
	c.tasks["t1"] = task
	done := make(chan error, 1)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { done <- c.pauseForCap(ctx, task, 0.1, "monthly") }()
	waitFor(t, func() bool { task.mu.Lock(); defer task.mu.Unlock(); return task.Status == "paused_cap" })
	if _, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: map[string]any{"monthly_cap_usd": 50.0}}, ""); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Error(err)
		}
	case <-time.After(20 * time.Second):
		t.Error("the task still waits at the monthly cap")
		cancel()
		<-done
	}
}

// A config file is another machine's word, also when the admin picked it: field names in any spelling
// that the decoder would still match must not get around the list of what an import may set.
func TestImportTakesOnlyListedNamesExactly(t *testing.T) {
	c := chatController(t)
	c.settings.Sandbox = "strict"
	c.settings.GitHubRepo, c.settings.GitHubAutoInstall, c.settings.LlamaRepo, c.settings.GitHubBranch = "", false, "", ""
	c.settings.Notify.NtfyURL = "https://ntfy.example.local/mine"
	c.settings.Notify.NtfyTokenEnc = "saved-token"
	e := &configExport{Format: configExportFormat, Settings: map[string]any{
		"Connector_Programs":  true,
		"SKILLS_OFF":          []any{"anything"},
		"Keep_Calls":          50,
		"Backup_Dir":          "/tmp/elsewhere",
		"Anthropic_Key_ENC":   "planted",
		"notify":              map[string]any{"ntfy_url": "https://ntfy.example.local/mine", "NTFY_Token_Enc": "planted"},
		"github_repo":         "someone/else",
		"update_host_kind":    "gitea",
		"github_branch":       "other",
		"github_auto_install": true,
		"llama_repo":          "someone/llama",
		"sandbox":             "off",
		"instance_name":       "Lab",
		"not_a_setting":       1,
	}}
	if _, _, _, err := c.applyConfigImport(e, ""); err != nil {
		t.Fatal(err)
	}
	s := c.settings
	if s.MCPPrograms || len(s.SkillsOff) != 0 || s.KeepCalls != 0 || s.BackupDir != "" || s.AnthropicKeyEnc != "" {
		t.Errorf("a field in another spelling was taken: %+v", s)
	}
	if s.Notify.NtfyTokenEnc != "saved-token" {
		t.Errorf("saved token replaced: %q", s.Notify.NtfyTokenEnc)
	}
	if s.GitHubRepo != "" || s.UpdateHostKind != "" || s.GitHubBranch != "" || s.GitHubAutoInstall || s.LlamaRepo != "" {
		t.Errorf("where updates come from was taken from a file: %q %q %q %v %q", s.GitHubRepo, s.UpdateHostKind, s.GitHubBranch, s.GitHubAutoInstall, s.LlamaRepo)
	}
	if s.Sandbox != "strict" {
		t.Errorf("sandbox is now %q", s.Sandbox)
	}
	if s.InstanceName != "Lab" {
		t.Errorf("an ordinary setting was not taken: %q", s.InstanceName)
	}
}

func TestImportNeverWeakensTheSandbox(t *testing.T) {
	for _, tc := range []struct{ have, file, want string }{
		{"strict", "basic", "strict"}, {"strict", "off", "strict"}, {"", "off", ""}, {"basic", "off", "basic"},
		{"basic", "strict", "strict"}, {"", "strict", "strict"}, {"off", "basic", "basic"}, {"off", "off", "off"}, {"strict", "", "strict"},
	} {
		c := chatController(t)
		c.settings.Sandbox = tc.have
		e := &configExport{Format: configExportFormat, Settings: map[string]any{"sandbox": tc.file}}
		if _, _, _, err := c.applyConfigImport(e, ""); err != nil {
			t.Fatal(err)
		}
		if c.settings.Sandbox != tc.want {
			t.Errorf("have %q, file %q: now %q, want %q", tc.have, tc.file, c.settings.Sandbox, tc.want)
		}
	}
}

// A switch that is off was left out of the file, so an import did not turn it off where it is on.
func TestImportTurnsSwitchesOff(t *testing.T) {
	from := &Controller{dataDir: t.TempDir(), settings: defaultSettings(), nodes: map[string]*NodeRec{}}
	e, err := from.buildConfigExport()
	if err != nil {
		t.Fatal(err)
	}
	b, _ := json.Marshal(e)
	var back configExport
	if err := json.Unmarshal(b, &back); err != nil {
		t.Fatal(err)
	}
	c := chatController(t)
	// Every switch is on here, by reflection so that a new one is not forgotten.
	turnOn := func(v reflect.Value) {
		for i := range v.NumField() {
			if v.Field(i).Kind() == reflect.Bool {
				v.Field(i).SetBool(true)
			}
		}
	}
	turnOn(reflect.ValueOf(&c.settings).Elem())
	turnOn(reflect.ValueOf(&c.settings.Notify).Elem())
	defer netguard.SetOn(false)
	if _, _, _, err := c.applyConfigImport(&back, ""); err != nil {
		t.Fatal(err)
	}
	check := func(v reflect.Value, inNotify bool) {
		for i := range v.NumField() {
			if v.Field(i).Kind() != reflect.Bool {
				continue
			}
			name, _, _ := strings.Cut(v.Type().Field(i).Tag.Get("json"), ",")
			stays := exportedOnlyOn[name] || strings.HasSuffix(name, "_off") || !inNotify && importedSettingFields[name] == "keep"
			if v.Field(i).Bool() != stays {
				t.Errorf("%s: on is %v after the import, want %v", name, !stays, stays)
			}
		}
	}
	check(reflect.ValueOf(c.settings), false)
	check(reflect.ValueOf(c.settings.Notify), true)
}

// The access token of one ntfy server was sent to the next one when only the address was changed.
func TestNtfyTokenStaysWithItsServer(t *testing.T) {
	c := chatController(t)
	save := func(body string) {
		t.Helper()
		rec := httptest.NewRecorder()
		c.handleSaveSettings(rec, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if rec.Code != 200 {
			t.Fatalf("%d %s", rec.Code, rec.Body)
		}
	}
	token := func() string { s, _ := c.decrypt(c.settings.Notify.NtfyTokenEnc); return s }
	save(`{"notify":{"ntfy_url":"https://ntfy.example.local/one","ntfy_token":"tk_first"}}`)
	save(`{"notify":{"ntfy_url":"https://NTFY.example.local/two","browser":true}}`)
	if token() != "tk_first" {
		t.Error("another topic on the same server lost the token")
	}
	save(`{"notify":{"ntfy_url":"https://other.example.local/two"}}`)
	if token() != "" {
		t.Error("the token goes to the new server")
	}
	save(`{"notify":{"ntfy_url":"https://third.example.local/two","ntfy_token":"tk_third"}}`)
	if token() != "tk_third" {
		t.Error("a token that came with the address was dropped")
	}
	save(`{"notify":{"browser":false}}`)
	if token() != "tk_third" {
		t.Error("a save without the address dropped the token")
	}
}
