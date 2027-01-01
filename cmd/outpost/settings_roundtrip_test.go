package main

// Every field of the settings form (settings_form.go), sent through the save and read back:
//
//  1. every field of the form has a line in settingsFormCases (a new one fails the test until it has);
//  2. a field that is sent arrives: in the live settings, and in settings.json, and no other setting changes with it;
//  3. a save that the disk refuses answers 500 and leaves the live settings exactly as they were.

import (
	"bytes"
	"encoding/json"
	"net"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"

	"outpost/internal/netguard"
)

// settingsFormCase is one field of the form: a body that sets it, the key of settings.json where it arrives and
// the value expected there ("*" for anything but empty: an encrypted key, a cleaned address). skip says why a
// field is not sent here.
type settingsFormCase struct {
	body, key, want string
	skip            string
}

var settingsFormCases = map[string]settingsFormCase{
	"anthropic_key":       {body: `{"anthropic_key":"sk-test"}`, key: "anthropic_key_enc", want: "*"},
	"hf_token":            {body: `{"hf_token":"hf_test"}`, key: "hf_token_enc", want: "*"},
	"openrouter_key":      {body: `{"openrouter_key":"or-test"}`, key: "openrouter_key_enc", want: "*"},
	"brave_key":           {body: `{"brave_key":"br-test"}`, key: "brave_key_enc", want: "*"},
	"github_token":        {body: `{"github_token":"gh-test"}`, key: "github_token_enc", want: "*"},
	"claude_model":        {skip: "only a model the saved list knows is taken (claude_settings_test.go)"},
	"local_node":          {skip: "true starts a node on this machine (controller_localnode tests)"},
	"connector_programs":  {skip: "a change starts work on the nodes in the background (controller_mcp tests)"},
	"default_cap_usd":     {body: `{"default_cap_usd":7.5}`, key: "default_cap_usd", want: `7.5`},
	"local_only":          {body: `{"local_only":true}`, key: "local_only", want: `true`},
	"own_net":             {body: `{"own_net":"off"}`, key: "own_net", want: `"off"`},
	"wake_for_work":       {body: `{"wake_for_work":true}`, key: "wake_for_work", want: `true`},
	"advisor":             {body: `{"advisor":"model:big-one"}`, key: "advisor", want: `"model:big-one"`},
	"default_planner":     {body: `{"default_planner":"claude"}`, key: "default_planner", want: `"claude"`},
	"auto_order":          {body: `{"auto_order":["claude","local"]}`, key: "auto_order", want: `["claude","local"]`},
	"health_amber":        {body: `{"health_amber":4,"health_red":9}`, key: "health_amber", want: `4`},
	"health_red":          {body: `{"health_amber":4,"health_red":9}`, key: "health_red", want: `9`},
	"searxng_url":         {body: `{"searxng_url":"https://search.example.local"}`, key: "searxng_url", want: "*"},
	"openrouter_model":    {body: `{"openrouter_model":"example/model"}`, key: "openrouter_model", want: `"example/model"`},
	"notify":              {body: `{"notify":{"browser":true,"ntfy_url":"https://ntfy.example.local/topic","digest_hour":7}}`, key: "notify.ntfy_url", want: `"https://ntfy.example.local/topic"`},
	"auto_resume":         {body: `{"auto_resume":false}`, key: "auto_resume_off", want: `true`},
	"best_of_n":           {body: `{"best_of_n":"all"}`, key: "best_of_n", want: `"all"`},
	"plan_check":          {body: `{"plan_check":true}`, key: "plan_check", want: `true`},
	"instructions":        {body: `{"instructions":"Use tabs."}`, key: "instructions", want: `"Use tabs."`},
	"chat_instructions":   {body: `{"chat_instructions":"Be brief."}`, key: "chat_instructions", want: `"Be brief."`},
	"chat_personas":       {body: `{"chat_personas":[{"name":"Tutor","text":"Explain each step."}]}`, key: "chat_personas", want: "*"},
	"api_cors_origins":    {body: `{"api_cors_origins":["https://app.example.local"]}`, key: "api_cors_origins", want: `["https://app.example.local"]`},
	"instance_name":       {body: `{"instance_name":"Lab"}`, key: "instance_name", want: `"Lab"`},
	"instance_accent":     {body: `{"instance_accent":"ACCENT"}`, key: "instance_accent", want: `"ACCENT"`},
	"trusted_proxies":     {body: `{"trusted_proxies":"192.0.2.1"}`, key: "trusted_proxies", want: `"192.0.2.1/32"`},
	"mcp_allow_paid":      {body: `{"mcp_allow_paid":true}`, key: "mcp_allow_paid", want: `true`},
	"mcp_allow_approve":   {body: `{"mcp_allow_approve":true}`, key: "mcp_allow_approve", want: `true`},
	"memory_on":           {body: `{"memory_on":false}`, key: "memory_off", want: `true`},
	"keep_model_copies":   {body: `{"keep_model_copies":true}`, key: "keep_model_copies", want: `true`},
	"setup_wizard_done":   {body: `{"setup_wizard_done":true}`, key: "setup_wizard", want: `"done"`},
	"model_source":        {body: `{"model_source":"https://mirror.example.local"}`, key: "model_source", want: "*"},
	"memory_suggest":      {body: `{"memory_suggest":false}`, key: "memory_suggest_off", want: `true`},
	"web_search":          {body: `{"web_search":true}`, key: "web_search", want: `true`},
	"chat_web_search":     {body: `{"chat_web_search":true}`, key: "chat_web_search", want: `true`},
	"chat_cluster_tools":  {body: `{"chat_cluster_tools":false}`, key: "chat_cluster_tools_off", want: `true`},
	"chat_skills":         {body: `{"chat_skills":false}`, key: "chat_skills_off", want: `true`},
	"chat_search_with":    {body: `{"chat_search_with":"local"}`, key: "chat_search_with", want: `"local"`},
	"agent_mode":          {body: `{"agent_mode":false}`, key: "agent_off", want: `true`},
	"web_allow_private":   {body: `{"web_allow_private":true}`, key: "web_allow_private", want: `true`},
	"connector_oauth":     {body: `{"connector_oauth":true}`, key: "connector_oauth", want: `true`},
	"pooling_enabled":     {body: `{"pooling_enabled":true}`, key: "pooling_enabled", want: `true`},
	"auto_free":           {body: `{"auto_free":false}`, key: "auto_free_off", want: `true`},
	"github_updates":      {body: `{"github_updates":false}`, key: "github_updates_off", want: `true`},
	"github_auto_install": {body: `{"github_auto_install":true}`, key: "github_auto_install", want: `true`},
	"github_check_hours":  {body: `{"github_check_hours":7}`, key: "github_check_hours", want: `7`},
	"github_repo":         {body: `{"github_repo":"example/outpost"}`, key: "github_repo", want: `"example/outpost"`},
	"update_host_kind":    {body: `{"github_repo":"https://git.example.local/example/outpost","update_host_kind":"gitea"}`, key: "update_host_kind", want: `"gitea"`},
	"llama_build":         {body: `{"llama_build":"b6789"}`, key: "llama_build", want: `"b6789"`},
	"llama_repo":          {body: `{"llama_repo":"example/llama.cpp"}`, key: "llama_repo", want: `"example/llama.cpp"`},
	"kv_cache":            {skip: "a change makes every chat start with a new key, in the background (controller_kvcache_test.go)"},
	"idle_unload":         {body: `{"idle_unload":"30m"}`, key: "idle_unload", want: `"30m"`},
	"keep_calls":          {body: `{"keep_calls":10}`, key: "keep_calls", want: `10`},
	"sandbox":             {body: `{"sandbox":"strict"}`, key: "sandbox", want: `"strict"`},
}

