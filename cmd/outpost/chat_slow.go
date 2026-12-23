package main

import (
	"context"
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
		"task", "tasks", "model", "models", "server", "servers", "vm", "vms",
		// Not "machine" alone: a washing machine is no node.
		"my machine*", "our machine*", "the machines", "these machines", "all machines", "which machine*", "what machines", "each machine", "every machine",
		"my computers", "our computers", "the computers", "all computers", "which computer*", "what computers", "each computer", "every computer"}
	// remoteWords are about the saved SSH servers and web APIs, whose texts are as long as all the other cluster tools' together.
	remoteWords = []string{"ssh", "api", "apis", "server", "servers", "vm", "vms", "gitea", "forgejo", "github", "proxmox"}
	heldWeak    = []string{"load", "loaded", "speed", "fast", "faster", "slow", "memory", "status", "running", "build", "code", "project", "start", "run"}
)

// holdBack holds back the tools that nothing in typed (what the person wrote in this chat) is about.
func (ct *clusterTools) holdBack(typed string) {
	norm := strings.ReplaceAll(bgNorm(typed), " machine learning ", " ")
	ct.held = len(ct.names()) > 0 && bgHits(norm, heldWords) == 0 && bgHits(norm, heldWeak) < 2 && !named(norm, ct.nodeNames())
	ct.heldRemote = !ct.noCluster && (ct.sshOffered() || ct.apiOffered()) && bgHits(norm, remoteWords) == 0 && !named(norm, ct.remoteNames())
	if st := ct.skills; st != nil {
		st.held = len(st.loaded) == 0 && !st.about(typed)
		if st.shortlisted() && len(st.listed) > slowSkillList {
			st.listed = st.listed[:slowSkillList] // best match first
		}
	}
}

func (ct *clusterTools) nodeNames() []string {
	var names []string
	ct.c.mu.Lock()
	defer ct.c.mu.Unlock()
	for _, n := range ct.c.nodes {
		names = append(names, n.Name)
	}
	return names
}

// remoteNames are the saved SSH servers and web APIs this chat may use.
func (ct *clusterTools) remoteNames() []string {
	var names []string
	if ct.sshOffered() {
		names = append(names, ct.c.sshChatNames()...)
	}
	if ct.apiOffered() {
		for _, a := range ct.c.apiChatList() {
			name, _, _ := strings.Cut(a, " (")
			names = append(names, name)
		}
	}
	return names
}

// named reports whether the message has one of the names in it.
func named(norm string, names []string) bool {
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
	return ct != nil && (ct.held || ct.heldRemote || ct.skills.isHeld())
}

// isHeld reports whether a tool of names is held back.
func (ct *clusterTools) isHeld(name string) bool {
	if name == toolSSHRun || name == toolAPIRequest {
		return ct.heldRemote
	}
	return ct.held
}

func (st *skillTools) isHeld() bool { return st != nil && st.held }

