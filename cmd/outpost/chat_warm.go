package main

import (
	"net/http"
	"sort"
	"strings"
	"time"
)

// A node unloads its model after it has been idle (Settings → Nodes), and the next message
// then waits while the model loads again, which can take many seconds. The chat box asks
// the controller to load it back as soon as the user starts typing, so the answer starts
// at once. Only a node that unloaded its model for idleness is touched, and only when no
// other node could answer right now.

const warmCooldown = 45 * time.Second

// warmTarget is the node to load the model back on for a chat with this node choice, or ""
// when nothing needs warming: a node that answers right now exists, or none was idle-unloaded.
func (c *Controller) warmTarget(pref string, ch *Chat) string {
	ids := c.workerNodes()
	sort.Strings(ids)
	c.mu.Lock()
	defer c.mu.Unlock()
	cold := func(id string) bool {
		hb := c.lastHB[id]
		return c.conns[id] != nil && hb != nil && hb.IdleUnloaded && !hb.GPUYielding && time.Since(c.warmed[id]) > warmCooldown
	}
	warm := func(id string, model string) bool {
		hb := c.lastHB[id]
		return c.conns[id] != nil && hb != nil && hb.InferenceRdy && !hb.IdleUnloaded && !hb.GPUYielding && (model == "" || hb.LoadedModel == model)
	}
	if ch != nil && ch.aff.node != "" && pref != chatPlanner && pref != chatResearch && cold(ch.aff.node) && (pref == "" || pref == "auto" || strings.HasPrefix(pref, chatModelPref)) {
		return ch.aff.node
	}
	model := ""
	switch {
	case pref == chatPlanner || pref == chatResearch:
		return ""
	case c.nodes[pref] != nil:
		if cold(pref) {
			return pref
		}
		return ""
	case strings.HasPrefix(pref, chatModelPref):
		model = strings.TrimPrefix(pref, chatModelPref)
	}
	for _, id := range ids {
		if warm(id, model) {
			return ""
		}
	}
	for _, id := range ids {
		if cold(id) && (model == "" || c.lastHB[id].LoadedModel == model) {
			return id
		}
	}
	return ""
}

// handleChatWarm: POST /api/chats/warm {"node": "auto" | node id | "model:<name>", "chat_id": ""}.
// It starts loading an idle-unloaded model back and answers at once.
func (c *Controller) handleChatWarm(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Node   string `json:"node"`
		ChatID string `json:"chat_id"`
	}
	if err := readJSONBody(w, r, &req); err != nil {
		return
	}
	var ch *Chat
	if req.ChatID != "" {
		if ch = c.getChat(req.ChatID); ch != nil && !owns(c.me(r).ID, ch.Owner) {
			ch = nil
		}
	}
	id := c.warmTarget(req.Node, ch)
	if id == "" {
		c.wakeForTyping(req.Node) // the model may be on a node that sleeps when idle (sleep.go)
		writeJSON(w, 200, map[string]any{"warming": false})
		return
	}
	c.mu.Lock()
	nc := c.conns[id]
	if c.warmed == nil {
		c.warmed = map[string]time.Time{}
	}
	c.warmed[id] = time.Now()
	c.mu.Unlock()
	if nc == nil || nc.send("model.wake", struct{}{}) != nil {
		writeJSON(w, 200, map[string]any{"warming": false})
		return
	}
	writeJSON(w, 200, map[string]any{"warming": true, "node": c.nodeLabel(id)})
}

// hbOf is a copy of the node's last heartbeat, nil when there is none.
func (c *Controller) hbOf(id string) *Heartbeat {
	c.mu.Lock()
	defer c.mu.Unlock()
	if hb := c.lastHB[id]; hb != nil {
		cp := *hb
		return &cp
	}
	return nil
}

// setChatLoading marks the chat as waiting for a node to load its model back ("" clears it).
func (c *Controller) setChatLoading(chatID, node string) {
	if ch := c.getChat(chatID); ch != nil {
		ch.mu.Lock()
		ch.Loading = node
		ch.mu.Unlock()
		taskLive.changed("chat_" + chatID)
	}
}
