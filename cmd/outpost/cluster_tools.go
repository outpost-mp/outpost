package main

// Cluster tools for chat: the same cluster questions and actions the MCP server offers (mcp_server.go),
// as tool calls a chat model can make, and as slash commands a person types (chat_commands.go).
//
// Reading tools run at once and show as a chip under the answer. Tools that change the cluster
// (start a task, load or unload a model) put a card in the chat and run only on the person's click;
// nobody answering counts as no. A typed slash command is the person's own OK, so it runs without a card.
// The chat acts as its owner: everybody sees only their own tasks, and loading and unloading are for
// admins, whose tools the other people are never offered. See docs/chat-and-api.md.

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"
)

const clusterAskTimeout = 120 * time.Second

// Kinds of action that need the person's OK, and that "Always allow" can remember.
const (
	actStartTask = "start_task"
	actLoadModel = "load_model"
	actUnload    = "unload_model"
)

var actionKinds = []string{actStartTask, actLoadModel, actUnload, toolMakeImage, toolMake3D}

// clusterSystem is added to the system message when the cluster tools are on.
const clusterSystem = "\n\nYou can look at the cluster and act on it with tools (cluster_status, list_models, list_tasks, task_status, task_files, estimate_speed, and for some people start_task, load_model, unload_model). " +
	"Call a tool only when the person asks about the nodes, models or their tasks, or asks you to load, unload or start something; answer everything else directly. " +
	"Anything that changes the cluster asks the person first: say in one line what you are about to do, then call the tool. " +
	"To load, switch or unload, call load_model or unload_model straight away with the node and model as the person wrote them (\"switch node01 to the 7B model\" is load_model, \"free up memory on node01\" is unload_model): the app checks the names and asks them to confirm, and a wrong name comes back with the choices. Do not look names up first. " +
	"For \"how fast would X run\" call estimate_speed and report its numbers and the bandwidth it assumed; never give a speed from memory. Never claim a change you did not get a result for. If the person said no, do not try again. Never invent a node or model name the person did not write."

type clusterKey struct{}

func clusterToolsFrom(ctx context.Context) *clusterTools {
	ct, _ := ctx.Value(clusterKey{}).(*clusterTools)
	return ct
}

// clusterTools is what one chat answer (or one typed command) may do, and what it did.
type clusterTools struct {
	c       *Controller
	chatID  string
	user    *User
	uid     string
	admin   bool
	plain   bool   // a plain chat: start_task is offered (project chats start tasks with their own blocks)
	node    string // the node answering this chat; it can never be unloaded or loaded over from here
	asked   bool   // a typed command: the person already said yes
	tainted bool   // outside text (web, a document from a link) is in this answer: Always allow is ignored
	mu      sync.Mutex
	notes   []string
	onNote  func([]string)
	// connectors: outside MCP servers (connectors.go). noCluster is set when only those are on (the cluster tools setting is off).
	conn       *connectorTools
	noCluster  bool
	connSrc    map[string]bool // connectors whose replies are in this answer
	skills     *skillTools     // skills_chat.go; nil when skills are off
	recall     *recallTools    // recall.go: the person's past chats and memory; nil unless they turned it on
	ssh        bool            // ssh_chat.go, http_apis_chat.go: this answer may run commands on saved SSH servers and call saved web APIs (an admin's own plain chat)
	held       bool            // chat_slow.go: the cluster tools are held back behind more_tools
	heldRemote bool            // the same for ssh_run and api_request
	short      bool            // chat_slow.go: short descriptions and rules, for a node that reads slowly
	opened     bool            // more_tools was called; the next request takes it
	flag       *outsideFlag    // this answer's own mark (chat_docs.go); nil for typed commands
	// carried: the conversation holds text the person brought in but did not type (webStats.carried).
	// knownURL says whether the person wrote an address or a search of this answer gave it; shownURLs are the
	// addresses connector results of this answer showed word for word (connectorTools.run).
	carried   bool
	knownURL  func(key string) bool
	shownURLs map[string]bool
}

// newClusterTools is nil when the chat has no owner account that may use them or the setting is off.
func (c *Controller) newClusterTools(chatID string, plain bool, node string) *clusterTools {
	owner := c.chatOwnerOf(chatID)
	u := c.currentUser(ownerID(owner))
	if u == nil {
		return nil
	}
	ct := &clusterTools{c: c, chatID: chatID, user: u, uid: ownerID(owner), admin: u.isAdmin(), plain: plain, node: node}
	ct.tainted = chatOutside(c.getChat(chatID))
	ct.onNote = func(n []string) {
		if ch := c.getChat(chatID); ch != nil {
			ch.mu.Lock()
			ch.Reading = n
			ch.mu.Unlock()
			taskLive.changed("chat_" + chatID)
		}
	}
	return ct
}

func (c *Controller) clusterToolsOn() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.settings.ChatClusterToolsOff
}

func (ct *clusterTools) setTainted() {
	ct.mu.Lock()
	ct.tainted = true
	ct.mu.Unlock()
	ct.flag.set()
}

func (ct *clusterTools) isTainted() bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.tainted || len(ct.connSrc) > 0
}

// setAddresses hands over what the answer's web tools know (chatWithToolset).
func (ct *clusterTools) setAddresses(carried bool, known func(string) bool) {
	ct.mu.Lock()
	ct.carried = ct.carried || carried
	if known != nil {
		ct.knownURL = known
	}
	ct.mu.Unlock()
}

func (ct *clusterTools) isCarried() bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.carried
}

