package main

// MCP tools for handing work to the cluster from a coding tool (Claude Code, Codex, opencode; see
// `outpost launch` in cli_launch.go): list_models, and start_chat, chat_reply and send_chat, which run an
// ordinary Outpost chat on a chosen model. The chat is saved like any other and shows in the caller's
// chat list in the web UI. The reply is written in the background, so start_chat returns at once and
// chat_reply fetches the answer (waiting a little if asked). The tools reach only the caller's own chats.

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"
)

type agentChatKey struct{}

// agentChatFrom reports whether a new chat is being started by an MCP tool (start_chat), so it is marked Agent.
func agentChatFrom(ctx context.Context) bool { v, _ := ctx.Value(agentChatKey{}).(bool); return v }

func (c *Controller) chatIsAgent(id string) bool {
	ch := c.getChat(id)
	if ch == nil {
		return false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	return ch.Agent
}

// mcpUser is the person an MCP call is from (authMCP admits admins only).
// handleMCP refuses a call with no user, so the fallback here is never the admin: it owns nothing.
func mcpUser(ctx context.Context) *User {
	if u, ok := ctx.Value(userKey{}).(*User); ok && u != nil {
		return u
	}
	return &User{ID: "nobody"}
}

// mcpModel is one loaded model as list_models reports it.
type mcpModel struct {
	Model  string `json:"model"`
	Node   string `json:"node"`
	NodeID string `json:"node_id"`
	Ctx    int    `json:"context"`
	Busy   bool   `json:"busy"`
}

// loadedModels lists the models that can answer now, one entry per node, sorted by model then node.
func (c *Controller) loadedModels() []mcpModel {
	var out []mcpModel
	for _, id := range c.workerNodes() {
		c.mu.Lock()
		hb := c.peekLiveLocked(id).hb
		busy := c.peekLiveLocked(id).reserved > 0
		model := ""
		if hb != nil {
			model = hb.LoadedModel
			busy = busy || hb.InferenceBusy > 0
		}
		c.mu.Unlock()
		if model == "" {
			continue
		}
		out = append(out, mcpModel{Model: model, Node: c.nodeLabel(id), NodeID: id, Ctx: c.nodeCtx(id), Busy: busy})
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Model != out[j].Model {
			return out[i].Model < out[j].Model
		}
		return out[i].Node < out[j].Node
	})
	return out
}

// nodeForModel picks the node to answer with a model name: an exact name first, then a part of one
// (case ignored), a free node before a busy one. "" or "auto" is "", meaning Outpost chooses.
func (c *Controller) nodeForModel(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || strings.EqualFold(name, "auto") {
		return "", nil
	}
	models := c.loadedModels()
	pick := func(match func(m mcpModel) bool) string {
		best := ""
		for _, m := range models {
			if !match(m) {
				continue
			}
			if !m.Busy {
				return m.NodeID
			}
			if best == "" {
				best = m.NodeID
			}
		}
		return best
	}
	if id := pick(func(m mcpModel) bool { return m.Model == name }); id != "" {
		return id, nil
	}
	low := strings.ToLower(name)
	matches := map[string]bool{}
	for _, m := range models {
		if strings.Contains(strings.ToLower(m.Model), low) {
			matches[m.Model] = true
		}
	}
	if len(matches) > 1 {
		var names []string
		for n := range matches {
			names = append(names, n)
		}
		sort.Strings(names)
		return "", fmt.Errorf("%q matches more than one loaded model (%s); give more of the name", name, strings.Join(names, ", "))
	}
	if id := pick(func(m mcpModel) bool { return strings.Contains(strings.ToLower(m.Model), low) }); id != "" {
		return id, nil
	}
	return "", fmt.Errorf("no node has a model called %q loaded; list_models shows the loaded ones", name)
}

func (c *Controller) mcpListModels() (string, any) {
	models := c.loadedModels()
	if len(models) == 0 {
		return "No model is loaded on any node that can answer now. Load one in the web UI (Models) or with `outpost models load`.", map[string]any{"models": []mcpModel{}}
	}
	var sb strings.Builder
	for _, m := range models {
		state := "free"
		if m.Busy {
			state = "busy"
		}
		fmt.Fprintf(&sb, "- %s on %s (context %d tokens, %s)\n", m.Model, m.Node, m.Ctx, state)
	}
	sb.WriteString("Pass a model name (or a part of one) as model to start_chat or start_task.")
	return sb.String(), map[string]any{"models": models}
}

// mcpOwnChat is the caller's own chat with that id that start_chat made, or an error that does not say
// whether another chat has that id. Only Agent chats: a message sent to a project conversation or an
// ordinary chat would act as if its owner typed it (a paid planner's answer, [start task] blocks, the
// chat's own tools), which would get round the MCP settings for paid planners and approval.
func (c *Controller) mcpOwnChat(ctx context.Context, id string) (*Chat, error) {
	ch := c.getChat(id)
	if ch == nil {
		return nil, fmt.Errorf("no such chat")
	}
	ch.mu.Lock()
	owner, agent, project := ch.Owner, ch.Agent, ch.ProjectID
	ch.mu.Unlock()
	// A chat that start_chat made and that was later moved into a project is a project conversation now:
	// its answers can come from the project's planner and start tasks, so it is out of reach like the rest.
	if !agent || project != "" || !owns(mcpUser(ctx).ID, owner) {
		return nil, fmt.Errorf("no such chat")
	}
	return ch, nil
}

