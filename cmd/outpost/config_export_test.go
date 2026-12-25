package main

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"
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

func TestImportOfAnotherChannelDropsTheHold(t *testing.T) {
	c := testController(t)
	c.settings.GitHubHoldVersion = "1.5.2"
	c.ghState = ghUpdateState{Latest: "1.5.3", Checked: time.Now()}
	if err := importJSON(t, c, `{"cleanup_days":3}`); err != nil || c.settings.GitHubHoldVersion != "1.5.2" || c.ghState.Latest == "" {
		t.Fatalf("an import without a channel changed the updates: %v", err)
	}
	if err := importJSON(t, c, `{"github_branch":"dev"}`); err != nil {
		t.Fatal(err)
	}
	if c.settings.GitHubBranch != "dev" || c.settings.GitHubHoldVersion != "" || c.ghState.Latest != "" {
		t.Errorf("channel %q, hold %q, newest %q", c.settings.GitHubBranch, c.settings.GitHubHoldVersion, c.ghState.Latest)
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
