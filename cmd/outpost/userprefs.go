package main

// Per-person defaults: the default planner, instructions for new chats and instructions for every task. Each is the
// person's own value when they set one, else the cluster's (Settings → Tasks for the planner and task instructions), so a one-person cluster behaves as
// before. Stored on the user record in users.json, so backups and rollbacks carry them.

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
)

// UserPrefs: nil or empty means "use the cluster's value".
type UserPrefs struct {
	ChatInstructions *string `json:"chat_instructions,omitempty"` // nil = cluster default; "" is not used (cleared to nil)
	TaskInstructions *string `json:"task_instructions,omitempty"`
	DefaultPlanner   string  `json:"default_planner,omitempty"`
	// AlwaysAllow are the kinds of cluster action the person said "Always allow" to on a chat card (cluster_tools.go).
	AlwaysAllow []string `json:"always_allow,omitempty"`
	// RunCode: new chats and project conversations start with Run code on. Off unless the person selected it
	// in Settings (Defaults); the switch in a chat changes that chat only and never this (chat_run.go).
	RunCode bool `json:"run_code,omitempty"`
	// SkillsOff are the skills (built in, own or shared) this person turned off (skills.go).
	SkillsOff []string `json:"skills_off,omitempty"`
	// ChatRecall: the person's chats may look up their earlier chats and memory (recall.go). Off until they turn it on.
	ChatRecall bool `json:"chat_recall,omitempty"`
}

// prefsFor returns the defaults that apply to the person: their own, else the cluster's.
// maxConnectorKeys is how many connector tools one person can mark "always allow".
const maxConnectorKeys = 200

func (c *Controller) prefsFor(uid string) (chatInstr, taskInstr, planner string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	chatInstr, taskInstr, planner = c.settings.ChatInstructions, c.settings.Instructions, c.settings.DefaultPlanner
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		if v := u.Prefs.ChatInstructions; v != nil {
			chatInstr = *v
		}
		if v := u.Prefs.TaskInstructions; v != nil {
			taskInstr = *v
		}
		if u.Prefs.DefaultPlanner != "" {
			planner = u.Prefs.DefaultPlanner
		}
	}
	return
}

// runCodeDefault: whether the person's new chats start with Run code on. It is off until they switch it on
// themselves; without an account record it is the cluster's setting.
func (c *Controller) runCodeDefault(uid string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		return u.Prefs.RunCode
	}
	return c.settings.RunCodeDefault
}

// prefsSavedNow waits, once c.mu is free, until a person's own setting is on disk: with their account, or, without
// accounts, with the settings.
func (c *Controller) prefsSavedNow() {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("waiting for a preference to be saved", p)()
	}
	c.usersSavedNow()
	c.settingsSavedNow()
}

// setRunCodeDefault sets whether the person's new chats and project conversations start with Run code on.
func (c *Controller) setRunCodeDefault(uid string, on bool) {
	defer c.prefsSavedNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		if u.Prefs.RunCode != on {
			u.Prefs.RunCode = on
			c.saveUsersLocked()
		}
		return
	}
	if c.settings.RunCodeDefault != on {
		c.settings.RunCodeDefault = on
		c.saveSettingsKeptLocked()
	}
}

// setChatInstrDefault makes text the person's own instructions for every chat. Without an account record (the old
// single-password setup) it is the cluster's default, as it always was.
func (c *Controller) setChatInstrDefault(uid, text string) {
	defer c.prefsSavedNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		if text == "" {
			u.Prefs.ChatInstructions = nil
		} else {
			u.Prefs.ChatInstructions = &text
		}
		c.saveUsersLocked()
		return
	}
	c.settings.ChatInstructions = text
	c.saveSettingsKeptLocked()
}