// settingsFormTags are the json names of the form's fields.
func settingsFormTags(t *testing.T) []string {
	t.Helper()
	var out []string
	for f := range reflect.TypeFor[settingsForm]().Fields() {
		name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
		if name == "" {
			t.Errorf("%s of the settings form has no json name", f.Name)
		}
		out = append(out, name)
	}
	return out
}

func TestEverySettingsFormFieldHasACase(t *testing.T) {
	tags := settingsFormTags(t)
	if len(tags) < 40 {
		t.Fatalf("read %d fields of the settings form; the test is not reading it", len(tags))
	}
	have := map[string]bool{}
	for _, tag := range tags {
		have[tag] = true
		if _, ok := settingsFormCases[tag]; !ok {
			t.Errorf("the settings form has %q, which has no line in settingsFormCases (settings_roundtrip_test.go)", tag)
		}
	}
	for tag := range settingsFormCases {
		if !have[tag] {
			t.Errorf("settingsFormCases has %q, which the settings form no longer has: take the line out", tag)
		}
	}
}

// settingsController is a controller with a data folder of its own and its settings loaded.
func settingsController(t *testing.T) *Controller {
	t.Helper()
	c := diskFullController(t)
	t.Cleanup(func() { netguard.SetOn(false); setTrustedProxies("") })
	return c
}

