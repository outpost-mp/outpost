package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func prefsController(t *testing.T) *Controller {
	t.Helper()
	c := &Controller{dataDir: t.TempDir(), projects: map[string]*Project{}, tasks: map[string]*Task{}}
	c.users = []*User{
		{ID: adminID, Name: "admin", Role: roleAdmin},
		{ID: "uA", Name: "Ann", Role: roleUser},
		{ID: "uB", Name: "Bea", Role: roleUser},
	}
	c.settings.ChatInstructions = "cluster chat"
	c.settings.Instructions = "cluster task"
	c.settings.DefaultPlanner = "auto"
	return c
}

func postPrefs(t *testing.T, c *Controller, uid, body string) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest("POST", "/api/me/prefs", strings.NewReader(body))
	c.withUser(r, c.currentUser(uid))
	w := httptest.NewRecorder()
	c.handlePrefs(w, r)
	return w
}

func TestPrefsFallBackToCluster(t *testing.T) {
	c := prefsController(t)
	chat, task, planner := c.prefsFor("uA")
	if chat != "cluster chat" || task != "cluster task" || planner != "auto" {
		t.Fatalf("%q %q %q", chat, task, planner)
	}
	// the old admin id "" is the admin
	if chat, _, _ := c.prefsFor(""); chat != "cluster chat" {
		t.Fatal(chat)
	}
}

func TestPrefsAreOwnAndPrivate(t *testing.T) {
	c := prefsController(t)
	if w := postPrefs(t, c, "uA", `{"chat_instructions":"Ann chat","task_instructions":"Ann task","default_planner":"auto_api"}`); w.Code != 200 {
		// Ann may not pay, but "auto_api" may stand in the settings: a task of theirs then runs on nodes only (tasks_http.go).
		t.Fatalf("auto_api for a non-paid user: %d", w.Code)
	}
	if w := postPrefs(t, c, "uA", `{"chat_instructions":"Ann chat","task_instructions":"Ann task","default_planner":"auto"}`); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	chat, task, planner := c.prefsFor("uA")
	if chat != "Ann chat" || task != "Ann task" || planner != "auto" {
		t.Fatalf("Ann: %q %q %q", chat, task, planner)
	}
	if chat, task, _ := c.prefsFor("uB"); chat != "cluster chat" || task != "cluster task" {
		t.Fatalf("Bea saw Ann's: %q %q", chat, task)
	}
	if chat, _, _ := c.prefsFor(adminID); chat != "cluster chat" {
		t.Fatal("admin saw Ann's")
	}
	// an empty string goes back to the cluster's value
	postPrefs(t, c, "uA", `{"chat_instructions":"  "}`)
	if chat, task, _ := c.prefsFor("uA"); chat != "cluster chat" || task != "Ann task" {
		t.Fatalf("%q %q", chat, task)
	}
	// persisted in users.json
	raw, err := os.ReadFile(filepath.Join(c.dataDir, "users.json"))
	if err != nil || !strings.Contains(string(raw), "Ann task") {
		t.Fatalf("not saved with the account: %v", err)
	}
}

func TestPrefsPaidPlannerRefused(t *testing.T) {
	c := prefsController(t)
	if w := postPrefs(t, c, "uA", `{"default_planner":"claude"}`); w.Code != 403 {
		t.Fatalf("a non-paid user set a cloud planner: %d", w.Code)
	}
	c.mu.Lock()
	c.userByIDLocked("uA").Paid = true
	c.mu.Unlock()
	c.settings.AnthropicKeyEnc = "x"
	if w := postPrefs(t, c, "uA", `{"default_planner":"claude"}`); w.Code == 403 {
		t.Fatalf("a paid user was refused: %s", w.Body)
	}
}

func TestPrefsNoAccountsSaysSo(t *testing.T) {
	c := &Controller{dataDir: t.TempDir()}
	r := httptest.NewRequest("POST", "/api/me/prefs", strings.NewReader(`{"task_instructions":"x"}`))
	w := httptest.NewRecorder()
	c.handlePrefs(w, r)
	if w.Code != http.StatusConflict {
		t.Fatalf("%d", w.Code)
	}
	// Chat instructions alone are saved as the cluster's, so the Settings box works before any account exists.
	w = httptest.NewRecorder()
	c.handlePrefs(w, httptest.NewRequest("POST", "/api/me/prefs", strings.NewReader(`{"chat_instructions":" Be brief. "}`)))
	if w.Code != 200 || c.settings.ChatInstructions != "Be brief." {
		t.Fatalf("%d %q", w.Code, c.settings.ChatInstructions)
	}
}

func TestChatDefaultIsPersonal(t *testing.T) {
	c := prefsController(t)
	c.setChatInstrDefault("uA", "Ann's default")
	if got, _, _ := c.prefsFor("uA"); got != "Ann's default" {
		t.Fatal(got)
	}
	if c.settings.ChatInstructions != "cluster chat" {
		t.Fatal("the cluster's default was changed by a person's own")
	}
	// no account record (single-password setup): the cluster's default, as before
	c2 := &Controller{dataDir: t.TempDir()}
	c2.setChatInstrDefault(adminID, "x")
	if c2.settings.ChatInstructions != "x" {
		t.Fatal("old setup")
	}
}

func TestScheduleUsesOwnersPlanner(t *testing.T) {
	c := prefsController(t)
	c.mu.Lock()
	c.userByIDLocked("uA").Paid = true
	c.userByIDLocked("uA").Prefs.DefaultPlanner = "openrouter"
	c.mu.Unlock()
	c.settings.AnthropicKeyEnc = "x"
	if err := c.scheduleAllowed(createReq{}, "uA"); err == nil {
		t.Fatal("a headless task of a person whose default planner is Claude was allowed")
	}
	if err := c.scheduleAllowed(createReq{}, "uB"); err != nil {
		t.Fatal(err)
	}
}

func TestAlwaysAllowConnectorKeyCap(t *testing.T) {
	c := prefsController(t)
	keys := []string{}
	for i := 0; i < 250; i++ {
		keys = append(keys, "mcp:srv:tool"+strings.Repeat("x", i%3)+string(rune('a'+i%26))+strings.Repeat("y", i/26))
	}
	b, _ := json.Marshal(map[string]any{"always_allow": append(keys, actionKinds[0])})
	if w := postPrefs(t, c, "uA", string(b)); w.Code != 200 {
		t.Fatalf("%d %s", w.Code, w.Body)
	}
	mcp, action := 0, 0
	for _, u := range c.users {
		if u.ID != "uA" {
			continue
		}
		for _, k := range u.Prefs.AlwaysAllow {
			if strings.HasPrefix(k, "mcp:") {
				mcp++
			} else {
				action++
			}
		}
	}
	if mcp != maxConnectorKeys || action != 1 {
		t.Fatalf("kept %d connector keys and %d action kinds, want %d and 1", mcp, action, maxConnectorKeys)
	}
}