// heldTools are the definitions held back.
func (ct *clusterTools) heldTools() []agentTool {
	if ct == nil {
		return nil
	}
	var out []agentTool
	for _, n := range ct.names() {
		if ct.isHeld(n) {
			out = append(out, ct.def(n))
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
	}
	if ct.heldRemote {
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

// openMore runs the more_tools call: the held-back tools and their rules join the next request (chatWithToolset puts
// them where they would have been), and stay for the rest of the chat.
func (ct *clusterTools) openMore() string {
	defs := ct.heldTools()
	if len(defs) == 0 {
		return "All tools are already listed."
	}
	ct.held, ct.heldRemote, ct.opened = false, false, true
	if ct.skills != nil {
		ct.skills.held = false
	}
	if ch := ct.c.getChat(ct.chatID); ch != nil {
		ch.mu.Lock()
		ch.MoreTools = true
		ch.mu.Unlock()
	}
	text := "These tools can be called now:"
	for _, d := range defs {
		text += " " + d.Name
	}
	return text + ". How to use them is in your instructions." + ct.skills.front()
}

// takeOpened is true once after more_tools brought the held-back tools.
func (ct *clusterTools) takeOpened() bool {
	o := ct.opened
	ct.opened = false
	return o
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
	return b.String(), ch.MoreTools
}

// The question for a fact to remember (memory.go) follows an answer on the same node. A slow node takes 10 to 30
// seconds over it, and the finished answer used to wait for that. There the answer is saved first and the question
// asked afterwards; the person's next message ends it, so that they never wait for it. The node is not reserved for the
// question (nor for the title), so other work can be sent there and wait behind it: reserving it would make that next
// message wait, or go to a node that has not read this chat.

// askAfterAnswer asks for the fact and puts it under the saved answer. It is false when the question was ended.
func (c *Controller) askAfterAnswer(ctx context.Context, ch *Chat, msgID string, ask func(context.Context) string) bool {
	fact := ask(ctx)
	ch.mu.Lock()
	defer ch.mu.Unlock()
	if ctx.Err() != nil { // whoever ended it has already cleared or replaced cancelAsk
		return false
	}
	ch.cancelAsk()
	ch.cancelAsk = nil
	if i := ch.msgIndex(msgID); fact != "" && i >= 0 && ch.Messages[i].Suggest == "" && c.memorySuggestOn() {
		ch.Messages[i].Suggest = fact
		ch.saveLocked()
		taskLive.changed("chat_" + ch.ID)
	}
	return true
}

// stopAskLocked ends the memory question still running after the last answer; it does not count as one of the chat's
// tries (maxMemoryTries). It is called with ch.mu held.
func (ch *Chat) stopAskLocked() {
	if ch.cancelAsk != nil {
		ch.cancelAsk()
		ch.cancelAsk = nil
		ch.MemTries = max(ch.MemTries-1, 0)
	}
}

// clusterSystemShort and clusterShortDefs say the same as clusterSystem and clusterToolDefs in under half the tokens.
// A question about the cluster cannot do without these tools, so on a slow node their length is most of the wait. A
// 4B model picked as well from them as from the long ones (docs/roadmap/short-chats-on-slow-nodes.md); models on
// faster nodes keep the long ones, which were tuned on more models. The tools themselves take the same arguments:
// what is left out here (a mixture of experts the library does not know) still works when a model sends it.
const clusterSystemShort = "\n\nYou can look at the cluster and change it with the tools. Call one only when the person asks about the nodes, models or their tasks, or asks you to load, unload or start something; answer everything else directly. " +
	"To load, switch or unload, call load_model or unload_model at once with the names as the person wrote them: the app checks them and asks the person to confirm. Say in one line what you are about to do first. " +
	"For how fast or how well a model would run or fit somewhere, call estimate_speed at once; never give a speed from memory. Never claim a change you did not get a result for, and never invent a node or model name. If the person said no, do not try again."

var clusterShortDefs = map[string]agentTool{
	"cluster_status": {Name: "cluster_status", Description: "The nodes online, the model each has loaded, whether it is busy, and how many tasks run or wait.", Params: objSchema(nil, map[string]any{})},
	"list_models":    {Name: "list_models", Description: "The models that can be loaded, with their size.", Params: objSchema(nil, map[string]any{})},
	"list_tasks": {Name: "list_tasks", Description: "The person's recent tasks: id, title, status.",
		Params: objSchema(nil, map[string]any{"limit": map[string]any{"type": "integer"}})},
	"task_status": {Name: "task_status", Description: "How one task is going: plan, progress, test results.",
		Params: objSchema([]string{"task_id"}, map[string]any{"task_id": str("id from list_tasks")})},
	"task_files": {Name: "task_files", Description: "A task's files, or with path the text of one.",
		Params: objSchema([]string{"task_id"}, map[string]any{"task_id": str("id from list_tasks"), "path": map[string]any{"type": "string"}})},
	"estimate_speed": {Name: "estimate_speed", Description: "How fast a model would run on a node or on other hardware, and whether it fits.",
		Params: objSchema(nil, map[string]any{
			"model":         str("the model's name as written; leave out when only its size is given"),
			"node":          str("a cluster node's name, never a graphics card's"),
			"bandwidth_gbs": map[string]any{"type": "number", "description": "memory bandwidth in GB/s of hardware that is not a node"},
			"memory_gb":     map[string]any{"type": "number", "description": "memory of that hardware"},
			"size_gb":       map[string]any{"type": "number", "description": "file size, only if the person gave it"},
		})},
	actStartTask: {Name: actStartTask, Description: "Starts a coding task: building or changing code. The person confirms.",
		Params: objSchema([]string{"prompt"}, map[string]any{"prompt": str("the whole request, understandable on its own")})},
	actLoadModel: {Name: actLoadModel, Description: "Loads or switches the model on a node; any part of a model's name will do. The person confirms.",
		Params: objSchema([]string{"model", "node"}, map[string]any{"model": map[string]any{"type": "string"}, "node": map[string]any{"type": "string"}})},
	actUnload: {Name: actUnload, Description: "Unloads a node's model to free its memory. The person confirms.",
		Params: objSchema([]string{"node"}, map[string]any{"node": map[string]any{"type": "string"}})},
}

// def is the definition of a cluster tool, the short one on a slow node where there is one.
func (ct *clusterTools) def(name string) agentTool {
	if d, ok := clusterShortDefs[name]; ok && ct.short {
		return d
	}
	return clusterToolDefs[name]
}

// rules is the cluster tools' part of the system message.
func (ct *clusterTools) rules() string {
	if ct.short {
		return clusterSystemShort
	}
	return clusterSystem
}
