package main

import (
	"math"
	"strings"
)

// Short chats on slow nodes. A node model is offered the cluster tools and the skills with every chat message, and
// their descriptions and rules are most of a short chat's prompt: a five-word question went out as 4,400 tokens. A
// GPU reads that in seconds. A small machine without one took almost 4 minutes (the lab's jetson01 reads about 20
// tokens a second, 2026-12-23) before it wrote a word.
//
// So on a node that was measured to read slowly, a plain chat holds those tools back while nothing the person typed
// is about them, and offers one small tool, more_tools, that brings them back. What was held back is offered in full
// from the first message that is about it, or once the model asks, and then stays for the rest of the chat: the
// node keeps the start of the prompt it has read only as long as it does not change.
//
// Faster nodes, nodes not measured yet and project chats are sent the same prompt as before.

const (
	slowReadTPS    = 100 // tokens a second; below this the held-back part alone takes over half a minute
	minReadMeasure = 256 // newly read tokens in a call whose reading speed says something about the node
	maxReadSpeeds  = 20  // models remembered per node
	slowSkillList  = 3   // skills listed next to the message on a slow node
	toolMoreTools  = "more_tools"
)

// chatSlow is what was decided for a chat on one node and model. It is kept, so that a node near the limit does not
// get another prompt start, and so have to read everything again, from one message to the next.
type chatSlow struct {
	node, model string
	slow        bool
}

// noteReadSpeedLocked folds the prompt reading speed of a finished call into the node's figure for that model. It is
// called with c.mu held.
func (c *Controller) noteReadSpeedLocked(n *NodeRec, out *InferenceOutput) {
	if out.Model == "" || out.PromptTPS <= 0 || out.PromptTokens-out.CachedTokens < minReadMeasure {
		return
	}
	old, known := n.ReadTPS[out.Model]
	v := out.PromptTPS
	if known {
		v = 0.7*old + 0.3*v
	}
	v = math.Round(v*10) / 10
	if known && math.Abs(v-old) < 0.05*old {
		return // not worth a save
	}
	// The map is replaced, not changed: node records are copied and read outside the lock.
	next := make(map[string]float64, len(n.ReadTPS)+1)
	for k, x := range n.ReadTPS {
		if known || len(next) < maxReadSpeeds-1 {
			next[k] = x
		}
	}
	next[out.Model] = v
	n.ReadTPS = next
	c.saveNodesSoonLocked()
}

// slowReader reports whether the node was measured to read prompts slowly with this model.
func (c *Controller) slowReader(node, model string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := c.nodes[node]
	if n == nil {
		return false
	}
	v := n.ReadTPS[model]
	return v > 0 && v < slowReadTPS
}

