package main

// "Programs contacting the internet on their own" (Settings → Security; docs/plans/no-phoning-home.md).
// One cluster-wide choice:
//
//	off   nothing beyond the always-on opt-outs (node_quiet.go)
//	on    model programs start behind the network lock, and commands the model runs have no network
//	      except package and source downloads
//	chat  the same, but every chat has a switch that opens the network for the commands the model
//	      runs there (Chat.NetOpen); new chats start closed. This is the default.
//
// Web search, connectors, model downloads, Claude and OpenRouter are done by Outpost itself and are
// never touched by this setting.

import (
	"context"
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

// codeNetBlocked reports whether commands the model runs for the chat (or for a task that no chat
// started, chatID "") have the network closed.
func (c *Controller) codeNetBlocked(chatID string) bool {
	switch c.ownNetMode() {
	case ownNetOff:
		return false
	case ownNetOn:
		return true
	}
	ch := c.getChat(chatID)
	if ch == nil {
		return true
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return !ch.NetOpen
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

type codeNetKey struct{}

// withCodeNet marks ctx: the commands run under it belong to a task whose network is closed
// (blocked) or follows the node's sandbox mode as before.
func withCodeNet(ctx context.Context, blocked bool) context.Context {
	return context.WithValue(ctx, codeNetKey{}, blocked)
}

// taskCodeNet marks ctx for a task's commands.
func (c *Controller) taskCodeNet(ctx context.Context, t *Task) context.Context {
	return withCodeNet(ctx, c.codeNetBlocked(t.ChatID))
}

// execNetworkFor is ExecSpec.Network for a command built for a task. Blocked: the network is closed
// unless the command installs packages or fetches source, and only on a node that can close it
// (a node that cannot keeps running the command as before rather than failing it).
func (c *Controller) execNetworkFor(ctx context.Context, nodeID string, argv []string) string {
	if blocked, _ := ctx.Value(codeNetKey{}).(bool); !blocked {
		return execNetwork(argv)
	}
	if installCommand(argv) {
		return "allow"
	}
	if !c.nodeCanCloseNet(nodeID) {
		return execNetwork(argv)
	}
	return "deny"
}

// nodeCanCloseNet: the node has a way to run one command without a network.
func (c *Controller) nodeCanCloseNet(nodeID string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[nodeID]
	if n == nil || n.Hello == nil {
		return false
	}
	if n.Hello.NetLock == "ok" { // Landlock network rules: the sandbox's own fallback works too
		return effectiveSandbox(c.settings.Sandbox, n.Sandbox) != sandboxOff
	}
	return effectiveSandbox(c.settings.Sandbox, n.Sandbox) == "strict" // strict refuses to start without one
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
		if c.conns[id] == nil {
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
			cant = append(cant, netUnlocked{c.nodeLabelLocked(id), "runs an older Outpost"})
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
		writeJSON(w, 409, map[string]string{"error": "the cluster's setting decides this for every chat (Settings → Security)"})
		return
	}
	ch.mu.Lock()
	ch.NetOpen = req.Open
	ch.saveLocked()
	ch.mu.Unlock()
	taskLive.changed("chat_" + ch.ID)
	writeJSON(w, 200, map[string]any{"ok": true, "net_open": req.Open})
}
