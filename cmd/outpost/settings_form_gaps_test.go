package main

import (
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func postSettings(c *Controller, body string) (int, string) {
	w := httptest.NewRecorder()
	c.handleSaveSettings(w, httptest.NewRequest("POST", "/api/settings", strings.NewReader(body)))
	return w.Code, w.Body.String()
}

// What a save makes of values at the edge, one after another on the same settings: taken, cleaned, passed over or refused.
func TestSettingsAtTheirEdges(t *testing.T) {
	c := settingsController(t)
	for _, x := range []struct {
		body, key, want string
		code            int
	}{
		{`{"notify":{"webhook_url":" https://example.local/hook ","public_url":" https://outpost.example.local ","browser":true,"actions":true}}`, "notify.webhook_url", `"https://example.local/hook"`, 200},
		{`{"notify":{}}`, "notify.public_url", `"https://outpost.example.local"`, 200},
		{`{"notify":{"browser":false}}`, "notify.actions", `true`, 200},
		{`{"notify":{"digest_hour":7}}`, "notify.digest_hour", `7`, 200},
		{`{"notify":{"digest_hour":-1}}`, "notify.digest_hour", `7`, 200},
		{`{"notify":{"digest_hour":24}}`, "notify.digest_hour", `7`, 200},
		{`{"notify":{"digest_hour":23}}`, "notify.digest_hour", `23`, 200},
		{`{"notify":{"digest_hour":0}}`, "notify.digest_hour", `24`, 200}, // midnight: 0 in the file is the default hour
		{`{"notify":{"events":{"disk_low":false,"no_such_event":true}}}`, "notify.events", `{"disk_low":false}`, 200},
		{`{"notify":{"events":{"node_offline":true}}}`, "notify.events", `{"disk_low":false,"node_offline":true}`, 200},
		{`{"notify":{"ntfy_token":"tk-1"}}`, "notify.ntfy_token_enc", "*", 200},
		{`{"notify":{"ntfy_token":" "}}`, "notify.ntfy_token_enc", "", 200},
		{`{"notify":{"heartbeat_url":"no address"}}`, "notify.heartbeat_url", "", 400},
		{`{"default_cap_usd":1000}`, "default_cap_usd", `1000`, 200},
		{`{"default_cap_usd":1000.5}`, "default_cap_usd", `1000`, 200},
		{`{"default_cap_usd":0}`, "default_cap_usd", `1000`, 200},
		{`{"claude_model":"no-such-model"}`, "claude_model", "same", 200},
		{`{"chat_search_with":"openrouter"}`, "chat_search_with", `"openrouter"`, 200},
		{`{"chat_search_with":"else"}`, "chat_search_with", "", 200},
		{`{"searxng_url":"ftp://x"}`, "searxng_url", "", 400},
		{`{"kv_cache":"sometimes"}`, "kv_cache", "", 400},
		{`{"keep_calls":11}`, "keep_calls", "", 400},
		{`{"keep_calls":25}`, "keep_calls", `25`, 200},
		{`{"model_source":"ftp://x"}`, "model_source", "", 400},
		{`{"llama_build":" b1234 "}`, "llama_build", `"b1234"`, 200},
		{`{"llama_build":"no tag"}`, "llama_build", `"b1234"`, 400},
		{`{"llama_build":""}`, "llama_build", "", 200},
		{`{"llama_repo":"example/llama.cpp"}`, "llama_repo", `"example/llama.cpp"`, 200},
		{`{"llama_repo":"no repository"}`, "llama_repo", `"example/llama.cpp"`, 400},
		{`{"llama_repo":"` + llamaDefaultRepo + `"}`, "llama_repo", "", 200},
		{`{"idle_unload":"soon"}`, "idle_unload", "", 400},
		{`{"idle_unload":" 2h "}`, "idle_unload", `"2h"`, 200},
		{`{"idle_unload":""}`, "idle_unload", "", 200},
		{`{"sandbox":"loose"}`, "sandbox", "same", 400},
		{`{"health_amber":1,"health_red":2}`, "health_amber", `1`, 200},
		{`{"health_amber":0}`, "health_amber", `1`, 400},
		{`{"health_red":1}`, "health_red", `2`, 400},
		{`{"health_red":1000}`, "health_red", `1000`, 200},
		{`{"health_red":1001}`, "health_red", `1000`, 400},
		{`{"setup_wizard_done":true}`, "setup_wizard", `"done"`, 200},
		{`{"setup_wizard_done":false}`, "setup_wizard", `"done"`, 200},
		{`{"github_check_hours":0}`, "github_check_hours", "", 200},
		{`{"local_only":true`, "local_only", "", 400}, // cut short on the way
	} {
		before := settingAt(t, liveSettings(t, c), x.key)
		want := x.want
		if want == "same" {
			want = before
		}
		code, answer := postSettings(c, x.body)
		got := settingAt(t, liveSettings(t, c), x.key)
		if code != x.code || want == "*" && got == "" || want != "*" && got != want {
			t.Errorf("%s: answered %d, %s is %s; want %d and %s (%s)", x.body, code, x.key, got, x.code, want, answer)
		}
		if strings.Contains(answer, `"error"`) != (code != 200) {
			t.Errorf("%s: answered %d with %.80s", x.body, code, answer)
		}
	}
	for hours, code := range map[string]int{"-1": 400, "100000": 400} {
		if got, _ := postSettings(c, `{"github_check_hours":`+hours+`}`); got != code {
			t.Errorf("a check every %s hours: %d", hours, got)
		}
	}
}

// Another update repository ends what belonged to the old one: the hold of a rollback, and the token when the server is another.
func TestAnotherUpdateRepository(t *testing.T) {
	c := settingsController(t)
	reset := func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.settings.GitHubRepo, c.settings.UpdateHostKind = "example/outpost", ""
		c.settings.GitHubTokenEnc, c.settings.GitHubHoldVersion = "sealed", "1.2.3"
	}
	for name, x := range map[string]struct {
		body        string
		token, hold bool // still there
	}{
		"the same repository":            {`{"github_repo":"example/outpost"}`, true, true},
		"another one on GitHub":          {`{"github_repo":"example/other"}`, true, false},
		"another server":                 {`{"github_repo":"https://git.example.local/example/outpost","update_host_kind":"gitea"}`, false, false},
		"another server and its token":   {`{"github_repo":"https://git.example.local/example/outpost","update_host_kind":"gitea","github_token":"new"}`, true, false},
		"something else is saved":        {`{"wake_for_work":true}`, true, true},
		"the token is taken out by hand": {`{"github_token":""}`, false, true},
	} {
		reset()
		if code, answer := postSettings(c, x.body); code != 200 {
			t.Errorf("%s: %d %s", name, code, answer)
		}
		if s := c.settings; (s.GitHubTokenEnc != "") != x.token || (s.GitHubHoldVersion != "") != x.hold {
			t.Errorf("%s: token kept %v, hold kept %v; want %v, %v", name, s.GitHubTokenEnc != "", s.GitHubHoldVersion != "", x.token, x.hold)
		}
		if name == "another server and its token" && c.settings.GitHubTokenEnc == "sealed" {
			t.Error("the old server's token stays with the new server")
		}
	}
}