// handlePrefs sets the caller's own defaults; an empty string goes back to the cluster's value.
func (c *Controller) handlePrefs(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ChatInstructions *string   `json:"chat_instructions"`
		TaskInstructions *string   `json:"task_instructions"`
		DefaultPlanner   *string   `json:"default_planner"`
		AlwaysAllow      *[]string `json:"always_allow"` // the whole list; only kinds of cluster action (cluster_tools.go)
		RunCode          *bool     `json:"run_code"`     // new chats start with Run code on
		ChatRecall       *bool     `json:"chat_recall"`  // chats may look up past chats and memory (recall.go)
	}
	if json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&req) != nil {
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	me := c.me(r)
	// As on the card itself (handleChatPrompt): a script with a token may take an "Always allow" back, never give one.
	byToken := c.viaTokenOnly(r)
	if byToken && req.AlwaysAllow != nil && c.addsAlwaysAllow(me.ID, *req.AlwaysAllow) {
		writeJSON(w, 403, map[string]string{"error": "\"Always allow\" is for a person: click it on the card in the web UI (an API token can only take it back)"})
		return
	}
	if req.ChatInstructions != nil {
		old, _, _ := c.prefsFor(me.ID)
		defer c.dropCopiedChatInstr(me.ID, old) // runs after the locks below are released
	}
	if req.ChatRecall != nil { // works without accounts too (the cluster's setting then)
		c.setChatRecall(me.ID, *req.ChatRecall)
		if req.RunCode == nil && req.ChatInstructions == nil && req.TaskInstructions == nil && req.DefaultPlanner == nil && req.AlwaysAllow == nil {
			writeJSON(w, 200, c.prefsView(me.ID))
			return
		}
	}
	if req.RunCode != nil { // works without accounts too (the cluster's setting then)
		c.setRunCodeDefault(me.ID, *req.RunCode)
		if req.ChatInstructions == nil && req.TaskInstructions == nil && req.DefaultPlanner == nil && req.AlwaysAllow == nil {
			writeJSON(w, 200, c.prefsView(me.ID))
			return
		}
	}
	if req.DefaultPlanner != nil {
		p := strings.TrimSpace(*req.DefaultPlanner)
		if p != "" {
			if isCloudPlanner(p) && !c.userMayPay(me.ID) {
				writeJSON(w, 403, map[string]string{"error": "you do not have permission to use paid cloud models; pick a planner on your nodes"})
				return
			}
			if p != "auto" && p != "auto_api" {
				c.mu.Lock()
				or := c.settings.OpenRouterModel
				c.mu.Unlock()
				if err := c.checkPlanner(p, or); err != nil {
					writeJSON(w, 400, map[string]string{"error": err.Error()})
					return
				}
			}
		}
		req.DefaultPlanner = &p
	}
	c.mu.Lock()
	u := c.userByIDLocked(me.ID)
	if u == nil {
		c.mu.Unlock()
		if req.ChatInstructions != nil && req.TaskInstructions == nil && req.DefaultPlanner == nil && req.AlwaysAllow == nil {
			c.setChatInstrDefault(me.ID, clipChatInstructions(*req.ChatInstructions)) // no accounts: the cluster's, as the chat dialog's old checkbox did
			writeJSON(w, 200, c.prefsView(me.ID))
			return
		}
		writeJSON(w, 409, map[string]string{"error": "there are no accounts yet; the cluster-wide planner and task instructions are under Settings → Tasks"})
		return
	}
	set := func(dst **string, src *string, clip func(string) string) {
		if src == nil {
			return
		}
		if v := clip(strings.TrimSpace(*src)); v == "" {
			*dst = nil
		} else {
			*dst = &v
		}
	}
	set(&u.Prefs.ChatInstructions, req.ChatInstructions, clipChatInstructions)
	set(&u.Prefs.TaskInstructions, req.TaskInstructions, clipInstructions)
	if req.DefaultPlanner != nil {
		u.Prefs.DefaultPlanner = *req.DefaultPlanner
	}
	if req.AlwaysAllow != nil {
		var keep []string
		connectorKeys := 0 // at most maxConnectorKeys "mcp:" keys; the built-in action kinds are not counted
		for _, k := range *req.AlwaysAllow {
			if slices.Contains(keep, k) || byToken && !slices.Contains(u.Prefs.AlwaysAllow, k) { // the second: taken back since the check above
				continue
			}
			if slices.Contains(actionKinds, k) {
				keep = append(keep, k)
			} else if strings.HasPrefix(k, "mcp:") && len(k) <= 200 && connectorKeys < maxConnectorKeys {
				keep = append(keep, k)
				connectorKeys++
			}
		}
		u.Prefs.AlwaysAllow = keep
	}
	c.saveUsersLocked()
	c.mu.Unlock()
	c.usersSavedNow()
	writeJSON(w, 200, c.prefsView(me.ID))
}

// addsAlwaysAllow reports whether list holds a kind of action that the person has not allowed.
func (c *Controller) addsAlwaysAllow(uid string, list []string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.userByIDLocked(ownerID(uid))
	return u != nil && slices.ContainsFunc(list, func(k string) bool {
		return (slices.Contains(actionKinds, k) || strings.HasPrefix(k, "mcp:")) && !slices.Contains(u.Prefs.AlwaysAllow, k)
	})
}

// prefsView is what /api/me shows: the person's own values, and the cluster's as the placeholder for each.
func (c *Controller) prefsView(uid string) map[string]any {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]any{"chat_instructions": "", "task_instructions": "", "default_planner": "", "always_allow": []string{},
		"cluster_chat_instructions": c.settings.ChatInstructions, "cluster_task_instructions": c.settings.Instructions,
		"cluster_default_planner": c.settings.DefaultPlanner, "run_code": c.settings.RunCodeDefault, "chat_recall": c.settings.ChatRecall}
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		out["run_code"] = u.Prefs.RunCode
		out["chat_recall"] = u.Prefs.ChatRecall
		if v := u.Prefs.ChatInstructions; v != nil {
			out["chat_instructions"] = *v
		}
		if v := u.Prefs.TaskInstructions; v != nil {
			out["task_instructions"] = *v
		}
		if len(u.Prefs.AlwaysAllow) > 0 {
			out["always_allow"] = append([]string(nil), u.Prefs.AlwaysAllow...)
		}
		out["default_planner"] = u.Prefs.DefaultPlanner
		out["has_account"] = true
	}
	return out
}

// dropCopiedChatInstr clears the per-chat instructions of the person's chats that are only a copy of
// their own instructions as they were (old). Chats made before the person's instructions applied to
// every chat hold such a copy; once the person changes theirs, the copy would be sent as well, as
// "for this chat", and could say the opposite.
func (c *Controller) dropCopiedChatInstr(uid, old string) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("dropCopiedChatInstr", p)()
	}

	old = strings.TrimSpace(old)
	if old == "" {
		return
	}
	for _, ch := range c.allChats() {
		ch.mu.Lock()
		if owns(uid, ch.Owner) && strings.TrimSpace(ch.Instructions) == old {
			ch.Instructions = ""
			ch.saveLocked()
		}
		ch.mu.Unlock()
	}
}