// sawAddresses records the addresses a result showed, so a later call may use one of them as it stands. An
// address the call itself handed over in another form (without https:// in front, say) is not one the result
// showed: a tool that repeats its input must not make a made-up address known.
func (ct *clusterTools) sawAddresses(text string, args any) {
	sent := strings.ToLower(strings.Join(argTexts(args), "\n"))
	ct.mu.Lock()
	defer ct.mu.Unlock()
	for _, m := range pageURLRe.FindAllString(text, -1) {
		k := pageKey(m)
		if k == "" || len(ct.shownURLs) >= 2000 {
			continue
		}
		if _, rest, ok := strings.Cut(k, "://"); ok && strings.Contains(sent, strings.ToLower(rest)) {
			continue
		}
		if ct.shownURLs == nil {
			ct.shownURLs = map[string]bool{}
		}
		ct.shownURLs[k] = true
	}
}

// argTexts are all the names and string values in a call's arguments.
func argTexts(args any) []string {
	var texts []string
	var walk func(v any)
	walk = func(v any) {
		switch x := v.(type) {
		case string:
			texts = append(texts, x)
		case []any:
			for _, e := range x {
				walk(e)
			}
		case map[string]any:
			for k, e := range x {
				texts = append(texts, k)
				walk(e)
			}
		}
	}
	walk(args)
	return texts
}

var (
	// argURLRe finds anything address-like in an argument: any letter case, one or more slashes of either kind,
	// up to the next blank. Wider than pageURLRe on purpose: what a tool on another machine makes of a string
	// is not known here.
	argURLRe = regexp.MustCompile(`(?i)https?:[\\/]+\S+`)
	// argHostRe is an address without http in front: host.tld/path or host.tld?query.
	argHostRe = regexp.MustCompile(`(?i)^(?:[a-z0-9-]+\.)+[a-z]{2,}(?::\d+)?[/?]\S*$`)
	// argBareHostRe is a host name alone or with anything after it (in an argument named as an address).
	argBareHostRe = regexp.MustCompile(`(?i)^(?:[a-z0-9-]+\.)+[a-z]{2,}(?::\d+)?(?:[/?#]\S*)?$`)
	// argURLNameRe: names of arguments that hold an address.
	argURLNameRe = regexp.MustCompile(`(?i)url|uri|link|href|address|endpoint|site|page|host|domain`)
)

// argKey is pageKey for an address in a call's arguments, and "" when it has anything that the compared
// form would drop or that a known address cannot have: a fragment, a quote or bracket, a backslash, more
// than one punctuation mark at its end.
func argKey(raw string) string {
	if strings.ContainsAny(raw, "#<>\"'`()[]{}\\|^") {
		return ""
	}
	if t := strings.TrimRight(raw, ".,;:!?"); len(raw)-len(t) > 1 {
		return ""
	}
	i := strings.Index(raw, ":")
	if i < 0 || !strings.HasPrefix(raw[i:], "://") || strings.HasPrefix(raw[i:], ":///") {
		return ""
	}
	return pageKey(raw)
}

// known is the check for the person's addresses as it stands now (setAddresses), or nil.
func (ct *clusterTools) known() func(string) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return ct.knownURL
}

// madeUpAddress returns the first web address in a call's arguments that nobody gave: it is not in the
// person's messages or attachments, not from this answer's search, and not shown word for word by a connector
// result of this answer. Such an address may have been put together from text the answer read, with private
// text inside it. Text sent beside a known address (another argument, a body) is not judged here: tools that
// can change things have their own rules (connectorTools.run).
func (ct *clusterTools) madeUpAddress(args any) string {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	known := func(k string) bool {
		return k != "" && (ct.shownURLs[k] || (ct.knownURL != nil && ct.knownURL(k)))
	}
	var check func(name string, v any) string
	check = func(name string, v any) string {
		switch x := v.(type) {
		case []any:
			for _, e := range x {
				if m := check(name, e); m != "" {
					return m
				}
			}
		case map[string]any:
			for k, e := range x {
				if m := check(k, e); m != "" {
					return m
				}
				if m := check("", k); m != "" {
					return m
				}
			}
		case string:
			whole := strings.TrimSpace(x)
			if loc := argURLRe.FindStringIndex(whole); loc != nil && loc[0] == 0 && loc[1] != len(whole) {
				return whole // an address with blanks in it: a tool may send all of it
			}
			for _, m := range argURLRe.FindAllString(x, -1) {
				if !known(argKey(m)) {
					return m
				}
			}
			if argURLRe.MatchString(x) || whole == "" {
				return ""
			}
			// no http in front: judged when the argument is named as an address, or the value is nothing but one
			if (argURLNameRe.MatchString(name) && argBareHostRe.MatchString(whole)) || argHostRe.MatchString(whole) {
				if !(known(argKey("https://"+whole)) || known(argKey("http://"+whole))) {
					return whole
				}
			}
		}
		return ""
	}
	return check("", args)
}

// setConnTainted marks the answer as holding outside text from one connector.
func (ct *clusterTools) setConnTainted(id string) {
	ct.mu.Lock()
	if ct.connSrc == nil {
		ct.connSrc = map[string]bool{}
	}
	ct.connSrc[id] = true
	ct.mu.Unlock()
	ct.flag.set()
}

// taintedApartFrom: outside text from a source other than this connector (the web, a document, another connector).
func (ct *clusterTools) taintedApartFrom(id string) bool {
	ct.mu.Lock()
	defer ct.mu.Unlock()
	if ct.tainted {
		return true
	}
	for k := range ct.connSrc {
		if k != id {
			return true
		}
	}
	return false
}

func (ct *clusterTools) note(s string) {
	ct.mu.Lock()
	if len(ct.notes) < maxProjectReadNotes {
		ct.notes = append(ct.notes, s)
	}
	n := append([]string(nil), ct.notes...)
	ct.mu.Unlock()
	if ct.onNote != nil {
		ct.onNote(n)
	}
}

