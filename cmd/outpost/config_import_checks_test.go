package main

import (
	"reflect"
	"strings"
	"testing"

	"outpost/internal/netguard"
	"time"
)

func TestImportCoversEverySetting(t *testing.T) {
	seen := map[string]bool{}
	rt := reflect.TypeOf(Settings{})
	for i := 0; i < rt.NumField(); i++ {
		name, _, _ := strings.Cut(rt.Field(i).Tag.Get("json"), ",")
		seen[name] = true
		if importedSettingFields[name] == "" {
			t.Errorf("Settings field %q is not in importedSettingFields: say whether an import checks it or keeps this controller's value", name)
		}
	}
	for name := range importedSettingFields {
		if !seen[name] {
			t.Errorf("importedSettingFields lists %q, which is not a Settings field", name)
		}
	}
}

// The answer said "10 settings imported" for a file of which this controller keeps its own proxies and origins.
func TestImportCountsWhatItTook(t *testing.T) {
	defer netguard.SetOn(false) // the import turns local-only mode on for the whole process: later tests must not inherit it
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	n, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: map[string]any{
		"health_amber": 5, "local_only": true, "trusted_proxies": []string{"192.0.2.1/32"}, "api_cors_origins": []string{"https://app.example.local"}, "no_such_setting": 1,
	}}, "")
	if err != nil || n != 2 || !c.settings.LocalOnly || len(c.settings.TrustedProxies) != 0 {
		t.Errorf("%d counted, %v, %+v", n, err, c.settings.TrustedProxies)
	}
}

func TestImportPutsBadSettingsBack(t *testing.T) {
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	c.settings.DefaultCapUSD = 5
	c.settings.ClaudeModel = "claude-opus-5-5"
	c.settings.MonthlyCapAsked = true
	c.settings.GitHubHoldVersion = "1.2.3"
	c.settings.BackupEnabled = false
	_, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: map[string]any{
		"claude_model": "nonsense", "default_cap_usd": 99999, "default_planner": "bogus", "llama_build": "not a tag",
		"idle_unload": "soon", "sandbox": "wild", "health_amber": 50, "health_red": 10, "github_check_hours": 100000,
		"placement": "weird", "monthly_cap_asked": false, "github_hold_version": "", "backup_enabled": true,
		"best_of_n": "lots", "chat_search_with": "x", "instructions": strings.Repeat("a", 100000),
		"notify": map[string]any{"digest_hour": 99, "events": map[string]bool{"question": true, "made_up": true}},
	}}, "")
	if err != nil {
		t.Fatal(err)
	}
	s := c.settings
	switch {
	case s.ClaudeModel != "claude-opus-5-5", s.DefaultCapUSD != 5:
		t.Errorf("model or cap taken from the file: %q %v", s.ClaudeModel, s.DefaultCapUSD)
	case s.DefaultPlanner != "auto":
		t.Errorf("planner = %q", s.DefaultPlanner)
	case s.LlamaBuild != "" || s.IdleUnload != "" || s.Sandbox != "" || s.Placement != "":
		t.Errorf("a bad value got through: %+v", s)
	case s.HealthAmber != 0 || s.HealthRed != 0:
		t.Errorf("health thresholds %d/%d should be put back", s.HealthAmber, s.HealthRed)
	case s.GitHubCheckHours != 0:
		t.Errorf("check hours %d", s.GitHubCheckHours)
	case !s.MonthlyCapAsked || s.GitHubHoldVersion != "1.2.3" || s.BackupEnabled:
		t.Errorf("this controller's own state was overwritten: %+v", s)
	case s.BestOfN == "lots" || s.ChatSearchWith != "":
		t.Errorf("best_of_n %q chat_search_with %q", s.BestOfN, s.ChatSearchWith)
	case len(s.Instructions) >= 100000:
		t.Errorf("instructions not clipped: %d", len(s.Instructions))
	case s.Notify.DigestHour != 0 || s.Notify.Events["made_up"] || !s.Notify.Events["question"]:
		t.Errorf("notify not cleaned: %+v", s.Notify)
	}
}

func TestImportKeepsSavedTaskOwnerAndHistory(t *testing.T) {
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	now := time.Now()
	c.templates = []*Template{{ID: "tpl_a", Owner: "u_bob", Name: "old", Created: now.Add(-time.Hour), Runs: []TplRun{{}}, LastTask: "t_1"}}
	imp := &configExport{Format: configExportFormat, Templates: []*Template{
		{ID: "tpl_a", Owner: "u_evil", Name: "renamed", Request: createReq{Project: "no-such"}, Runs: []TplRun{{}, {}}, LastTask: "t_other"},
		{ID: "tpl_new", Owner: "u_evil", Name: "fresh", Then: "tpl_elsewhere", LastTask: "t_x", Runs: []TplRun{{}}},
	}}
	if _, tpl, _, err := c.applyConfigImport(imp, "u_alice"); err != nil || tpl != 2 {
		t.Fatalf("import: %d %v", tpl, err)
	}
	a, n := c.templateLocked("tpl_a"), c.templateLocked("tpl_new")
	if a.Owner != "u_bob" || a.Name != "renamed" || len(a.Runs) != 1 || a.LastTask != "t_1" || a.Request.Project != "" {
		t.Errorf("existing saved task: %+v", a)
	}
	if n.Owner != "u_alice" || n.Then != "" || n.LastTask != "" || len(n.Runs) != 0 {
		t.Errorf("new saved task: %+v", n)
	}
}

// AU-4: every setting the table marks "keep" stays as it was, whatever the file says.
func TestImportKeepsEveryKeepSetting(t *testing.T) {
	c := &Controller{settings: defaultSettings(), dataDir: t.TempDir(), nodes: map[string]*NodeRec{}}
	before := c.settings
	file := map[string]any{}
	rt := reflect.TypeOf(Settings{})
	fields := map[string]int{}
	for i := 0; i < rt.NumField(); i++ {
		name := strings.Split(rt.Field(i).Tag.Get("json"), ",")[0]
		if importedSettingFields[name] != "keep" {
			continue
		}
		fields[name] = i
		// A value of the field's kind that differs from the one held now.
		cur := reflect.ValueOf(before).Field(i)
		switch cur.Kind() {
		case reflect.Bool:
			file[name] = !cur.Bool()
		case reflect.Int, reflect.Int64:
			file[name] = cur.Int() + 7
		case reflect.String:
			file[name] = cur.String() + "changed"
		case reflect.Slice:
			if cur.Type().Elem().Kind() == reflect.String {
				file[name] = []string{"changed"}
			} else {
				file[name] = []map[string]any{{"name": "changed", "path": "/mnt/changed"}}
			}
		case reflect.Pointer:
			file[name] = map[string]any{"file": "changed"}
		default:
			t.Fatalf("%s: add a case for kind %s", name, cur.Kind())
		}
	}
	for _, name := range []string{"chat_recall", "skills_off", "connector_oauth", "setup_wizard", "model_shares"} {
		if _, ok := file[name]; !ok {
			t.Fatalf("%s is not exercised", name)
		}
	}
	if _, _, _, err := c.applyConfigImport(&configExport{Format: configExportFormat, Settings: file}, ""); err != nil {
		t.Fatal(err)
	}
	for name, i := range fields {
		was, now := reflect.ValueOf(before).Field(i).Interface(), reflect.ValueOf(c.settings).Field(i).Interface()
		if !reflect.DeepEqual(was, now) {
			t.Errorf("%s was taken from the file: %v -> %v", name, was, now)
		}
	}
}