func (c *Controller) mcpStartChat(ctx context.Context, a map[string]any) (string, bool) {
	prompt := argStr(a, "prompt")
	if prompt == "" {
		return "prompt is required", true
	}
	node, err := c.nodeForModel(argStr(a, "model"))
	if err != nil {
		return err.Error(), true
	}
	// A plain chat only: a project conversation would act on [start task] and thread blocks in the answer,
	// which would get round the MCP settings for paid planners and approval.
	off := false
	req := map[string]any{"text": prompt, "node": firstNonEmpty(node, "auto"), "run_code": &off}
	code, b := c.mcpLocal(context.WithValue(ctx, agentChatKey{}, true), "POST", "/api/chats", req)
	if code != 200 {
		return "could not start the chat: " + errText(b), true
	}
	var r struct{ ID string }
	json.Unmarshal(b, &r)
	return fmt.Sprintf("Started chat %s; the answer is being written now. Fetch it with chat_reply (wait_seconds up to 50). It is also in the web UI: %s", r.ID, c.mcpLink("/chat/"+r.ID)), false
}

func (c *Controller) mcpSendChat(ctx context.Context, a map[string]any) (string, bool) {
	id, text := argStr(a, "chat_id"), argStr(a, "text")
	if text == "" {
		return "text is required", true
	}
	if _, err := c.mcpOwnChat(ctx, id); err != nil {
		return err.Error(), true
	}
	req := map[string]any{"text": text}
	if m := argStr(a, "model"); m != "" {
		node, err := c.nodeForModel(m)
		if err != nil {
			return err.Error(), true
		}
		req["node"] = firstNonEmpty(node, "auto")
	}
	code, b := c.mcpLocal(ctx, "POST", "/api/chats/"+url.PathEscape(id)+"/messages", req)
	if code != 200 {
		return "message refused: " + errText(b), true
	}
	return "Sent; the answer is being written. Fetch it with chat_reply.", false
}

// mcpChatReply reports the chat's last answer, or that it is still being written. wait_seconds (at most
// 50, under the 60 second request limit MCP clients use by default) waits for the answer first.
func (c *Controller) mcpChatReply(ctx context.Context, a map[string]any) (string, bool) {
	ch, err := c.mcpOwnChat(ctx, argStr(a, "chat_id"))
	if err != nil {
		return err.Error(), true
	}
	wait := 0
	if f, ok := a["wait_seconds"].(float64); ok && f > 0 {
		wait = min(int(f), 50)
	}
	deadline := time.Now().Add(time.Duration(wait) * time.Second)
	for {
		ch.mu.Lock()
		busy := ch.Busy
		var last *ChatMsg
		if n := len(ch.Messages); n > 0 && ch.Messages[n-1].Role == "assistant" {
			m := ch.Messages[n-1]
			last = &m
		}
		ch.mu.Unlock()
		if busy == "" || !time.Now().Before(deadline) {
			return mcpReplyText(ch.ID, busy, last)
		}
		select {
		case <-ctx.Done():
			return "stopped waiting: " + ctx.Err().Error(), true
		case <-time.After(500 * time.Millisecond):
		}
	}
}

func mcpReplyText(id, busy string, last *ChatMsg) (string, bool) {
	if busy != "" {
		s := "Still " + busy + "; call chat_reply again."
		if last != nil && last.Text != "" {
			s += "\n\nSo far:\n" + mcpClip(last.Text, 50<<10)
		}
		return s, false
	}
	if last == nil {
		return "No answer in chat " + id + " yet.", false
	}
	if last.Error != "" && last.Text == "" {
		s := "The answer failed: " + last.Error
		if last.Partial != "" {
			s += "\n\nWhat it had written until then:\n" + mcpClip(last.Partial, 200<<10)
		}
		return s, true
	}
	text := mcpClip(last.Text, 200<<10)
	var meta []string
	if last.Model != "" {
		meta = append(meta, last.Model)
	}
	if last.TPS > 0 {
		meta = append(meta, fmt.Sprintf("%.1f tok/s", last.TPS))
	}
	if last.Cut {
		meta = append(meta, "stopped at the length limit")
	}
	if len(meta) > 0 {
		text += "\n\n(" + strings.Join(meta, ", ") + ")"
	}
	return text, false
}

func mcpClip(s string, n int) string {
	out, _, _, cut := clipLines(s, n)
	if !cut {
		return out
	}
	return out + "\n…(cut at " + fmt.Sprint(n>>10) + " KB)"
}

// mcpChatRoutes adds the chat handlers the tools call in process.
func (c *Controller) mcpChatRoutes(m *http.ServeMux) {
	m.HandleFunc("POST /api/chats", c.handleNewChat)
	m.HandleFunc("POST /api/chats/{id}/messages", c.handleChatSend)
}