func (ct *clusterTools) allNotes() []string {
	if ct == nil {
		return nil
	}
	ct.mu.Lock()
	defer ct.mu.Unlock()
	return append([]string(nil), ct.notes...)
}

var clusterToolDefs = map[string]agentTool{
	"estimate_speed": estimateSpeedDef,
	toolSSHRun:       sshRunDef,
	toolAPIRequest:   apiRequestDef,
	"cluster_status": {Name: "cluster_status", Description: "Returns the nodes online, the model each has loaded, whether it is busy, and how many tasks run or wait. Use when: asked about the nodes, what is loaded or how busy the cluster is. Not for: the models available to load (use list_models) or one task (use task_status).", Params: objSchema(nil, map[string]any{})},
	"list_models":    {Name: "list_models", Description: "Returns the models in the library that are ready to load, with their size and which nodes have each loaded. Use when: asked what models exist or before load_model. Not for: what a node has loaded right now (use cluster_status).", Params: objSchema(nil, map[string]any{})},
	"list_tasks": {Name: "list_tasks", Description: "Returns the person's most recent tasks with id, title and status. Use when: asked what tasks exist or to find a task id. Not for: details of one task (use task_status).",
		Params: objSchema(nil, map[string]any{"limit": map[string]any{"type": "integer", "description": "how many (default 10, at most 50)"}})},
	"task_status": {Name: "task_status", Description: "Returns one task's state: questions waiting, the plan, subtask progress, test results and the result note. Use when: asked how a task is going. Not for: the list of tasks (use list_tasks) or its files (use task_files).",
		Params: objSchema([]string{"task_id"}, map[string]any{"task_id": str("task id from list_tasks, e.g. t_ab12cd")})},
	"task_files": {Name: "task_files", Description: "Returns the list of a task's files, or with path one file's text. Use when: asked what a task wrote or to show one of its files. Not for: progress or test results (use task_status).",
		Params: objSchema([]string{"task_id"}, map[string]any{"task_id": str("task id"), "path": str("optional file path from the list")})},
	actStartTask: {Name: actStartTask, Description: "Starts a coding task on the cluster after the person says yes; a planner splits it for the nodes. Use when: the person asks to build or change code. Not for: questions, or checking a task (use task_status). Write the whole request, understandable on its own.",
		Params: objSchema([]string{"prompt"}, map[string]any{"prompt": str("what to build or change, in full, e.g. a Python CLI that converts CSV to JSON, with tests")})},
	actLoadModel: {Name: actLoadModel, Description: "Loads a model on a node after the person says yes, replacing what it has loaded; a catalog model is downloaded first. Use when: asked to load, switch or put a model on a node; call it at once with the names as written. Not for: listing models (use list_models).",
		Params: objSchema([]string{"model", "node"}, map[string]any{"model": str("model name as the person wrote it, e.g. qwen3-coder-30b or 7B"), "node": str("node name as the person wrote it, e.g. node01")})},
	actUnload: {Name: actUnload, Description: "Unloads the model a node has loaded after the person says yes; the file stays on disk. Use when: asked to unload or free up a node's memory; call it at once. Not for: switching models (use load_model).",
		Params: objSchema([]string{"node"}, map[string]any{"node": str("node name as the person wrote it, e.g. node01")})},
}

// names of the tools this person's chat is offered, in order.
func (ct *clusterTools) names() []string {
	if ct.noCluster {
		return nil
	}
	n := []string{"cluster_status", "list_models", "list_tasks", "task_status", "task_files", "estimate_speed"}
	if ct.plain {
		n = append(n, actStartTask)
	}
	if ct.admin {
		n = append(n, actLoadModel, actUnload)
	}
	if ct.sshOffered() {
		n = append(n, toolSSHRun)
	}
	if ct.apiOffered() {
		n = append(n, toolAPIRequest)
	}
	return n
}

func (ct *clusterTools) tools() []agentTool {
	var out []agentTool
	for _, n := range ct.names() {
		if !ct.isHeld(n) {
			out = append(out, ct.def(n))
		}
	}
	if ct.holding() {
		out = append(out, ct.moreToolsDef())
	}
	if ct.conn != nil {
		out = append(out, ct.conn.defs...)
	}
	out = append(out, ct.recall.tools()...)
	return append(out, ct.skills.tools()...)
}

func (ct *clusterTools) has(name string) bool {
	return name == toolMoreTools || slices.Contains(ct.names(), name) || ct.conn.has(name) || (name == connAllTools && ct.conn.shortlisted()) || ct.skills.has(name) || ct.recall.has(name)
}

// ownSystem is the part of system about Outpost's own tools.
func (ct *clusterTools) ownSystem() string {
	s := ""
	if !ct.noCluster && !ct.held {
		s = ct.rules()
	}
	if !ct.noCluster && !ct.heldRemote {
		s += ct.sshSystem() + ct.apiSystem()
	}
	return s + ct.recall.system() + ct.skills.system()
}

// system is the text added to the system message for these tools.
func (ct *clusterTools) system() string {
	s := ct.ownSystem()
	if ct.conn != nil {
		s += connectorSystem
		if ct.conn.shortlisted() {
			s += fmt.Sprintf(" Only %d of the %d outside tools are listed: the ones that match the person's message. If none fits, call all_tools to see the rest.", len(ct.conn.defs)-1, ct.conn.total)
			ct.note(fmt.Sprintf("Offered %d of %d connector tools that match", len(ct.conn.defs)-1, ct.conn.total))
		}
		if ct.conn.leftOut > 0 {
			ct.note(fmt.Sprintf("%d connector tools left out; switch some off in Settings", ct.conn.leftOut))
		}
	}
	return s
}

