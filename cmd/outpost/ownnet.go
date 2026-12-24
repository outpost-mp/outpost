package main

// "Phoning home" (Settings → Security and tokens; docs/plans/no-phoning-home.md).
// One cluster-wide choice:
//
//	off   nothing beyond the always-on opt-outs (node_quiet.go)
//	on    model programs start behind the network lock
//	chat  the same, and every chat has a switch that opens the network for the programs the model
//	      runs there with Run code (Chat.NetOpen); new chats start closed. This is the default.
//
// A program the model runs in a chat (Run code) has no network in any mode unless that switch
// opened it. Commands that tasks run are not touched here: they fetch dependencies as they build
// and test, so their network stays with each node's sandbox mode (strict closes it for everything
// but download commands).
//
// Web search, connectors, model downloads, Claude and OpenRouter are done by Outpost itself and are
// never touched by this setting.

import (
	"net/http"
	"sort"
)

const (
	ownNetOff  = "off"
	ownNetOn   = "on"
	ownNetChat = "chat"
)

func normOwnNet(s string) string {
	switch s {
	case ownNetOff, ownNetOn:
		return s
	}
	return ownNetChat
}

// ownNetMode is the setting's value.
func (c *Controller) ownNetMode() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return normOwnNet(c.settings.OwnNet)
}

// chatNetOpen reports whether the chat's own switch opened the network for code the model runs
// there. Only "Per chat" has such a switch.
func (c *Controller) chatNetOpen(ch *Chat) bool {
	if ch == nil || c.ownNetMode() != ownNetChat {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.NetOpen
}

// netUnlocked is one online node that cannot lock its model programs, and why.
type netUnlocked struct {
	Name string `json:"name"`
	Why  string `json:"why"`
}

// netUnlockedLocked lists the online nodes that cannot lock their model programs, for the
// settings card. c.mu must be held.
func (c *Controller) netUnlockedLocked() (online int, cant []netUnlocked) {
	cant = []netUnlocked{}
	for id, n := range c.nodes {
		if c.peekLiveLocked(id).conn == nil {
			continue
		}
		online++
		lock := ""
		if n.Hello != nil {
			lock = n.Hello.NetLock
		}
		switch lock {
		case "ok":
		case "":
			cant = append(cant, netUnlocked{c.nodeLabelLocked(id), "needs an Outpost update"})
		default:
			cant = append(cant, netUnlocked{c.nodeLabelLocked(id), lock})
		}
	}
	sort.Slice(cant, func(i, j int) bool { return cant[i].Name < cant[j].Name })
	return online, cant
}

// handleChatNetOpen opens or closes the network for code the model runs in one chat. It never
// changes the cluster's setting.
func (c *Controller) handleChatNetOpen(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Open bool `json:"open"`
	}
	ch := c.chatForChange(w, r, &req)
	if ch == nil {
		return
	}
	if c.ownNetMode() != ownNetChat {
		writeJSON(w, 409, map[string]string{"error": "the cluster's setting decides this for every chat (Settings → Security and tokens)"})
		return
	}
	ch.mu.Lock()
	ch.NetOpen = req.Open
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]any{"ok": true, "net_open": req.Open})
}