// chatSlowOn is slowReader, decided once for a chat on a node and model.
func (c *Controller) chatSlowOn(chatID, node, model string) bool {
	slow := c.slowReader(node, model)
	ch := c.getChat(chatID)
	if ch == nil {
		return slow
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ch.slow.node != node || ch.slow.model != model {
		ch.slow = chatSlow{node, model, slow}
	}
	return ch.slow.slow
}

// Words that are about the cluster tools. One of heldWords is enough; heldWeak count two or more together.
var (
	heldWords = []string{"node*", "gpu", "gpus", "vram", "cluster", "outpost", "unload", "gguf", "tok s", "tokens per second",
		"task", "tasks", "model", "models", "ssh", "api", "server", "servers"}
	heldWeak = []string{"load", "loaded", "speed", "fast", "faster", "slow", "memory", "status", "running", "build", "code", "project", "start", "run"}
)

// holdBack holds back the tools that nothing in typed (what the person wrote in this chat) is about.
func (ct *clusterTools) holdBack(typed string) {
	norm := bgNorm(typed)
	ct.held = len(ct.names()) > 0 && bgHits(norm, heldWords) == 0 && bgHits(norm, heldWeak) < 2 && !ct.namesSomething(norm)
	if st := ct.skills; st != nil {
		st.held = len(st.loaded) == 0 && !st.about(typed)
		if st.shortlisted() && len(st.listed) > slowSkillList {
			st.listed = st.listed[:slowSkillList] // best match first
		}
	}
}

// namesSomething: the message names a node, a saved SSH server or a saved API.
func (ct *clusterTools) namesSomething(norm string) bool {
	var names []string
	ct.c.mu.Lock()
	for _, n := range ct.c.nodes {
		names = append(names, n.Name)
	}
	ct.c.mu.Unlock()
	if ct.sshOffered() {
		names = append(names, ct.c.sshChatNames()...)
	}
	if ct.apiOffered() {
		for _, a := range ct.c.apiChatList() {
			name, _, _ := strings.Cut(a, " (")
			names = append(names, name)
		}
	}
	for _, name := range names {
		if n := strings.TrimSpace(bgNorm(name)); n != "" && strings.Contains(norm, " "+n+" ") {
			return true
		}
	}
	return false
}

// about reports whether the text is about one of the skills: a word of its name, or two of its description.
func (st *skillTools) about(text string) bool {
	qs := queryWords(text)
	for _, s := range st.list {
		name, desc, n := wordSet(s.Name), wordSet(s.Description), 0
		for _, q := range qs {
			switch {
			case q == "help": // starts "home-lab-helper", and half of all questions
			case wordMatch(name, q):
				return true
			case !skillFiller[q] && desc[q]:
				n++
			}
		}
		if n >= 2 {
			return true
		}
	}
	return strings.Contains(strings.ToLower(text), "skill") // to make one, with none there yet
}

// skillFiller are words many skill descriptions share that say nothing about what the skill is for.
var skillFiller = map[string]bool{"use": true, "when": true, "asked": true, "ask": true, "not": true, "then": true, "one": true, "two": true, "three": true,
	"such": true, "other": true, "another": true, "someone": true, "something": true, "person": true, "their": true, "them": true, "out": true, "own": true,
	"which": true, "why": true, "find": true, "help": true, "need": true, "needs": true, "like": true, "example": true, "good": true, "more": true, "has": true,
	"does": true, "before": true, "way": true, "name": true, "list": true, "say": true, "says": true, "write": true, "explain": true}

// holding reports whether anything is held back in this answer.
func (ct *clusterTools) holding() bool {
	return ct != nil && (ct.held || ct.skills.isHeld())
}

func (st *skillTools) isHeld() bool { return st != nil && st.held }

// heldTools are the definitions held back.
func (ct *clusterTools) heldTools() []agentTool {
	if ct == nil {
		return nil
	}
	var out []agentTool
	if ct.held {
		for _, n := range ct.names() {
			out = append(out, clusterToolDefs[n])
		}
	}
	if ct.skills.isHeld() {
		out = append(out, ct.skills.defs()...)
	}
	return out
}

// moreToolsDef is the tool that brings the held-back ones, naming what this person would get.
func (ct *clusterTools) moreToolsDef() agentTool {
	var use []string
	if ct.held {
		use = append(use, "to check this cluster's nodes, models or tasks, or how fast a model would run")
		if ct.plain {
			use = append(use, "to start a coding task")
		}
		if ct.admin {
			use = append(use, "to load or unload a model")
		}
		if ct.sshOffered() {
			use = append(use, "to run a command on a saved server")
		}
		if ct.apiOffered() {
			use = append(use, "to call a saved web API")
		}
	}
	if ct.skills.isHeld() {
		use = append(use, "to use or save a skill (instructions for a kind of job)")
	}
	return agentTool{Name: toolMoreTools, Description: "Shows more tools, which you can call next. Use when: the person asks you " + strings.Join(use, ", ") +
		". Not for: anything you can answer yourself.", Params: objSchema(nil, map[string]any{})}
}

// openMore runs the more_tools call: the held-back tools join the next request, and stay for the rest of the chat.
func (ct *clusterTools) openMore() string {
	defs := ct.heldTools()
	if len(defs) == 0 {
		return "All tools are already listed."
	}
	cluster, skills := ct.held, ct.skills.isHeld()
	ct.held, ct.opened = false, append(ct.opened, defs...)
	text := "These tools can be called now:"
	for _, d := range defs {
		text += " " + d.Name
	}
	text += "."
	if cluster {
		text += ct.clusterText()
	}
	if skills {
		ct.skills.held = false
		text += ct.skills.system() + ct.skills.front()
	}
	if ch := ct.c.getChat(ct.chatID); ch != nil {
		ch.mu.Lock()
		ch.moreTools = true
		ch.mu.Unlock()
	}
	return text
}

// takeOpened returns the tools more_tools brought since the last round (once each).
func (ct *clusterTools) takeOpened() []agentTool {
	p := ct.opened
	ct.opened = nil
	return p
}

// typedInChat is everything the person typed in the chat, and whether the model already asked for the tools held
// back in it.
func (c *Controller) typedInChat(chatID string) (typed string, opened bool) {
	ch := c.getChat(chatID)
	if ch == nil {
		return "", false
	}
	ch.mu.Lock()
	defer ch.mu.Unlock()
	var b strings.Builder
	for _, m := range ch.Messages {
		if m.Role == "user" {
			b.WriteString(m.Text)
			b.WriteByte('\n')
		}
	}
	return b.String(), ch.moreTools
}