func intArg(a map[string]any, k string) int {
	switch v := a[k].(type) {
	case float64:
		return int(v)
	case string:
		var i int
		fmt.Sscan(v, &i)
		return i
	}
	return 0
}

// exactNumbers reads the arguments again with their numbers as written; bodyOnly does that for "body" alone (the rest is
// Outpost's own and read with intArg).
func exactNumbers(raw string, args map[string]any, bodyOnly bool) map[string]any {
	var exact map[string]any
	d := json.NewDecoder(strings.NewReader(raw))
	d.UseNumber()
	if d.Decode(&exact) != nil {
		return args
	}
	if bodyOnly {
		if b, ok := exact["body"]; ok {
			args["body"] = b
		}
		return args
	}
	return exact
}

// run is one tool call from the model: it asks first when the tool changes the cluster, and returns
// the text the model sees.
func (ct *clusterTools) run(ctx context.Context, call toolCall, capChars int) string {
	var args map[string]any
	if err := json.Unmarshal([]byte(call.Args), &args); err != nil {
		return "error: the arguments are not a JSON object: " + err.Error()
	}
	if !ct.has(call.Name) {
		return "Error: this tool is not available to the person you are talking to."
	}
	if ct.conn.has(call.Name) || call.Name == toolAPIRequest {
		// These arguments go on to another service, on the card and on the wire as the model wrote them. As a float64 a long
		// id loses its last digits: 1234567890123456789 became 1234567890123456800, somebody else's message or order.
		args = exactNumbers(call.Args, args, call.Name == toolAPIRequest)
	}
	// What the project's read tools read in this answer counts here too: a cloned project's file is outside
	// text, and any project file is text nobody typed.
	if pj := projectCtxFrom(ctx); pj != nil {
		if pj.tainted() {
			ct.setTainted()
		}
		if pj.carried() {
			ct.setAddresses(true, nil)
		}
	}
	if ct.recall.has(call.Name) {
		return clipTool(ct.recall.run(ctx, ct, call.Name, args), capChars, "call read_chat again with from= to read on")
	}
	if ct.skills.has(call.Name) {
		return clipTool(ct.skills.run(ctx, ct, call.Name, args), capChars, "ask for something narrower")
	}
	if call.Name == toolMoreTools {
		return ct.openMore() // Outpost's own text, which must arrive whole
	}
	if call.Name == connAllTools {
		ct.note("Listed all connector tools")
		return ct.conn.allTools()
	}
	if ct.conn.has(call.Name) {
		// A call the model wrote as text (textToolCalls gives those the id "textN") may be an echo of a line it read.
		fromText := strings.HasPrefix(call.ID, "text")
		return clipTool(ct.conn.run(ctx, ct, call.Name, args, fromText), capChars, "if the tool takes a page, offset or limit argument, call it again with that to get the rest; otherwise ask for something narrower")
	}
	text, _ := ct.exec(ctx, call.Name, args)
	return clipTool(text, capChars, "ask for something narrower")
}

// exec runs a tool by name; the bool is false when it failed or was not allowed. ct.asked says a typed
// command already had the person's OK.
func (ct *clusterTools) exec(ctx context.Context, name string, a map[string]any) (string, bool) {
	c := ct.c
	switch name {
	case "cluster_status":
		ct.note("Checked cluster status")
		return c.clusterStatusFor(ct.uid, ct.admin), true
	case "list_models":
		ct.note("Listed models")
		return c.listReadyModels(), true
	case "list_tasks":
		n := 10
		if k := intArg(a, "limit"); k > 0 {
			n = min(k, 50)
		}
		// In a project's chat or thread the model took other projects' tasks for this project's work, so it gets only
		// this project's. A typed /tasks is the person asking, and lists them all.
		if ch := c.getChat(ct.chatID); ch != nil && !ct.asked {
			if pid := ch.projectID(); pid != "" {
				ct.note("Listed this project's tasks")
				return c.listProjectTasks(n, ct.uid, pid), true
			}
		}
		ct.note("Listed your tasks")
		return c.listTasksFor(n, ct.uid, false), true
	case "task_status":
		id := argStr(a, "task_id")
		out, isErr := c.taskStatusFor(id, ct.uid, false)
		if c.taskOutsideByID(id) { // the task read outside text; what it wrote may repeat it
			ct.setTainted()
		}
		ct.note("Checked task " + id)
		return out, !isErr
	case "task_files":
		id := argStr(a, "task_id")
		t := c.getTask(id)
		if t == nil || !owns(ct.uid, t.Owner) {
			return "no such task", false
		}
		if c.taskProjectLost(t) {
			return "this task's files belong to a project its owner can no longer open", false
		}
		if c.taskOutsideByID(id) {
			ct.setTainted()
		}
		ct.note("Read files of task " + id)
		out, isErr := c.mcpTool(context.WithValue(ctx, userKey{}, ct.user), "get_files", a)
		return out, !isErr
	case "estimate_speed":
		ct.note("Calculated a speed estimate")
		return c.estimateSpeedTool(a)
	case actStartTask:
		prompt := argStr(a, "prompt")
		if !ct.plain && !ct.asked {
			return "Starting a task is not offered in this conversation.", false
		}
		if prompt == "" {
			return "prompt is required", false
		}
		if !ct.confirm(ctx, actStartTask, "Start a task?", "", prompt, "Planner: a local model (Auto). The plan still waits for your approval before nodes write anything.") {
			return actionDeclined, false
		}
		opt := createOpts{Owner: ct.uid, Via: c.msgr.viaOfChat(ct.chatID, ct.uid)}
		if !ct.asked { // a typed /start is the person's own text
			opt.Written, opt.Known = true, ct.known()
			if ct.isTainted() {
				opt.HoldReason = taintedHold
			}
		}
		t, _, err := c.createTask(createReq{Prompt: prompt, Planner: "auto"}, nil, opt)
		if err != nil {
			return "could not start the task: " + err.Error(), false
		}
		ct.note("Started task " + t.ID)
		return fmt.Sprintf("Started task %s. A local planner works on the plan first; it may ask questions, and the plan waits for the person's approval. Web UI: %s", t.ID, c.mcpLink("/tasks/"+t.ID)), true
	case actLoadModel:
		return ct.loadModel(ctx, argStr(a, "model"), argStr(a, "node"))
	case actUnload:
		return ct.unloadModel(ctx, argStr(a, "node"))
	case toolSSHRun:
		return ct.sshRunTool(ctx, argStr(a, "server"), argStr(a, "command"), intArg(a, "timeout_s"))
	case toolAPIRequest:
		return ct.apiRequestTool(ctx, a)
	}
	return "unknown tool " + name, false
}

