package main

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"outpost/internal/toolscript"
)

// tool_script: the model writes one short script that calls the chat's other tools as functions and gets
// back only what the script prints (docs/roadmap/tool-scripts.md). It saves a small model's context twice:
// several calls cost one turn, and a long result stays in a variable instead of the conversation.
//
// The script runs inside the controller in a locked-down interpreter (internal/toolscript): it has no
// files, no network, no imports and no clock, and its steps and memory are counted. The only thing it can
// do is call a tool, and every such call goes through the same function a direct call does (the dispatch
// closure in chatWithToolset). So a tool that shows a card when called directly shows the same card when a
// script calls it, outside text marks the answer the same way, and a tool the person is not offered is
// not there. A script never reaches a node: run_code cannot be called from one.
const (
	toolScript = "tool_script"

	scriptMaxCalls      = 20     // tool calls in one script
	scriptCallsPerReply = 40     // tool calls from scripts in one answer
	scriptInnerCap      = 60_000 // characters of one tool result a script may hold (a direct call's result is cut to fit the context)
	scriptMinCtx        = 6000   // tokens of context below which the tool is not offered: its description would cost more than it saves
)

// scriptSystem is added to the system message when the tool is offered. Without it a small model often
// starts calling tools one at a time and runs out of turns (the probe, 2026-12-22).
const scriptSystem = "\n\nWhen a job needs more than two tool calls (the same tool for several items, or one call feeding the next), or a tool's result is long and you need only part of it, write one short script for the " + toolScript + " tool instead of calling the tools one at a time."

var toolScriptDef = agentTool{Name: toolScript,
	Description: "Runs a short Python script in which every other tool is a function, and returns only what the script prints. " +
		"Use when: the job needs several tool calls (a loop over items, one call feeding the next), or a tool's result is long and you need a few lines of it. " +
		"Not for: a single call (call that tool directly). " +
		"Call tools with named arguments; each returns text, e.g. page = read_page(url=\"https://example.com\"). json.loads(text) parses JSON. " +
		"Keep long results in variables and print only what you need. Basic Python only: no import, no try/except, no files. At most 20 tool calls.",
	Params: objSchema([]string{"script"}, map[string]any{"script": str("the script, e.g. for it in json.loads(list_items()): print(it[\"id\"], it[\"title\"])")})}

// scriptOffered: the tool is offered where it earns the room its description takes in every request. That is
// an answer with tools whose results are long or come one item at a time: a project's files, connector
// tools, saved web APIs and servers. A chat with only the web pair or the cluster tools goes without, so
// its request is what it was before.
func scriptOffered(ts chatToolset, tools []agentTool, ctxTok int) bool {
	if ts.noScript || ctxTok < scriptMinCtx {
		return false
	}
	ct := ts.cluster
	if ts.project == nil && !(ct != nil && (ct.conn != nil || ct.apiOffered() || ct.sshOffered())) {
		return false
	}
	n := 0
	for _, t := range tools {
		if scriptable(t.Name) {
			n++
		}
	}
	return n >= 2
}

// scriptable: tools a script may call. run_code starts a program on a node, which is a different thing
// with its own rules, and a script calling a script would only hide calls from the limits.
func scriptable(name string) bool { return name != toolScript && name != "run_code" }

// scriptRun is the state scripts share within one answer.
type scriptRun struct {
	calls int // tool calls scripts made in this answer
}

// runToolScript runs one tool_script call. tools is what the answer may call right now; dispatch runs one
// call exactly as a direct call would and returns the text for the model.
func (c *Controller) runToolScript(ctx context.Context, sr *scriptRun, argsJSON string, tools []agentTool, alias func(string) string, capChars int, dispatch func(call WireToolCall, capChars int) string) (text string, called []string) {
	if alias == nil {
		alias = func(string) string { return "" }
	}
	src, ok := scriptArg(argsJSON)
	if !ok {
		return "Error: give the script as text in the \"script\" argument.", nil
	}
	var st []toolscript.Tool
	for _, t := range tools {
		if scriptable(t.Name) {
			st = append(st, toolscript.Tool{Name: t.Name, Required: positional(t.Params), Alias: alias(t.Name)})
		}
	}
	left := scriptCallsPerReply - sr.calls
	if left <= 0 {
		return fmt.Sprintf("Error: scripts have made %d tool calls in this answer, which is the most allowed. Answer from what you have.", sr.calls), nil
	}
	n := 0
	res := toolscript.Run(ctx, src, st, func(_ context.Context, name, args string) string {
		if !scriptable(name) {
			return "Error: " + name + " cannot be called from a script."
		}
		n++
		sr.calls++
		called = append(called, name)
		var call WireToolCall
		call.ID, call.Type = fmt.Sprintf("script%d", sr.calls), "function"
		call.Function.Name, call.Function.Arguments = name, args
		return dispatch(call, scriptInnerCap)
	}, toolscript.Limits{MaxCalls: min(scriptMaxCalls, left)})

	out := clipTool(strings.TrimRight(res.Output, "\n"), capChars, "print less: only the lines you need")
	if res.Cut {
		out += "\n[The script printed more than is kept. Print less.]"
	}
	if res.Err == "" {
		if out == "" {
			return fmt.Sprintf("The script ran (%s) and printed nothing. Use print() for what you need to see.", countOf(n, "tool call")), called
		}
		return out, called
	}
	text = res.Err
	if out != "" {
		text += "\n\nPrinted before the error:\n" + out
	}
	if n > 0 {
		text += fmt.Sprintf("\n\nThese tool calls ran before the error and are not undone: %s. Do not repeat one that changed something.", strings.Join(called, ", "))
	}
	return text + "\nFix the script and call " + toolScript + " again, or call the tools one at a time.", called
}

// positional is the order arguments given without a name are taken in: the required ones as the tool lists
// them, or the tool's only argument. A connector's schema arrives as JSON, so its list is []any.
func positional(params map[string]any) []string {
	var req []string
	switch r := params["required"].(type) {
	case []string:
		req = append(req, r...)
	case []any:
		for _, v := range r {
			if s, ok := v.(string); ok {
				req = append(req, s)
			}
		}
	}
	if props, _ := params["properties"].(map[string]any); len(req) == 0 && len(props) == 1 {
		for k := range props {
			req = append(req, k)
		}
	}
	return req
}

// scriptArg reads the script from the call's arguments. Some models send the script alone, not in an object.
func scriptArg(argsJSON string) (string, bool) {
	var a struct {
		Script *string `json:"script"`
		Code   *string `json:"code"`
	}
	if err := json.Unmarshal([]byte(argsJSON), &a); err == nil {
		if a.Script != nil {
			return *a.Script, true
		}
		if a.Code != nil {
			return *a.Code, true
		}
		return "", false
	}
	if t := strings.TrimSpace(argsJSON); t != "" && !strings.HasPrefix(t, "{") {
		return argsJSON, true
	}
	return "", false
}

func withoutTool(tools []agentTool, name string) []agentTool {
	out := make([]agentTool, 0, len(tools))
	for _, t := range tools {
		if t.Name != name {
			out = append(out, t)
		}
	}
	return out
}

// scriptAlias is the short name a script may also use for a connector's tool: the tool's own name, without
// the mcp_<connector>_ in front that keeps the offered names apart. Models drop that prefix often.
func (ct *clusterTools) scriptAlias(name string) string {
	if ct == nil || ct.conn == nil {
		return ""
	}
	it, ok := ct.conn.items[name]
	if !ok {
		return ""
	}
	return strings.ReplaceAll(slug(it.tool.Name), "-", "_")
}