// settingAt is the value at key ("a" or "a.b") of the settings as JSON, "" when it is not there.
func settingAt(t *testing.T, settingsJSON []byte, key string) string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(settingsJSON, &m); err != nil {
		t.Fatal(err)
	}
	head, rest, nested := strings.Cut(key, ".")
	v := m[head]
	if nested && v != nil {
		return settingAt(t, v, rest)
	}
	var tight bytes.Buffer
	if v == nil || json.Compact(&tight, v) != nil {
		return string(v)
	}
	return tight.String()
}

func liveSettings(t *testing.T, c *Controller) []byte {
	t.Helper()
	c.mu.Lock()
	defer c.mu.Unlock()
	b, err := json.Marshal(c.settings)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func settingsCaseBody(tag string, x settingsFormCase) (body, want string) {
	if tag != "instance_accent" {
		return x.body, x.want
	}
	accent := ""
	for a := range instanceAccents { // any accent the controller knows
		if accent == "" || a < accent {
			accent = a
		}
	}
	return strings.ReplaceAll(x.body, "ACCENT", accent), strings.ReplaceAll(x.want, "ACCENT", accent)
}

func TestSettingsFormRoundTrip(t *testing.T) {
	for tag, x := range settingsFormCases {
		if x.skip != "" {
			continue
		}
		t.Run(tag, func(t *testing.T) {
			c := settingsController(t)
			body, want := settingsCaseBody(tag, x)
			if before := settingAt(t, liveSettings(t, c), x.key); want != "*" && before == want {
				t.Fatalf("%s is %s before the save: the case proves nothing, pick another value", x.key, before)
			}
			w := httptest.NewRecorder()
			c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
			if w.Code != 200 {
				t.Fatalf("saving %s answered %d: %s", body, w.Code, w.Body.String())
			}
			onDisk, err := os.ReadFile(c.settingsPath())
			if err != nil {
				t.Fatal(err)
			}
			for where, b := range map[string][]byte{"the live settings": liveSettings(t, c), "settings.json": onDisk} {
				got := settingAt(t, b, x.key)
				if want == "*" && (got == "" || got == `""` || got == "null" || got == "[]") {
					t.Errorf("%s: %s is empty after saving %s", where, x.key, body)
				} else if want != "*" && got != want {
					t.Errorf("%s: %s is %q after saving %s, want %s", where, x.key, got, body, want)
				}
			}
		})
	}
}

// TestRefusedSettingsSaveChangesNothing sends every field while the disk refuses the save.
func TestRefusedSettingsSaveChangesNothing(t *testing.T) {
	for tag, x := range settingsFormCases {
		if x.skip != "" {
			continue
		}
		t.Run(tag, func(t *testing.T) {
			c := settingsController(t)
			if err := saveSettingsNow(c); err != nil { // so there is a last saved state to go back to
				t.Fatal(err)
			}
			before := liveSettings(t, c)
			repair := breakDisk(t, c)
			defer repair()
			body, _ := settingsCaseBody(tag, x)
			w := httptest.NewRecorder()
			c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
			if w.Code != 500 {
				t.Fatalf("saving %s on a disk that takes nothing answered %d", body, w.Code)
			}
			if after := liveSettings(t, c); string(after) != string(before) {
				t.Errorf("a refused save of %s left the settings changed:\nbefore %s\nafter  %s", body, before, after)
			}
		})
	}
}

// TestRefusedSettingsSaveHasNoSideEffects: what a setting changes outside the settings waits for the save too.
func TestRefusedSettingsSaveHasNoSideEffects(t *testing.T) {
	const body = `{"local_only":true,"trusted_proxies":"192.0.2.7","health_amber":4,"health_red":9,"github_repo":"example/other",` +
		`"notify":{"ntfy_url":"https://ntfy.example.local/other","events":{"task_done":false}},"keep_calls":0}`
	for _, refused := range []bool{true, false} {
		c := settingsController(t)
		c.mu.Lock()
		c.settings.Notify.Events = map[string]bool{"task_done": true}
		c.settings.KeepCalls = 10
		c.ghState.Error = "from the old repository"
		c.mu.Unlock()
		err := saveSettingsNow(c)
		if err != nil {
			t.Fatal(err)
		}
		c.nt.actMu.Lock()
		c.nt.acts = map[string]*actLink{"link": {}}
		c.nt.actMu.Unlock()
		before := liveSettings(t, c)
		want := 200
		if refused {
			defer breakDisk(t, c)()
			want = 500
		}
		w := httptest.NewRecorder()
		c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		if w.Code != want {
			t.Fatalf("answered %d, want %d: %s", w.Code, want, w.Body)
		}
		h := c.healthLog()
		h.mu.Lock()
		amber := h.amber
		h.mu.Unlock()
		c.nt.actMu.Lock()
		links := len(c.nt.acts)
		c.nt.actMu.Unlock()
		c.mu.Lock()
		gh := c.ghState.Error
		c.mu.Unlock()
		if done := []bool{netguard.On(), isTrustedProxy(net.ParseIP("192.0.2.7")), amber == 4, links == 0, gh == ""}; slices.Contains(done, refused) {
			t.Errorf("save refused %v: local only, trusted proxy, health limits, links ended, update state cleared: %v, want all %v", refused, done, !refused)
		}
		if after := liveSettings(t, c); (string(after) == string(before)) != refused {
			t.Errorf("save refused %v: before %s\nafter %s", refused, before, after)
		}
	}
}

func TestTaskCapOutOfRangeIsRefused(t *testing.T) {
	c := testController(t)
	c.settings = defaultSettings()
	post := func(body string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
		return w
	}
	for _, v := range []string{"0", "-1", "1500"} {
		if w := post(`{"best_of_n":"off","default_cap_usd":` + v + `}`); w.Code != 400 || !strings.Contains(w.Body.String(), "1000") {
			t.Errorf("%s: %d %s", v, w.Code, w.Body)
		}
	}
	if c.settings.DefaultCapUSD != 2 || c.settings.BestOfN != "" {
		t.Errorf("a refused save changed something: cap %v, best of %q", c.settings.DefaultCapUSD, c.settings.BestOfN)
	}
	if w := post(`{"best_of_n":"off"}`); w.Code != 200 {
		t.Errorf("a save without a cap: %d %s", w.Code, w.Body)
	}
	if w := post(`{"default_cap_usd":1000}`); w.Code != 200 || c.settings.DefaultCapUSD != 1000 {
		t.Errorf("1000: %d %s", w.Code, w.Body)
	}
	c.settings.DefaultCapUSD = 5000 // from a file edited by hand: the form sends back what it was shown
	if w := post(`{"default_cap_usd":5000}`); w.Code != 200 {
		t.Errorf("unchanged: %d %s", w.Code, w.Body)
	}
}