const actionDeclined = "The person did not approve this, so it was not done. Say so in your answer and do not try again."

// confirm shows the card and waits; the yes also covers a typed command.
func (ct *clusterTools) confirm(ctx context.Context, kind, title, what, quote, note string) bool {
	// A chat with connectors on takes its tool descriptions from outside servers, so Always allow does not apply
	// to cluster actions there either (AT-12).
	return ct.confirmAlways(ct.isTainted() || ct.conn != nil, ctx, kind, title, what, quote, note)
}

// confirmAlways is confirm where the caller says whether "Always allow" must be ignored (outside text is in the answer).
func (ct *clusterTools) confirmAlways(ignoreAlways bool, ctx context.Context, kind, title, what, quote, note string) bool {
	return ct.ask(ctx, ignoreAlways, false, &ChatPrompt{State: "action", Kind: kind, Title: title, What: what, Quote: quote, Note: note})
}

// ask shows an action card and waits. A typed command (ct.asked) skips it unless force is set.
func (ct *clusterTools) ask(ctx context.Context, ignoreAlways, force bool, p *ChatPrompt) bool {
	if (ct.asked && !force) || (!ignoreAlways && ct.c.alwaysAllowed(ct.uid, p.Kind)) {
		markActed(ctx) // the action goes ahead: this answer is not retried on its own (answerChatNode)
		return true
	}
	p.ID = newID("act")
	p.Seconds, p.Deadline = int(clusterAskTimeout/time.Second), time.Now().Add(clusterAskTimeout).UnixMilli()
	ans := ct.c.askChat(ctx, ct.chatID, p, clusterAskTimeout)
	ct.c.setChatPrompt(ct.chatID, nil)
	switch ans {
	case "yes":
		markActed(ctx)
		return true
	case "always":
		markActed(ctx)
		if !p.NoAlways { // a card without the button is a plain yes, however the answer was sent
			ct.c.setAlwaysAllow(ct.uid, p.Kind, true)
		}
		return true
	}
	ct.note("Skipped: " + strings.ToLower(strings.TrimSuffix(p.Title, "?")) + " (you said no)")
	return false
}

// ---- who may skip the card ----

func (c *Controller) alwaysAllowed(uid, kind string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	if u := c.userByIDLocked(ownerID(uid)); u != nil {
		return slices.Contains(u.Prefs.AlwaysAllow, kind)
	}
	return false
}

func (c *Controller) setAlwaysAllow(uid, kind string, on bool) {
	if !slices.Contains(actionKinds, kind) && !strings.HasPrefix(kind, "mcp:") {
		return
	}
	defer c.prefsSavedNow()
	c.mu.Lock()
	defer c.mu.Unlock()
	u := c.userByIDLocked(ownerID(uid))
	if u == nil {
		return
	}
	has := slices.Contains(u.Prefs.AlwaysAllow, kind)
	switch {
	case on && !has:
		u.Prefs.AlwaysAllow = append(u.Prefs.AlwaysAllow, kind)
	case !on && has:
		u.Prefs.AlwaysAllow = slices.DeleteFunc(u.Prefs.AlwaysAllow, func(k string) bool { return k == kind })
	default:
		return
	}
	c.saveUsersLocked()
}

// ---- names to ids ----

// findOnlineNode finds an online node by name or id; an ambiguous or unknown name says what is available.
func (c *Controller) findOnlineNode(name string) (string, string) {
	name = strings.ToLower(strings.TrimSpace(name))
	type cand struct{ id, label string }
	var all []cand
	c.mu.Lock()
	for id, n := range c.nodes {
		if c.peekLiveLocked(id).conn != nil {
			all = append(all, cand{id, displayName(n)})
		}
	}
	c.mu.Unlock()
	sort.Slice(all, func(i, j int) bool { return all[i].label < all[j].label })
	var names []string
	for _, a := range all {
		names = append(names, a.label)
	}
	if name == "" {
		return "", "Name a node. Online: " + strings.Join(names, ", ")
	}
	for _, a := range all {
		if strings.ToLower(a.label) == name || a.id == name {
			return a.id, ""
		}
	}
	var hits []cand
	for _, a := range all {
		if strings.Contains(strings.ToLower(a.label), name) {
			hits = append(hits, a)
		}
	}
	if len(hits) == 1 {
		return hits[0].id, ""
	}
	if len(hits) > 1 {
		var hn []string
		for _, h := range hits {
			hn = append(hn, h.label)
		}
		return "", "More than one node matches \"" + name + "\": " + strings.Join(hn, ", ")
	}
	return "", "No online node called \"" + name + "\". Online: " + strings.Join(names, ", ")
}

func modelName(m *ModelRec) string { return firstNonEmpty(m.Label, m.Name) }

