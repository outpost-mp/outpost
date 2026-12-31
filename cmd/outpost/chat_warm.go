package main

import (
	"net/http"
	"slices"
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
// last is the node that answered in this chat last, or "".
func (c *Controller) warmTarget(pref, last string) string {
	ids := c.workerNodes()
	sort.Strings(ids)
	c.mu.Lock()
	defer c.mu.Unlock()
	cold := func(id string) bool {
		hb := c.peekLiveLocked(id).hb
		return c.peekLiveLocked(id).conn != nil && hb != nil && hb.IdleUnloaded && !hb.GPUYielding && time.Since(c.peekLiveLocked(id).warmed) > warmCooldown
	}
	warm := func(id string, model string) bool {
		hb := c.peekLiveLocked(id).hb
		return c.peekLiveLocked(id).conn != nil && hb != nil && hb.InferenceRdy && !hb.IdleUnloaded && !hb.GPUYielding && (model == "" || hb.LoadedModel == model)
	}
	model := ""
	if last != "" && slices.Contains(ids, last) && cold(last) {
		// Its cached start of this chat is worth more than another warm node, unless a model was picked that it does not hold.
		want, picked := strings.CutPrefix(pref, chatModelPref)
		if prefAuto(pref) && !c.nodeByHandLocked(last) || picked && c.peekLiveLocked(last).hb.LoadedModel == want {
			return last
		}
	}
	switch {
	case projectOnlyNode(pref) || pref == chatResearch:
		return ""
	case c.nodes[pref] != nil:
		if slices.Contains(ids, pref) && cold(pref) { // not a paused node
			return pref
		}
		return ""
	case strings.HasPrefix(pref, chatModelPref):
		model = strings.TrimPrefix(pref, chatModelPref)
	}
	if model == "" {
		ids = slices.DeleteFunc(ids, c.nodeByHandLocked) // Auto does not use their models
	}
	for _, id := range ids {
		if warm(id, model) {
			return ""
		}
	}
	for _, id := range ids {
		if cold(id) && (model == "" || c.peekLiveLocked(id).hb.LoadedModel == model) {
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
		writeJSON(w, 400, map[string]string{"error": msgBadRequest})
		return
	}
	last := ""
	if req.ChatID != "" {
		if ch := c.getChat(req.ChatID); ch != nil && owns(c.me(r).ID, ch.Owner) {
			ch.mu.Lock()
			last = ch.aff.node
			ch.mu.Unlock()
		}
	}
	id := c.warmTarget(req.Node, last)
	if id == "" {
		c.wakeForTyping(req.Node) // the model may be on a node that sleeps when idle (sleep.go)
		writeJSON(w, 200, map[string]any{"warming": false})
		return
	}
	c.mu.Lock()
	nc := c.peekLiveLocked(id).conn
	c.liveLocked(id).warmed = time.Now()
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
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		cp := *hb
		return &cp
	}
	return nil
}

// setChatLoading marks the chat as waiting for a node to load its model back ("" clears it).
func (c *Controller) setChatLoading(chatID, node string) {
	if p := recover(); p != nil { // running after a fault (crash.go)
		defer crashAfterCleanup("setChatLoading", p)()
	}

	if ch := c.getChat(chatID); ch != nil {
		ch.mu.Lock()
		ch.Loading = node
		ch.mu.Unlock()
		taskLive.changed("chat_" + chatID)
	}
}