// Which settings the nodes hear of at once.
func TestSettingsThatGoToTheNodes(t *testing.T) {
	c := settingsController(t)
	c.mu.Lock()
	c.nodes = map[string]*NodeRec{"a": {ID: "a", Hello: &Hello{OS: "linux", Arch: "amd64", AgentVersion: Version}}}
	c.mu.Unlock()
	a := playNode(t, c, "a")
	heard := func() int {
		n := 0
		for _, m := range a.told() {
			if strings.HasPrefix(m, "node.settings") {
				n++
			}
		}
		return n
	}
	for _, body := range []string{`{"idle_unload":"30m"}`, `{"sandbox":"strict"}`, `{"local_only":true}`, `{"own_net":"off"}`} {
		was := heard()
		if code, answer := postSettings(c, body); code != 200 {
			t.Fatalf("%s: %s", body, answer)
		}
		waitUntil(t, "the node to hear of "+body, func() bool { return heard() > was })
	}
}

// Switching the memory pool off, and what is written down when the calls that are kept change.
func TestWhatFollowsFromASave(t *testing.T) {
	c := settingsController(t)
	on := true
	c.mu.Lock()
	c.settings.PoolingEnabled, c.settings.PoolingNotice = &on, true
	c.nodes = map[string]*NodeRec{"a": {ID: "a", Pool: []string{"b"}}, "b": {ID: "b"}}
	c.mu.Unlock()
	if postSettings(c, `{"wake_for_work":true}`); len(c.nodes["a"].Pool) != 1 || !c.settings.PoolingNotice {
		t.Error("another setting took the pool apart")
	}
	if postSettings(c, `{"pooling_enabled":true}`); len(c.nodes["a"].Pool) != 1 || c.settings.PoolingNotice {
		t.Error("pooling stays on: the pool stays, and the notice goes")
	}
	if postSettings(c, `{"pooling_enabled":false}`); len(c.nodes["a"].Pool) != 0 || c.poolingOnLocked() {
		t.Errorf("pooling is off, and the pool is %v", c.nodes["a"].Pool)
	}
	audited := func() string { b, _ := os.ReadFile(filepath.Join(c.dataDir, "audit.log")); return string(b) }
	was := audited()
	if postSettings(c, `{"keep_calls":10}`); !strings.Contains(audited(), "settings.keep_calls") || !strings.Contains(audited(), "0 -\\u003e 10") && !strings.Contains(audited(), "0 -> 10") {
		t.Errorf("not written down: %q", audited())
	}
	was = audited()
	if postSettings(c, `{"keep_calls":10}`); audited() != was {
		t.Error("nothing changed, and it was written down")
	}
}