// findReadyModel finds a ready library model by name or label.
func (c *Controller) findReadyModel(name string) (*ModelRec, string) {
	want := strings.ToLower(strings.TrimSpace(name))
	c.mu.Lock()
	var ready []*ModelRec
	for _, m := range c.models {
		if m.Status == "ready" && !m.Embedding && !m.Speech && !m.Rerank && !m.Decision && !m.Picture {
			ready = append(ready, m)
		}
	}
	c.mu.Unlock()
	sort.Slice(ready, func(i, j int) bool { return ready[i].Name < ready[j].Name })
	if want == "" {
		return nil, "Name a model from list_models."
	}
	for _, m := range ready {
		if strings.ToLower(m.Name) == want || strings.ToLower(m.Label) == want {
			return m, ""
		}
	}
	var hits []*ModelRec
	for _, m := range ready {
		if strings.Contains(strings.ToLower(m.Name+" "+m.Label), want) {
			hits = append(hits, m)
		}
	}
	if len(hits) == 1 {
		return hits[0], ""
	}
	if len(hits) > 1 {
		sort.Slice(hits, func(i, j int) bool { return len(hits[i].Name) < len(hits[j].Name) })
		var hn []string
		for _, h := range hits[:min(len(hits), 6)] {
			hn = append(hn, modelName(h))
		}
		return nil, "More than one model matches \"" + name + "\": " + strings.Join(hn, ", ") + ". Use the full name."
	}
	return nil, "No ready model in the library matches \"" + name + "\"; this tool never downloads models."
}

// listReadyModels is list_models.
func (c *Controller) listReadyModels() string {
	c.mu.Lock()
	var ready []*ModelRec
	manual := map[string]bool{}
	for _, m := range c.models {
		if m.Status == "ready" && !m.Embedding && !m.Speech && !m.Rerank && !m.Decision && !m.Picture {
			ready = append(ready, m)
			manual[m.Name] = m.manualOnly()
		}
	}
	on := map[string][]string{} // model file -> nodes that have it loaded
	for id, lv := range c.lives {
		hb := lv.hb
		if hb == nil {
			continue
		}
		if hb != nil && hb.LoadedModel != "" && c.peekLiveLocked(id).conn != nil {
			if n := c.nodes[id]; n != nil {
				on[hb.LoadedModel] = append(on[hb.LoadedModel], displayName(n))
			}
		}
	}
	c.mu.Unlock()
	if len(ready) == 0 {
		return "No models are ready in the library."
	}
	sort.Slice(ready, func(i, j int) bool { return ready[i].Name < ready[j].Name })
	var sb strings.Builder
	for _, m := range ready {
		fmt.Fprintf(&sb, "- %s (%s)", modelName(m), m.Name)
		if m.BytesTotal >= 1e8 {
			fmt.Fprintf(&sb, ", %.1f GB", float64(m.BytesTotal)/1e9)
		}
		if m.Vision {
			sb.WriteString(", reads images")
		}
		if manual[m.Name] {
			sb.WriteString(", only loaded when a person asks for it")
		}
		if n := on[m.Name]; len(n) > 0 {
			sort.Strings(n)
			sb.WriteString(", loaded on " + strings.Join(n, ", "))
		}
		sb.WriteString("\n")
	}
	return strings.TrimSpace(sb.String())
}

// ---- load and unload (admins only, through the handlers the Load and Unload buttons use) ----

// localCall runs one of the node handlers in process as the given person.
func (c *Controller) localCall(u *User, method, path string, body any) (int, []byte) {
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(method, path, bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	c.withUser(req, u)
	m := http.NewServeMux()
	m.HandleFunc("POST /api/nodes/{id}/load", c.handleLoadModel)
	m.HandleFunc("POST /api/nodes/{id}/unload", c.handleUnloadModel)
	rec := httptest.NewRecorder()
	m.ServeHTTP(rec, req)
	return rec.Code, rec.Body.Bytes()
}

// nodeBlocked says why a node must not be loaded over or unloaded from this chat, or "".
func (ct *clusterTools) nodeBlocked(id string) string {
	if id == ct.node {
		return "That node is answering this conversation right now, so its model cannot be changed from here."
	}
	c := ct.c
	c.mu.Lock()
	busy := c.peekLiveLocked(id).reserved > 0
	c.mu.Unlock()
	if busy {
		return "That node is working on a task or another answer right now; try again when it is free."
	}
	return ""
}

func (ct *clusterTools) loadedOn(id string) string {
	c := ct.c
	c.mu.Lock()
	defer c.mu.Unlock()
	if hb := c.peekLiveLocked(id).hb; hb != nil {
		return hb.LoadedModel
	}
	return ""
}

// loadPick is the model a load names: a ready library model, or a catalog entry that is added to the library on the way.
type loadPick struct {
	name, label string
	bytes       int64
	catalog     bool // not in the library yet: added (nodes download it from Hugging Face) before the load
	direct      bool // nodes download it from Hugging Face
	engine      bool // a vLLM folder model: loaded as before, with no planning
}

// findLoadModel finds what "load X" names: the library first, then the built-in catalog.
func (c *Controller) findLoadModel(name string) (*loadPick, string) {
	m, why := c.findReadyModel(name)
	if m != nil {
		return &loadPick{name: m.Name, label: modelName(m), bytes: m.BytesTotal, direct: m.Storage == "direct", engine: m.Format != ""}, ""
	}
	if strings.HasPrefix(why, "More than one") || strings.TrimSpace(name) == "" {
		return nil, why
	}
	want := strings.ToLower(strings.TrimSpace(name))
	var hits []CatalogEntry
	c.mu.Lock()
	for _, e := range catalogNow() {
		if e.Embedding || e.Speech || e.Rerank || e.Decision {
			continue
		}
		if lm := c.models[e.ID]; lm != nil && lm.Status != "failed" {
			continue // in the library but not ready yet (downloading): findReadyModel already said no
		}
		if strings.ToLower(e.ID) == want || strings.ToLower(e.Label) == want {
			hits = []CatalogEntry{e}
			break
		}
		if !e.Hidden && strings.Contains(strings.ToLower(e.ID+" "+e.Label), want) {
			hits = append(hits, e)
		}
	}
	c.mu.Unlock()
	switch {
	case len(hits) == 1:
		e := hits[0]
		return &loadPick{name: e.ID, label: firstNonEmpty(e.Label, e.ID), bytes: e.Bytes, catalog: true, direct: true}, ""
	case len(hits) > 1:
		sort.Slice(hits, func(i, j int) bool { return len(hits[i].ID) < len(hits[j].ID) })
		var hn []string
		for _, h := range hits[:min(len(hits), 6)] {
			hn = append(hn, firstNonEmpty(h.Label, h.ID))
		}
		return nil, "No library model matches \"" + name + "\", and more than one catalog model does: " + strings.Join(hn, ", ") + ". Use the full name."
	}
	return nil, "No model in the library or the catalog matches \"" + name + "\". Ready models: use list_models (or /models)."
}

// planNamedLoad works out what loading one named model on one node takes: a download, removals to make room
// (by the same rules as Auto in chat: chat_switch.go), and the model it replaces. c.mu must not be held.
func (c *Controller) planNamedLoad(id string, pk *loadPick) (*chatLoadPlan, string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	n, hb := c.nodes[id], c.peekLiveLocked(id).hb
	if n == nil || n.Hello == nil || hb == nil {
		return nil, "that node has not reported in yet; try again in a moment"
	}
	if pk.engine {
		on := false
		for _, sm := range n.Hello.Models {
			on = on || sm.Name == pk.name
		}
		return &chatLoadPlan{Node: id, NodeName: c.nodeLabelLocked(id), Model: pk.name, Label: pk.label, Bytes: pk.bytes, Download: !on, Prev: hb.LoadedModel, byPerson: true}, ""
	}
	p, why := c.planOnNodeFilter(id, n, hb, needGeneral, pk.name, true, true)
	if p == nil {
		if strings.Contains(why, "llama.cpp") {
			return nil, why
		}
		return nil, "it does not fit that node's memory, or there is no room on its disk even after removing models that may go (never one used in the last day, in use, or the last of its kind)"
	}
	return p, ""
}

// loadNote is the card's explanation of what a load does besides loading.
func loadNote(p *chatLoadPlan, pk *loadPick) string {
	var parts []string
	gb := func(b int64) string { return fmt.Sprintf("%.1f GB", float64(b)/1e9) }
	if p.replaces {
		parts = append(parts, p.NodeName+" has another file under this name, from a model that was removed from the library. It is deleted first.")
	}
	switch {
	case p.Download && pk.catalog:
		parts = append(parts, "It is added to the library, and "+p.NodeName+" downloads "+gb(p.Bytes)+" from Hugging Face first.")
	case p.Download && pk.direct:
		parts = append(parts, p.NodeName+" downloads "+gb(p.Bytes)+" from Hugging Face first.")
	case p.Download:
		parts = append(parts, p.NodeName+" copies "+gb(p.Bytes)+" from the library first.")
	}
	if p.Prev != "" {
		parts = append(parts, "It replaces what is loaded there now ("+p.Prev+"); that file stays on the node.")
	}
	if len(p.Removals) > 0 {
		parts = append(parts, "To make room, these are removed from "+p.NodeName+"'s disk:")
	}
	return strings.Join(parts, " ")
}

func (ct *clusterTools) loadModel(ctx context.Context, model, node string) (string, bool) {
	if !ct.admin {
		return "Only an admin can load models.", false
	}
	pk, why := ct.c.findLoadModel(model)
	if pk == nil {
		return why, false
	}
	id, why := ct.c.findOnlineNode(node)
	if id == "" {
		return why, false
	}
	if why := ct.nodeBlocked(id); why != "" {
		return why, false
	}
	nodeName := ct.c.nodeLabel(id)
	if cur := ct.loadedOn(id); cur == pk.name {
		ct.c.endLoan(id) // asked for by name: no longer only a task's model (task_loans.go)
		return pk.label + " is already loaded on " + nodeName + ".", true
	}
	hand := ct.c.handSeq(id) // a person's Load or Unload from here on, also while the card waits, stops the removals
	plan, why := ct.c.planNamedLoad(id, pk)
	if plan == nil {
		return "Cannot load " + pk.label + " on " + nodeName + ": " + why + ".", false
	}
	what := fmt.Sprintf("Load %s on %s", pk.label, nodeName)
	if pk.bytes > 0 {
		what += fmt.Sprintf(" (%.1f GB)", float64(pk.bytes)/1e9)
	}
	// A typed /load is the person's OK, except when it downloads, removes files or replaces the loaded model: those
	// get a card. Always allow can cover a replace, never a download or a removal.
	weighty := plan.Download || len(plan.Removals) > 0 || plan.Prev != ""
	if !ct.asked || weighty {
		card := &ChatPrompt{State: "action", Kind: actLoadModel, Title: "Load a model on " + nodeName + "?", What: what, Note: loadNote(plan, pk), Removals: plan.Removals, NoAlways: len(plan.Removals) > 0}
		// Always allow covers a plain load only: never a download, a catalog add or a removal.
		ignoreAlways := ct.isTainted() || ct.conn != nil || len(plan.Removals) > 0 || plan.Download || pk.catalog
		if !ct.ask(ctx, ignoreAlways, ct.asked, card) {
			return actionDeclined, false
		}
		// The card may have waited two minutes: the node must still be free and hold what the card said.
		if why := ct.nodeBlocked(id); why != "" {
			return why, false
		}
		if now := ct.loadedOn(id); now != plan.Prev {
			return "The model on " + nodeName + " changed while waiting for your OK, so nothing was loaded; try again.", false
		}
	}
	if !plan.Download && len(plan.Removals) == 0 && !pk.catalog {
		code, b := ct.c.localCall(ct.user, "POST", "/api/nodes/"+id+"/load", ct.loadBody(id, pk.name))
		if code != 200 {
			return "could not load: " + errText(b), false
		}
		ct.note("Started loading " + pk.label + " on " + nodeName + " (you allowed it)")
		return fmt.Sprintf("Started loading %s on %s. It takes a minute or two; cluster_status shows when it is ready.", pk.label, nodeName), true
	}
	// Adding to the library and removing files take a while: they run on their own, and a failure shows in the node's details.
	u, body := ct.user, ct.loadBody(id, pk.name)
	go func() {
		bctx, cancel := context.WithTimeout(context.WithValue(context.Background(), sinceHandKey{}, planNote{hand: hand}), ct.c.chatLoadLimit(pk.name))
		defer cancel()
		fail := func(err error) {
			log.Printf("load %s on %s from chat failed: %v", pk.name, id, explainErr(err))
			ct.c.setNodeOp(id, OpStatus{Op: "model.load", Target: pk.name, State: "failed", Error: explainErr(err)})
		}
		if pk.catalog {
			if err := ct.c.ensureInLibrary(bctx, pk.name); err != nil {
				fail(err)
				return
			}
		}
		// The card may have waited two minutes, and adding to the library takes a while: check again that
		// the node is free and the same models may go.
		if why := ct.nodeBlocked(id); why != "" {
			fail(errors.New(why))
			return
		}
		if len(plan.Removals) > 0 {
			again, why := ct.c.planNamedLoad(id, pk)
			if again == nil || !sameRemovals(again.Removals, plan.Removals) {
				fail(errors.New("the node changed while waiting for your OK, so nothing was removed; try again" + map[bool]string{true: ": " + why, false: ""}[why != ""]))
				return
			}
		}
		if len(plan.Removals) > 0 {
			if err := ct.c.sourceStillHas(bctx, plan); err != nil {
				fail(fmt.Errorf("nothing was removed: %w", err))
				return
			}
		}
		if err := ct.c.removeForRoom(bctx, plan); err != nil {
			fail(err)
			return
		}
		if code, b := ct.c.localCall(u, "POST", "/api/nodes/"+id+"/load", body); code != 200 {
			fail(errors.New(errText(b)))
		}
	}()
	ct.note("Started loading " + pk.label + " on " + nodeName + " (you allowed it)")
	return fmt.Sprintf("Started loading %s on %s. Fetching %.1f GB first can take a while; cluster_status (or /status) shows when it is ready, and the Nodes page shows any failure.", pk.label, nodeName, float64(plan.Bytes)/1e9), true
}

func sameRemovals(a, b []evictCand) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Name != b[i].Name {
			return false
		}
	}
	return true
}

// loadBody is the Load button's request for a node, with that node's saved load settings when they are this model's.
// Those of another model (its context, its draft model) do not fit this one: it then loads with its own defaults.
func (ct *clusterTools) loadBody(id, name string) map[string]any {
	body := map[string]any{"name": name, "pool": []string{}}
	pooling := ct.c.poolingOn()
	ct.c.mu.Lock()
	if n := ct.c.nodes[id]; n != nil && n.LoadPrefs != nil && n.LoadPrefs.Name == name {
		p := n.LoadPrefs
		body["ctx"], body["gpu_layers"], body["threads"], body["extra_args"] = p.Ctx, p.GPULayers, p.Threads, strings.Join(p.ExtraArgs, " ")
		body["cpu_moe"], body["cache_type"], body["flash_attn"], body["draft"], body["parallel"] = p.CPUMoe, p.CacheType, p.FlashAttn, p.Draft, p.Parallel
		body["split_mode"] = p.SplitMode
		// Its pool too, while every helper is there: a load without it takes the pool apart.
		if pooling && !slices.ContainsFunc(n.Pool, func(h string) bool { return ct.c.peekLiveLocked(h).conn == nil }) {
			body["pool"] = append([]string{}, n.Pool...)
		}
	}
	ct.c.mu.Unlock()
	return body
}

func (ct *clusterTools) unloadModel(ctx context.Context, node string) (string, bool) {
	if !ct.admin {
		return "Only an admin can unload models.", false
	}
	id, why := ct.c.findOnlineNode(node)
	if id == "" {
		return why, false
	}
	nodeName := ct.c.nodeLabel(id)
	cur := ct.loadedOn(id)
	if cur == "" {
		return "Nothing is loaded on " + nodeName + ".", true
	}
	if why := ct.nodeBlocked(id); why != "" {
		return why, false
	}
	if !ct.confirm(ctx, actUnload, "Unload the model on "+nodeName+"?", "Unload "+cur+" from "+nodeName, "", "The model file stays on the node, so loading it again is quick.") {
		return actionDeclined, false
	}
	// The card may have waited two minutes: the node must still be free and hold the model the card named.
	if why := ct.nodeBlocked(id); why != "" {
		return why, false
	}
	if now := ct.loadedOn(id); now != cur {
		return "The model on " + nodeName + " changed while waiting for your OK, so nothing was unloaded.", false
	}
	code, b := ct.c.localCall(ct.user, "POST", "/api/nodes/"+id+"/unload", map[string]any{})
	if code != 200 {
		return "could not unload: " + errText(b), false
	}
	ct.note("Unloaded " + cur + " from " + nodeName + " (you allowed it)")
	return "Unloaded " + cur + " from " + nodeName + ".", true
}
